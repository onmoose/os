// Package brainlaunch implements host-agent's first-boot brain bootstrap: the
// short sequence that brings the moose-brain container up during host-agent's
// own startup, after Docker is ready (CONTROL_PLANE.md # Locked: host-agent
// launches the brain container; BUILD.md # First-boot brain bootstrap).
//
// The sequence is deliberately small — host-agent stays minimal (CONTROL_PLANE.md
// # Locked: implementation specifics):
//
//  1. If Docker doesn't already have the brain image, docker-load the bundled
//     tarball (offline-first; the box boots with zero internet).
//  2. Lockstep check: read the brain image's declared protocol major from its
//     OCI label and refuse to launch a brain whose major this host-agent does
//     not speak — a botched partial update is caught here, with a clear error,
//     instead of as first-request failures.
//  3. Run the brain container with restart=unless-stopped. After that, Docker
//     keeps the brain alive across host-agent restarts; host-agent does not
//     supervise it in steady state — so a brain container that already exists
//     is left untouched.
//
// The registry-pull step (BUILD.md # First-boot brain bootstrap step 3) is
// deferred with the rest of the real update path (epic #161); only the bundled
// image is used today.
package brainlaunch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/onmoose/os/internal/protocol"
)

// ErrProtocolMismatch is returned (wrapped) when the brain image's declared
// wire-protocol major does not match the major this host-agent speaks. Callers
// discriminate it with errors.Is to distinguish a refused launch (a real
// version-skew condition) from an operational failure (Docker unreachable, a
// missing tarball).
var ErrProtocolMismatch = errors.New("brain protocol version mismatch")

// Docker is the narrow slice of the `docker` CLI the brain bootstrap needs.
// Consumer-side interface (AGENTS.md # Go code discipline): the production impl
// shells out to docker (see CLIDocker); tests pass a recording fake. Only this
// package consumes it, so it lives here, not in a provider package.
type Docker interface {
	// ImagePresent reports whether Docker already has the named image locally.
	ImagePresent(ctx context.Context, ref string) (bool, error)
	// ImageID returns the ID of the image ref names (a tag, a digest or an ID),
	// or "" when Docker does not have it.
	ImageID(ctx context.Context, ref string) (string, error)
	// Load docker-loads an image tarball (`docker load -i <path>`).
	Load(ctx context.Context, tarPath string) error
	// ImageLabel returns the value of one OCI label on an image, or "" if the
	// image carries no such label.
	ImageLabel(ctx context.Context, ref, label string) (string, error)
	// ContainerExists reports whether a container with the given name exists, in
	// any state (running, exited, created).
	ContainerExists(ctx context.Context, name string) (bool, error)
	// Run starts a detached container (`docker run -d …`).
	Run(ctx context.Context, spec RunSpec) error
	// NetworkCreate creates a Docker network, treating "already exists" as
	// success (idempotent). host-agent seeds the shared ingress network the
	// proxy, brain, Caddy and UI all attach to.
	NetworkCreate(ctx context.Context, name string) error
	// ContainerSandboxed reports whether an existing container already runs
	// with the capability sandbox proxyRunSpec asks for. A container's
	// capabilities are fixed at create time, so this is the only way to tell a
	// proxy created before the sandbox landed from one created after (#431).
	ContainerSandboxed(ctx context.Context, name string) (bool, error)
	// Remove force-removes a container by name, treating "no such container"
	// as success.
	Remove(ctx context.Context, name string) error
}

// RunSpec is one `docker run -d` invocation — a container host-agent launches.
type RunSpec struct {
	Name    string
	Image   string
	Restart string   // Docker restart policy, e.g. "unless-stopped"
	Network string   // Docker network to attach to (empty → default bridge)
	Aliases []string // extra network aliases (beyond the container name)
	Mounts  []Mount  // bind mounts
	Env     []EnvVar
	// CapDrop lists Linux capabilities to drop, in `docker run` spelling
	// ("ALL"), and SecurityOpt is passed through as --security-opt. Empty means
	// "leave Docker's default", which is what the brain still runs with — see
	// proxyRunSpec for the sandbox the proxy gets and why the brain has none.
	CapDrop     []string
	SecurityOpt []string
	// UsernsMode is passed as --userns. The proxy and the brain both set it to
	// hostUserns. Empty leaves Docker's default.
	UsernsMode string
	// Tmpfs lists container paths that get a fresh tmpfs (--tmpfs). See
	// proxyRunSpec for why the proxy needs one on /run.
	Tmpfs []string
}

// hostUserns is the --userns value for the socket proxy and the brain. It keeps
// them in the host user namespace when the Docker daemon runs with a
// daemon-wide userns-remap. Both must act as real host root: the proxy holds
// the raw Docker socket, which a remapped root could not use, and the brain
// gives app data to real host ids and writes the host's /var/lib/moose as real
// root. host-agent always passes it, without asking Docker whether the remap is
// on: on a daemon without the remap the flag changes nothing, so it cannot
// drift from daemon.json (CONTROL_PLANE.md # Locked: control-plane container
// hardening, APP_ISOLATION.md # User-namespace tiers).
const hostUserns = "host"

// Mount is a host→container bind mount.
type Mount struct {
	Source   string // host path
	Target   string // container path
	ReadOnly bool   // mount :ro (e.g. the Docker socket into the proxy)
}

// EnvVar is one `-e KEY=VALUE` for the container.
type EnvVar struct {
	Key   string
	Value string
}

// Config is the brain bootstrap's configuration. host-agent builds it from its
// environment (production defaults, overridable for the test lane).
type Config struct {
	// Image is the brain image reference to launch (tag or digest).
	Image string
	// ImageTar is the bundled tarball docker-loaded when Image is absent.
	ImageTar string
	// ContainerName is the brain container's name (the idempotency key).
	ContainerName string
	// DataDir is the host data root bind-mounted into the brain (state lives
	// under it). StateDir is the brain's state directory (under DataDir).
	DataDir  string
	StateDir string
	// SocketPath is the host-agent socket the brain dials. Its directory is
	// bind-mounted into the brain so the socket node is visible at the same path.
	SocketPath string

	// --- control-plane transport (M1b) ---

	// Network is the shared Docker network the proxy, brain, Caddy and UI all
	// attach to (CONTROL_PLANE.md # Caddy is moose substrate). host-agent seeds
	// it; the brain references it as external when it reconciles Caddy + UI.
	Network string
	// ProxyImage / ProxyImageTar are the docker-socket-proxy image and its
	// offline bundle (docker-loaded if the image is absent, same as the brain).
	ProxyImage    string
	ProxyImageTar string
	// ProxyContainerName is the proxy container's name (idempotency key).
	ProxyContainerName string
	// ControlPlaneDir is the host directory holding the control-plane compose +
	// caddy.json. Passed to the brain as MOOSE_CONTROL_PLANE_DIR and bind-mounted
	// same-path (the daemon resolves compose bind sources as host paths) so the
	// brain's `docker compose up` finds caddy.json where the daemon expects it.
	ControlPlaneDir string
	// UIUpstream is the moose-ui dial target passed to the brain as
	// MOOSE_DASHBOARD_UI_UPSTREAM; its presence is what makes the brain install
	// the dashboard route. Empty leaves the brain without a dashboard route.
	UIUpstream string
	// CaddyImage selects the Caddy image the brain's control-plane `docker compose
	// up` runs, passed through as MOOSE_CADDY_IMAGE (the compose substitutes
	// ${MOOSE_CADDY_IMAGE:-caddy:2-alpine}; ControlPlaneUp inherits the brain's
	// env). The hosted profile sets it to the caddy-dns/acmedns build, which the
	// "*.<box-id>.onmoose.io" wildcard cert needs (ACME DNS-01 — os #207/C3b).
	// Empty leaves compose on stock caddy:2-alpine — the appliance, which does no
	// ACME — so the var is only emitted when set.
	CaddyImage string
	// CatalogURL is the control-plane catalog origin the brain syncs the Door-1
	// catalog from (GET /catalog), passed as MOOSE_CATALOG_URL. Empty leaves
	// the brain on its own default (the public control plane). The air-gapped test
	// lane points it at an inert address and seeds the store from a staged
	// snapshot file instead (CatalogFile).
	CatalogURL string
	// AppDomain sets the app domain (#727), passed as MOOSE_APP_DOMAIN. Empty
	// on a real box: the brain has the domain itself, and without one app
	// hosting is off. The test lanes set it.
	AppDomain string
	// CatalogCacheDir is where the brain caches proxied catalog icons and
	// screenshots, passed as MOOSE_CATALOG_CACHE_DIR. It must live under DataDir
	// (the default does) so it rides the brain's DataDir bind mount. The catalog
	// snapshot itself is never written there — a box holds it in memory only
	// (APP_STORE.md # Failure modes). Empty leaves the brain on its own default.
	CatalogCacheDir string
	// CatalogFile is a staged snapshot the brain reads once at startup, passed as
	// MOOSE_CATALOG_FILE. It exists for the air-gapped test lanes, which have no
	// control plane to sync from; the brain reads it and never writes it. Empty on
	// a real box, which gets its catalog from CatalogURL and nowhere else.
	CatalogFile string
	// OfflineInstall sets MOOSE_OFFLINE_INSTALL on the brain — trust the
	// catalog-promised digest of a locally-loaded image when its pull fails
	// (APP_LIFECYCLE.md # image digest pinning). Set on a baked, registry-less
	// box (the air-gapped QEMU lane); off on a box with a registry.
	OfflineInstall bool
	// ProfileMarkerPath is the host path of the environment-profile marker
	// (/etc/moose/profile — ENVIRONMENT.md # How the profile is realized). The
	// brain reads it at startup to resolve appliance vs hosted (the /setup gate,
	// the mDNS-publish skip, …), but it runs in a container that only mounts the
	// agent socket dir + DataDir — neither covers /etc/moose — so without this it
	// always reads "appliance" (the no-op default) regardless of what the image
	// stamped. host-agent mounts the marker read-only at the same path so the
	// containerized brain resolves the profile exactly as it would natively.
	// Empty (an unmarked appliance box, `make dev`) skips the mount; the brain
	// then resolves appliance, which is correct for an unmarked box.
	ProfileMarkerPath string
	// SharedRoot is the household shared tree (protocol.SharedRoot,
	// /srv/moose/shared), mounted read-write into the brain at the same path
	// (#519). Before a household folder app installs, the brain creates the
	// elected <Folder>[/<subfolder>] under it, owned root:moose-shared with mode
	// 02770 (lifecycle prepareSharedSource, STORAGE.md # Permissions), and then
	// binds that same host path into the app. Without the mount the brain sees
	// no shared tree and every household folder install fails.
	//
	// host-agent sets it only after EnsureSharedTree has made the tree exist
	// with the right group and mode. A bind of a missing source would make
	// Docker create it root:root 0755, which is the wrong owner for the tree
	// and would then be kept. Empty skips the mount: `make dev`, or a box
	// where the tree could not be prepared.
	SharedRoot string
}

// Launch runs the first-boot brain bootstrap. It is idempotent: a brain
// container that already exists is left to Docker (host-agent does not supervise
// it), so re-running across host-agent restarts is a no-op. A failure — load
// error, Docker unreachable, or a refused protocol mismatch — is returned for
// the caller to log; host-agent treats it as non-fatal and keeps serving so the
// box stays diagnosable.
func Launch(ctx context.Context, d Docker, cfg Config) error {
	// 1. Ensure the image is present, docker-loading the bundled tarball if not.
	present, err := d.ImagePresent(ctx, cfg.Image)
	if err != nil {
		return fmt.Errorf("check brain image %q: %w", cfg.Image, err)
	}
	if !present {
		slog.Info("brain image absent; loading bundled tarball",
			"image", cfg.Image, "path", cfg.ImageTar)
		if err := d.Load(ctx, cfg.ImageTar); err != nil {
			return fmt.Errorf("docker load %q: %w", cfg.ImageTar, err)
		}
	}

	// 2. Lockstep major-version check before launch.
	want := strconv.Itoa(protocol.Major)
	got, err := d.ImageLabel(ctx, cfg.Image, protocol.ImageProtocolMajorLabel)
	if err != nil {
		return fmt.Errorf("read brain protocol label: %w", err)
	}
	if got != want {
		return fmt.Errorf("%w: brain image %q declares protocol major %q, host-agent speaks %q",
			ErrProtocolMismatch, cfg.Image, got, want)
	}

	// 3. Start the brain container if it isn't already there.
	exists, err := d.ContainerExists(ctx, cfg.ContainerName)
	if err != nil {
		return fmt.Errorf("check brain container %q: %w", cfg.ContainerName, err)
	}
	if exists {
		slog.Info("brain container already present; leaving it to Docker",
			"container", cfg.ContainerName)
		return nil
	}

	if err := d.Run(ctx, runSpec(cfg)); err != nil {
		return fmt.Errorf("run brain container: %w", err)
	}
	slog.Info("brain container launched",
		"container", cfg.ContainerName, "image", cfg.Image)
	return nil
}

// proxyDialAlias is the network alias the brain dials the socket-proxy by
// (CONTROL_PLANE.md # Docker socket exposure: "tcp://docker-proxy:2375"). The
// proxy container's own name carries the moose- prefix; this alias keeps the
// brain's DOCKER_HOST stable regardless of that name.
const proxyDialAlias = "docker-proxy"

// dockerSockPath is the raw Docker socket, bind-mounted read-only into the proxy
// — the one place on the box it is exposed to a container. The brain never gets
// it (CONTROL_PLANE.md # Locked: Docker socket exposure).
const dockerSockPath = "/var/run/docker.sock"

// proxyAllowlist is the docker-socket-proxy env allowlist — the endpoint
// families the brain needs to manage app + control-plane containers, kept in
// sync with dev/control-plane/compose.yml. Every family here is load-bearing:
// dropping any of them breaks a real brain path, so the list is already as
// narrow as it can be (measured, #430).
//
// The flags gate by URL prefix and method only. tecnativa/docker-socket-proxy
// never reads request bodies, so it CANNOT filter what an allowed request asks
// for: a permitted POST /containers/create with Privileged:true and
// Binds:["/:/host"] passes straight through and, once started, is host root.
// So granting CONTAINERS+POST is a container escape for anyone who can reach
// :2375 — confirmed on a real box (#430). The only control on that is network
// reachability: nothing but the brain may reach the proxy. No app joins the
// network the proxy is on (#608); Caddy reaches apps on their own networks.
// See CONTROL_PLANE.md # Locked: Docker socket exposure and THREAT_MODEL.md B2.
//
// EXEC, by contrast, IS denied — it is a URL family this allowlist omits, not a
// body field. That is why managed-DB provisioning runs the engine's client in a
// one-shot `docker run` container (CONTAINERS/POST), not `docker exec`
// (DECISIONS.md 2026-06-15 — re-architected off exec).
func proxyAllowlist() []EnvVar {
	return []EnvVar{
		{Key: "POST", Value: "1"},
		{Key: "PING", Value: "1"},
		{Key: "VERSION", Value: "1"},
		{Key: "INFO", Value: "1"},
		{Key: "CONTAINERS", Value: "1"},
		{Key: "IMAGES", Value: "1"},
		{Key: "NETWORKS", Value: "1"},
		{Key: "VOLUMES", Value: "1"},
	}
}

// EnsureTransport seeds the brain's Docker transport before Launch: the shared
// ingress network and the docker-socket-proxy that fronts the raw socket. host-
// agent owns this because the brain cannot bootstrap its own sole Docker path —
// the proxy IS that path (the spike, socket-proxy-compose-validation.md). It is
// idempotent: an existing network or proxy container is left untouched, so it is
// safe across host-agent restarts. A failure is returned for the caller to log;
// host-agent treats it as non-fatal (the brain then comes up unable to reach
// Docker, the same degraded posture as before the proxy existed).
func EnsureTransport(ctx context.Context, d Docker, cfg Config) error {
	if err := d.NetworkCreate(ctx, cfg.Network); err != nil {
		return fmt.Errorf("create ingress network %q: %w", cfg.Network, err)
	}

	present, err := d.ImagePresent(ctx, cfg.ProxyImage)
	if err != nil {
		return fmt.Errorf("check proxy image %q: %w", cfg.ProxyImage, err)
	}
	if !present {
		slog.Info("proxy image absent; loading bundled tarball",
			"image", cfg.ProxyImage, "path", cfg.ProxyImageTar)
		if err := d.Load(ctx, cfg.ProxyImageTar); err != nil {
			return fmt.Errorf("docker load %q: %w", cfg.ProxyImageTar, err)
		}
	}

	exists, err := d.ContainerExists(ctx, cfg.ProxyContainerName)
	if err != nil {
		return fmt.Errorf("check proxy container %q: %w", cfg.ProxyContainerName, err)
	}
	if exists {
		// A container's capability set is fixed when it is created, so a proxy
		// that predates #431 keeps Docker's full default set for as long as it
		// lives — a restart does not re-apply the flags, and nothing else
		// recreates this container. Left alone, the hardening would reach new
		// boxes only. Recreate it once, here, before the brain is launched
		// (Launch runs after EnsureTransport), and it converges on the next
		// host-agent start. An already-running brain loses its Docker transport
		// for the moment the container is gone; its Docker calls are per-request
		// HTTP, so an in-flight one fails and the next succeeds.
		sandboxed, err := d.ContainerSandboxed(ctx, cfg.ProxyContainerName)
		if err != nil {
			// Not fatal: a hardening check must not be the thing that stops a
			// box booting. Keep the container we have and say why.
			slog.Warn("could not read the proxy container's sandbox; leaving it as it is",
				"container", cfg.ProxyContainerName, "err", err)
			return nil
		}
		if sandboxed {
			slog.Info("proxy container already present; leaving it to Docker",
				"container", cfg.ProxyContainerName)
			return nil
		}
		slog.Info("proxy container predates the container sandbox; recreating it",
			"container", cfg.ProxyContainerName)
		if err := d.Remove(ctx, cfg.ProxyContainerName); err != nil {
			return fmt.Errorf("remove unsandboxed proxy container %q: %w", cfg.ProxyContainerName, err)
		}
		// From here the box has NO Docker transport until the run below
		// succeeds, and nothing retries it before the next host-agent start —
		// so a daemon that is briefly busy would cost the box its transport for
		// the rest of the boot. There is nothing to fall back to (the old
		// container is gone), so try more than once.
		if err := runProxyWithRetry(ctx, d, cfg); err != nil {
			return fmt.Errorf("relaunch proxy container %q after removing the unsandboxed one (the box has no Docker transport until host-agent starts again): %w",
				cfg.ProxyContainerName, err)
		}
		slog.Info("socket-proxy recreated with the container sandbox",
			"container", cfg.ProxyContainerName, "image", cfg.ProxyImage)
		return nil
	}
	if err := d.Run(ctx, proxyRunSpec(cfg)); err != nil {
		return fmt.Errorf("run proxy container: %w", err)
	}
	slog.Info("socket-proxy launched",
		"container", cfg.ProxyContainerName, "image", cfg.ProxyImage)
	return nil
}

// proxyRunRetries / proxyRunRetryDelay bound the retry the recreate path uses.
// A var, not a const, so a test can drop the wait to zero.
var (
	proxyRunRetries    = 3
	proxyRunRetryDelay = 2 * time.Second
)

// runProxyWithRetry runs the hardened proxy, retrying a bounded number of times.
// Only the recreate path uses it: there the old container is already removed, so
// giving up on the first error leaves the box with no path to Docker. A first
// launch has no such asymmetry — nothing was taken away — and keeps its single
// attempt.
func runProxyWithRetry(ctx context.Context, d Docker, cfg Config) error {
	var err error
	for attempt := 1; attempt <= proxyRunRetries; attempt++ {
		if err = d.Run(ctx, proxyRunSpec(cfg)); err == nil {
			return nil
		}
		slog.Warn("relaunching the socket-proxy failed",
			"container", cfg.ProxyContainerName, "attempt", attempt, "err", err)
		if attempt == proxyRunRetries {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(proxyRunRetryDelay):
		}
	}
	return err
}

// proxyRunSpec assembles the docker-socket-proxy `docker run`. The raw socket is
// mounted read-only; the brain reaches the proxy by the docker-proxy alias.
//
// It runs under the same sandbox every app container gets — all capabilities
// dropped, no-new-privileges (APP_ISOLATION.md # Capabilities & privilege, #431).
// This is the container holding the raw Docker socket, so it is the one where a
// bug is worth the most. haproxy needs no capability here: it binds :2375, above
// the privileged range, so not even CAP_NET_BIND_SERVICE. A read-only root is
// deliberately NOT set — the image's entrypoint writes its generated config to
// /tmp and haproxy writes /run and /var/lib/haproxy, so read_only would mean
// three tmpfs mounts pinned to another project's internal paths
// (CONTROL_PLANE.md # Locked: control-plane container hardening).
func proxyRunSpec(cfg Config) RunSpec {
	return RunSpec{
		Name:        cfg.ProxyContainerName,
		Image:       cfg.ProxyImage,
		Restart:     "unless-stopped",
		Network:     cfg.Network,
		Aliases:     []string{proxyDialAlias},
		Mounts:      []Mount{{Source: dockerSockPath, Target: dockerSockPath, ReadOnly: true}},
		Env:         proxyAllowlist(),
		CapDrop:     []string{"ALL"},
		SecurityOpt: []string{"no-new-privileges:true"},
		UsernsMode:  hostUserns,
		// On a remapped daemon Docker keeps a host-userns container's image
		// files owned by the remapped root, so the image's /run belongs to that
		// id, not to real root. With every capability dropped, real root has no
		// DAC_OVERRIDE there, so haproxy cannot create /run/haproxy.pid and
		// exits. A fresh tmpfs is owned by real root, so the pid file works and
		// no capability is given back. /tmp is 1777, so the entrypoint's
		// generated config needs nothing. On a daemon without the remap the
		// tmpfs is harmless: haproxy writes only its pid file there.
		Tmpfs: []string{"/run"},
	}
}

// sharedTreeMode is the household shared tree's mode, 02770: setgid, so a new
// child keeps the moose-shared group, plus group rwx and no access for others
// (STORAGE.md # Permissions). The brain uses the same mode for the folders it
// creates below it (lifecycle sharedDirMode).
const sharedTreeMode = os.ModeSetgid | 0o770

// EnsureSharedTree makes sure the household shared tree exists as a real
// directory owned ownerUID:sharedGID with mode 02770, before the
// brain is launched with it mounted (#519). It runs on every host-agent start,
// on both profiles: the hosted image has no /srv/moose at all, and the
// appliance creates nothing there yet.
//
//   - Missing: the parent is created 0755 if needed, then the tree itself.
//   - Present: its owner, group and mode are set back to the STORAGE.md model.
//     That is the contract for the tree's root, so a box that drifted is
//     repaired on the next start. The owner matters too: a user who owned the
//     root could change its mode again. Only the root is touched, never
//     anything inside it.
//   - A symlink or a file at that path is an error. Nothing is changed, and the
//     caller must not mount it.
//
// ownerUID is 0 on a box (host-agent runs as root, and STORAGE.md says
// root:moose-shared). It is a parameter only so a test can run unprivileged.
func EnsureSharedTree(root string, ownerUID, sharedGID int) error {
	fi, err := os.Lstat(root)
	switch {
	case err == nil && !fi.IsDir():
		return fmt.Errorf("shared tree %q is not a real directory (a file or a symlink is in the way)", root)
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(filepath.Dir(root), 0o755); err != nil {
			return fmt.Errorf("create parent of shared tree %q: %w", root, err)
		}
		if err := os.Mkdir(root, sharedTreeMode); err != nil && !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("create shared tree %q: %w", root, err)
		}
		slog.Info("shared tree created", "dir", root)
	case err != nil:
		return fmt.Errorf("check shared tree %q: %w", root, err)
	}
	// Owner and group first, then mode: Mkdir's mode is masked by the umask,
	// and a chown can clear the setgid bit, so the mode is set last.
	if err := os.Chown(root, ownerUID, sharedGID); err != nil {
		return fmt.Errorf("set owner of shared tree %q: %w", root, err)
	}
	if err := os.Chmod(root, sharedTreeMode); err != nil {
		return fmt.Errorf("set mode of shared tree %q: %w", root, err)
	}
	return nil
}

// caddySocketDirMode keeps Caddy's admin socket dir to its owner. Only Caddy
// writes there, and the brain, as real root, reaches it whatever the mode.
const caddySocketDirMode = 0o700

// EnsureCaddySocketDir makes sure the dir that holds Caddy's admin socket,
// <controlPlaneDir>/caddy (protocol.CaddySocketDir), exists with mode 0700 and
// is owned ownerID:ownerID, before the brain brings Caddy up (#608). The
// control-plane compose binds it into Caddy at protocol.CaddySocketMount.
//
// The owner is the host id Caddy's root maps to: the remap base under Docker's
// daemon-wide userns-remap, 0 without it. Caddy runs with every capability
// dropped, so it can create its socket only in a dir it owns. Without this,
// Docker would create the bind source as host root and Caddy's admin API would
// not start, leaving the brain unable to set any route.
//
// It runs on every host-agent start and sets the owner and mode again each
// time, so a box whose remap was turned on later is repaired on the next
// start. Only the dir is touched: a socket left inside by an earlier Caddy is
// replaced by Caddy itself. A file or a symlink at the path is an error, and
// nothing is changed.
func EnsureCaddySocketDir(controlPlaneDir string, ownerID int) error {
	dir := filepath.Join(controlPlaneDir, protocol.CaddySocketDir)
	fi, err := os.Lstat(dir)
	switch {
	case err == nil && !fi.IsDir():
		return fmt.Errorf("caddy socket dir %q is not a real directory (a file or a symlink is in the way)", dir)
	case errors.Is(err, os.ErrNotExist):
		if err := os.Mkdir(dir, caddySocketDirMode); err != nil && !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("create caddy socket dir %q: %w", dir, err)
		}
		slog.Info("caddy socket dir created", "dir", dir, "uid", ownerID)
	case err != nil:
		return fmt.Errorf("check caddy socket dir %q: %w", dir, err)
	}
	if err := os.Chown(dir, ownerID, ownerID); err != nil {
		return fmt.Errorf("set owner of caddy socket dir %q: %w", dir, err)
	}
	if err := os.Chmod(dir, caddySocketDirMode); err != nil {
		return fmt.Errorf("set mode of caddy socket dir %q: %w", dir, err)
	}
	return nil
}

// RunSpecFor exposes the brain's `docker run` invocation for cfg.
//
// The control-plane updater recreates the brain on a new image and must produce
// a container **identical to a first-boot one except for the image** — same
// mounts, same env, same network, same restart policy. Rebuilding that spec
// there would be a second copy of the brain's launch contract, and the two
// would drift the first time a mount is added: the box would boot fine and only
// diverge after an update, which is the worst possible time to find out.
func RunSpecFor(cfg Config) RunSpec { return runSpec(cfg) }

// runSpec assembles the brain's `docker run` invocation from cfg. The brain
// mounts the host-agent socket directory (to reach host-agent) and the data
// root (SQLite state lives under it), reads its config from MOOSE_* env, and
// runs with restart=unless-stopped so Docker supervises it after launch. It is
// deliberately not given the Docker socket — the brain reaches Docker only
// through the host-agent-seeded socket-proxy at tcp://docker-proxy:2375
// (CONTROL_PLANE.md # Locked: control-plane container hardening). It joins the ingress network so
// it can reach the proxy and Caddy by name, and carries the env that points
// it at the proxy, Caddy, and the staged control-plane compose. On a box made
// since #608 the brain dials Caddy's admin API on a unix socket it reads from
// the staged caddy.json instead of MOOSE_CADDY_ADMIN (CONTROL_PLANE.md # Locked:
// Caddy is moose substrate).
//
// Unlike the proxy, the brain gets no capability sandbox (#431). It chowns app
// data directories to the uid it elects for an app (lifecycle, APP_ISOLATION.md
// # Runtime identity & data ownership), so CAP_CHOWN is load-bearing and
// `cap_drop: ALL` would break an install. Hardening it means naming the
// capabilities it does need and proving that set on a booted box, which is its
// own change — CONTROL_PLANE.md # Locked: control-plane container hardening
// and THREAT_MODEL.md B2 record the residual.
func runSpec(cfg Config) RunSpec {
	sockDir := filepath.Dir(cfg.SocketPath)
	mounts := []Mount{
		{Source: sockDir, Target: sockDir},
		{Source: cfg.DataDir, Target: cfg.DataDir},
	}
	// Mount the environment-profile marker read-only at the same path so the
	// containerized brain reads it exactly as it would natively (see
	// Config.ProfileMarkerPath). Skipped when empty — an unmarked box resolves
	// appliance, the no-op default.
	if cfg.ProfileMarkerPath != "" {
		mounts = append(mounts, Mount{Source: cfg.ProfileMarkerPath, Target: cfg.ProfileMarkerPath, ReadOnly: true})
	}
	// The household shared tree, read-write at the same path, so the brain can
	// prepare a shared folder source before an app binds it (see
	// Config.SharedRoot). Only the shared tree: /home is deliberately not
	// mounted. Personal folder sources are prepared by host-agent
	// (POST /v1/users/{username}/prepare-folder), so the brain never holds
	// every user's private files.
	if cfg.SharedRoot != "" {
		mounts = append(mounts, Mount{Source: cfg.SharedRoot, Target: cfg.SharedRoot})
	}
	env := []EnvVar{
		{Key: "MOOSE_STATE_DIR", Value: cfg.StateDir},
		{Key: "MOOSE_AGENT_SOCK", Value: cfg.SocketPath},
		{Key: "DOCKER_HOST", Value: "tcp://" + proxyDialAlias + ":2375"},
		// For a brain from before #608. A newer brain reads the admin address
		// from the staged caddy.json, which on a box made since #608 is a
		// unix socket, and uses this only when that read fails.
		{Key: "MOOSE_CADDY_ADMIN", Value: "http://moose-caddy:2019"},
		// The app-unresponsive probe dials Caddy by service name, not the
		// container's own loopback (the natively-run dev default).
		{Key: "MOOSE_CADDY_PROBE_URL", Value: "http://moose-caddy"},
		{Key: "MOOSE_CONTROL_PLANE_DIR", Value: cfg.ControlPlaneDir},
		{Key: "MOOSE_DASHBOARD_UI_UPSTREAM", Value: cfg.UIUpstream},
	}
	// Control-plane catalog origin + asset cache dir (the cache is under DataDir,
	// already mounted — see Config.CatalogCacheDir), plus the staged snapshot file
	// the air-gapped lanes seed from. Each is emitted only when set so an unset
	// value leaves the brain on its own default rather than pointing it at an
	// empty "".
	if cfg.AppDomain != "" {
		env = append(env, EnvVar{Key: "MOOSE_APP_DOMAIN", Value: cfg.AppDomain})
	}
	if cfg.CatalogURL != "" {
		env = append(env, EnvVar{Key: "MOOSE_CATALOG_URL", Value: cfg.CatalogURL})
	}
	if cfg.CatalogCacheDir != "" {
		env = append(env, EnvVar{Key: "MOOSE_CATALOG_CACHE_DIR", Value: cfg.CatalogCacheDir})
	}
	if cfg.CatalogFile != "" {
		env = append(env, EnvVar{Key: "MOOSE_CATALOG_FILE", Value: cfg.CatalogFile})
	}
	// The hosted Caddy image (caddy-dns/acmedns build). Emit only when set so an
	// unset CaddyImage leaves the control-plane compose on its stock-caddy default
	// (the appliance does no ACME — Config.CaddyImage).
	if cfg.CaddyImage != "" {
		env = append(env, EnvVar{Key: "MOOSE_CADDY_IMAGE", Value: cfg.CaddyImage})
	}
	// Air-gapped install mode (registry-less box). Emit only when set — the brain
	// defaults it off (a box with a registry pulls + verifies as usual).
	if cfg.OfflineInstall {
		env = append(env, EnvVar{Key: "MOOSE_OFFLINE_INSTALL", Value: "true"})
	}
	return RunSpec{
		Name:    cfg.ContainerName,
		Image:   cfg.Image,
		Restart: "unless-stopped",
		Network: cfg.Network,
		Mounts:  mounts,
		Env:     env,
		// The brain keeps Docker's default capabilities (#442), so the remapped
		// owner of its own image files does not stop it, and it needs no tmpfs.
		// The control-plane update builds the brain from this same spec
		// (RunSpecFor), so a brain an update recreates keeps the host namespace.
		UsernsMode: hostUserns,
	}
}
