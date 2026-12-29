package caddy

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// AskApp asks a new app version for its first page, before any visitor can
// reach it (#727, APP_HOSTING.md # When is a new version good?). It points the
// app's copy in the moose-probe server at upstream and GETs / there. The app's
// own route is not touched, so visitors still get the splash. socket is the
// host path of the probe socket (EnableProbeServer).
//
// It is true for any answer of the app, also a 404 or a 503: the app listens on
// its port. Caddy marks what came from the app (answeredHeader). An answer with
// no mark is Caddy saying that it could not reach the app.
func (c *Client) AskApp(ctx context.Context, socket, instanceID, host, upstream string) (bool, error) {
	c.probeMu.Lock()
	err := c.upsertRouteByID(ctx, probeRoutesPath, probeRouteID(instanceID), host, map[string]any{
		"@id":    probeRouteID(instanceID),
		"match":  []any{map[string]any{"host": []string{host}}},
		"handle": []any{probeProxy(upstream)},
	})
	c.probeMu.Unlock()
	if err != nil {
		return false, fmt.Errorf("write the probe route: %w", err)
	}
	client := &http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", socket)
			},
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1/", nil)
	if err != nil {
		return false, err
	}
	req.Host = host
	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.Header.Get(ProbeHeader) != "":
		return false, fmt.Errorf("the probe server has no route for %s", host)
	case resp.Header.Get(answeredHeader) == "":
		return false, fmt.Errorf("no answer on %s: %s", upstream, resp.Status)
	}
	return true, nil
}

// answeredHeader is on every probe answer that came from the app itself.
const answeredHeader = "X-Moose-App-Answered"

// probeProxy sends the probe to the app with no gate and nothing to strip,
// since only the brain asks. An app may not answer with the no-route mark
// itself.
func probeProxy(upstream string) map[string]any {
	return map[string]any{
		"handler":   "reverse_proxy",
		"upstreams": []any{map[string]any{"dial": upstream}},
		"headers": map[string]any{
			"response": map[string]any{
				"delete": []any{ProbeHeader},
				"set":    map[string]any{answeredHeader: []any{"1"}},
			},
		},
	}
}
