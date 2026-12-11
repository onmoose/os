package main

import (
	"context"
	"log/slog"
	"sync"
)

// gatewaySource is the slice of hostclient.Client the ingress gateway uses.
type gatewaySource interface {
	NetworkGateway(ctx context.Context) (string, error)
}

// proxyProtocolWriter is the slice of caddy.Client the ingress gateway uses.
type proxyProtocolWriter interface {
	EnsureProxyProtocol(ctx context.Context, gateway string) error
}

// ingressGateway keeps Caddy's PROXY protocol listener in step with the
// box's default gateway, on a hosted box (ENVIRONMENT.md # Shared ingress,
// #685). The host proxy in front of the box connects from that gateway, and
// Caddy takes a PROXY protocol header from it and from no other address.
//
// The gateway comes from DHCP and is not fixed: a box that moves to another
// host gets another one. So the brain never stores it. It asks host-agent at
// startup, on every health tick, and when it writes Caddy's config again
// after Caddy lost it (#613), and writes the wrapper when the answer differs
// from what Caddy holds.
//
// When host-agent does not know the gateway (no default route yet, or a
// host-agent older than the route), nothing is written and Caddy keeps what
// it has. With no wrapper at all, every visitor appears as the gateway and
// the host's probe gets a 400, so the host sends no header: the box keeps
// working, with one shared address for everyone, until the gateway is known.
//
// A nil *ingressGateway is the appliance: every method is a no-op.
type ingressGateway struct {
	host  gatewaySource
	caddy proxyProtocolWriter

	mu sync.Mutex
	// written is the gateway Caddy holds, "" until a write worked.
	written string
	// quiet is set once a failed or empty read was logged, so a host-agent
	// that cannot answer logs once and not on every tick.
	quiet bool
}

// write asks host-agent for the gateway and writes the wrapper, whatever
// Caddy holds: the startup does this, and so does a restore after Caddy lost
// its config. An error means Caddy refused the write. A gateway host-agent
// does not know is not an error, so it never holds back the restore's mark.
func (g *ingressGateway) write(ctx context.Context) error {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	// Caddy holds nothing of ours until this write works: on a restore it
	// just lost its config. So an unknown gateway leaves written empty, and
	// the first tick that knows it writes the wrapper.
	g.written = ""
	gw := g.read(ctx)
	if gw == "" {
		return nil
	}
	if err := g.caddy.EnsureProxyProtocol(ctx, gw); err != nil {
		return err
	}
	g.written = gw
	return nil
}

// check runs on the health tick. It writes the wrapper only when the gateway
// changed since the last write that worked, or when no write has worked yet.
func (g *ingressGateway) check(ctx context.Context) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	gw := g.read(ctx)
	if gw == "" || gw == g.written {
		return
	}
	if g.written != "" {
		slog.Info("ingress: the default gateway changed", "gateway", gw, "from", g.written)
	}
	if err := g.caddy.EnsureProxyProtocol(ctx, gw); err != nil {
		slog.Warn("ingress: could not write the proxy protocol listener; trying again next tick", "gateway", gw, "err", err)
		return
	}
	g.written = gw
}

// read returns the gateway host-agent reports, or "" when it cannot tell.
// Called with mu held.
func (g *ingressGateway) read(ctx context.Context) string {
	gw, err := g.host.NetworkGateway(ctx)
	switch {
	case err != nil:
		if !g.quiet {
			slog.Warn("ingress: could not read the default gateway from host-agent; visitors appear as the host proxy until it can", "err", err)
			g.quiet = true
		}
		return ""
	case gw == "":
		if !g.quiet {
			slog.Warn("ingress: host-agent does not know the default gateway yet; visitors appear as the host proxy until it does")
			g.quiet = true
		}
		return ""
	}
	g.quiet = false
	return gw
}
