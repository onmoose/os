package api

// moose's AI on a hosted box at the API boundary: the box-level account every
// user can bind to and nobody can edit or delete, its placeholder resolution, the
// admin's cancel behind the re-prompt, and the plain-words AI state of an app.

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onmoose/os/internal/audit"
	"github.com/onmoose/os/internal/auth"
	"github.com/onmoose/os/internal/inference"
	"github.com/onmoose/os/internal/store"
)

// fakeInference is the box's AI service as the API sees it.
type fakeInference struct {
	mu         sync.Mutex
	st         inference.Status
	revokeErr  error
	revokeAlls int
	cancelled  []bool
	sub        inference.SubscriptionState
	refreshes  int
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

func (f *fakeInference) SetCancelled(c bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.st.Cancelled = c
	f.cancelled = append(f.cancelled, c)
	return nil
}

func (f *fakeInference) RevokeAll(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revokeAlls++
	return f.revokeErr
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

// Every user sees the box account first, and only while access is on.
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

	// Cancelled, then not registered: gone.
	f.mu.Lock()
	f.st.Cancelled = true
	f.mu.Unlock()
	if list := h.accountIDs(); len(list) != 0 {
		t.Fatalf("list while cancelled = %+v", list)
	}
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

func TestMooseAIStateForTheSettingsScreen(t *testing.T) {
	h, f := mooseHarness(t)
	admin := h.setupAdmin("alice", "pass1")
	h.seedMooseApp("i_ai", admin.ID)

	code, raw := h.doRaw("GET", "/api/v1/ai-services/moose", nil)
	got := decodeRaw[MooseAIDTO](t, raw)
	if code != http.StatusOK || !got.Offered || !got.Enabled || len(got.UsedBy) != 1 || got.UsedBy[0].InstanceID != "i_ai" {
		t.Fatalf("state = %d %+v", code, got)
	}
	f.mu.Lock()
	f.st.Cancelled = true
	f.mu.Unlock()
	_, raw = h.doRaw("GET", "/api/v1/ai-services/moose", nil)
	if got := decodeRaw[MooseAIDTO](t, raw); !got.Offered || got.Enabled {
		t.Fatalf("cancelled state = %+v", got)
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

func TestCancelNeedsAnAdminAndTheRePrompt(t *testing.T) {
	h, f := mooseHarness(t)
	admin := h.setupAdmin("alice", "pass1")
	h.seedMooseApp("i_ai", admin.ID)

	// Without elevation: refused, nothing changed.
	code, raw := h.doRaw("PUT", "/api/v1/ai-services/moose", map[string]any{"enabled": false})
	if code != http.StatusForbidden || !strings.Contains(string(raw), "elevation_required") {
		t.Fatalf("cancel without re-prompt = %d %s", code, raw)
	}
	if f.revokeAlls != 0 || f.Status().Cancelled {
		t.Fatal("an un-elevated cancel changed something")
	}

	// A member cannot, elevated or not.
	h.addMember("u_bob", "bob", "bobpass")
	h.loginAs("bob", "bobpass")
	h.elevate("bobpass")
	code, _ = h.doRaw("PUT", "/api/v1/ai-services/moose", map[string]any{"enabled": false})
	if code != http.StatusForbidden || f.revokeAlls != 0 {
		t.Fatalf("member cancel = %d (revokes %d)", code, f.revokeAlls)
	}
	code, _ = h.doRaw("PUT", "/api/v1/ai-services/moose", map[string]any{"enabled": true})
	if code != http.StatusForbidden {
		t.Fatalf("member turn-on = %d", code)
	}
}

func TestCancelRevokesClearsAndRestartsAndReenableMakesItBindable(t *testing.T) {
	h, f := mooseHarness(t)
	admin := h.setupAdmin("alice", "pass1")
	h.seedMooseApp("i_ai", admin.ID)
	h.elevate("pass1")

	code, raw := h.doRaw("PUT", "/api/v1/ai-services/moose", map[string]any{"enabled": false})
	if code != http.StatusOK {
		t.Fatalf("cancel = %d %s", code, raw)
	}
	out := decodeRaw[MooseAISetDTO](t, raw)
	if out.Enabled || out.JobID == "" {
		t.Fatalf("answer = %+v", out)
	}
	if f.revokeAlls != 1 || !f.Status().Cancelled {
		t.Fatalf("revokeAlls = %d, status = %+v", f.revokeAlls, f.Status())
	}
	if job := awaitJob(t, h.apiSrv, out.JobID); job.Status != "completed" {
		t.Fatalf("job = %s %+v", job.Status, job.Error)
	}
	if v := h.storedValues("i_ai"); len(v) != 1 || v["SEARCH_KEY"] != "s" {
		t.Fatalf("values after cancel = %v", v)
	}
	if strings.Contains(h.overrideOf("i_ai"), "msk_live") {
		t.Fatalf("the key is still in the app:\n%s", h.overrideOf("i_ai"))
	}
	if b, _ := h.st.ListInstanceAIBindings("i_ai"); len(b) != 0 {
		t.Fatalf("bindings = %+v", b)
	}
	if keys, _ := h.st.ListInferenceKeys(); len(keys) != 0 {
		t.Fatalf("key rows = %+v", keys)
	}
	if !h.hasAuditEvent(audit.ActionAIInferenceCancel, store.BoxAIAccountID, true) {
		t.Fatal("cancel was not audited")
	}
	// The app now shows "needs setup".
	code, raw = h.doRaw("GET", "/api/v1/apps/i_ai/config", nil)
	cfg := decodeRaw[AppConfigDTO](t, raw)
	if code != http.StatusOK || !cfg.NeedsSetup || len(cfg.AIBindings) != 0 {
		t.Fatalf("config after cancel = %d %+v", code, cfg)
	}
	// The account is gone from the pickers while cancelled.
	if list := h.accountIDs(); len(list) != 0 {
		t.Fatalf("list while cancelled = %+v", list)
	}

	// Turn it on again: bindable again, nothing re-bound by itself.
	code, raw = h.doRaw("PUT", "/api/v1/ai-services/moose", map[string]any{"enabled": true})
	if code != http.StatusOK || !decodeRaw[MooseAISetDTO](t, raw).Enabled || f.Status().Cancelled {
		t.Fatalf("enable = %d %s", code, raw)
	}
	if list := h.accountIDs(); len(list) != 1 || !list[0].BoxAccount {
		t.Fatalf("list after turning on = %+v", list)
	}
	if b, _ := h.st.ListInstanceAIBindings("i_ai"); len(b) != 0 {
		t.Fatalf("an app was re-bound by itself: %+v", b)
	}
	if !h.hasAuditEvent(audit.ActionAIInferenceEnable, store.BoxAIAccountID, true) {
		t.Fatal("turning on was not audited")
	}
}

// A cancel the service cannot take changes nothing: the keys are not revoked, so
// the apps keep theirs, and the flag is put back.
func TestCancelThatTheServiceRefusesChangesNothing(t *testing.T) {
	h, f := mooseHarness(t)
	admin := h.setupAdmin("alice", "pass1")
	h.seedMooseApp("i_ai", admin.ID)
	h.elevate("pass1")
	f.revokeErr = &inference.Error{Status: 503, Code: inference.CodeUnavailable}

	code, raw := h.doRaw("PUT", "/api/v1/ai-services/moose", map[string]any{"enabled": false})
	if code != http.StatusBadGateway || !strings.Contains(string(raw), "Nothing was changed") {
		t.Fatalf("cancel = %d %s", code, raw)
	}
	if f.Status().Cancelled {
		t.Fatal("the cancelled flag stayed on after a failed cancel")
	}
	if v := h.storedValues("i_ai"); v["CUSTOM_API_KEY"] != "msk_live" {
		t.Fatalf("the app lost its key although nothing was revoked: %v", v)
	}
	if b, _ := h.st.ListInstanceAIBindings("i_ai"); len(b) != 1 {
		t.Fatalf("bindings = %+v", b)
	}
	if !h.hasAuditEvent(audit.ActionAIInferenceCancel, store.BoxAIAccountID, false) {
		t.Fatal("the failed cancel was not audited")
	}
}

func TestCancelOnABoxWithoutMoose(t *testing.T) {
	h, _ := aiHarness(t)
	h.setupAdmin("alice", "pass1")
	h.elevate("pass1")
	code, _ := h.doRaw("PUT", "/api/v1/ai-services/moose", map[string]any{"enabled": false})
	if code != http.StatusNotFound {
		t.Fatalf("cancel with no service = %d; want 404", code)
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
