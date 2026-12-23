package inference

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeCloud is a fake inference service. It checks a registration and a signed
// request the way the real one does, in the same order and with its own copy of
// the signed string (it does not call SignedString, so a drift in the box's copy
// is a failure here and not a quiet match).
type fakeCloud struct {
	t   *testing.T
	srv *httptest.Server

	mu         sync.Mutex
	boxID      string
	user, pass string
	pub        ed25519.PublicKey
	now        time.Time
	nonces     map[string]bool
	keys       map[string]string // key id -> instance id
	live       map[string]bool   // instance id -> has a live key
	nextKey    int

	// Knobs a test sets.
	registerFails int    // answer 503 this many times first
	mintStatus    int    // answer this status to a mint (with mintCode)
	mintCode      string //
	revokeStatus  int    // answer this status to a revoke
	revokeCode    string // the code with it; empty means unavailable
	onMint        func() // runs inside a mint, after the key exists
	subBody       string // answer to a subscription read; empty answers 404
	subStatus     int    // answer this status to a subscription read, with no body

	// What the test reads back.
	revokes       int // revoke requests that arrived, refused ones included
	registerCalls int
	signedCalls   []string // "METHOD path" of each verified signed request
	mintBodies    []string
	subCalls      int
}

func newFakeCloud(t *testing.T, boxID, user, pass string) *fakeCloud {
	f := &fakeCloud{
		t: t, boxID: boxID, user: user, pass: pass,
		now: time.Unix(1_767_225_600, 0), nonces: map[string]bool{}, keys: map[string]string{}, live: map[string]bool{},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeCloud) clock() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.now }

func writeErr(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": "words " + code, "code": code})
}

func (f *fakeCloud) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == RegisterPath && r.Method == http.MethodPost {
		f.register(w, r)
		return
	}
	if r.Method == http.MethodDelete {
		f.revokes++
	}
	f.signed(w, r)
}

func (f *fakeCloud) register(w http.ResponseWriter, r *http.Request) {
	f.registerCalls++
	if f.registerFails > 0 {
		f.registerFails--
		writeErr(w, http.StatusServiceUnavailable, CodeUnavailable)
		return
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var req struct {
		BoxID     string `json:"box_id"`
		PublicKey string `json:"public_key"`
		AcmeDNS   struct {
			Username string `json:"username"`
			Password string `json:"password"`
		} `json:"acme_dns"`
	}
	if err := dec.Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, CodeBadRequest)
		return
	}
	pub, err := base64.StdEncoding.DecodeString(req.PublicKey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		writeErr(w, http.StatusBadRequest, CodeBadRequest)
		return
	}
	userOK := subtle.ConstantTimeCompare([]byte(req.AcmeDNS.Username), []byte(f.user)) == 1
	passOK := subtle.ConstantTimeCompare([]byte(req.AcmeDNS.Password), []byte(f.pass)) == 1
	if req.BoxID != f.boxID || !userOK || !passOK {
		writeErr(w, http.StatusForbidden, CodeRegistrationDenied)
		return
	}
	if f.pub != nil {
		writeErr(w, http.StatusConflict, CodeAlreadyRegistered)
		return
	}
	f.pub = pub
	w.WriteHeader(http.StatusCreated)
	_, _ = io.WriteString(w, "{}")
}

// signed is the order of the real service's check: the headers, the timestamp,
// the nonce's shape, the signature's shape, the registered key, the signature
// over the request, and only then the nonce is claimed.
func (f *fakeCloud) signed(w http.ResponseWriter, r *http.Request) {
	box := r.Header.Get("X-Moose-Box")
	tsRaw := r.Header.Get("X-Moose-Timestamp")
	nonceRaw := r.Header.Get("X-Moose-Nonce")
	sigRaw := r.Header.Get("X-Moose-Signature")
	if box == "" || tsRaw == "" || nonceRaw == "" || sigRaw == "" {
		writeErr(w, http.StatusUnauthorized, CodeBadSignature)
		return
	}
	ts, err := strconv.ParseInt(tsRaw, 10, 64)
	if err != nil || strconv.FormatInt(ts, 10) != tsRaw {
		writeErr(w, http.StatusUnauthorized, CodeBadSignature)
		return
	}
	if d := f.now.Sub(time.Unix(ts, 0)); d > 5*time.Minute || d < -5*time.Minute {
		writeErr(w, http.StatusUnauthorized, CodeStaleTimestamp)
		return
	}
	nonce, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(nonceRaw, "="))
	if err != nil || len(nonce) != 16 {
		writeErr(w, http.StatusUnauthorized, CodeBadSignature)
		return
	}
	sig, err := base64.StdEncoding.DecodeString(sigRaw)
	if err != nil || len(sig) != ed25519.SignatureSize {
		writeErr(w, http.StatusUnauthorized, CodeBadSignature)
		return
	}
	if box != f.boxID || f.pub == nil {
		writeErr(w, http.StatusUnauthorized, CodeNotRegistered)
		return
	}
	body, _ := io.ReadAll(r.Body)
	sum := sha256.Sum256(body)
	want := strings.Join([]string{"moose-box-v1", r.Method, r.URL.RequestURI(), hex.EncodeToString(sum[:]), tsRaw, nonceRaw, box}, "\n")
	if !ed25519.Verify(f.pub, []byte(want), sig) {
		writeErr(w, http.StatusUnauthorized, CodeBadSignature)
		return
	}
	canon := base64.RawURLEncoding.EncodeToString(nonce)
	if f.nonces[canon] {
		writeErr(w, http.StatusUnauthorized, CodeReplayedNonce)
		return
	}
	f.nonces[canon] = true
	f.signedCalls = append(f.signedCalls, r.Method+" "+r.URL.RequestURI())

	switch {
	case r.Method == http.MethodGet && r.URL.Path == SubscriptionPath:
		f.subCalls++
		if f.subStatus != 0 {
			writeErr(w, f.subStatus, CodeUnavailable)
			return
		}
		if f.subBody == "" {
			writeErr(w, http.StatusNotFound, CodeBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, f.subBody)
	case r.Method == http.MethodPost && r.URL.Path == KeysPath:
		f.mint(w, body)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, KeysPath+"/"):
		if f.revokeStatus != 0 {
			code := f.revokeCode
			if code == "" {
				code = CodeUnavailable
			}
			writeErr(w, f.revokeStatus, code)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, KeysPath+"/")
		inst, ok := f.keys[id]
		if !ok {
			writeErr(w, http.StatusNotFound, CodeKeyNotFound)
			return
		}
		delete(f.live, inst)
		w.WriteHeader(http.StatusNoContent)
	default:
		writeErr(w, http.StatusNotFound, CodeBadRequest)
	}
}

func (f *fakeCloud) mint(w http.ResponseWriter, body []byte) {
	var req struct {
		InstanceID string `json:"instance_id"`
	}
	if json.Unmarshal(body, &req) != nil || req.InstanceID == "" {
		writeErr(w, http.StatusBadRequest, CodeBadRequest)
		return
	}
	f.mintBodies = append(f.mintBodies, string(body))
	if f.mintStatus != 0 {
		writeErr(w, f.mintStatus, f.mintCode)
		return
	}
	f.nextKey++
	id := fmt.Sprintf("ik_%d", f.nextKey)
	f.keys[id] = req.InstanceID
	f.live[req.InstanceID] = true
	if f.onMint != nil {
		f.onMint()
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"key_id": id, "key": "msk_" + id, "base_url": "https://inference.example.test/v1",
		"models": map[string]string{"chat": "moose-medium"},
	})
}

// memMeta is a map-backed Meta.
type memMeta struct {
	mu sync.Mutex
	m  map[string]string
}

func newMemMeta() *memMeta { return &memMeta{m: map[string]string{}} }

func (m *memMeta) Get(k string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.m[k]
	return v, ok, nil
}
func (m *memMeta) Set(k, v string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.m[k] = v
	return nil
}
