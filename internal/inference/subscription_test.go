package inference

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const planAnswer = `{"billed": true,
 "box": {"name": "andrei", "cpus": 2, "memory_gb": 4, "disk_gb": 80, "price": {"amount": 990, "currency": "eur", "interval": "month"}},
 "extras": [],
 "antler": {"level": 20, "name": "Antler 20", "price": {"amount": 2000, "currency": "eur", "interval": "month"},
   "usage": {"period": {"used_percent": 37}, "five_hours": {"used_percent": 80, "opens_at": "2026-12-18T15:00:00Z"}, "week": {"used_percent": 12}}},
 "links": {"change_size": "https://example.test/size", "change_antler": "https://example.test/antler"}}`

const noPlanAnswer = `{"billed": true, "box": {"name": "andrei", "cpus": 1, "memory_gb": 2, "disk_gb": 40, "price": {"amount": 490, "currency": "eur", "interval": "month"}},
 "extras": [], "antler": null, "links": {"change_size": "https://example.test/size", "change_antler": "https://example.test/antler"}}`

func TestParseSubscriptionReadsTheAnswer(t *testing.T) {
	s, err := ParseSubscription([]byte(planAnswer))
	if err != nil {
		t.Fatal(err)
	}
	if !s.Billed || s.Box == nil || s.Box.CPUs != 2 || s.Box.Price.Amount != 990 || s.Box.Price.Interval != "month" {
		t.Fatalf("box = %+v", s.Box)
	}
	if s.Antler == nil || s.Antler.Name != "Antler 20" || s.Antler.Level != 20 || s.Antler.Usage == nil {
		t.Fatalf("antler = %+v", s.Antler)
	}
	u := s.Antler.Usage
	if u.Period.UsedPercent != 37 || u.FiveHours.OpensAt != "2026-12-18T15:00:00Z" || u.Week.OpensAt != "" {
		t.Fatalf("usage = %+v %+v %+v", u.Period, u.FiveHours, u.Week)
	}
	if s.Links.ChangeSize == "" || s.Links.ChangeAntler == "" || s.Extras == nil || len(s.Extras) != 0 {
		t.Fatalf("links = %+v extras = %v", s.Links, s.Extras)
	}
}

func TestParseSubscriptionIgnoresUnknownFieldsAndKeepsUnknownKinds(t *testing.T) {
	raw := `{"billed": true, "future": {"a": 1},
	  "extras": [{"kind": "backup_space", "name": "More backup", "price": {"amount": 300, "currency": "eur", "interval": "month"}, "quantity": 5},
	             {"kind": "from_the_future", "name": "Something new", "price": {"amount": 100, "currency": "eur", "interval": "month"}, "x": {}}],
	  "antler": {"level": 5, "name": "Antler 5", "price": {"amount": 500, "currency": "eur", "interval": "month"}, "new_field": true},
	  "links": {"change_size": "https://a.test", "change_antler": "https://b.test", "invoices": "https://c.test"}}`
	s, err := ParseSubscription([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Extras) != 2 || s.Extras[1].Kind != "from_the_future" || s.Extras[1].Name != "Something new" || s.Extras[1].Price.Amount != 100 {
		t.Fatalf("extras = %+v", s.Extras)
	}
	if s.Antler == nil || s.Antler.Usage != nil || s.Antler.Description != "" {
		t.Fatalf("a plan with no usage or description: %+v", s.Antler)
	}
	d, err := ParseSubscription([]byte(`{"billed": true, "antler": {"level": 5, "name": "Antler 5", "description": "Light use", "price": {"amount": 500, "currency": "eur", "interval": "month"}}}`))
	if err != nil || d.Antler == nil || d.Antler.Description != "Light use" {
		t.Fatalf("description = %+v, %v", d.Antler, err)
	}
}

func TestParseSubscriptionNotBilledAndNullExtras(t *testing.T) {
	s, err := ParseSubscription([]byte(`{"billed": false, "extras": null}`))
	if err != nil || s.Billed || s.Antler != nil || s.Extras == nil {
		t.Fatalf("%+v, %v", s, err)
	}
	if _, err := ParseSubscription([]byte(`not json`)); err == nil {
		t.Fatal("want an error")
	}
}

func (f *fixture) advance(d time.Duration) {
	f.cloud.mu.Lock()
	f.cloud.now = f.cloud.now.Add(d)
	f.cloud.mu.Unlock()
}

// The read is signed like the key API: the fake checks the signature over the
// method, path and the rest, and answers 401 otherwise.
func TestSubscriptionReadIsSignedAndKept(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	f.cloud.subBody = planAnswer
	st := f.svc.RefreshSubscription(context.Background())
	if st.Answer == nil || st.Unreachable || st.ReadAt.IsZero() || st.Answer.Antler == nil {
		t.Fatalf("state = %+v", st)
	}
	if len(f.cloud.signedCalls) != 1 || f.cloud.signedCalls[0] != "GET "+SubscriptionPath {
		t.Fatalf("calls = %v", f.cloud.signedCalls)
	}
	// A restart knows the last answer before it reads again.
	again := f.build(t, f.meta)
	if got := again.Subscription(); got.Answer == nil || got.Answer.Antler.Name != "Antler 20" || !got.ReadAt.Equal(st.ReadAt) {
		t.Fatalf("after restart = %+v", got)
	}
}

func TestFailedReadKeepsTheLastAnswer(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	f.cloud.subBody = planAnswer
	first := f.svc.RefreshSubscription(context.Background())
	f.advance(time.Minute)
	f.cloud.mu.Lock()
	f.cloud.subStatus = http.StatusServiceUnavailable
	f.cloud.mu.Unlock()
	st := f.svc.RefreshSubscription(context.Background())
	if st.Answer == nil || st.Answer.Antler == nil || !st.Unreachable || !st.ReadAt.Equal(first.ReadAt) {
		t.Fatalf("state after a failed read = %+v", st)
	}
	if !st.Stale(f.cloud.clock()) {
		t.Fatal("an unreachable state is stale")
	}
	// And it comes back.
	f.advance(time.Minute)
	f.cloud.mu.Lock()
	f.cloud.subStatus = 0
	f.cloud.mu.Unlock()
	if st := f.svc.RefreshSubscription(context.Background()); st.Unreachable || !st.ReadAt.After(first.ReadAt) {
		t.Fatalf("state after it recovered = %+v", st)
	}
}

func TestStaleAfterFifteenMinutes(t *testing.T) {
	read := time.Unix(1_000_000, 0)
	st := SubscriptionState{Answer: &Subscription{}, ReadAt: read}
	if st.Stale(read.Add(14 * time.Minute)) {
		t.Fatal("14 minutes is not stale")
	}
	if !st.Stale(read.Add(16 * time.Minute)) {
		t.Fatal("16 minutes is stale")
	}
	if (SubscriptionState{}).Stale(read) {
		t.Fatal("no answer at all is not stale, it is unknown")
	}
}

func TestRefreshIsRateLimited(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	f.cloud.subBody = planAnswer
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		f.svc.RefreshSubscription(ctx)
	}
	if f.cloud.subCalls != 1 {
		t.Fatalf("5 refreshes at one moment made %d calls", f.cloud.subCalls)
	}
	f.advance(minRefreshGap + time.Second)
	f.svc.RefreshSubscription(ctx)
	if f.cloud.subCalls != 2 {
		t.Fatalf("a refresh after the gap made %d calls in all", f.cloud.subCalls)
	}
	// A failed read counts as a try too: a down service is not hammered.
	f.advance(minRefreshGap + time.Second)
	f.cloud.mu.Lock()
	f.cloud.subStatus = http.StatusServiceUnavailable
	f.cloud.mu.Unlock()
	f.svc.RefreshSubscription(ctx)
	f.svc.RefreshSubscription(ctx)
	if f.cloud.subCalls != 3 {
		t.Fatalf("a failed read was tried again at once: %d calls", f.cloud.subCalls)
	}
}

func TestNoReadBeforeRegistration(t *testing.T) {
	f := newFixture(t)
	f.cloud.subBody = planAnswer
	if st := f.svc.RefreshSubscription(context.Background()); st.Answer != nil || f.cloud.subCalls != 0 {
		t.Fatalf("state = %+v, calls = %d", st, f.cloud.subCalls)
	}
}

// The account is made only when the answer is billed and has a plan.
func TestAccountIsMadeOnlyWithAPlan(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	made := 0
	f.svc.onPlan = func() error { made++; return nil }
	ctx := context.Background()
	steps := []struct {
		body string
		want int
	}{
		{noPlanAnswer, 0},
		{`{"billed": false, "antler": {"level": 5, "name": "Antler 5", "price": {"amount": 1, "currency": "eur", "interval": "month"}}}`, 0},
		{planAnswer, 1},
		// The plan goes: nothing removes the account, and nothing makes it again
		// either.
		{noPlanAnswer, 1},
	}
	for i, st := range steps {
		f.advance(time.Minute)
		f.cloud.mu.Lock()
		f.cloud.subBody = st.body
		f.cloud.mu.Unlock()
		f.svc.RefreshSubscription(ctx)
		if made != st.want {
			t.Fatalf("step %d: the account was made %d times, want %d", i, made, st.want)
		}
	}
	if p := f.svc.Plan(); p != nil {
		t.Fatalf("plan after it went = %+v", p)
	}
}

func TestAccountFailureIsTriedAtTheNextRead(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	f.cloud.subBody = planAnswer
	calls := 0
	f.svc.onPlan = func() error {
		calls++
		if calls == 1 {
			return context.DeadlineExceeded
		}
		return nil
	}
	f.svc.RefreshSubscription(context.Background())
	f.advance(time.Minute)
	f.svc.RefreshSubscription(context.Background())
	if calls != 2 {
		t.Fatalf("calls = %d", calls)
	}
}

// A box whose read fails (an older control plane has no such route) keeps what
// it has and is not broken: keys still work.
func TestSubscriptionNotFoundLeavesKeysWorking(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	st := f.svc.RefreshSubscription(context.Background())
	if st.Answer != nil || !st.Unreachable {
		t.Fatalf("state = %+v", st)
	}
	if _, err := f.svc.IssueKey(context.Background(), "app-1"); err != nil {
		t.Fatal(err)
	}
}

func TestMessagesNameAntler(t *testing.T) {
	m := Message(CodeAntlerRequired)
	if !strings.Contains(m, "Antler") || strings.Contains(strings.ToLower(m), "moose") {
		t.Fatalf("message = %q", m)
	}
}

// slowService is a service whose subscription route blocks until release is
// closed, on a box that is already registered.
func slowService(t *testing.T) (svc *Service, calls *atomic.Int32, release chan struct{}) {
	t.Helper()
	calls = &atomic.Int32{}
	release = make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, noPlanAnswer)
	}))
	t.Cleanup(srv.Close)
	meta := newMemMeta()
	_ = meta.Set(MetaRegistered, "true")
	svc, err := New(Options{BoxID: testBox, Origin: srv.URL, Meta: meta, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return svc, calls, release
}

// A read in flight is not queued behind: the other asks answer at once from what
// the box has, and only one call is made.
func TestRefreshDoesNotQueueBehindARead(t *testing.T) {
	svc, calls, release := slowService(t)
	done := make(chan SubscriptionState)
	go func() { done <- svc.RefreshSubscription(context.Background()) }()
	deadline := time.Now().Add(2 * time.Second)
	for calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	for i := 0; i < 5; i++ {
		start := time.Now()
		if st := svc.RefreshSubscription(context.Background()); st.Answer != nil {
			t.Fatalf("state = %+v", st)
		}
		if time.Since(start) > 500*time.Millisecond {
			t.Fatal("a refresh waited for the read in flight")
		}
	}
	close(release)
	if st := <-done; st.Answer == nil {
		t.Fatalf("the read in flight = %+v", st)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("calls = %d", n)
	}
}

// A read that hangs ends at the short timeout, and the gap counts from the end of
// the call, so the next ask is not another full call at once.
func TestRefreshTimesOutAndTheGapStartsAtTheEnd(t *testing.T) {
	old := subscriptionTimeout
	subscriptionTimeout = 50 * time.Millisecond
	t.Cleanup(func() { subscriptionTimeout = old })
	svc, calls, release := slowService(t)
	defer close(release)
	st := svc.RefreshSubscription(context.Background())
	if !st.Unreachable || st.Answer != nil {
		t.Fatalf("state = %+v", st)
	}
	svc.RefreshSubscription(context.Background())
	if n := calls.Load(); n != 1 {
		t.Fatalf("calls = %d, want 1 (the gap holds after a slow failure)", n)
	}
}

type recordHandler struct {
	mu   *sync.Mutex
	logs *[]string
}

func (h recordHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h recordHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	*h.logs = append(*h.logs, r.Level.String()+" "+r.Message)
	h.mu.Unlock()
	return nil
}
func (h recordHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h recordHandler) WithGroup(string) slog.Handler      { return h }

func TestFailedReadsAreLoggedOncePerOutage(t *testing.T) {
	var mu sync.Mutex
	var logs []string
	old := slog.Default()
	slog.SetDefault(slog.New(recordHandler{&mu, &logs}))
	t.Cleanup(func() { slog.SetDefault(old) })
	count := func(prefix string) int {
		mu.Lock()
		defer mu.Unlock()
		n := 0
		for _, l := range logs {
			if strings.HasPrefix(l, prefix) {
				n++
			}
		}
		return n
	}

	f := newFixture(t)
	f.register(t)
	ctx := context.Background()
	try := func() { f.advance(time.Minute); f.svc.RefreshSubscription(ctx) }

	// The route is absent: one Info, no Warn, however often.
	for i := 0; i < 4; i++ {
		try()
	}
	if count("INFO inference: the control plane has no subscription route") != 1 || count("WARN") != 0 {
		t.Fatalf("404: logs = %v", logs)
	}
	// A different failure is one Warn, then quiet.
	f.cloud.mu.Lock()
	f.cloud.subStatus = http.StatusServiceUnavailable
	f.cloud.mu.Unlock()
	for i := 0; i < 4; i++ {
		try()
	}
	if count("WARN") != 1 {
		t.Fatalf("503: logs = %v", logs)
	}
	// A good read ends the outage; the next failure is said again.
	f.cloud.mu.Lock()
	f.cloud.subStatus, f.cloud.subBody = 0, planAnswer
	f.cloud.mu.Unlock()
	try()
	f.cloud.mu.Lock()
	f.cloud.subStatus = http.StatusServiceUnavailable
	f.cloud.mu.Unlock()
	try()
	if count("WARN") != 2 {
		t.Fatalf("after a good read: logs = %v", logs)
	}
}
