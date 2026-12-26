package api

// moose's AI on a hosted box at the API boundary: the box-level account every
// user can bind to and nobody can edit or delete, its placeholder resolution, the
// admin's cancel behind the re-prompt, and the plain-words AI state of an app.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onmoose/os/internal/auth"
	"github.com/onmoose/os/internal/inference"
	"github.com/onmoose/os/internal/manifest"
	"github.com/onmoose/os/internal/store"
)

// fakeInference is the box's AI service as the API sees it.
type fakeInference struct {
	mu        sync.Mutex
	st        inference.Status
	sub       inference.SubscriptionState
	refreshes int
	// onRefresh runs inside a refresh, to make the account as a read of a plan
	// does.
	onRefresh func()
}

func (f *fakeInference) Subscription() inference.SubscriptionState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sub
}

func (f *fakeInference) RefreshSubscription(context.Context) inference.SubscriptionState {
	f.mu.Lock()
	f.refreshes++
	fn := f.onRefresh
	st := f.sub
	f.mu.Unlock()
	if fn != nil {
		fn()
	}
	return st
}

func (f *fakeInference) Status() inference.Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.st
}

// mooseHarness is an AI harness with the moose account made and a registered
// service. alice is the admin.
func mooseHarness(t *testing.T) (*harness, *fakeInference) {
	t.Helper()
	h, _ := aiHarness(t)
	f := &fakeInference{st: inference.Status{Registered: true}}
	h.apiSrv.SetInference(f)
	now := time.Now()
	if err := h.st.EnsureBoxAIAccount(store.AIAccount{ID: store.BoxAIAccountID, ProviderID: "moose", Label: "moose", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	return h, f
}

// mooseAntlerHarness is mooseHarness with the given entry (a JSON object) in
// the catalog's AI providers, which the lifecycle reads for the Antler models.
func mooseAntlerHarness(t *testing.T, entry string) (*harness, *fakeInference) {
	t.Helper()
	h, _ := aiHarnessWith(t, entry)
	f := &fakeInference{st: inference.Status{Registered: true}}
	h.apiSrv.SetInference(f)
	now := time.Now()
	if err := h.st.EnsureBoxAIAccount(store.AIAccount{ID: store.BoxAIAccountID, ProviderID: "moose", Label: "moose", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	return h, f
}

func (h *harness) accountIDs() []AIAccountDTO {
	h.t.Helper()
	code, raw := h.doRaw("GET", "/api/v1/ai-accounts", nil)
	if code != http.StatusOK {
		h.t.Fatalf("list = %d %s", code, raw)
	}
	return decodeRaw[struct {
		Accounts []AIAccountDTO `json:"accounts"`
	}](h.t, raw).Accounts
}

// seedMooseApp is an installed, stopped app bound to the moose account through
// its OpenAI-compatible slot, with the key row the lifecycle would have made.
func (h *harness) seedMooseApp(id, ownerID string) {
	h.t.Helper()
	h.seedAIApp(id, "AI Demo", ownerID, "")
	cfg := []store.InstanceConfig{
		{AppEnv: "CUSTOM_API_KEY", Value: "msk_live", Secret: true},
		{AppEnv: "CUSTOM_BASE_URL", Value: "https://gw.example/v1"},
		{AppEnv: "CUSTOM_MODELS", Value: "moose-medium"},
		{AppEnv: "SEARCH_KEY", Value: "s"},
	}
	if err := h.st.SetInstanceConfig(id, cfg); err != nil {
		h.t.Fatal(err)
	}
	b := store.AIBinding{Slot: "ai.openai_compatible", AccountID: store.BoxAIAccountID,
		Models: map[string][]string{"models.chat": {"moose-medium"}}, Envs: []string{"CUSTOM_API_KEY", "CUSTOM_BASE_URL", "CUSTOM_MODELS", "CUSTOM_EMBED"}}
	if err := h.st.SetInstanceAIBindings(id, []store.AIBinding{b}); err != nil {
		h.t.Fatal(err)
	}
	if err := h.st.PutInferenceKey(store.InferenceKey{InstanceID: id, KeyID: "ik_1", Key: "msk_live", BaseURL: "https://gw.example/v1", UpdatedAt: time.Now()}); err != nil {
		h.t.Fatal(err)
	}
}

// Every user sees the box account first, and only while the box is registered.
func TestMooseAccountIsListedForEveryUser(t *testing.T) {
	h, f := mooseHarness(t)
	h.setupAdmin("alice", "pass1")
	h.createAIAccount(aiAccountBody("Work"))

	list := h.accountIDs()
	if len(list) != 2 || list[0].ID != store.BoxAIAccountID || !list[0].BoxAccount || list[0].KeySet || list[0].Label != "Antler" {
		t.Fatalf("admin's list = %+v", list)
	}
	if list[1].BoxAccount {
		t.Fatalf("a user's own account is flagged as the box's: %+v", list[1])
	}

	h.addMember("u_bob", "bob", "bobpass")
	h.loginAs("bob", "bobpass")
	if list := h.accountIDs(); len(list) != 1 || list[0].ID != store.BoxAIAccountID {
		t.Fatalf("member's list = %+v", list)
	}

	// Not registered: gone.
	f.mu.Lock()
	f.st = inference.Status{}
	f.mu.Unlock()
	if list := h.accountIDs(); len(list) != 0 {
		t.Fatalf("list while not registered = %+v", list)
	}
}

func TestNoMooseAccountWithoutAService(t *testing.T) {
	h, _ := aiHarness(t) // no SetInference: the appliance
	h.setupAdmin("alice", "pass1")
	if err := h.st.EnsureBoxAIAccount(store.AIAccount{ID: store.BoxAIAccountID, ProviderID: "moose", Label: "moose"}); err != nil {
		t.Fatal(err)
	}
	if list := h.accountIDs(); len(list) != 0 {
		t.Fatalf("list = %+v", list)
	}
	if _, err := h.apiSrv.usableAIAccount(authIdentity(t, h), store.BoxAIAccountID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("usable without a service = %v", err)
	}
}

func authIdentity(t *testing.T, h *harness) auth.Identity {
	t.Helper()
	u, err := h.st.GetUserByUsername("alice")
	if err != nil {
		t.Fatal(err)
	}
	return auth.Identity{User: u}
}

// Nobody edits or deletes the box account like a user's account.
func TestMooseAccountCannotBeEditedOrDeleted(t *testing.T) {
	h, _ := mooseHarness(t)
	h.setupAdmin("alice", "pass1")
	h.elevate("pass1")

	code, _ := h.doRaw("PUT", "/api/v1/ai-accounts/"+store.BoxAIAccountID, map[string]any{"provider_id": "moose", "label": "mine", "api_key": "sk-x"})
	if code != http.StatusNotFound {
		t.Fatalf("edit = %d; want 404", code)
	}
	code, _ = h.doRaw("DELETE", "/api/v1/ai-accounts/"+store.BoxAIAccountID, nil)
	if code != http.StatusNotFound {
		t.Fatalf("delete = %d; want 404", code)
	}
	if got, err := h.st.GetAIAccount(store.BoxAIAccountID); err != nil || got.Label != "moose" || got.APIKey != "" {
		t.Fatalf("account after attempts = %+v (%v)", got, err)
	}
}

// A binding to the box account resolves with values that satisfy `requires`,
// only for the OpenAI-compatible slot, and is usable by a member.
func TestResolveBindingToMoose(t *testing.T) {
	h, _ := mooseHarness(t)
	h.setupAdmin("alice", "pass1")
	acct, err := h.apiSrv.usableAIAccount(authIdentity(t, h), store.BoxAIAccountID)
	if err != nil {
		t.Fatal(err)
	}
	lookup := func(id string) (store.AIAccount, error) {
		if id == store.BoxAIAccountID {
			return acct, nil
		}
		return store.AIAccount{}, store.ErrNotFound
	}
	man := parseAIAppManifest(t)
	cfg, bs, err := resolveInstallWithAI(man, nil, []AIBindingBody{{Slot: "ai.openai_compatible", AccountID: store.BoxAIAccountID}}, lookup, testAIProviders())
	if err != nil {
		t.Fatal(err)
	}
	got := configValues(cfg)
	if got["CUSTOM_API_KEY"] == "" || got["CUSTOM_BASE_URL"] == "" || got["CUSTOM_MODELS"] == "" || got["CUSTOM_EMBED"] != "" {
		t.Fatalf("values = %v: key, address and chat model only", got)
	}
	if len(bs) != 1 || bs[0].AccountID != store.BoxAIAccountID || len(bs[0].Envs) == 0 {
		t.Fatalf("bindings = %+v", bs)
	}
	// A typed value for a field the binding fills is refused, as for any account.
	if _, _, err := resolveInstallWithAI(man, map[string]string{"CUSTOM_BASE_URL": "x"}, []AIBindingBody{{Slot: "ai.openai_compatible", AccountID: store.BoxAIAccountID}}, lookup, testAIProviders()); err == nil {
		t.Fatal("a typed value for a bound field must be refused")
	}
	// A native slot does not fit: moose serves the OpenAI-compatible shape.
	_, _, err = resolveInstallWithAI(man, nil, []AIBindingBody{{Slot: "ai.acme", AccountID: store.BoxAIAccountID}}, lookup, testAIProviders())
	if err == nil || !strings.Contains(err.Error(), "does not work with this app's ai.acme slot") {
		t.Fatalf("native slot err = %v", err)
	}

	// A member can use it, another user's account stays unreachable.
	h.addMember("u_bob", "bob", "bobpass")
	bob, _ := h.st.GetUserByUsername("bob")
	if _, err := h.apiSrv.usableAIAccount(auth.Identity{User: bob}, store.BoxAIAccountID); err != nil {
		t.Fatalf("member cannot use the box account: %v", err)
	}
}

// A request's picks for a model list are all kept on the binding, and a single
// model keeps its first.
func TestBoxSlotKeepsEverySelectedModelOfAList(t *testing.T) {
	man := parseAIAppManifest(t)
	fields := fillableSlots(man)["ai.openai_compatible"]
	acct := store.AIAccount{ID: store.BoxAIAccountID, ProviderID: "moose", Label: "moose"}
	got, err := resolveBoxSlot(man, "ai.openai_compatible", fields, map[string][]string{"models.chat": {" moose-large ", "moose-medium", "moose-large", ""}}, acct)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"moose-large", "moose-medium"}; !slices.Equal(got.models["models.chat"], want) {
		t.Fatalf("models.chat = %v, want %v", got.models["models.chat"], want)
	}
	// An app with a single chat model keeps the first one.
	one, err := manifest.Parse([]byte(strings.Replace(aiAppManifestYML, "role: ai.openai_compatible.models.chat\n    separator: \";\"", "role: ai.openai_compatible.model.chat", 1)))
	if err != nil {
		t.Fatal(err)
	}
	got, err = resolveBoxSlot(one, "ai.openai_compatible", fillableSlots(one)["ai.openai_compatible"], map[string][]string{"model.chat": {"moose-large", "moose-medium"}}, acct)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"moose-large"}; !slices.Equal(got.models["model.chat"], want) {
		t.Fatalf("model.chat = %v, want %v", got.models["model.chat"], want)
	}
}

// A normal config save that re-sends the app's Antler binding applies the model
// rule: a recorded model the Antler entry no longer lists is dropped, the ones it
// lists stay, and an app left with none gets the entry's default. It works on a
// box that is not billed, where the re-sent binding is not checked.
func TestSaveWithTheExistingAntlerBindingDropsWithdrawnModels(t *testing.T) {
	h, f := mooseAntlerHarness(t, `{"id":"moose","name":"Antler","defaults":{"chat":"moose-medium"},
		"models":[{"id":"moose-medium","name":"M","types":["chat"]}]}`)
	admin := h.setupAdmin("alice", "pass1")
	f.mu.Lock()
	f.sub = inference.SubscriptionState{ReadAt: time.Now(), Answer: &inference.Subscription{Billed: false}}
	f.mu.Unlock()
	keep := []map[string]any{{"slot": "ai.openai_compatible", "account_id": store.BoxAIAccountID}}

	for i, tc := range []struct {
		recorded []string
		want     string
	}{
		{[]string{"moose-large", "moose-medium"}, "moose-medium"},
		{[]string{"moose-medium"}, "moose-medium"},
		{[]string{"moose-gone", "moose-large"}, "moose-medium"},
	} {
		id := fmt.Sprintf("i_ai%d", i)
		h.seedMooseApp(id, admin.ID)
		b := store.AIBinding{Slot: "ai.openai_compatible", AccountID: store.BoxAIAccountID,
			Models: map[string][]string{"models.chat": tc.recorded}, Envs: []string{"CUSTOM_API_KEY", "CUSTOM_BASE_URL", "CUSTOM_MODELS", "CUSTOM_EMBED"}}
		if err := h.st.SetInstanceAIBindings(id, []store.AIBinding{b}); err != nil {
			t.Fatal(err)
		}
		cfg, _ := h.st.GetInstanceConfig(id)
		for j := range cfg {
			if cfg[j].AppEnv == "CUSTOM_MODELS" {
				cfg[j].Value = strings.Join(tc.recorded, ";")
			}
		}
		if err := h.st.SetInstanceConfig(id, cfg); err != nil {
			t.Fatal(err)
		}
		code, raw := h.doRaw("PUT", "/api/v1/apps/"+id+"/config", map[string]any{
			"fields":      map[string]string{"SEARCH_KEY": "changed"},
			"ai_bindings": keep,
		})
		if code != http.StatusOK {
			t.Fatalf("save = %d %s", code, raw)
		}
		if job := awaitJob(t, h.apiSrv, decodeRaw[Job](t, raw).ID); job.Status != "completed" {
			t.Fatalf("job = %s %+v", job.Status, job.Error)
		}
		v := h.storedValues(id)
		if v["SEARCH_KEY"] != "changed" || v["CUSTOM_MODELS"] != tc.want || v["CUSTOM_API_KEY"] != "msk_live" {
			t.Fatalf("case %d: values = %v, want models %q and the key kept", i, v, tc.want)
		}
		bs, _ := h.st.ListInstanceAIBindings(id)
		if len(bs) != 1 || !slices.Equal(bs[0].Models["models.chat"], []string{tc.want}) || bs[0].AccountID != store.BoxAIAccountID {
			t.Fatalf("case %d: bindings = %+v", i, bs)
		}
	}
}

func TestMooseAIStateForTheSettingsScreen(t *testing.T) {
	h, _ := mooseHarness(t)
	admin := h.setupAdmin("alice", "pass1")
	h.seedMooseApp("i_ai", admin.ID)

	code, raw := h.doRaw("GET", "/api/v1/ai-services/moose", nil)
	got := decodeRaw[MooseAIDTO](t, raw)
	if code != http.StatusOK || !got.Offered || len(got.UsedBy) != 1 || got.UsedBy[0].InstanceID != "i_ai" {
		t.Fatalf("state = %d %+v", code, got)
	}

	// No service: not offered, and the lists are empty, never null.
	h2, _ := aiHarness(t)
	h2.setupAdmin("alice", "pass1")
	_, raw = h2.doRaw("GET", "/api/v1/ai-services/moose", nil)
	if got := decodeRaw[MooseAIDTO](t, raw); got.Offered || got.UsedBy == nil {
		t.Fatalf("no-service state = %+v", got)
	}
}

// The apps that use moose follow the app list's visibility: a member is not
// told the name of another user's personal app.
func TestMooseAIUsedByHidesOtherUsersPersonalApps(t *testing.T) {
	h, _ := mooseHarness(t)
	admin := h.setupAdmin("alice", "pass1")
	h.seedMooseApp("i_alice", admin.ID)
	h.addMember("u_bob", "bob", "bobpass")
	h.seedMooseApp("i_bob", "u_bob")

	usedBy := func() []string {
		t.Helper()
		code, raw := h.doRaw("GET", "/api/v1/ai-services/moose", nil)
		if code != http.StatusOK {
			t.Fatalf("state = %d %s", code, raw)
		}
		var ids []string
		for _, u := range decodeRaw[MooseAIDTO](t, raw).UsedBy {
			ids = append(ids, u.InstanceID)
		}
		return ids
	}
	if got := usedBy(); len(got) != 2 {
		t.Fatalf("admin sees %v, want both apps", got)
	}
	h.loginAs("bob", "bobpass")
	if got := usedBy(); len(got) != 1 || got[0] != "i_bob" {
		t.Fatalf("member sees %v, want only their own app", got)
	}
}

// On a box the control plane does not bill, an app already on Antler keeps
// saving its other settings, even when the save re-sends its Antler binding. Only
// a new binding to Antler is refused.
func TestUnbilledBoxKeepsAnExistingAntlerBindingButRefusesANewOne(t *testing.T) {
	h, f := mooseHarness(t)
	admin := h.setupAdmin("alice", "pass1")
	h.seedMooseApp("i_ai", admin.ID)
	work := h.createAIAccount(aiAccountBody("Work"))
	h.seedAIApp("i_other", "AI Other", admin.ID, work.ID)
	f.mu.Lock()
	f.sub = inference.SubscriptionState{ReadAt: time.Now(), Answer: &inference.Subscription{Billed: false}}
	f.mu.Unlock()

	code, raw := h.doRaw("PUT", "/api/v1/apps/i_ai/config", map[string]any{
		"fields":      map[string]string{"SEARCH_KEY": "changed"},
		"ai_bindings": []map[string]any{{"slot": "ai.openai_compatible", "account_id": store.BoxAIAccountID}},
	})
	if code != http.StatusOK {
		t.Fatalf("save with the existing binding = %d %s", code, raw)
	}
	if job := awaitJob(t, h.apiSrv, decodeRaw[Job](t, raw).ID); job.Status != "completed" {
		t.Fatalf("job = %s %+v", job.Status, job.Error)
	}
	if v := h.storedValues("i_ai"); v["SEARCH_KEY"] != "changed" || v["CUSTOM_API_KEY"] != "msk_live" {
		t.Fatalf("values = %v", v)
	}
	if b, _ := h.st.ListInstanceAIBindings("i_ai"); len(b) != 1 || b[0].AccountID != store.BoxAIAccountID {
		t.Fatalf("bindings = %+v", b)
	}

	code, raw = h.doRaw("PUT", "/api/v1/apps/i_other/config", map[string]any{
		"ai_bindings": []map[string]any{{"slot": "ai.acme", "account_id": store.BoxAIAccountID}},
	})
	if code != http.StatusUnprocessableEntity || !strings.Contains(string(raw), "no such AI account") {
		t.Fatalf("new binding = %d %s", code, raw)
	}

	// A slot given twice is refused whichever entry comes first, the kept Antler
	// binding included.
	keep := map[string]any{"slot": "ai.openai_compatible", "account_id": store.BoxAIAccountID}
	other := map[string]any{"slot": "ai.openai_compatible", "account_id": work.ID}
	for _, pair := range [][]map[string]any{{keep, other}, {other, keep}} {
		code, raw = h.doRaw("PUT", "/api/v1/apps/i_ai/config", map[string]any{"ai_bindings": pair})
		if code != http.StatusUnprocessableEntity || !strings.Contains(string(raw), "more than once") {
			t.Fatalf("slot twice %v = %d %s", pair, code, raw)
		}
	}
}

// There is no box-wide switch: an app picks Antler for itself.
func TestNoBoxWideSwitchForAntler(t *testing.T) {
	h, _ := mooseHarness(t)
	h.setupAdmin("alice", "pass1")
	h.elevate("pass1")
	for _, enabled := range []bool{false, true} {
		code, _ := h.doRaw("PUT", "/api/v1/ai-services/moose", map[string]any{"enabled": enabled})
		if code != http.StatusMethodNotAllowed && code != http.StatusNotFound {
			t.Fatalf("PUT enabled=%v = %d; want it gone", enabled, code)
		}
	}
}

// The app's AI state shows the box account as the caller's own, and the service's
// last error in plain words.
func TestAppConfigShowsTheMooseBindingAndItsError(t *testing.T) {
	h, _ := mooseHarness(t)
	admin := h.setupAdmin("alice", "pass1")
	h.seedMooseApp("i_ai", admin.ID)

	code, raw := h.doRaw("GET", "/api/v1/apps/i_ai/config", nil)
	cfg := decodeRaw[AppConfigDTO](t, raw)
	if code != http.StatusOK || len(cfg.AIBindings) != 1 {
		t.Fatalf("config = %d %s", code, raw)
	}
	b := cfg.AIBindings[0]
	if !b.BoxAccount || !b.Mine || b.AccountLabel != "Antler" || b.Message != "" {
		t.Fatalf("binding = %+v", b)
	}
	if strings.Contains(string(raw), "msk_live") {
		t.Fatalf("the key is in the config answer: %s", raw)
	}

	if err := h.st.SetInferenceKeyError("i_ai", inference.CodeBillingInactive, time.Time{}); err != nil {
		t.Fatal(err)
	}
	_, raw = h.doRaw("GET", "/api/v1/apps/i_ai/config", nil)
	b = decodeRaw[AppConfigDTO](t, raw).AIBindings[0]
	if !strings.Contains(b.Message, "payment") || strings.Contains(b.Message, "[placeholder]") {
		t.Fatalf("message = %q", b.Message)
	}
	if b.Code != inference.CodeBillingInactive || b.OpensAt != "" {
		t.Fatalf("code = %q opens_at = %q", b.Code, b.OpensAt)
	}

	// The two plan codes: the code for the page's account link, and the reopening
	// time of a used-up window.
	if err := h.st.SetInferenceKeyError("i_ai", inference.CodeAntlerRequired, time.Time{}); err != nil {
		t.Fatal(err)
	}
	_, raw = h.doRaw("GET", "/api/v1/apps/i_ai/config", nil)
	b = decodeRaw[AppConfigDTO](t, raw).AIBindings[0]
	if b.Code != inference.CodeAntlerRequired || b.OpensAt != "" || !strings.Contains(b.Message, "plan") {
		t.Fatalf("antler_required binding = %+v", b)
	}
	opens := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	if err := h.st.SetInferenceKeyError("i_ai", inference.CodeUsageWindowReached, opens); err != nil {
		t.Fatal(err)
	}
	_, raw = h.doRaw("GET", "/api/v1/apps/i_ai/config", nil)
	b = decodeRaw[AppConfigDTO](t, raw).AIBindings[0]
	if b.Code != inference.CodeUsageWindowReached || b.OpensAt != opens.Format(time.RFC3339) {
		t.Fatalf("usage_window_reached binding = %+v", b)
	}
	// Once its time has passed the refusal is stale and shows nothing.
	if err := h.st.SetInferenceKeyError("i_ai", inference.CodeUsageWindowReached, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	_, raw = h.doRaw("GET", "/api/v1/apps/i_ai/config", nil)
	b = decodeRaw[AppConfigDTO](t, raw).AIBindings[0]
	if b.Message != "" || b.Code != "" || b.OpensAt != "" {
		t.Fatalf("a window that has opened still shows: %+v", b)
	}
}

// putAntlerModels saves the app's Antler binding again with the given models
// and returns the answer.
func (h *harness) putAntlerModels(id string, models map[string][]string) (int, []byte) {
	h.t.Helper()
	return h.doRaw("PUT", "/api/v1/apps/"+id+"/config", map[string]any{
		"ai_bindings": []map[string]any{{"slot": "ai.openai_compatible", "account_id": store.BoxAIAccountID, "models": models}},
	})
}

func (h *harness) wantAntlerModels(id string, want ...string) {
	h.t.Helper()
	if v := h.storedValues(id); v["CUSTOM_MODELS"] != strings.Join(want, ";") || v["CUSTOM_API_KEY"] != "msk_live" {
		h.t.Fatalf("values = %v, want models %v and the key kept", v, want)
	}
	bs, _ := h.st.ListInstanceAIBindings(id)
	if len(bs) != 1 || !slices.Equal(bs[0].Models["models.chat"], want) {
		h.t.Fatalf("bindings = %+v, want models %v", bs, want)
	}
}

// A changed model on a binding the app already has is saved, on a box that is
// not billed too. The harness has no key service in the lifecycle, so a save
// that asked for a key would fail.
func TestSaveAppliesAChangedModelToTheExistingAntlerBinding(t *testing.T) {
	const listed = `{"id":"moose","name":"Antler","defaults":{"chat":"moose-medium"},
		"models":[{"id":"moose-medium","name":"M","types":["chat"]},{"id":"moose-large","name":"L","types":["chat"]}]}`
	for name, harnessFor := range map[string]func(t *testing.T) (*harness, *fakeInference){
		"entry available":   func(t *testing.T) (*harness, *fakeInference) { return mooseAntlerHarness(t, listed) },
		"entry unavailable": mooseHarness,
	} {
		t.Run(name, func(t *testing.T) {
			h, f := harnessFor(t)
			admin := h.setupAdmin("alice", "pass1")
			h.seedMooseApp("i_ai", admin.ID)
			f.mu.Lock()
			f.sub = inference.SubscriptionState{ReadAt: time.Now(), Answer: &inference.Subscription{Billed: false}}
			f.mu.Unlock()
			save := func(models map[string][]string) {
				t.Helper()
				code, raw := h.putAntlerModels("i_ai", models)
				if code != http.StatusOK {
					t.Fatalf("save = %d %s", code, raw)
				}
				if job := awaitJob(t, h.apiSrv, decodeRaw[Job](t, raw).ID); job.Status != "completed" {
					t.Fatalf("job = %s %+v", job.Status, job.Error)
				}
			}
			before := h.storedValues("i_ai")
			save(map[string][]string{"models.chat": {"moose-medium"}})
			h.wantAntlerModels("i_ai", "moose-medium")
			if got := h.storedValues("i_ai"); !maps.Equal(got, before) {
				t.Fatalf("an unchanged re-send changed %v to %v", before, got)
			}
			save(map[string][]string{"models.chat": {" moose-large ", "moose-medium"}})
			h.wantAntlerModels("i_ai", "moose-large", "moose-medium")
			// A setting the request does not name keeps its models.
			save(nil)
			h.wantAntlerModels("i_ai", "moose-large", "moose-medium")
		})
	}
}

func TestSaveRefusesAnInvalidModelOnTheExistingAntlerBinding(t *testing.T) {
	h, _ := mooseHarness(t)
	admin := h.setupAdmin("alice", "pass1")
	h.seedMooseApp("i_ai", admin.ID)
	for name, models := range map[string]map[string][]string{
		"unknown setting":   {"model.chat": {"a"}},
		"empty id":          {"models.chat": {"a", " "}},
		"control character": {"models.chat": {"a\nb"}},
		"duplicate":         {"models.chat": {"a", "a"}},
		"separator":         {"models.chat": {"a;b"}},
		"none":              {"models.chat": {}},
		"two for one":       {"model.embedding": {"a", "b"}},
	} {
		if code, raw := h.putAntlerModels("i_ai", models); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: save = %d %s", name, code, raw)
		}
	}
	h.wantAntlerModels("i_ai", "moose-medium")
}
