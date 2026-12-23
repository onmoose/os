package inference

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onmoose/os/internal/hostagent/updatetarget"
)

// The same inputs as the signed-string vector of the service: the expected values
// were worked out from the service's own function, not from this package's.
func TestSignedStringVector(t *testing.T) {
	const nonce = "AAECAwQFBgcICQoLDA0ODw" // the bytes 0..15, base64url unpadded
	got := string(SignedString("POST", "/api/inference/keys", []byte(`{"instance_id":"app-1"}`), "1767225600", nonce, "andrei"))
	want := "moose-box-v1\nPOST\n/api/inference/keys\nc214b29421230af0551a2b1e87f7f92046dc23692fb4962754b6fa0d7c69aa33\n1767225600\nAAECAwQFBgcICQoLDA0ODw\nandrei"
	if got != want {
		t.Fatalf("signed string = %q\nwant %q", got, want)
	}
	got = string(SignedString("DELETE", "/api/inference/keys", nil, "1767225600", nonce, "andrei"))
	want = "moose-box-v1\nDELETE\n/api/inference/keys\ne3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855\n1767225600\nAAECAwQFBgcICQoLDA0ODw\nandrei"
	if got != want {
		t.Fatalf("signed string (no body) = %q\nwant %q", got, want)
	}
}

func TestDefaultOriginMatchesTheUpdateTargetDefault(t *testing.T) {
	got, err := ResolveOrigin("", "")
	if err != nil || got != DefaultOrigin {
		t.Fatalf("default = %q, %v", got, err)
	}
	o, err := ResolveOrigin(updatetarget.DefaultURL, "")
	if err != nil || o != DefaultOrigin {
		t.Fatalf("origin of the update target default = %q, %v; want %q", o, err, DefaultOrigin)
	}
}

func TestResolveOrigin(t *testing.T) {
	for _, tc := range []struct{ name, seed, env, want string }{
		{"seed wins", "https://api.staging.example/api/updates/target?x=1", "https://env.example/t", "https://api.staging.example"},
		{"env next", "", "http://127.0.0.1:8080/api/updates/target", "http://127.0.0.1:8080"},
		{"spaces trimmed", "  https://a.example/x  ", "", "https://a.example"},
	} {
		got, err := ResolveOrigin(tc.seed, tc.env)
		if err != nil || got != tc.want {
			t.Errorf("%s: got %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
	for _, bad := range []string{"ftp://x.example/t", "not a url", "https:///path", "/relative"} {
		if _, err := ResolveOrigin(bad, ""); err == nil {
			t.Errorf("%q: want an error, not a fallback", bad)
		}
	}
}

// fixture is a service wired to a fake cloud.
type fixture struct {
	cloud *fakeCloud
	meta  *memMeta
	svc   *Service
	waits []time.Duration
}

const (
	testBox  = "andrei"
	testUser = "acme-user"
	testPass = "acme-secret-password"
)

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{cloud: newFakeCloud(t, testBox, testUser, testPass), meta: newMemMeta()}
	f.svc = f.build(t, f.meta)
	return f
}

func (f *fixture) build(t *testing.T, meta Meta) *Service {
	t.Helper()
	svc, err := New(Options{
		BoxID: testBox, Origin: f.cloud.srv.URL, Enrollment: Credentials{Username: testUser, Password: testPass},
		Meta: meta, HTTP: f.cloud.srv.Client(), Now: f.cloud.clock,
		Wait: func(ctx context.Context, d time.Duration) error { f.waits = append(f.waits, d); return ctx.Err() },
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func (f *fixture) register(t *testing.T) {
	t.Helper()
	if err := f.svc.Register(context.Background()); err != nil {
		t.Fatalf("register: %v", err)
	}
}

func TestSigningKeyIsMadeOnceAndKept(t *testing.T) {
	f := newFixture(t)
	v, ok, _ := f.meta.Get(MetaSigningKey)
	if !ok {
		t.Fatal("no signing key stored")
	}
	seed, err := base64.StdEncoding.DecodeString(v)
	if err != nil || len(seed) != ed25519.SeedSize {
		t.Fatalf("stored key is not a 32-byte seed: %v", err)
	}
	again := f.build(t, f.meta)
	if !bytes.Equal(again.PublicKey(), f.svc.PublicKey()) {
		t.Fatal("a second start made a new key")
	}
	other := f.build(t, newMemMeta())
	if bytes.Equal(other.PublicKey(), f.svc.PublicKey()) {
		t.Fatal("two boxes got one key")
	}
	// A stored key that cannot be read stops the start, never replaces the key.
	bad := newMemMeta()
	_ = bad.Set(MetaSigningKey, "not base64 !!")
	if _, err := New(Options{BoxID: testBox, Origin: f.cloud.srv.URL, Meta: bad}); err == nil {
		t.Fatal("a broken stored key must be an error")
	}
}

func TestRegistrationSuccess(t *testing.T) {
	f := newFixture(t)
	if f.svc.Status().Registered {
		t.Fatal("registered before asking")
	}
	f.register(t)
	if !f.svc.Status().Registered || !f.svc.Status().Available() {
		t.Fatalf("status = %+v", f.svc.Status())
	}
	if !bytes.Equal(f.cloud.pub, f.svc.PublicKey()) {
		t.Fatal("the service holds a different key than the box's")
	}
	if v, _, _ := f.meta.Get(MetaRegistered); v != "true" {
		t.Fatalf("registration not recorded: %q", v)
	}
	// A restart does not register again.
	again := f.build(t, f.meta)
	again.RegisterUntilDone(context.Background())
	if f.cloud.registerCalls != 1 {
		t.Fatalf("registered %d times", f.cloud.registerCalls)
	}
}

func TestRegistrationRetriesWithBackoff(t *testing.T) {
	f := newFixture(t)
	f.cloud.registerFails = 3
	f.svc.RegisterUntilDone(context.Background())
	if !f.svc.Status().Registered {
		t.Fatal("not registered after the service came back")
	}
	if f.cloud.registerCalls != 4 {
		t.Fatalf("calls = %d, want 3 failures and 1 success", f.cloud.registerCalls)
	}
	want := []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second}
	if len(f.waits) != 3 || f.waits[0] != want[0] || f.waits[1] != want[1] || f.waits[2] != want[2] {
		t.Fatalf("waits = %v, want %v", f.waits, want)
	}
	if got := registrationBackoff(50); got != 30*time.Minute {
		t.Fatalf("backoff cap = %v", got)
	}
}

func TestRegistrationStopsWhenTheContextEnds(t *testing.T) {
	f := newFixture(t)
	f.cloud.registerFails = 1000
	ctx, cancel := context.WithCancel(context.Background())
	f.svc.wait = func(ctx context.Context, d time.Duration) error { cancel(); return ctx.Err() }
	f.svc.RegisterUntilDone(ctx)
	if f.cloud.registerCalls != 1 {
		t.Fatalf("calls = %d", f.cloud.registerCalls)
	}
}

// A 409 for a key this box does not hold is logged plainly and never retried.
func TestRegistration409IsNotRetried(t *testing.T) {
	f := newFixture(t)
	f.cloud.pub, _, _ = ed25519.GenerateKey(nil) // another key is registered
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)

	f.svc.RegisterUntilDone(context.Background())
	if f.svc.Status().Registered {
		t.Fatal("registered although the service holds another key")
	}
	if f.cloud.registerCalls != 1 || len(f.waits) != 0 {
		t.Fatalf("calls = %d, waits = %v: a 409 must not be retried", f.cloud.registerCalls, f.waits)
	}
	if !strings.Contains(logs.String(), "already holds a different key") {
		t.Fatalf("the 409 was not logged plainly: %s", logs.String())
	}
}

// The first answer was lost: the service holds this box's own key. The signed
// check finds that out, so the box is registered without the operator.
func TestRegistration409WithOwnKeyIsRecorded(t *testing.T) {
	f := newFixture(t)
	f.cloud.pub = f.svc.PublicKey()
	f.svc.RegisterUntilDone(context.Background())
	if !f.svc.Status().Registered {
		t.Fatal("the box's own registered key was not recognised")
	}
	if f.cloud.registerCalls != 1 {
		t.Fatalf("calls = %d", f.cloud.registerCalls)
	}
}

func TestRegistrationNeverLogsSecrets(t *testing.T) {
	f := newFixture(t)
	f.cloud.registerFails = 1
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(old)
	f.svc.RegisterUntilDone(context.Background())
	if _, err := f.svc.IssueKey(context.Background(), "app-1"); err != nil {
		t.Fatal(err)
	}
	v, _, _ := f.meta.Get(MetaSigningKey)
	for _, secret := range []string{testPass, v, "msk_ik_1"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("a secret is in the log: %q", secret)
		}
	}
	if logs.Len() == 0 {
		t.Fatal("nothing logged; the check proves nothing")
	}
}

func TestRegistrationNeedsTheSeededCredentials(t *testing.T) {
	f := newFixture(t)
	svc, err := New(Options{BoxID: testBox, Origin: f.cloud.srv.URL, Meta: newMemMeta(), HTTP: f.cloud.srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Register(context.Background()); err == nil || f.cloud.registerCalls != 0 {
		t.Fatalf("a box with no credentials must not call (err=%v, calls=%d)", err, f.cloud.registerCalls)
	}
}

func TestWrongCredentialsAreRefused(t *testing.T) {
	f := newFixture(t)
	svc, _ := New(Options{BoxID: testBox, Origin: f.cloud.srv.URL, Meta: newMemMeta(), HTTP: f.cloud.srv.Client(),
		Enrollment: Credentials{Username: testUser, Password: "wrong"}})
	err := svc.Register(context.Background())
	if CodeOf(err) != CodeRegistrationDenied {
		t.Fatalf("err = %v", err)
	}
}

func TestIssueKeyIsSignedAndAnswered(t *testing.T) {
	f := newFixture(t)
	if _, err := f.svc.IssueKey(context.Background(), "app-1"); !errors.Is(err, ErrNotRegistered) {
		t.Fatalf("before registration: %v", err)
	}
	f.register(t)
	k, err := f.svc.IssueKey(context.Background(), "app-1")
	if err != nil {
		t.Fatal(err)
	}
	if k.KeyID != "ik_1" || k.Key != "msk_ik_1" || k.BaseURL != "https://inference.example.test/v1" || k.Models["chat"] != "moose-medium" {
		t.Fatalf("issued = %+v", k)
	}
	if len(f.cloud.mintBodies) != 1 || f.cloud.mintBodies[0] != `{"instance_id":"app-1"}` {
		t.Fatalf("mint body = %v", f.cloud.mintBodies)
	}
	if got := f.cloud.signedCalls; len(got) != 1 || got[0] != "POST /api/inference/keys" {
		t.Fatalf("signed calls = %v", got)
	}
}

func TestRevokeOne(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	k, _ := f.svc.IssueKey(context.Background(), "app-1")
	f.svc.RevokeKey(context.Background(), k.KeyID)
	if f.cloud.live["app-1"] {
		t.Fatal("the key is still live after a revoke")
	}
	// A key the service does not know counts as revoked and is not retried.
	f.svc.RevokeKey(context.Background(), "ik_unknown")
	if left, _ := f.svc.pending(); len(left) != 0 {
		t.Fatalf("pending = %v", left)
	}
}

func TestRevokeThatCannotBeDoneIsRetried(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	k, _ := f.svc.IssueKey(context.Background(), "app-1")
	f.cloud.revokeStatus = http.StatusServiceUnavailable
	f.svc.RevokeKey(context.Background(), k.KeyID)
	if left, _ := f.svc.pending(); len(left) != 1 || left[0] != k.KeyID {
		t.Fatalf("pending = %v", left)
	}
	f.svc.RetryRevokes(context.Background())
	if left, _ := f.svc.pending(); len(left) != 1 {
		t.Fatalf("still down, so still pending: %v", left)
	}
	f.cloud.revokeStatus = 0
	f.svc.RetryRevokes(context.Background())
	if left, _ := f.svc.pending(); len(left) != 0 || f.cloud.live["app-1"] {
		t.Fatalf("pending = %v, live = %v", left, f.cloud.live)
	}
}

func TestServiceErrorsReachTheCallerWithTheirCode(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	f.cloud.mintStatus, f.cloud.mintCode = http.StatusPaymentRequired, CodeBillingInactive
	_, err := f.svc.IssueKey(context.Background(), "app-1")
	if CodeOf(err) != CodeBillingInactive {
		t.Fatalf("err = %v", err)
	}
	if got := PlainMessage(err); !strings.Contains(got, "payment") {
		t.Fatalf("message = %q", got)
	}
	var e *Error
	if !errors.As(err, &e) || e.Status != http.StatusPaymentRequired {
		t.Fatalf("a billing refusal keeps its status: %v", err)
	}
}

func TestAKeyRequestWithoutAPlanIsRefusedWithItsCode(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	f.cloud.mintStatus, f.cloud.mintCode = http.StatusPaymentRequired, CodeAntlerRequired
	_, err := f.svc.IssueKey(context.Background(), "app-1")
	if CodeOf(err) != CodeAntlerRequired {
		t.Fatalf("err = %v", err)
	}
	if got := PlainMessage(err); !strings.Contains(got, "plan") || strings.Contains(got, "[placeholder]") || strings.Contains(got, "moose") {
		t.Fatalf("message = %q", got)
	}
	var e *Error
	if !errors.As(err, &e) || e.Status != http.StatusPaymentRequired {
		t.Fatalf("a refusal for no plan keeps its status: %v", err)
	}
}

func TestSkewedClockIsSaidPlainly(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	f.svc.client.Now = func() time.Time { return f.cloud.clock().Add(-10 * time.Minute) }
	_, err := f.svc.IssueKey(context.Background(), "app-1")
	if CodeOf(err) != CodeStaleTimestamp {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(PlainMessage(err), "clock") {
		t.Fatalf("message = %q", PlainMessage(err))
	}
}

func TestMessageHasWordsForEveryCode(t *testing.T) {
	for _, c := range []string{CodeBillingInactive, CodeInsufficientQuota, CodeRateLimitExceeded, CodeKeyRevoked, CodeInvalidAPIKey,
		CodeModelNotFound, CodeUpstream, CodeInferenceOff, CodeTooManyKeys, CodeStaleTimestamp, CodeNotRegistered, CodeRateLimited,
		CodeAntlerRequired, CodeUsageWindowReached, "made_up"} {
		m := Message(c)
		if strings.Contains(m, "[placeholder]") || strings.Contains(m, "moose") || len(m) < 20 {
			t.Errorf("%s: %q", c, m)
		}
	}
}

func TestUnreachableServiceIsRetryable(t *testing.T) {
	f := newFixture(t)
	f.cloud.srv.Close()
	err := f.svc.Register(context.Background())
	var e *Error
	if !errors.As(err, &e) || !sameForEveryKey(err) || e.Status != 0 {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "http") {
		t.Fatalf("the error names the URL: %v", err)
	}
}

// --- the check of the apps' keys and the re-request rule -----------------

type fakeBook struct {
	mu        sync.Mutex
	holders   []Holder
	errors    map[string]string
	opens     map[string]time.Time
	reissued  []string
	reissueEr error
}

func (b *fakeBook) Holders() ([]Holder, error) { return b.holders, nil }
func (b *fakeBook) SetError(id, code string, opensAt time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.errors == nil {
		b.errors = map[string]string{}
	}
	if b.opens == nil {
		b.opens = map[string]time.Time{}
	}
	b.errors[id] = code
	b.opens[id] = opensAt
	return nil
}
func (b *fakeBook) Reissue(_ context.Context, id, _ string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reissued = append(b.reissued, id)
	return b.reissueEr
}

// gateway answers /models by key: a fixed answer for each key.
func gateway(t *testing.T, answers map[string][2]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("probe path = %q", r.URL.Path)
		}
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		a, ok := answers[key]
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		status, code := a[0].(int), a[1].(string)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if code == "" {
			_, _ = w.Write([]byte(`{"object":"list","data":[]}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": "m", "type": "t", "code": code}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRevokedKeyGetsANewOne(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	gw := gateway(t, map[string][2]any{
		"k-revoked": {401, CodeKeyRevoked}, "k-good": {200, ""}, "k-paused": {402, CodeBillingInactive}, "k-bad": {401, CodeInvalidAPIKey},
	})
	book := &fakeBook{
		errors: map[string]string{"app-good": CodeBillingInactive}, // an old error, to be cleared
		holders: []Holder{
			{InstanceID: "app-revoked", Key: "k-revoked", BaseURL: gw.URL + "/v1"},
			{InstanceID: "app-good", Key: "k-good", BaseURL: gw.URL + "/v1"},
			{InstanceID: "app-paused", Key: "k-paused", BaseURL: gw.URL + "/v1"},
			{InstanceID: "app-bad", Key: "k-bad", BaseURL: gw.URL + "/v1", UpdatedAt: f.cloud.clock()},
		},
	}
	f.svc.SetKeyBook(book)
	f.svc.CheckKeys(context.Background())

	if len(book.reissued) != 1 || book.reissued[0] != "app-revoked" {
		t.Fatalf("reissued = %v: only a revoked key gets a new one", book.reissued)
	}
	if book.errors["app-good"] != "" {
		t.Fatalf("a good answer must clear the error: %v", book.errors)
	}
	if book.errors["app-paused"] != CodeBillingInactive || book.errors["app-bad"] != CodeInvalidAPIKey {
		t.Fatalf("errors = %v: the user's errors are kept, not acted on", book.errors)
	}
}

func TestFailedReRequestIsShownToTheUser(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	book := &fakeBook{reissueEr: &Error{Status: 402, Code: CodeBillingInactive}}
	f.svc.SetKeyBook(book)
	f.svc.KeyRevoked(context.Background(), "app-1", "")
	if book.errors["app-1"] != CodeBillingInactive {
		t.Fatalf("errors = %v", book.errors)
	}
	// An error with no code still says the key is revoked.
	book.reissueEr = errors.New("disk full")
	f.svc.KeyRevoked(context.Background(), "app-2", "")
	if book.errors["app-2"] != CodeKeyRevoked {
		t.Fatalf("errors = %v", book.errors)
	}
}

func TestAGatewayThatCannotBeReachedChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	book := &fakeBook{holders: []Holder{{InstanceID: "app-1", Key: "k", BaseURL: "http://127.0.0.1:1/v1"}}, errors: map[string]string{"app-1": CodeKeyRevoked}}
	f.svc.SetKeyBook(book)
	f.svc.CheckKeys(context.Background())
	if len(book.reissued) != 0 || book.errors["app-1"] != CodeKeyRevoked {
		t.Fatalf("reissued = %v, errors = %v", book.reissued, book.errors)
	}
}

// A box that an earlier version switched Antler off on has the old flag stored.
// It is cleared when the service starts, and Antler is available whatever it said.
func TestOldCancelFlagIsClearedAtStart(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	if err := f.meta.Set(MetaCancelled, "true"); err != nil {
		t.Fatal(err)
	}
	again := f.build(t, f.meta)
	if st := again.Status(); !st.Registered || !st.Available() {
		t.Fatalf("status after restart = %+v", st)
	}
	if v, _, _ := f.meta.Get(MetaCancelled); v == "true" {
		t.Fatal("the old cancel flag was not cleared")
	}
	if _, err := again.IssueKey(context.Background(), "app-1"); err != nil {
		t.Fatalf("a key was refused after the old flag: %v", err)
	}
}

// The service lost the box's key (its registration was cleared there). The next
// signed call says not_registered, and the box registers again by itself.
func TestBoxRegistersAgainWhenTheServiceLostItsKey(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	f.cloud.pub = nil // cleared on the service side

	_, err := f.svc.IssueKey(context.Background(), "app-1")
	if CodeOf(err) != CodeNotRegistered {
		t.Fatalf("err = %v", err)
	}
	if f.svc.Status().Registered {
		t.Fatal("still thinks it is registered")
	}
	if v, _, _ := f.meta.Get(MetaRegistered); v != "false" {
		t.Fatalf("the cleared registration was not kept: %q", v)
	}
	if _, err := f.svc.IssueKey(context.Background(), "app-1"); !errors.Is(err, ErrNotRegistered) {
		t.Fatalf("a call before it registers again must not reach the service: %v", err)
	}

	// Run registers again, and reads the subscription again, which makes the
	// account.
	made := make(chan struct{}, 4)
	f.cloud.subBody = planAnswer
	f.svc.onPlan = func() error { made <- struct{}{}; return nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go f.svc.Run(ctx)
	<-made // the start's own pass: it saw "not registered" and registered at once
	if !f.svc.Status().Registered || f.cloud.registerCalls != 2 {
		t.Fatalf("registered = %v, calls = %d", f.svc.Status().Registered, f.cloud.registerCalls)
	}
	if _, err := f.svc.IssueKey(context.Background(), "app-1"); err != nil {
		t.Fatalf("after registering again: %v", err)
	}

	// And again while Run is going: the signal is what brings it back.
	f.cloud.mu.Lock()
	f.cloud.pub = nil
	f.cloud.mu.Unlock()
	if _, err := f.svc.IssueKey(context.Background(), "app-2"); CodeOf(err) != CodeNotRegistered {
		t.Fatalf("err = %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		f.cloud.mu.Lock()
		n := f.cloud.registerCalls
		f.cloud.mu.Unlock()
		if n == 3 && f.svc.Status().Registered {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("registered = %v, calls = %d", f.svc.Status().Registered, f.cloud.registerCalls)
}

// The check after a 409 can itself fail. That says nothing about whose key it
// is, so the registration is retried, not given up.
func TestFailedRecoveryCheckIsRetried(t *testing.T) {
	f := newFixture(t)
	f.cloud.pub = f.svc.PublicKey()
	f.cloud.revokeStatus = http.StatusServiceUnavailable
	f.svc.wait = func(ctx context.Context, d time.Duration) error {
		f.waits = append(f.waits, d)
		f.cloud.mu.Lock()
		f.cloud.revokeStatus = 0
		f.cloud.mu.Unlock()
		return ctx.Err()
	}
	f.svc.RegisterUntilDone(context.Background())
	if !f.svc.Status().Registered {
		t.Fatal("gave up on a check that only failed to run")
	}
	if len(f.waits) != 1 || f.cloud.registerCalls != 2 {
		t.Fatalf("waits = %v, calls = %d", f.waits, f.cloud.registerCalls)
	}
}

// A signature the service refuses is final, however it is worded: not_registered
// and bad_signature both mean the key it holds is another one.
func TestRefusedSignatureAfter409IsFinal(t *testing.T) {
	f := newFixture(t)
	f.cloud.pub, _, _ = ed25519.GenerateKey(nil)
	err := f.svc.Register(context.Background())
	if CodeOf(err) != CodeAlreadyRegistered {
		t.Fatalf("err = %v", err)
	}
}

// The gateway's answers for the two codes reach the app's AI state: the code, and for
// a used-up window the time it opens again. Only the key request's answer and the
// model list are seen by the box, so this is the model list answering them.
func TestCheckKeysKeepsAWindowRefusalAndItsReopeningTime(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	opens := f.cloud.clock().Add(90 * time.Minute).UTC()
	var open atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		w.Header().Set("Content-Type", "application/json")
		if open.Load() {
			_, _ = w.Write([]byte(`{"object":"list","data":[]}`))
			return
		}
		switch key {
		case "k-window":
			w.Header().Set("Retry-After", "5400")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"m","type":"rate_limit_error","code":"usage_window_reached","window":"5h","opens_at":"` + opens.Format(time.RFC3339) + `"}}`))
		case "k-plan":
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"error":{"message":"m","type":"billing_error","code":"antler_required"}}`))
		}
	}))
	t.Cleanup(srv.Close)
	book := &fakeBook{holders: []Holder{
		{InstanceID: "app-window", Key: "k-window", BaseURL: srv.URL + "/v1"},
		{InstanceID: "app-plan", Key: "k-plan", BaseURL: srv.URL + "/v1"},
	}}
	f.svc.SetKeyBook(book)
	f.svc.CheckKeys(context.Background())
	if book.errors["app-window"] != CodeUsageWindowReached || !book.opens["app-window"].Equal(opens) {
		t.Fatalf("window: %q opens %v, want %v", book.errors["app-window"], book.opens["app-window"], opens)
	}
	if book.errors["app-plan"] != CodeAntlerRequired || !book.opens["app-plan"].IsZero() {
		t.Fatalf("plan: %q opens %v", book.errors["app-plan"], book.opens["app-plan"])
	}
	if len(book.reissued) != 0 {
		t.Fatalf("reissued = %v: neither is a reason to ask for a new key", book.reissued)
	}

	// The window opens: the next good answer clears the code and the time.
	open.Store(true)
	f.svc.CheckKeys(context.Background())
	for _, id := range []string{"app-window", "app-plan"} {
		if book.errors[id] != "" || !book.opens[id].IsZero() {
			t.Fatalf("%s after a good answer: %q opens %v", id, book.errors[id], book.opens[id])
		}
	}
}

// issue asks for a key for each instance and returns the key ids.
func (f *fixture) issue(t *testing.T, instances ...string) []string {
	t.Helper()
	var ids []string
	for _, in := range instances {
		k, err := f.svc.IssueKey(context.Background(), in)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, k.KeyID)
	}
	return ids
}

func (f *fixture) revokes() int {
	f.cloud.mu.Lock()
	defer f.cloud.mu.Unlock()
	return f.cloud.revokes
}

func (f *fixture) wantPending(t *testing.T, ids ...string) {
	t.Helper()
	if left, err := f.svc.pending(); err != nil || !slices.Equal(left, ids) {
		t.Fatalf("pending = %v (%v), want %v", left, err, ids)
	}
}

// A wrong clock refuses every signed call. The revokes are kept, a pass costs
// one call, and they happen once the clock is right.
func TestRevokeRefusedForAWrongClockIsKept(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	ids := f.issue(t, "app-1", "app-2")
	f.svc.client.Now = func() time.Time { return f.cloud.clock().Add(-10 * time.Minute) }
	for _, id := range ids {
		f.svc.RevokeKey(context.Background(), id)
	}
	f.wantPending(t, ids...)
	before := f.revokes()
	f.svc.RetryRevokes(context.Background())
	f.wantPending(t, ids...)
	if got := f.revokes() - before; got != 1 {
		t.Fatalf("a pass with a bad clock made %d calls, want 1", got)
	}
	f.svc.client.Now = f.cloud.clock
	f.svc.RetryRevokes(context.Background())
	f.wantPending(t)
	if f.cloud.live["app-1"] || f.cloud.live["app-2"] {
		t.Fatalf("live = %v", f.cloud.live)
	}
}

func TestOnlyABadRequestDropsARefusedRevoke(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
		kept   bool
	}{
		{400, CodeBadRequest, false},
		{401, CodeStaleTimestamp, true},
		{401, CodeReplayedNonce, true},
		{401, CodeBadSignature, true},
		{401, CodeNotRegistered, true},
		{403, CodeInferenceOff, true},
		{403, "something_new", true},
		{500, CodeInternal, true},
	} {
		f := newFixture(t)
		f.register(t)
		ids := f.issue(t, "app-1")
		f.cloud.revokeStatus, f.cloud.revokeCode = tc.status, tc.code
		f.svc.RevokeKey(context.Background(), ids[0])
		left, _ := f.svc.pending()
		if (len(left) == 1) != tc.kept {
			t.Errorf("%d %s: pending = %v, kept want %v", tc.status, tc.code, left, tc.kept)
		}
		// The same answer on a retry. (not_registered leaves the box
		// unregistered, so no retry is made.)
		f.svc.queueRevoke(ids[0])
		f.svc.RetryRevokes(context.Background())
		left, _ = f.svc.pending()
		if (len(left) == 1) != tc.kept {
			t.Errorf("%d %s after a retry: pending = %v, kept want %v", tc.status, tc.code, left, tc.kept)
		}
	}
}

func TestNoRevokeRetryWhileUnregistered(t *testing.T) {
	f := newFixture(t)
	f.svc.queueRevoke("ik_1")
	f.svc.RetryRevokes(context.Background())
	f.wantPending(t, "ik_1")
	if f.revokes() != 0 {
		t.Fatalf("revoke calls = %d", f.revokes())
	}
}

// A pass that stops early keeps the keys it did not try.
func TestAStoppedPassKeepsWhatItDidNotTry(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	for _, id := range []string{"ik_unknown", "ik_a", "ik_b"} {
		f.svc.queueRevoke(id)
	}
	calls := 0
	// The first call is good, every later one has a wrong clock.
	f.svc.client.Now = func() time.Time {
		calls++
		if calls == 1 {
			return f.cloud.clock()
		}
		return f.cloud.clock().Add(-10 * time.Minute)
	}
	f.svc.RetryRevokes(context.Background())
	f.wantPending(t, "ik_a", "ik_b")
	if f.revokes() != 2 {
		t.Fatalf("revoke calls = %d, want 2", f.revokes())
	}
}

func TestUnknownKeyIsReplacedOnlyWhenOld(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	gw := gateway(t, map[string][2]any{"k-old": {401, CodeInvalidAPIKey}, "k-young": {401, CodeInvalidAPIKey}})
	now := f.cloud.clock()
	book := &fakeBook{holders: []Holder{
		{InstanceID: "app-old", Key: "k-old", BaseURL: gw.URL + "/v1", UpdatedAt: now.Add(-24 * time.Hour)},
		{InstanceID: "app-young", Key: "k-young", BaseURL: gw.URL + "/v1", UpdatedAt: now.Add(-23 * time.Hour)},
	}}
	f.svc.SetKeyBook(book)
	f.svc.CheckKeys(context.Background())
	if !slices.Equal(book.reissued, []string{"app-old"}) {
		t.Fatalf("reissued = %v", book.reissued)
	}
	if book.errors["app-young"] != CodeInvalidAPIKey || book.errors["app-old"] != "" {
		t.Fatalf("errors = %v", book.errors)
	}
	// A re-request that fails with no code keeps what the gateway said.
	book.reissueEr = errors.New("disk full")
	f.svc.CheckKeys(context.Background())
	if book.errors["app-old"] != CodeInvalidAPIKey {
		t.Fatalf("errors = %v", book.errors)
	}
}
