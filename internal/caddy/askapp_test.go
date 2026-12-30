package caddy

import (
	"context"
	"net"
	"net/http"
	"path/filepath"
	"testing"
)

func TestAskApp(t *testing.T) {
	c, a := newProbeAdmin(t, true)
	sock := filepath.Join(t.TempDir(), "p.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	status, mark, host, fromApp := 200, "", "", true
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host = r.Host
		if mark != "" {
			w.Header().Set(ProbeHeader, mark)
		}
		if fromApp {
			w.Header().Set(answeredHeader, "1")
		}
		w.WriteHeader(status)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	ctx := context.Background()
	for _, tc := range []struct {
		status int
		mark   string
		app    bool
		want   bool
	}{{200, "", true, true}, {302, "", true, true}, {404, "", true, true}, {500, "", true, true}, {503, "", true, true}, {502, "", false, false}, {503, "", false, false}, {200, ProbeSplash, false, false}} {
		status, mark, fromApp = tc.status, tc.mark, tc.app
		got, err := c.AskApp(ctx, sock, "site-1", "site.box.apps.test", "moose-site-1-app:80")
		if got != tc.want || (err == nil) != tc.want {
			t.Errorf("%d %q = %v, %v", tc.status, tc.mark, got, err)
		}
	}
	if host != "site.box.apps.test" {
		t.Errorf("asked for %q", host)
	}
	// Only the probe's copy is written: visitors still get what they had.
	a.mu.Lock()
	n := len(a.routes)
	a.mu.Unlock()
	if n != 1 {
		t.Errorf("%d app routes, want only the catch-all", n)
	}
	_ = srv.Close()
	if ok, err := c.AskApp(ctx, sock, "site-1", "h", "u:1"); ok || err == nil {
		t.Errorf("no probe server = %v, %v", ok, err)
	}
}
