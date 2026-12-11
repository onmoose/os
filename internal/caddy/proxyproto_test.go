package caddy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// wrapperAdmin stands in for Caddy's admin API on the listener-wrappers path
// only: it holds the array, and answers PATCH and PUT the way Caddy does (a
// PATCH needs the key to exist, a PUT needs it absent).
type wrapperAdmin struct {
	mu      sync.Mutex
	have    bool
	body    []map[string]any
	methods []string
	fail    int // a status to answer every write with, when set
}

func (a *wrapperAdmin) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if r.URL.Path != listenerWrappersPath {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		a.methods = append(a.methods, r.Method)
		if a.fail != 0 {
			w.WriteHeader(a.fail)
			return
		}
		b, _ := io.ReadAll(r.Body)
		var body []map[string]any
		if err := json.Unmarshal(b, &body); err != nil {
			t.Errorf("body is not an array of wrappers: %s", b)
		}
		switch {
		case r.Method == "PATCH" && !a.have:
			w.WriteHeader(http.StatusNotFound)
		case r.Method == "PUT" && a.have:
			w.WriteHeader(http.StatusConflict)
		case r.Method == "PATCH" || r.Method == "PUT":
			a.have, a.body = true, body
		default:
			t.Errorf("unexpected method %s", r.Method)
		}
	})
}

func TestEnsureProxyProtocol(t *testing.T) {
	admin := &wrapperAdmin{}
	srv := httptest.NewServer(admin.handler(t))
	defer srv.Close()
	c := New(srv.URL)
	ctx := context.Background()

	// A fresh Caddy has no wrappers: the PATCH misses and a PUT creates them.
	if err := c.EnsureProxyProtocol(ctx, "10.75.71.1"); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if got := admin.methods; len(got) != 2 || got[0] != "PATCH" || got[1] != "PUT" {
		t.Errorf("first write methods = %v, want [PATCH PUT]", got)
	}
	checkWrappers(t, admin.body, "10.75.71.1/32")

	// A new gateway replaces them in place, never appends.
	admin.methods = nil
	if err := c.EnsureProxyProtocol(ctx, "10.75.72.1"); err != nil {
		t.Fatalf("second write: %v", err)
	}
	if got := admin.methods; len(got) != 1 || got[0] != "PATCH" {
		t.Errorf("second write methods = %v, want [PATCH]", got)
	}
	checkWrappers(t, admin.body, "10.75.72.1/32")
}

// checkWrappers asserts the exact wrapper list: proxy_protocol first, allowed
// from the gateway alone with the header optional, then tls. The order is
// what makes Caddy read the header before the TLS handshake on :443.
func checkWrappers(t *testing.T, got []map[string]any, allow string) {
	t.Helper()
	if len(got) != 2 {
		t.Fatalf("wrappers = %v, want proxy_protocol then tls", got)
	}
	pp := got[0]
	if pp["wrapper"] != "proxy_protocol" || pp["fallback_policy"] != "skip" {
		t.Errorf("first wrapper = %v, want proxy_protocol with fallback_policy skip", pp)
	}
	al, _ := pp["allow"].([]any)
	if len(al) != 1 || al[0] != allow {
		t.Errorf("allow = %v, want [%s]", pp["allow"], allow)
	}
	if len(pp) != 3 {
		t.Errorf("proxy_protocol has extra keys: %v", pp)
	}
	if got[1]["wrapper"] != "tls" || len(got[1]) != 1 {
		t.Errorf("second wrapper = %v, want tls", got[1])
	}
}

func TestEnsureProxyProtocolRefusesABadGateway(t *testing.T) {
	admin := &wrapperAdmin{}
	srv := httptest.NewServer(admin.handler(t))
	defer srv.Close()
	c := New(srv.URL)
	for _, gw := range []string{"", "not-an-ip", "fe80::1", "10.0.0.0/8"} {
		if err := c.EnsureProxyProtocol(context.Background(), gw); err == nil {
			t.Errorf("gateway %q: want an error", gw)
		}
	}
	if len(admin.methods) != 0 {
		t.Errorf("a bad gateway must write nothing, got %v", admin.methods)
	}
}

func TestEnsureProxyProtocolReportsARejectedWrite(t *testing.T) {
	admin := &wrapperAdmin{fail: http.StatusBadRequest}
	srv := httptest.NewServer(admin.handler(t))
	defer srv.Close()
	if err := New(srv.URL).EnsureProxyProtocol(context.Background(), "10.75.71.1"); err == nil {
		t.Fatal("want an error when Caddy rejects the wrappers")
	}
}
