package api

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/onmoose/os/internal/auth"
	"github.com/onmoose/os/internal/inference"
	"github.com/onmoose/os/internal/profile"
	"github.com/onmoose/os/internal/store"
)

func price(amount int64) inference.Price {
	return inference.Price{Amount: amount, Currency: "EUR", Interval: "month"}
}

func planSub(read time.Time) inference.SubscriptionState {
	return inference.SubscriptionState{ReadAt: read, Answer: &inference.Subscription{
		Billed: true,
		Box:    &inference.BoxPlan{Name: "andrei", CPUs: 2, MemoryGB: 4, DiskGB: 80, Price: price(990)},
		Extras: []inference.Extra{{Kind: "from_the_future", Name: "Something new", Price: price(100)}},
		Antler: &inference.Antler{Level: 20, Name: "Antler 20", Price: price(2000), Usage: &inference.Usage{
			Period:    &inference.Window{UsedPercent: 37},
			FiveHours: &inference.Window{UsedPercent: 180, OpensAt: "2026-12-18T15:00:00+01:00"},
			Week:      &inference.Window{UsedPercent: 12, OpensAt: "not a time"},
		}},
		Links: inference.Links{ChangeSize: "https://example.test/size", ChangeAntler: "javascript:alert(1)"},
	}}
}

// billingHarness is a hosted box with a registered service and two users: alice,
// the box's owner and admin, and bob, an admin who is not the owner. It starts
// as bob's session is not open: the caller logs in.
func billingHarness(t *testing.T) (*harness, *fakeInference) {
	t.Helper()
	h, _ := aiHarness(t)
	f := &fakeInference{st: inference.Status{Registered: true}}
	alice := h.setupAdmin("alice", "pass1")
	h.addMember("u_bob", "bob", "bobpass")
	h.apiSrv.SetInference(f)
	h.apiSrv.SetEnvironment(profile.Hosted, "cindy-fox", nil)
	if err := h.st.SetBoxMeta(store.BoxMetaOwnerUserID, alice.ID); err != nil {
		t.Fatal(err)
	}
	return h, f
}

func TestBillingIsForTheOwnerOnly(t *testing.T) {
	h, f := billingHarness(t)
	f.sub = planSub(time.Now())

	code, raw := h.doRaw("GET", "/api/v1/billing", nil)
	if code != http.StatusOK {
		t.Fatalf("owner = %d %s", code, raw)
	}
	h.loginAs("bob", "bobpass")
	for _, path := range []string{"/api/v1/billing", "/api/v1/billing?refresh=true"} {
		code, raw := h.doRaw("GET", path, nil)
		if code != http.StatusForbidden || strings.Contains(string(raw), "990") || strings.Contains(string(raw), "example.test") {
			t.Fatalf("a user who is not the owner got %d %s", code, raw)
		}
	}
	if f.refreshes != 0 {
		t.Fatalf("a refused caller made the box read the subscription %d times", f.refreshes)
	}
}

func TestBillingIsNotFoundOnABoxWithoutTheService(t *testing.T) {
	h, _ := aiHarness(t)
	h.setupAdmin("alice", "pass1")
	if code, _ := h.doRaw("GET", "/api/v1/billing", nil); code != http.StatusNotFound {
		t.Fatalf("no service = %d", code)
	}
}

func TestBillingAnswer(t *testing.T) {
	h, f := billingHarness(t)
	f.sub = planSub(time.Now())
	code, raw := h.doRaw("GET", "/api/v1/billing", nil)
	b := decodeRaw[BillingDTO](t, raw)
	if code != http.StatusOK || !b.Billed || b.Stale || b.Unreachable || b.ReadAt == 0 {
		t.Fatalf("state = %d %+v", code, b)
	}
	if b.Box == nil || b.Box.Price.Amount != 990 || b.Box.Price.Currency != "eur" || b.Box.CPUs != 2 || b.Box.MemoryGB != 4 || b.Box.DiskGB != 80 {
		t.Fatalf("box = %+v", b.Box)
	}
	if len(b.Extras) != 1 || b.Extras[0].Name != "Something new" || b.Extras[0].Price.Amount != 100 {
		t.Fatalf("extras = %+v", b.Extras)
	}
	if b.Antler == nil || b.Antler.Name != "Antler 20" || b.Antler.Usage == nil {
		t.Fatalf("antler = %+v", b.Antler)
	}
	u := b.Antler.Usage
	if u.FiveHours.UsedPercent != 100 || u.FiveHours.OpensAt != "2026-12-18T14:00:00Z" || u.Week.OpensAt != "" || u.Period.UsedPercent != 37 {
		t.Fatalf("usage = %+v %+v %+v", u.Period, u.FiveHours, u.Week)
	}
	// Only a web address is given on: the other link is dropped.
	if b.Links.ChangeSize != "https://example.test/size" || b.Links.ChangeAntler != "" {
		t.Fatalf("links = %+v", b.Links)
	}
}

func TestBillingExtrasAreAListWhenEmptyAndNotBilledHasNoPage(t *testing.T) {
	h, f := billingHarness(t)
	_, raw := h.doRaw("GET", "/api/v1/billing", nil)
	if b := decodeRaw[BillingDTO](t, raw); b.Billed || b.ReadAt != 0 || b.Extras == nil {
		t.Fatalf("never read = %+v", b)
	}
	f.sub = inference.SubscriptionState{ReadAt: time.Now(), Answer: &inference.Subscription{Billed: false, Box: &inference.BoxPlan{Name: "x"}}}
	_, raw = h.doRaw("GET", "/api/v1/billing", nil)
	if b := decodeRaw[BillingDTO](t, raw); b.Billed || b.Box != nil || b.Antler != nil {
		t.Fatalf("not billed = %+v", b)
	}
}

func TestBillingStaleAndUnreachable(t *testing.T) {
	h, f := billingHarness(t)
	f.sub = planSub(time.Now().Add(-time.Hour))
	_, raw := h.doRaw("GET", "/api/v1/billing", nil)
	if b := decodeRaw[BillingDTO](t, raw); !b.Stale || b.Unreachable || b.Box == nil {
		t.Fatalf("old answer = %+v", b)
	}
	f.sub = planSub(time.Now())
	f.sub.Unreachable = true
	_, raw = h.doRaw("GET", "/api/v1/billing", nil)
	if b := decodeRaw[BillingDTO](t, raw); !b.Stale || !b.Unreachable || b.Box == nil || b.Antler == nil {
		t.Fatalf("unreachable keeps the last answer = %+v", b)
	}
}

func TestBillingRefreshOnlyWhenAsked(t *testing.T) {
	h, f := billingHarness(t)
	f.sub = planSub(time.Now())
	h.doRaw("GET", "/api/v1/billing", nil)
	if f.refreshes != 0 {
		t.Fatalf("a plain read made %d refreshes", f.refreshes)
	}
	h.doRaw("GET", "/api/v1/billing?refresh=true", nil)
	if f.refreshes != 1 {
		t.Fatalf("refresh = %d", f.refreshes)
	}
}

// Antler is offered as a link while the box is billed and has no plan: every user
// is told, and only the owner is given the address.
func TestMooseAIOffersAPlanToABilledBoxWithNone(t *testing.T) {
	h, f := billingHarness(t)
	f.sub = inference.SubscriptionState{ReadAt: time.Now(), Answer: &inference.Subscription{
		Billed: true, Links: inference.Links{ChangeAntler: "https://example.test/antler"},
	}}
	_, raw := h.doRaw("GET", "/api/v1/ai-services/moose", nil)
	got := decodeRaw[MooseAIDTO](t, raw)
	if got.Offered || !got.NeedsPlan || got.GetAntlerURL != "https://example.test/antler" {
		t.Fatalf("owner = %+v", got)
	}
	if _, raw := h.doRaw("GET", "/api/v1/ai-accounts", nil); strings.Contains(string(raw), store.BoxAIAccountID) {
		t.Fatalf("the account is listed with no plan: %s", raw)
	}

	h.loginAs("bob", "bobpass")
	_, raw = h.doRaw("GET", "/api/v1/ai-services/moose", nil)
	got = decodeRaw[MooseAIDTO](t, raw)
	if got.Offered || !got.NeedsPlan || got.GetAntlerURL != "" || strings.Contains(string(raw), "example.test") {
		t.Fatalf("not the owner = %s", raw)
	}
}

func TestMooseAIOffersNothingToABoxThatIsNotBilledOrNotRead(t *testing.T) {
	h, f := billingHarness(t)
	_, raw := h.doRaw("GET", "/api/v1/ai-services/moose", nil)
	if got := decodeRaw[MooseAIDTO](t, raw); got.NeedsPlan || got.Offered {
		t.Fatalf("not read = %+v", got)
	}
	f.sub = inference.SubscriptionState{ReadAt: time.Now(), Answer: &inference.Subscription{Billed: false, Links: inference.Links{ChangeAntler: "https://example.test/antler"}}}
	_, raw = h.doRaw("GET", "/api/v1/ai-services/moose", nil)
	if got := decodeRaw[MooseAIDTO](t, raw); got.NeedsPlan || got.Offered || got.GetAntlerURL != "" {
		t.Fatalf("not billed = %+v", got)
	}
}

// The panel's poll: a refresh that finds a plan makes the account, and the same
// answer then says it is offered.
func TestMooseAIRefreshSeesThePlanArrive(t *testing.T) {
	h, f := billingHarness(t)
	f.sub = inference.SubscriptionState{ReadAt: time.Now(), Answer: &inference.Subscription{Billed: true}}
	f.onRefresh = func() {
		f.mu.Lock()
		f.sub = planSub(time.Now())
		f.mu.Unlock()
		now := time.Now()
		_ = h.st.EnsureBoxAIAccount(store.AIAccount{ID: store.BoxAIAccountID, ProviderID: "moose", Label: "Antler", CreatedAt: now, UpdatedAt: now})
	}
	_, raw := h.doRaw("GET", "/api/v1/ai-services/moose?refresh=true", nil)
	got := decodeRaw[MooseAIDTO](t, raw)
	if !got.Offered || got.NeedsPlan || got.GetAntlerURL != "" || got.PlanName != "Antler 20" || f.refreshes != 1 {
		t.Fatalf("after the plan = %+v (refreshes %d)", got, f.refreshes)
	}
	list := h.accountIDs()
	if len(list) != 1 || list[0].Label != "Antler 20" {
		t.Fatalf("accounts = %+v", list)
	}
}

// The plan's description and the change-plan link reach the AI services card; a
// plan with no description gives none.
func TestMooseAIPlanDescriptionAndChangeLink(t *testing.T) {
	h, f := billingHarness(t)
	now := time.Now()
	_ = h.st.EnsureBoxAIAccount(store.AIAccount{ID: store.BoxAIAccountID, ProviderID: "moose", Label: "Antler", CreatedAt: now, UpdatedAt: now})
	f.sub = planSub(now)
	f.sub.Answer.Antler.Description = " For everyday use "
	f.sub.Answer.Links.ChangeAntler = "https://example.test/antler"
	_, raw := h.doRaw("GET", "/api/v1/ai-services/moose", nil)
	got := decodeRaw[MooseAIDTO](t, raw)
	if got.PlanDescription != "For everyday use" || got.ChangePlanURL != "https://example.test/antler" {
		t.Fatalf("state = %+v", got)
	}
	f.sub.Answer.Antler.Description = ""
	_, raw = h.doRaw("GET", "/api/v1/ai-services/moose", nil)
	if got := decodeRaw[MooseAIDTO](t, raw); got.PlanDescription != "" {
		t.Fatalf("state = %+v", got)
	}
}

// A box the control plane says it does not bill is offered no Antler even when
// the account exists (an upgraded box made it at registration): not offered, not
// in the list, not bindable. The account and its bindings stay, and a box with no
// good read yet keeps today's behaviour.
func TestUnbilledBoxIsOfferedNoAntlerEvenWithTheAccount(t *testing.T) {
	h, f := billingHarness(t)
	now := time.Now()
	_ = h.st.EnsureBoxAIAccount(store.AIAccount{ID: store.BoxAIAccountID, ProviderID: "moose", Label: "Antler", CreatedAt: now, UpdatedAt: now})

	// No good read yet: offered.
	_, raw := h.doRaw("GET", "/api/v1/ai-services/moose", nil)
	if got := decodeRaw[MooseAIDTO](t, raw); !got.Offered {
		t.Fatalf("no read yet = %+v", got)
	}
	if list := h.accountIDs(); len(list) != 1 {
		t.Fatalf("list with no read = %+v", list)
	}

	f.sub = inference.SubscriptionState{ReadAt: now, Answer: &inference.Subscription{Billed: false}}
	_, raw = h.doRaw("GET", "/api/v1/ai-services/moose", nil)
	if got := decodeRaw[MooseAIDTO](t, raw); got.Offered || got.NeedsPlan {
		t.Fatalf("unbilled = %+v", got)
	}
	if list := h.accountIDs(); len(list) != 0 {
		t.Fatalf("list while unbilled = %+v", list)
	}
	user, _ := h.st.GetUserByUsername("alice")
	if _, err := h.apiSrv.usableAIAccount(auth.Identity{User: user}, store.BoxAIAccountID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("bindable while unbilled: %v", err)
	}
	if _, err := h.st.GetAIAccount(store.BoxAIAccountID); err != nil {
		t.Fatalf("the account must stay: %v", err)
	}
}

// A box whose plan goes away keeps the account, so the apps keep their bindings.
func TestMooseAIKeepsTheAccountWhenThePlanGoes(t *testing.T) {
	h, f := billingHarness(t)
	now := time.Now()
	if err := h.st.EnsureBoxAIAccount(store.AIAccount{ID: store.BoxAIAccountID, ProviderID: "moose", Label: "moose", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	f.sub = inference.SubscriptionState{ReadAt: now, Answer: &inference.Subscription{Billed: true}}
	_, raw := h.doRaw("GET", "/api/v1/ai-services/moose", nil)
	if got := decodeRaw[MooseAIDTO](t, raw); !got.Offered || got.NeedsPlan {
		t.Fatalf("no plan, account kept = %+v", got)
	}
	if list := h.accountIDs(); len(list) != 1 || list[0].Label != "Antler" {
		t.Fatalf("accounts = %+v", list)
	}
}
