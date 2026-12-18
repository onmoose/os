package inference

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// The box_meta keys this package keeps. They exist on a hosted box only.
const (
	// MetaSigningKey is the box's Ed25519 signing key as the standard base64 of
	// its 32-byte seed. Made once, at the first start of a brain that has none.
	// It is never logged.
	MetaSigningKey = "inference_signing_key"
	// MetaRegistered is "true" once the box's public key is recorded.
	MetaRegistered = "inference_registered"
	// MetaCancelled is "true" while an admin has cancelled moose's access.
	MetaCancelled = "inference_cancelled"
	// MetaPending is a JSON list of key ids that could not be revoked yet.
	MetaPending = "inference_pending_revokes"
)

// Meta is the brain's small key-value state (the store's box_meta), as this
// package uses it. ok is false for a key that was never set.
type Meta interface {
	Get(key string) (value string, ok bool, err error)
	Set(key, value string) error
}

// Credentials are the box's acme-dns username and password from its seed.
type Credentials struct {
	Username string
	Password string
}

func (c Credentials) complete() bool { return c.Username != "" && c.Password != "" }

// Holder is one app instance's key as the box holds it, for the check that finds
// a revoked one.
type Holder struct {
	InstanceID string
	KeyID      string
	Key        string
	BaseURL    string
}

// KeyBook is what the periodic check needs of the rest of the brain: the keys it
// holds, a place to note the last error of one, and the way to give an app a new
// key and restart it.
type KeyBook interface {
	Holders() ([]Holder, error)
	// SetError records the last error code of an app's key, with the time it may
	// be asked again when the answer gave one (zero otherwise), or clears it with
	// an empty code.
	SetError(instanceID, code string, opensAt time.Time) error
	// Reissue asks for a new key for the app and restarts it with it.
	// revokedKeyID is the key the gateway named revoked: an app that holds
	// another key by then (a save replaced it) is left alone. Empty means any.
	Reissue(ctx context.Context, instanceID, revokedKeyID string) error
}

// Options builds a Service.
type Options struct {
	BoxID string
	// Origin is scheme://host of the box's cloud origin.
	Origin     string
	Enrollment Credentials
	Meta       Meta
	HTTP       Doer
	// Now, Wait and Rand are for tests. Nil means the clock, a real wait and
	// crypto/rand.
	Now  func() time.Time
	Wait func(ctx context.Context, d time.Duration) error
	Rand io.Reader
	// OnPlan makes the box-level Antler account. It runs after a read of the
	// subscription that shows a billed box with a plan, and again after every such
	// read, so it must be safe to repeat. A failure is tried again at the next
	// read.
	OnPlan func() error
}

// Service is the box's relationship with the inference service. It is safe for
// concurrent use.
type Service struct {
	boxID      string
	enrollment Credentials
	meta       Meta
	client     *Client
	http       Doer
	now        func() time.Time
	wait       func(ctx context.Context, d time.Duration) error
	onPlan     func() error

	// rereg is signalled when the service says it has no key for this box, so
	// Run registers again.
	rereg chan struct{}

	mu         sync.Mutex // guards the three below, and the writes of meta
	registered bool
	cancelled  bool
	book       KeyBook

	// refreshMu makes one read at a time; subMu guards the answer and the time
	// of the last try (subscription.go).
	refreshMu sync.Mutex
	subMu     sync.Mutex
	subState  SubscriptionState
	lastTry   time.Time
	// subFailure is the kind of the latest failed read, "" after a good one.
	subFailure string
}

// New makes the service. It reads the signing key from the state, or makes and
// stores one when there is none: the box has one key for life. A state that
// cannot be read or written is an error, because a key that is not kept would
// register a key the next start no longer holds.
func New(o Options) (*Service, error) {
	if o.BoxID == "" || o.Origin == "" || o.Meta == nil {
		return nil, errors.New("inference: a box id, an origin and a state are required")
	}
	r := o.Rand
	if r == nil {
		r = rand.Reader
	}
	key, err := loadOrMakeKey(o.Meta, r)
	if err != nil {
		return nil, err
	}
	s := &Service{
		boxID: o.BoxID, enrollment: o.Enrollment, meta: o.Meta, http: o.HTTP,
		now: o.Now, wait: o.Wait, onPlan: o.OnPlan, rereg: make(chan struct{}, 1),
		client: &Client{Origin: strings.TrimRight(o.Origin, "/"), BoxID: o.BoxID, Key: key, HTTP: o.HTTP, Now: o.Now, Rand: o.Rand},
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.wait == nil {
		s.wait = sleep
	}
	if v, ok, err := o.Meta.Get(MetaRegistered); err != nil {
		return nil, fmt.Errorf("read registration state: %w", err)
	} else if ok && v == "true" {
		s.registered = true
	}
	s.loadSubscription()
	if v, ok, err := o.Meta.Get(MetaCancelled); err != nil {
		return nil, fmt.Errorf("read cancel state: %w", err)
	} else if ok && v == "true" {
		s.cancelled = true
	}
	return s, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// loadOrMakeKey returns the stored signing key, or makes one and stores it.
func loadOrMakeKey(m Meta, r io.Reader) (ed25519.PrivateKey, error) {
	v, ok, err := m.Get(MetaSigningKey)
	if err != nil {
		return nil, fmt.Errorf("read signing key: %w", err)
	}
	if ok {
		seed, err := base64.StdEncoding.DecodeString(v)
		if err != nil || len(seed) != ed25519.SeedSize {
			// Replacing a key that is stored but unreadable would orphan the
			// registration made with it, so this stops instead.
			return nil, errors.New("the stored signing key is not a valid key")
		}
		return ed25519.NewKeyFromSeed(seed), nil
	}
	_, priv, err := ed25519.GenerateKey(r)
	if err != nil {
		return nil, fmt.Errorf("make signing key: %w", err)
	}
	if err := m.Set(MetaSigningKey, base64.StdEncoding.EncodeToString(priv.Seed())); err != nil {
		return nil, fmt.Errorf("store signing key: %w", err)
	}
	slog.Info("inference: made this box's signing key")
	return priv, nil
}

// PublicKey is the public half of the signing key.
func (s *Service) PublicKey() ed25519.PublicKey {
	return s.client.Key.Public().(ed25519.PublicKey)
}

// Client is the signed client, for callers that make one call themselves.
func (s *Service) Client() *Client { return s.client }

// Status says what the box can do with the service right now.
type Status struct {
	// Registered is whether the service holds the box's key.
	Registered bool
	// Cancelled is whether an admin cancelled moose's access.
	Cancelled bool
}

// Available is whether apps can be bound to moose: registered, and not
// cancelled.
func (s Status) Available() bool { return s.Registered && !s.Cancelled }

// Status reports the current state.
func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Status{Registered: s.registered, Cancelled: s.cancelled}
}

// SetKeyBook gives the service the keys it checks. Until it is set the check does
// nothing.
func (s *Service) SetKeyBook(b KeyBook) {
	s.mu.Lock()
	s.book = b
	s.mu.Unlock()
}

// setFlag stores a "true" or cleared flag in the state.
func (s *Service) setFlag(key string, on bool) error {
	v := "false"
	if on {
		v = "true"
	}
	return s.meta.Set(key, v)
}

// SetCancelled records that an admin cancelled moose's access, or turned it
// back on. The flag is kept across restarts.
func (s *Service) SetCancelled(on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.setFlag(MetaCancelled, on); err != nil {
		return fmt.Errorf("record the access setting: %w", err)
	}
	s.cancelled = on
	return nil
}

// registrationBackoff is the wait before the nth try after a failure: ten
// seconds, doubling, up to half an hour.
func registrationBackoff(attempt int) time.Duration {
	d := 10 * time.Second
	for i := 0; i < attempt && d < 30*time.Minute; i++ {
		d *= 2
	}
	return min(d, 30*time.Minute)
}

// Register makes one registration attempt and records the result. It returns
// nil when the box is registered afterwards. A box that already has a key at the
// service (409) is checked by a signed request: when the service accepts the
// signature, the key it holds is this box's own (an earlier answer was lost) and
// the box is registered. Otherwise the 409 is final and returned.
func (s *Service) Register(ctx context.Context) error {
	if s.Status().Registered {
		return nil
	}
	if !s.enrollment.complete() {
		return errors.New("the box has no acme-dns credentials to register with")
	}
	err := s.client.Register(ctx, s.enrollment.Username, s.enrollment.Password)
	if CodeOf(err) == CodeAlreadyRegistered {
		switch ok, final, perr := s.ownKeyIsRegistered(ctx); {
		case ok:
			slog.Info("inference: the service already holds this box's key; registration is recorded", "box_id", s.boxID)
			err = nil
		case !final:
			// The check itself failed (no answer, a fault, a limit). That says
			// nothing about whose key it is, so it is retried like any failure.
			err = perr
		}
	}
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.setFlag(MetaRegistered, true); err != nil {
		return fmt.Errorf("record the registration: %w", err)
	}
	s.registered = true
	return nil
}

// ownKeyIsRegistered asks whether the service accepts this box's signature, with
// a revoke of a key that does not exist. Any answer that is past the signature
// check proves the key is the registered one: key_not_found, or inference_off.
// final is true only when the service refused the signature itself (401
// bad_signature or not_registered): then the key it holds is not this box's.
// Any other failure is neither, and err says what it was.
func (s *Service) ownKeyIsRegistered(ctx context.Context) (ok, final bool, err error) {
	err = s.client.RevokeKey(ctx, "ik_registration_check")
	switch CodeOf(err) {
	case CodeKeyNotFound, CodeInferenceOff:
		return true, false, nil
	case CodeBadSignature, CodeNotRegistered:
		var e *Error
		if errors.As(err, &e) && e.Status == http.StatusUnauthorized {
			return false, true, err
		}
	}
	return err == nil, false, err
}

// noteCallError acts on what a signed call learned. A service that has no key for
// this box any more (its registration was cleared there) answers not_registered:
// the box forgets that it is registered and registers again, so it is not broken
// until someone notices.
func (s *Service) noteCallError(err error) {
	var e *Error
	if !errors.As(err, &e) || e.Code != CodeNotRegistered || e.Status != http.StatusUnauthorized {
		return
	}
	s.mu.Lock()
	was := s.registered
	if was {
		if err := s.setFlag(MetaRegistered, false); err != nil {
			slog.Error("inference: could not record that the registration is gone", "err", err)
		}
		s.registered = false
	}
	s.mu.Unlock()
	if !was {
		return
	}
	slog.Warn("inference: the service has no key for this box; registering again", "box_id", s.boxID)
	select {
	case s.rereg <- struct{}{}:
	default:
	}
}

// RegisterUntilDone registers the box, retrying with backoff on any failure,
// until it is registered, the service says the box already has another key, or
// ctx ends. A 409 is logged plainly and never retried. Neither the password nor a
// key is logged.
func (s *Service) RegisterUntilDone(ctx context.Context) {
	for attempt := 0; ; attempt++ {
		err := s.Register(ctx)
		if err == nil {
			return
		}
		if CodeOf(err) == CodeAlreadyRegistered {
			slog.Error("inference: the service already holds a different key for this box, so this box cannot register again; AI from moose stays off until that key is reset",
				"box_id", s.boxID)
			return
		}
		wait := registrationBackoff(attempt)
		slog.Warn("inference: registration failed; will try again", "box_id", s.boxID, "err", err, "retry_after", wait.String())
		if s.wait(ctx, wait) != nil {
			return
		}
	}
}

// ErrCancelled is returned when a key is asked for while an admin has cancelled
// moose's access.
var ErrCancelled = errors.New("moose's AI access is cancelled")

// IssueKey asks for a key for an app instance. A box that is not registered gets
// ErrNotRegistered without a call, and one whose access is cancelled gets
// ErrCancelled. The flag is read again once the key exists: a cancel that landed
// during the call has already revoked every key it knew of, so the new one is
// revoked here and never handed out.
func (s *Service) IssueKey(ctx context.Context, instanceID string) (Issued, error) {
	st := s.Status()
	if st.Cancelled {
		return Issued{}, ErrCancelled
	}
	if !st.Registered {
		return Issued{}, ErrNotRegistered
	}
	k, err := s.client.MintKey(ctx, instanceID)
	if err != nil {
		s.noteCallError(err)
		slog.Warn("inference: key request failed", "instance_id", instanceID, "err", err)
		return Issued{}, err
	}
	if s.Status().Cancelled {
		s.RevokeKey(ctx, k.KeyID)
		return Issued{}, ErrCancelled
	}
	slog.Info("inference: key issued", "instance_id", instanceID)
	return k, nil
}

// Available is whether moose's AI can be bound now.
func (s *Service) Available() bool { return s.Status().Available() }

// RevokeKey revokes one key. A key the service does not know counts as revoked.
// A failure that asking again may fix (no answer, a server fault) puts the key on
// a list that is retried, so an uninstall never leaves a live key behind because
// the service was down for a minute. Any other failure is logged and dropped.
func (s *Service) RevokeKey(ctx context.Context, keyID string) {
	if keyID == "" {
		return
	}
	err := s.client.RevokeKey(ctx, keyID)
	if err == nil || CodeOf(err) == CodeKeyNotFound {
		return
	}
	s.noteCallError(err)
	var e *Error
	if errors.As(err, &e) && e.Retryable() {
		slog.Warn("inference: key revoke failed; will retry", "key_id", keyID, "err", err)
		s.queueRevoke(keyID)
		return
	}
	slog.Error("inference: key revoke refused", "key_id", keyID, "err", err)
}

// RevokeAll revokes every key of the box. It is the cancel of moose's access, so
// a failure is returned and the caller stops. The retry list is emptied too: all
// its keys are revoked by this call.
func (s *Service) RevokeAll(ctx context.Context) error {
	if !s.Status().Registered {
		return nil
	}
	if err := s.client.RevokeAll(ctx); err != nil {
		s.noteCallError(err)
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.meta.Set(MetaPending, "[]"); err != nil {
		slog.Warn("inference: clear the revoke retry list failed", "err", err)
	}
	return nil
}

func (s *Service) pending() ([]string, error) {
	v, ok, err := s.meta.Get(MetaPending)
	if err != nil || !ok || v == "" {
		return nil, err
	}
	var ids []string
	if err := json.Unmarshal([]byte(v), &ids); err != nil {
		return nil, fmt.Errorf("the revoke retry list is not readable: %w", err)
	}
	return ids, nil
}

func (s *Service) setPending(ids []string) error {
	raw, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	return s.meta.Set(MetaPending, string(raw))
}

func (s *Service) queueRevoke(keyID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids, err := s.pending()
	if err != nil {
		slog.Error("inference: read the revoke retry list failed", "err", err)
		ids = nil
	}
	if !slices.Contains(ids, keyID) {
		ids = append(ids, keyID)
	}
	if err := s.setPending(ids); err != nil {
		slog.Error("inference: keep the revoke retry list failed", "key_id", keyID, "err", err)
	}
}

// RetryRevokes revokes the keys on the retry list. A key that cannot be revoked
// yet stays on it.
func (s *Service) RetryRevokes(ctx context.Context) {
	s.mu.Lock()
	ids, err := s.pending()
	s.mu.Unlock()
	if err != nil {
		slog.Error("inference: read the revoke retry list failed", "err", err)
		return
	}
	var left []string
	for _, id := range ids {
		err := s.client.RevokeKey(ctx, id)
		if err != nil {
			s.noteCallError(err)
		}
		var e *Error
		if err == nil || CodeOf(err) == CodeKeyNotFound || (errors.As(err, &e) && !e.Retryable()) {
			continue
		}
		left = append(left, id)
	}
	if len(left) == len(ids) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// A key queued while this ran is on the list now; keep it.
	now, err := s.pending()
	if err != nil {
		return
	}
	for _, id := range now {
		if !slices.Contains(ids, id) && !slices.Contains(left, id) {
			left = append(left, id)
		}
	}
	if err := s.setPending(left); err != nil {
		slog.Error("inference: keep the revoke retry list failed", "err", err)
	}
}

// checkEvery and firstCheck set the pace of the key check; retryEvery the pace of
// the revoke retries.
const (
	firstCheck = time.Minute
	checkEvery = 10 * time.Minute
	retryEvery = time.Minute
)

// Run registers the box, reads its subscription (which makes the Antler account
// when the box has a plan), then keeps the revoke retries, the key check and the
// subscription read going until ctx ends. It blocks, so the brain runs it in its
// own goroutine.
func (s *Service) Run(ctx context.Context) {
	s.registerAndRead(ctx)
	retry := time.NewTicker(retryEvery)
	defer retry.Stop()
	nextCheck := s.now().Add(firstCheck)
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.rereg:
			s.registerAndRead(ctx)
			continue
		case <-retry.C:
		}
		s.RetryRevokes(ctx)
		if !s.now().Before(nextCheck) {
			s.RefreshSubscription(ctx)
			s.CheckKeys(ctx)
			nextCheck = s.now().Add(checkEvery)
		}
	}
}

// registerAndRead registers the box until it is, then reads its subscription
// once. It runs at start, and again when the service loses the box's key. A read
// that fails is not retried here: the check below reads again, and a page that
// is open asks sooner.
func (s *Service) registerAndRead(ctx context.Context) {
	s.RegisterUntilDone(ctx)
	if ctx.Err() == nil && s.Status().Registered {
		s.RefreshSubscription(ctx)
	}
}

// CheckKeys asks the inference service's gateway about each app's key and acts
// on what it learns. The box cannot see what its apps send, so this is where it
// learns that a key was revoked (for example on a box restored from a backup
// after its keys were revoked): a key that the gateway names revoked gets a new
// key and a restart, unless moose's access is cancelled. Any other error the
// gateway gives is kept for the app's AI state, and a good answer clears it.
// A gateway that cannot be reached changes nothing.
func (s *Service) CheckKeys(ctx context.Context) {
	s.mu.Lock()
	book := s.book
	s.mu.Unlock()
	if book == nil || !s.Status().Available() {
		return
	}
	holders, err := book.Holders()
	if err != nil {
		slog.Error("inference: read the app keys failed", "err", err)
		return
	}
	for _, h := range holders {
		ref, reached := s.probe(ctx, h)
		if !reached {
			continue
		}
		if ref.Code == CodeKeyRevoked {
			s.KeyRevoked(ctx, h.InstanceID, h.KeyID)
			continue
		}
		if err := book.SetError(h.InstanceID, ref.Code, ref.OpensAt); err != nil {
			slog.Warn("inference: note an app's key state failed", "instance_id", h.InstanceID, "err", err)
		}
	}
}

// KeyRevoked is the re-request rule: the gateway said an app's key was revoked,
// so the app gets a new key and a restart, unless an admin cancelled moose's
// access, in which case nothing is done. A failed re-request keeps its error code
// for the app's AI state. keyID is the key found revoked; an app that holds
// another key by the time this runs keeps it.
func (s *Service) KeyRevoked(ctx context.Context, instanceID, keyID string) {
	s.mu.Lock()
	book, cancelled := s.book, s.cancelled
	s.mu.Unlock()
	if cancelled || book == nil {
		return
	}
	if err := book.Reissue(ctx, instanceID, keyID); err != nil {
		code := CodeOf(err)
		if code == "" {
			code = CodeKeyRevoked
		}
		slog.Warn("inference: new key for a revoked key failed", "instance_id", instanceID, "err", err)
		if serr := book.SetError(instanceID, code, time.Time{}); serr != nil {
			slog.Warn("inference: note an app's key state failed", "instance_id", instanceID, "err", serr)
		}
		return
	}
	slog.Info("inference: an app's revoked key was replaced", "instance_id", instanceID)
}

// probe asks the gateway for its model list with the app's key. The gateway
// answers that call as it would a request: refused for a key that is revoked or
// unknown, and for billing_inactive, antler_required, insufficient_quota and
// usage_window_reached, but never for the request limits, and it neither uses the
// allowance nor counts toward those limits. The Refusal's code is empty for a good answer, and carries the
// reopening time of a usage window when the gateway gave one; reached is false
// when no usable answer came.
func (s *Service) probe(ctx context.Context, h Holder) (ref Refusal, reached bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(h.BaseURL, "/")+"/models", nil)
	if err != nil {
		return Refusal{}, false
	}
	req.Header.Set("Authorization", "Bearer "+h.Key)
	d := s.http
	if d == nil {
		d = NewHTTPClient()
	}
	resp, err := d.Do(req)
	if err != nil {
		return Refusal{}, false
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if resp.StatusCode == http.StatusOK {
		return Refusal{}, true
	}
	// OpenAI's shape and Anthropic's both carry the code inside "error".
	ref, ok := ParseRefusal(resp.Header, raw, s.now())
	return ref, ok
}
