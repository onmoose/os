package main

import (
	"context"
	"errors"
	"testing"
)

type fakeGatewaySource struct {
	gw  string
	err error
}

func (f *fakeGatewaySource) NetworkGateway(context.Context) (string, error) { return f.gw, f.err }

type fakeProxyWriter struct {
	writes []string
	err    error
}

func (f *fakeProxyWriter) EnsureProxyProtocol(_ context.Context, gw string) error {
	if f.err != nil {
		return f.err
	}
	f.writes = append(f.writes, gw)
	return nil
}

func TestIngressGatewayCheckWritesOnlyOnChange(t *testing.T) {
	src := &fakeGatewaySource{gw: "10.75.71.1"}
	cd := &fakeProxyWriter{}
	g := &ingressGateway{host: src, caddy: cd}
	ctx := context.Background()

	g.check(ctx)
	g.check(ctx)
	if len(cd.writes) != 1 || cd.writes[0] != "10.75.71.1" {
		t.Fatalf("writes = %v, want one write of 10.75.71.1", cd.writes)
	}

	// The box moved to another host: the new gateway is written once.
	src.gw = "10.80.1.1"
	g.check(ctx)
	g.check(ctx)
	if len(cd.writes) != 2 || cd.writes[1] != "10.80.1.1" {
		t.Fatalf("writes = %v, want the new gateway written once", cd.writes)
	}
}

func TestIngressGatewayUnknownChangesNothing(t *testing.T) {
	ctx := context.Background()
	for _, src := range []*fakeGatewaySource{
		{gw: ""},
		{err: errors.New("404 Not Found")}, // a host-agent older than the route
	} {
		cd := &fakeProxyWriter{}
		g := &ingressGateway{host: src, caddy: cd, written: "10.75.71.1"}
		g.check(ctx)
		if len(cd.writes) != 0 {
			t.Errorf("writes = %v, want none while the gateway is unknown", cd.writes)
		}
		if g.written != "10.75.71.1" {
			t.Errorf("written = %q, want the tick to keep what Caddy holds", g.written)
		}
		if err := g.write(ctx); err != nil {
			t.Fatalf("write with an unknown gateway: %v, want no error (it must not hold back the restore's mark)", err)
		}
		if len(cd.writes) != 0 {
			t.Errorf("writes = %v, want none while the gateway is unknown", cd.writes)
		}
	}
}

// TestIngressGatewayRestoreWithUnknownGatewayWritesLater pins the recovery
// after a Caddy recreate while host-agent could not say the gateway: the
// restore writes nothing, and the first tick that knows the gateway writes
// the wrapper, even though it is the gateway written before the recreate.
func TestIngressGatewayRestoreWithUnknownGatewayWritesLater(t *testing.T) {
	ctx := context.Background()
	src := &fakeGatewaySource{gw: "10.75.71.1"}
	cd := &fakeProxyWriter{}
	g := &ingressGateway{host: src, caddy: cd}
	g.check(ctx)

	src.gw, src.err = "", errors.New("host-agent restarting")
	if err := g.write(ctx); err != nil {
		t.Fatal(err)
	}
	src.gw, src.err = "10.75.71.1", nil
	g.check(ctx)
	if len(cd.writes) != 2 {
		t.Fatalf("writes = %v, want the wrapper written again once the gateway is known", cd.writes)
	}
}

// TestIngressGatewayWriteIsForced pins the restore path (#613): Caddy lost
// its config, so the wrapper is written even though the gateway is the one
// written before.
func TestIngressGatewayWriteIsForced(t *testing.T) {
	cd := &fakeProxyWriter{}
	g := &ingressGateway{host: &fakeGatewaySource{gw: "10.75.71.1"}, caddy: cd, written: "10.75.71.1"}
	if err := g.write(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(cd.writes) != 1 {
		t.Fatalf("writes = %v, want one forced write", cd.writes)
	}
}

func TestIngressGatewayFailedWriteIsRetried(t *testing.T) {
	cd := &fakeProxyWriter{err: errors.New("caddy said 400")}
	g := &ingressGateway{host: &fakeGatewaySource{gw: "10.75.71.1"}, caddy: cd}
	ctx := context.Background()

	if err := g.write(ctx); err == nil {
		t.Fatal("write: want Caddy's error back")
	}
	g.check(ctx)
	if g.written != "" {
		t.Fatalf("written = %q after failed writes, want empty", g.written)
	}
	cd.err = nil
	g.check(ctx)
	if len(cd.writes) != 1 || g.written != "10.75.71.1" {
		t.Fatalf("writes = %v, written = %q; want the next tick to write it", cd.writes, g.written)
	}
}

func TestIngressGatewayNilIsTheAppliance(t *testing.T) {
	var g *ingressGateway
	g.check(context.Background())
	if err := g.write(context.Background()); err != nil {
		t.Fatal(err)
	}
}
