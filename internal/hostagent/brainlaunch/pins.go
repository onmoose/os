package brainlaunch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/onmoose/os/internal/hostagent/controlplane"
)

// pinsFile records the image ID behind each local tag the control plane was
// started from, beside the ledger in MOOSE_CONTROL_PLANE_DIR.
const pinsFile = "image-pins.json"

// PinImages replaces every control-plane image named by a local tag with that
// image's ID: the brain, the socket proxy and Caddy in cfg, and moose-ui in the
// staged compose (CONTROL_PLANE.md # Locked: control-plane images start by ID or
// digest).
//
// Why: `docker load` moves a tag to whatever image a tar names it for. A box
// that builds a user's app loads a tar it does not trust, so a tag such as
// moose-caddy-acmedns:dev could come to mean the user's image, and the next
// recreate would run it as Caddy. An ID is the hash of the image, so it cannot
// be moved.
//
// The ID of a tag is looked up once and kept in pinsFile, so a tag that moves
// later changes nothing. The IDs are not baked into the OS image on purpose: a
// box loads its bundled images once, at first boot, so an OS update that named
// newer IDs would name images the box does not have.
//
// It never fails the boot. What it cannot pin keeps its tag, which is how a box
// started before this, and the reason is logged.
func PinImages(ctx context.Context, d Docker, cfg *Config) {
	if cfg.ControlPlaneDir == "" {
		return
	}
	p := pinner{d: d, path: filepath.Join(cfg.ControlPlaneDir, pinsFile)}
	p.read()

	cfg.Image = p.pin(ctx, cfg.Image, cfg.ImageTar)
	cfg.ProxyImage = p.pin(ctx, cfg.ProxyImage, cfg.ProxyImageTar)
	cfg.CaddyImage = p.pin(ctx, cfg.CaddyImage, "")

	ui, err := controlplane.ReadUIImage(cfg.ControlPlaneDir)
	if err != nil {
		slog.Warn("could not read the dashboard image to pin it", "err", err)
	} else if id := p.pin(ctx, ui, ""); id != ui {
		if _, err := controlplane.RewriteUIImage(cfg.ControlPlaneDir, id); err != nil {
			slog.Warn("could not pin the dashboard image", "image", ui, "err", err)
		}
	}
	p.write()
}

type pinner struct {
	d       Docker
	path    string
	ids     map[string]string // local tag -> image ID
	changed bool
}

// pin returns the image ID to start ref from, or ref itself when it already
// names fixed bytes or cannot be pinned. tar is the bundled tarball that holds
// the image, or "".
func (p *pinner) pin(ctx context.Context, ref, tar string) string {
	if ref == "" || strings.Contains(ref, "sha256:") {
		return ref
	}
	known := p.ids[ref]
	if known != "" {
		id, err := p.d.ImageID(ctx, known)
		// A Docker error is not "the image is gone": keep the pin, never fall
		// back to a tag that may have moved.
		if err != nil || id != "" {
			return known
		}
		slog.Warn("a pinned control-plane image is gone from Docker; pinning it again", "image", ref, "image_id", known)
	}
	id, err := p.d.ImageID(ctx, ref)
	// A lost pin is read again from the box's own tarball, which also puts the
	// tag back on the right image.
	if err == nil && tar != "" && (id == "" || known != "") {
		if err = p.d.Load(ctx, tar); err == nil {
			id, err = p.d.ImageID(ctx, ref)
		}
	}
	if err != nil || id == "" {
		slog.Warn("could not pin a control-plane image; it keeps its tag", "image", ref, "err", err)
		return ref
	}
	p.ids[ref], p.changed = id, true
	slog.Info("control-plane image pinned", "image", ref, "image_id", id)
	return id
}

func (p *pinner) read() {
	p.ids = map[string]string{}
	b, err := os.ReadFile(p.path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err == nil {
		err = json.Unmarshal(b, &p.ids)
	}
	if err != nil || p.ids == nil {
		p.ids = map[string]string{}
		slog.Warn("could not read the control-plane image pins; making them again", "err", err)
	}
}

func (p *pinner) write() {
	if !p.changed {
		return
	}
	b, err := json.MarshalIndent(p.ids, "", "  ")
	if err == nil {
		err = controlplane.WriteFileAtomic(p.path, append(b, '\n'), 0o644)
	}
	if err != nil {
		slog.Warn("could not save the control-plane image pins", "err", fmt.Errorf("%s: %w", pinsFile, err))
	}
}
