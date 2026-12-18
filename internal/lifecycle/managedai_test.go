package lifecycle

// Apps bound to the box-level moose AI account (managedai.go): the key is asked
// for when the app is installed, written into its fields, revoked when the app
// goes, replaced when the service says it was revoked, and taken away by the
// cancel in Settings.

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onmoose/os/internal/manifest"
	"github.com/onmoose/os/internal/store"
)

const mooseManifest = `
id: mooseapp
manifest_version: 1
name: Moose App
version: "1.0"
compose_file: compose.yml
main_service: app
main_port: 8080
preferred_slugs: [mooseapp]
permissions:
  internet: true
  lan: false
config:
  - app_env: LLM_API_KEY
    title: "Key"
    description: "d"
    secret: true
    role: ai.openai_compatible.api_key
  - app_env: LLM_BASE_URL
    title: "URL"
    description: "d"
    role: ai.openai_compatible.base_url
  - app_env: LLM_MODEL
    title: "Model"
    description: "d"
    role: ai.openai_compatible.model.chat
  - app_env: PLAIN
    title: "Plain"
    description: "d"
`

// fakeManaged is a fake inference service for the lifecycle.
type fakeManaged struct {
	mu      sync.Mutex
	n       int
	issued  []string // instance ids, in order
	revoked []string
	fail    error
	// off makes Available false, the way a cancel does.
	off bool
	// onIssue runs inside IssueKey, after the key exists, like a cancel that
	// lands during the request.
	onIssue func()
}

func (f *fakeManaged) Available() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.off
}

func (f *fakeManaged) IssueKey(_ context.Context, instanceID string) (ManagedKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return ManagedKey{}, f.fail
	}
	f.n++
	f.issued = append(f.issued, instanceID)
	if f.onIssue != nil {
		defer f.onIssue()
	}
	id := "ik_" + string(rune('0'+f.n))
	return ManagedKey{KeyID: id, Key: "msk_" + id, BaseURL: "https://gw.example/v1", Models: map[string]string{"chat": "moose-medium"}}, nil
}

func (f *fakeManaged) RevokeKey(_ context.Context, keyID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revoked = append(f.revoked, keyID)
}

func (f *fakeManaged) lastKey() string { return "msk_ik_" + string(rune('0'+f.n)) }

// mooseEnv is a test env with the moose account and a fake service.
func mooseEnv(t *testing.T) (*testEnv, *fakeManaged) {
	t.Helper()
	e := newTestEnv(t)
	e.createAIAccount(t, "ai_1") // makes u_admin
	now := time.Unix(1_700_000_000, 0)
	if err := e.store.EnsureBoxAIAccount(store.AIAccount{ID: store.BoxAIAccountID, ProviderID: "moose", Label: "moose", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	f := &fakeManaged{}
	e.m.SetManagedAI(f)
	e.writeCatalogApp(t, "mooseapp", mailCompose, mooseManifest)
	e.docker.digests[testImage] = testDigest
	return e, f
}

// mooseInstall installs mooseapp the way the API hands it over: bound to the
// moose account, with placeholder values.
func mooseInstall(t *testing.T, e *testEnv) (store.Instance, error) {
	t.Helper()
	man := mustLoadApp(t, e.m, "mooseapp")
	values, models := PlaceholderSlotValues(man.Manifest, "ai.openai_compatible")
	cfg := []store.InstanceConfig{{AppEnv: "PLAIN", Value: "keep"}}
	for _, f := range man.Manifest.Config {
		if v := values[f.AppEnv]; v != "" {
			cfg = append(cfg, store.InstanceConfig{AppEnv: f.AppEnv, Value: v, Secret: f.Secret})
		}
	}
	bindings := []store.AIBinding{{Slot: "ai.openai_compatible", AccountID: store.BoxAIAccountID, Models: models,
		Envs: []string{"LLM_API_KEY", "LLM_BASE_URL", "LLM_MODEL"}}}
	return e.m.Install(context.Background(), man, Owner{UserID: "u_admin", Username: "admin"}, store.ScopeHousehold, nil, "", cfg, bindings, nil)
}

func TestPlaceholderValuesFillTheChatSlotOnly(t *testing.T) {
	man, err := manifest.Parse([]byte(mooseManifest))
	if err != nil {
		t.Fatal(err)
	}
	values, models := PlaceholderSlotValues(man, "ai.openai_compatible")
	if len(values) != 3 || values["LLM_API_KEY"] == "" || values["LLM_BASE_URL"] == "" || values["LLM_MODEL"] == "" {
		t.Fatalf("values = %v", values)
	}
	if got := models["model.chat"]; len(got) != 1 || got[0] == "" {
		t.Fatalf("models = %v", models)
	}
	if v, m := PlaceholderSlotValues(man, "ai.anthropic"); len(v) != 0 || len(m) != 0 {
		t.Fatalf("a slot the app has not: %v %v", v, m)
	}
}

func TestInstallAsksForTheKeyAndWritesIt(t *testing.T) {
	e, f := mooseEnv(t)
	inst, err := mooseInstall(t, e)
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if len(f.issued) != 1 || f.issued[0] != inst.ID {
		t.Fatalf("issued for %v, want the new instance %s", f.issued, inst.ID)
	}
	app := readOverrideEnv(t, e, inst.ID).Services["app"].Environment
	if app["LLM_API_KEY"] != "msk_ik_1" || app["LLM_BASE_URL"] != "https://gw.example/v1" || app["LLM_MODEL"] != "moose-medium" || app["PLAIN"] != "keep" {
		t.Fatalf("override env = %v", app)
	}
	for _, c := range mustConfig(t, e, inst.ID) {
		if c.AppEnv == "LLM_API_KEY" && !c.Secret {
			t.Fatal("the key is not marked secret")
		}
		if strings.Contains(c.Value, "pending") {
			t.Fatalf("a placeholder was stored: %+v", c)
		}
	}
	b, _ := e.store.ListInstanceAIBindings(inst.ID)
	if len(b) != 1 || b[0].AccountID != store.BoxAIAccountID || b[0].Models["model.chat"][0] != "moose-medium" {
		t.Fatalf("bindings = %+v", b)
	}
	k, err := e.store.GetInferenceKey(inst.ID)
	if err != nil || k.KeyID != "ik_1" || k.Key != "msk_ik_1" || k.BaseURL != "https://gw.example/v1" {
		t.Fatalf("key row = %+v (%v)", k, err)
	}
}

func mustConfig(t *testing.T, e *testEnv, id string) []store.InstanceConfig {
	t.Helper()
	c, err := e.store.GetInstanceConfig(id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestUninstallRevokesTheKey(t *testing.T) {
	e, f := mooseEnv(t)
	inst, err := mooseInstall(t, e)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.m.Uninstall(context.Background(), inst.ID); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	if len(f.revoked) != 1 || f.revoked[0] != "ik_1" {
		t.Fatalf("revoked = %v", f.revoked)
	}
	if keys, _ := e.store.ListInferenceKeys(); len(keys) != 0 {
		t.Fatalf("key rows = %+v", keys)
	}
}

func TestUninstallOfAnAppWithoutAKeyRevokesNothing(t *testing.T) {
	e, f := mooseEnv(t)
	inst := installAIApp(t, e, "aiapp") // bound to a user account
	if err := e.m.Uninstall(context.Background(), inst.ID); err != nil {
		t.Fatal(err)
	}
	if len(f.revoked) != 0 || len(f.issued) != 0 {
		t.Fatalf("issued %v, revoked %v", f.issued, f.revoked)
	}
}

func TestFailedInstallRevokesTheKeyItAskedFor(t *testing.T) {
	e, f := mooseEnv(t)
	// The key is asked for before the app starts, so a failed start is a
	// failure after the key exists.
	e.docker.composeUpErr = errors.New("compose up failed")
	if _, err := mooseInstall(t, e); err == nil {
		t.Fatal("the install must fail")
	}
	if len(f.issued) != 1 || len(f.revoked) != 1 || f.revoked[0] != "ik_1" {
		t.Fatalf("issued %v, revoked %v: a key for an app that was never installed must be revoked", f.issued, f.revoked)
	}
	if list, _ := e.store.List(); len(list) != 0 {
		t.Fatalf("rows left: %v", list)
	}
}

func TestInstallWithoutTheServiceFailsPlainly(t *testing.T) {
	e, _ := mooseEnv(t)
	e.m.SetManagedAI(nil)
	_, err := mooseInstall(t, e)
	if !errors.Is(err, ErrManagedAIOff) {
		t.Fatalf("err = %v", err)
	}
	if list, _ := e.store.List(); len(list) != 0 {
		t.Fatalf("a failed install left rows: %v", list)
	}
}

func TestInstallKeyRefusalFailsTheInstallAndLeavesNothing(t *testing.T) {
	e, f := mooseEnv(t)
	f.fail = errors.New("[placeholder] AI is paused")
	_, err := mooseInstall(t, e)
	if err == nil || !strings.Contains(err.Error(), "AI is paused") {
		t.Fatalf("err = %v", err)
	}
	if list, _ := e.store.List(); len(list) != 0 {
		t.Fatalf("rows left: %v", list)
	}
}

// The re-request rule's action: a new key goes into the app and the app is
// restarted; the old key is not revoked by the box (the service did that).
func TestReissueGivesANewKeyAndRestarts(t *testing.T) {
	e, f := mooseEnv(t)
	inst, err := mooseInstall(t, e)
	if err != nil {
		t.Fatal(err)
	}
	before := composeUps(e, inst.ID)
	if err := e.m.ReissueManagedKey(context.Background(), inst.ID, ""); err != nil {
		t.Fatalf("reissue: %v", err)
	}
	if len(f.issued) != 2 {
		t.Fatalf("issued = %v", f.issued)
	}
	app := readOverrideEnv(t, e, inst.ID).Services["app"].Environment
	if app["LLM_API_KEY"] != "msk_ik_2" || app["PLAIN"] != "keep" {
		t.Fatalf("override env after reissue = %v", app)
	}
	if k, _ := e.store.GetInferenceKey(inst.ID); k.KeyID != "ik_2" || k.ErrorCode != "" {
		t.Fatalf("key row = %+v", k)
	}
	if composeUps(e, inst.ID) != before+1 {
		t.Fatalf("a running app must be recreated once")
	}
}

func TestReissueFailureKeepsTheAppAndReturnsTheError(t *testing.T) {
	e, f := mooseEnv(t)
	inst, _ := mooseInstall(t, e)
	f.fail = errors.New("no payment")
	if err := e.m.ReissueManagedKey(context.Background(), inst.ID, ""); err == nil || err.Error() != "no payment" {
		t.Fatalf("err = %v: the service's own error must reach the caller", err)
	}
	if app := readOverrideEnv(t, e, inst.ID).Services["app"].Environment; app["LLM_API_KEY"] != "msk_ik_1" {
		t.Fatalf("the app's key changed on a failed reissue: %v", app)
	}
}

func TestReissueOfAnAppNotOnMooseDoesNothing(t *testing.T) {
	e, f := mooseEnv(t)
	inst := installAIApp(t, e, "aiapp")
	if err := e.m.ReissueManagedKey(context.Background(), inst.ID, ""); err != nil {
		t.Fatal(err)
	}
	if len(f.issued) != 0 {
		t.Fatalf("a key was asked for an app that is not on moose: %v", f.issued)
	}
}

// Cancel: the fields leave the apps and the apps restart showing nothing set.
func TestClearManagedAI(t *testing.T) {
	e, _ := mooseEnv(t)
	inst, err := mooseInstall(t, e)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := e.m.ClearManagedAI()
	if err != nil || len(ids) != 1 || ids[0] != inst.ID {
		t.Fatalf("ids = %v (%v)", ids, err)
	}
	before := composeUps(e, inst.ID)
	if err := e.m.RestampConfig(context.Background(), ids); err != nil {
		t.Fatal(err)
	}
	app := readOverrideEnv(t, e, inst.ID).Services["app"].Environment
	for _, k := range []string{"LLM_API_KEY", "LLM_BASE_URL", "LLM_MODEL"} {
		if _, ok := app[k]; ok {
			t.Fatalf("%s is still in the app: %v", k, app)
		}
	}
	if app["PLAIN"] != "keep" {
		t.Fatalf("a field the account did not give was cleared: %v", app)
	}
	if composeUps(e, inst.ID) != before+1 {
		t.Fatal("the app was not restarted")
	}
	if b, _ := e.store.ListInstanceAIBindings(inst.ID); len(b) != 0 {
		t.Fatalf("bindings = %+v", b)
	}
	// Bound again by hand after turning access back on: a config edit.
	f2 := e.m.managed.(*fakeManaged)
	man, _ := manifest.Parse([]byte(mooseManifest))
	values, models := PlaceholderSlotValues(man, "ai.openai_compatible")
	var cfg []store.InstanceConfig
	for _, f := range man.Config {
		if v := values[f.AppEnv]; v != "" {
			cfg = append(cfg, store.InstanceConfig{AppEnv: f.AppEnv, Value: v, Secret: f.Secret})
		}
	}
	err = e.m.UpdateConfig(context.Background(), inst.ID, func(*manifest.Manifest, []store.InstanceConfig, []store.AIBinding) (ConfigChange, error) {
		return ConfigChange{Values: cfg, Slots: []string{"ai.openai_compatible"},
			Bindings: []store.AIBinding{{Slot: "ai.openai_compatible", AccountID: store.BoxAIAccountID, Models: models,
				Envs: []string{"LLM_API_KEY", "LLM_BASE_URL", "LLM_MODEL"}}}}, nil
	})
	if err != nil {
		t.Fatalf("bind by hand: %v", err)
	}
	app = readOverrideEnv(t, e, inst.ID).Services["app"].Environment
	if app["LLM_API_KEY"] != f2.lastKey() || strings.Contains(app["LLM_MODEL"], "pending") {
		t.Fatalf("env after binding by hand = %v", app)
	}
	if k, err := e.store.GetInferenceKey(inst.ID); err != nil || k.Key != f2.lastKey() {
		t.Fatalf("key row = %+v (%v)", k, err)
	}
}

// A config edit that takes moose away from the app revokes its key.
func TestEditingAwayFromMooseRevokesTheKey(t *testing.T) {
	e, f := mooseEnv(t)
	inst, err := mooseInstall(t, e)
	if err != nil {
		t.Fatal(err)
	}
	err = e.m.UpdateConfig(context.Background(), inst.ID, func(*manifest.Manifest, []store.InstanceConfig, []store.AIBinding) (ConfigChange, error) {
		return ConfigChange{Values: []store.InstanceConfig{{AppEnv: "PLAIN", Value: "keep"}}, Slots: []string{"ai.openai_compatible"}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.revoked) != 1 || f.revoked[0] != "ik_1" {
		t.Fatalf("revoked = %v", f.revoked)
	}
	if keys, _ := e.store.ListInferenceKeys(); len(keys) != 0 {
		t.Fatalf("key rows = %+v", keys)
	}
}

// An edit that leaves the app on moose and changes a plain value keeps the key.
func TestEditingAPlainValueKeepsTheKey(t *testing.T) {
	e, f := mooseEnv(t)
	inst, _ := mooseInstall(t, e)
	cur := mustConfig(t, e, inst.ID)
	for i := range cur {
		if cur[i].AppEnv == "PLAIN" {
			cur[i].Value = "changed"
		}
	}
	err := e.m.UpdateConfig(context.Background(), inst.ID, func(*manifest.Manifest, []store.InstanceConfig, []store.AIBinding) (ConfigChange, error) {
		return ConfigChange{Values: cur}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.issued) != 1 || len(f.revoked) != 0 {
		t.Fatalf("issued %v, revoked %v", f.issued, f.revoked)
	}
	if app := readOverrideEnv(t, e, inst.ID).Services["app"].Environment; app["LLM_API_KEY"] != "msk_ik_1" || app["PLAIN"] != "changed" {
		t.Fatalf("env = %v", app)
	}
}

// A cancel that lands while an install is asking for its key: the install is
// undone and the key revoked, so no app is left bound to moose after the cancel.
func TestInstallLosesToACancelThatLandsDuringTheKeyRequest(t *testing.T) {
	e, f := mooseEnv(t)
	f.onIssue = func() { f.off = true }
	_, err := mooseInstall(t, e)
	if !errors.Is(err, ErrManagedAICancelled) {
		t.Fatalf("err = %v", err)
	}
	if len(f.revoked) != 1 || f.revoked[0] != "ik_1" {
		t.Fatalf("revoked = %v", f.revoked)
	}
	if list, _ := e.store.List(); len(list) != 0 {
		t.Fatalf("rows left: %v", list)
	}
	if keys, _ := e.store.ListInferenceKeys(); len(keys) != 0 {
		t.Fatalf("key rows left: %+v", keys)
	}
}

// The same for a save that binds an installed app to moose.
func TestConfigEditLosesToACancelThatLandsDuringTheKeyRequest(t *testing.T) {
	e, f := mooseEnv(t)
	inst, err := mooseInstall(t, e)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.ClearManagedAI(); err != nil {
		t.Fatal(err)
	}
	man, _ := manifest.Parse([]byte(mooseManifest))
	values, models := PlaceholderSlotValues(man, "ai.openai_compatible")
	var cfg []store.InstanceConfig
	for _, fld := range man.Config {
		if v := values[fld.AppEnv]; v != "" {
			cfg = append(cfg, store.InstanceConfig{AppEnv: fld.AppEnv, Value: v, Secret: fld.Secret})
		}
	}
	f.revoked = nil
	f.onIssue = func() { f.off = true }
	err = e.m.UpdateConfig(context.Background(), inst.ID, func(*manifest.Manifest, []store.InstanceConfig, []store.AIBinding) (ConfigChange, error) {
		return ConfigChange{Values: cfg, Slots: []string{"ai.openai_compatible"},
			Bindings: []store.AIBinding{{Slot: "ai.openai_compatible", AccountID: store.BoxAIAccountID, Models: models,
				Envs: []string{"LLM_API_KEY", "LLM_BASE_URL", "LLM_MODEL"}}}}, nil
	})
	if !errors.Is(err, ErrManagedAICancelled) {
		t.Fatalf("err = %v", err)
	}
	if b, _ := e.store.ListInstanceAIBindings(inst.ID); len(b) != 0 {
		t.Fatalf("bindings = %+v", b)
	}
	if len(f.revoked) != 1 {
		t.Fatalf("revoked = %v: the new key must be revoked", f.revoked)
	}
	app := readOverrideEnv(t, e, inst.ID).Services["app"].Environment
	if _, ok := app["LLM_API_KEY"]; ok {
		t.Fatalf("the app holds a key after a cancel: %v", app)
	}
	if keys, _ := e.store.ListInferenceKeys(); len(keys) != 0 {
		t.Fatalf("key rows = %+v", keys)
	}
}

// breakOverride makes the app's override unreadable, so the next rewrite of it
// fails, and returns a func that puts it back.
func breakOverride(t *testing.T, e *testEnv, id string) func() {
	t.Helper()
	p := filepath.Join(e.stateDir, "instances", id, "compose.override.yml")
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("services: ["), 0o644); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.WriteFile(p, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// mooseBindChange binds the app's AI slot to the moose account, the way the
// API hands a config edit over.
func mooseBindChange(*manifest.Manifest, []store.InstanceConfig, []store.AIBinding) (ConfigChange, error) {
	man, _ := manifest.Parse([]byte(mooseManifest))
	values, models := PlaceholderSlotValues(man, "ai.openai_compatible")
	cfg := []store.InstanceConfig{{AppEnv: "PLAIN", Value: "keep"}}
	for _, f := range man.Config {
		if v := values[f.AppEnv]; v != "" {
			cfg = append(cfg, store.InstanceConfig{AppEnv: f.AppEnv, Value: v, Secret: f.Secret})
		}
	}
	return ConfigChange{Values: cfg, Slots: []string{"ai.openai_compatible"},
		Bindings: []store.AIBinding{{Slot: "ai.openai_compatible", AccountID: store.BoxAIAccountID, Models: models,
			Envs: []string{"LLM_API_KEY", "LLM_BASE_URL", "LLM_MODEL"}}}}, nil
}

// A new key whose file write fails is revoked, so the app's own check finds the
// row's key revoked and asks again, and the next try writes it.
func TestReissueWhoseFileWriteFailsRevokesTheNewKeyAndRetries(t *testing.T) {
	e, f := mooseEnv(t)
	inst, err := mooseInstall(t, e)
	if err != nil {
		t.Fatal(err)
	}
	restore := breakOverride(t, e, inst.ID)
	if err := e.m.ReissueManagedKey(context.Background(), inst.ID, ""); err == nil {
		t.Fatal("reissue with an unwritable file succeeded")
	}
	if len(f.revoked) != 1 || f.revoked[0] != "ik_2" {
		t.Fatalf("revoked = %v: the key the app never got must be revoked", f.revoked)
	}
	restore()
	if err := e.m.ReissueManagedKey(context.Background(), inst.ID, ""); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if app := readOverrideEnv(t, e, inst.ID).Services["app"].Environment; app["LLM_API_KEY"] != "msk_ik_3" {
		t.Fatalf("env after the retry = %v", app)
	}
	if k, _ := e.store.GetInferenceKey(inst.ID); k.KeyID != "ik_3" {
		t.Fatalf("key row = %+v", k)
	}
}

// A new key whose values cannot be stored is revoked: no row will ever name it.
func TestReissueWhoseStoreWriteFailsRevokesTheNewKey(t *testing.T) {
	e, f := mooseEnv(t)
	inst, err := mooseInstall(t, e)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(e.stateDir, "moose.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER fail_config BEFORE INSERT ON instance_config BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if err := e.m.ReissueManagedKey(context.Background(), inst.ID, ""); err == nil {
		t.Fatal("reissue with a failing store succeeded")
	}
	if len(f.revoked) != 1 || f.revoked[0] != "ik_2" {
		t.Fatalf("revoked = %v: the unrecorded key must be revoked", f.revoked)
	}
	if k, _ := e.store.GetInferenceKey(inst.ID); k.KeyID != "ik_1" {
		t.Fatalf("key row = %+v", k)
	}
}

// The same for a save that binds an app to moose: a key whose file write fails
// is revoked.
func TestConfigEditWhoseFileWriteFailsRevokesTheNewKey(t *testing.T) {
	e, f := mooseEnv(t)
	inst, err := mooseInstall(t, e)
	if err != nil {
		t.Fatal(err)
	}
	breakOverride(t, e, inst.ID)
	if err := e.m.UpdateConfig(context.Background(), inst.ID, mooseBindChange); err == nil {
		t.Fatal("save with an unwritable file succeeded")
	}
	if len(f.revoked) != 1 || f.revoked[0] != "ik_2" {
		t.Fatalf("revoked = %v", f.revoked)
	}
}

// A save that loses to a cancel undoes only its own app. The other apps on
// moose are the cancel's to clear and restart, so its clear still finds them.
func TestConfigEditLosingToACancelLeavesOtherAppsToTheCancel(t *testing.T) {
	e, f := mooseEnv(t)
	other, err := mooseInstall(t, e)
	if err != nil {
		t.Fatal(err)
	}
	// A second app, not on moose yet.
	man2 := strings.NewReplacer("id: mooseapp", "id: mooseapp2", "[mooseapp]", "[mooseapp2]").Replace(mooseManifest)
	e.writeCatalogApp(t, "mooseapp2", mailCompose, man2)
	inst, err := e.m.Install(context.Background(), mustLoadApp(t, e.m, "mooseapp2"), Owner{UserID: "u_admin", Username: "admin"},
		store.ScopeHousehold, nil, "", []store.InstanceConfig{{AppEnv: "PLAIN", Value: "keep"}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	// The cancel's flag lands while the save asks for its key; its revoke and
	// clear have not run yet.
	f.onIssue = func() { f.off = true }
	if err := e.m.UpdateConfig(context.Background(), inst.ID, mooseBindChange); !errors.Is(err, ErrManagedAICancelled) {
		t.Fatalf("err = %v", err)
	}
	if b, _ := e.store.ListInstanceAIBindings(inst.ID); len(b) != 0 {
		t.Fatalf("the saving app is still bound: %+v", b)
	}
	if b, _ := e.store.ListInstanceAIBindings(other.ID); len(b) != 1 {
		t.Fatalf("the other app's binding was cleared by the save: %+v", b)
	}
	if _, err := e.store.GetInferenceKey(other.ID); err != nil {
		t.Fatalf("the other app's key row was cleared by the save: %v", err)
	}
	// The cancel's own clear still finds the other app, so it restarts it.
	ids, err := e.m.ClearManagedAI()
	if err != nil || len(ids) != 1 || ids[0] != other.ID {
		t.Fatalf("cancel's clear = %v (%v)", ids, err)
	}
}

// A revoke the check found for a key a save has since replaced makes no second
// key and no second restart.
func TestReissueForAKeyAlreadyReplacedDoesNothing(t *testing.T) {
	e, f := mooseEnv(t)
	inst, err := mooseInstall(t, e)
	if err != nil {
		t.Fatal(err)
	}
	// The check probed ik_1; a reissue then replaced it with ik_2.
	if err := e.m.ReissueManagedKey(context.Background(), inst.ID, "ik_1"); err != nil {
		t.Fatal(err)
	}
	before := composeUps(e, inst.ID)
	if err := e.m.ReissueManagedKey(context.Background(), inst.ID, "ik_1"); err != nil {
		t.Fatal(err)
	}
	if len(f.issued) != 2 || composeUps(e, inst.ID) != before {
		t.Fatalf("issued %v, ups %d -> %d: a replaced key must not be replaced again", f.issued, before, composeUps(e, inst.ID))
	}
	if k, _ := e.store.GetInferenceKey(inst.ID); k.KeyID != "ik_2" {
		t.Fatalf("key row = %+v", k)
	}
}
