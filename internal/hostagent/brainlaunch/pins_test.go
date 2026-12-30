package brainlaunch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onmoose/os/internal/hostagent/controlplane"
)

const (
	idBrain = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	idProxy = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	idCaddy = "sha256:3333333333333333333333333333333333333333333333333333333333333333"
	idUI    = "sha256:4444444444444444444444444444444444444444444444444444444444444444"
	idEvil  = "sha256:6666666666666666666666666666666666666666666666666666666666666666"
	caddy   = "moose-caddy-acmedns:dev"
)

// pinSetup is a hosted box before its first pin: four images by tag, and the
// staged compose naming moose-ui:dev.
func pinSetup(t *testing.T) (*fakeDocker, Config) {
	t.Helper()
	cfg := testConfig()
	cfg.ControlPlaneDir = t.TempDir()
	cfg.CaddyImage = caddy
	compose := "services:\n  caddy:\n    image: ${MOOSE_CADDY_IMAGE:-caddy:2-alpine}\n  moose-ui:\n    image: moose-ui:dev\n"
	if err := os.WriteFile(filepath.Join(cfg.ControlPlaneDir, controlplane.ComposeFile), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newFake()
	f.ids = map[string]string{
		cfg.Image: idBrain, cfg.ProxyImage: idProxy, caddy: idCaddy, "moose-ui:dev": idUI,
		idBrain: idBrain, idProxy: idProxy, idCaddy: idCaddy, idUI: idUI, idEvil: idEvil,
	}
	return f, cfg
}

func uiImage(t *testing.T, cfg Config) string {
	t.Helper()
	ref, err := controlplane.ReadUIImage(cfg.ControlPlaneDir)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func TestPinImagesNamesEveryImageByID(t *testing.T) {
	f, cfg := pinSetup(t)
	PinImages(context.Background(), f, &cfg)
	if cfg.Image != idBrain || cfg.ProxyImage != idProxy || cfg.CaddyImage != idCaddy {
		t.Errorf("images = %q, %q, %q, want the three IDs", cfg.Image, cfg.ProxyImage, cfg.CaddyImage)
	}
	if got := uiImage(t, cfg); got != idUI {
		t.Errorf("compose names moose-ui %q, want %q", got, idUI)
	}
	if v := envVal(runSpec(cfg).Env, "MOOSE_CADDY_IMAGE"); v != idCaddy {
		t.Errorf("the brain gets MOOSE_CADDY_IMAGE=%q, want the ID", v)
	}
}

// The attack the pins are for: a loaded tar moves the tag after the first pin.
func TestPinImagesKeepsThePinWhenTheTagMoves(t *testing.T) {
	f, cfg := pinSetup(t)
	first := cfg
	PinImages(context.Background(), f, &first)
	for _, tag := range []string{cfg.Image, cfg.ProxyImage, caddy, "moose-ui:dev"} {
		f.ids[tag] = idEvil
	}
	next := cfg // host-agent starts again, with the tags from its environment
	PinImages(context.Background(), f, &next)
	if next.Image != idBrain || next.ProxyImage != idProxy || next.CaddyImage != idCaddy {
		t.Errorf("after the tags moved: %q, %q, %q, want the first IDs", next.Image, next.ProxyImage, next.CaddyImage)
	}
	if got := uiImage(t, next); got != idUI {
		t.Errorf("after the tag moved, compose names moose-ui %q, want %q", got, idUI)
	}
}

// Docker not answering is not a reason to trust a tag that may have moved.
func TestPinImagesKeepsThePinWhenDockerFails(t *testing.T) {
	f, cfg := pinSetup(t)
	first := cfg
	PinImages(context.Background(), f, &first)
	f.idErr = errors.New("daemon is busy")
	next := cfg
	PinImages(context.Background(), f, &next)
	if next.CaddyImage != idCaddy {
		t.Errorf("Caddy = %q, want the pin %q", next.CaddyImage, idCaddy)
	}
}

func TestPinImagesLeavesADigestAlone(t *testing.T) {
	f, cfg := pinSetup(t)
	cfg.Image = "ghcr.io/onmoose/brain@" + idEvil
	PinImages(context.Background(), f, &cfg)
	if want := "ghcr.io/onmoose/brain@" + idEvil; cfg.Image != want {
		t.Errorf("brain = %q, want %q unchanged", cfg.Image, want)
	}
}

func TestPinImagesLoadsTheTarballOfAnAbsentImage(t *testing.T) {
	f, cfg := pinSetup(t)
	delete(f.ids, cfg.Image)
	f.idsAfterLoad = map[string]string{cfg.Image: idBrain}
	PinImages(context.Background(), f, &cfg)
	if cfg.Image != idBrain || len(f.loadPaths) != 1 || f.loadPaths[0] != cfg.ImageTar {
		t.Errorf("brain = %q after loading %v, want %q from %q", cfg.Image, f.loadPaths, idBrain, cfg.ImageTar)
	}
}

// A pinned image that is gone is read from the box's own tarball again, not
// from whatever its tag means by then.
func TestPinImagesReloadsALostPin(t *testing.T) {
	f, cfg := pinSetup(t)
	first := cfg
	PinImages(context.Background(), f, &first)
	delete(f.ids, idBrain)
	f.ids[cfg.Image] = idEvil
	f.idsAfterLoad = map[string]string{cfg.Image: idBrain, idBrain: idBrain}
	next := cfg
	PinImages(context.Background(), f, &next)
	if next.Image != idBrain {
		t.Errorf("brain = %q, want %q from the tarball", next.Image, idBrain)
	}
}

// What cannot be pinned keeps its tag, so a box still boots.
func TestPinImagesNeverStopsTheBoot(t *testing.T) {
	f, cfg := pinSetup(t)
	f.idErr = errors.New("daemon down")
	want := cfg
	PinImages(context.Background(), f, &cfg)
	if cfg.Image != want.Image || cfg.CaddyImage != want.CaddyImage {
		t.Errorf("images = %q, %q, want the tags", cfg.Image, cfg.CaddyImage)
	}
	if _, err := os.Stat(filepath.Join(cfg.ControlPlaneDir, pinsFile)); !os.IsNotExist(err) {
		t.Errorf("a pins file was written with nothing pinned: %v", err)
	}
}

func TestPinImagesMakesABrokenPinsFileAgain(t *testing.T) {
	f, cfg := pinSetup(t)
	p := filepath.Join(cfg.ControlPlaneDir, pinsFile)
	if err := os.WriteFile(p, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	PinImages(context.Background(), f, &cfg)
	b, err := os.ReadFile(p)
	if err != nil || !strings.Contains(string(b), idCaddy) || cfg.CaddyImage != idCaddy {
		t.Errorf("Caddy = %q, pins file = %s (%v), want it pinned again", cfg.CaddyImage, b, err)
	}
}
