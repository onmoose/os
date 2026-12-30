// Package lifecycle implements the app install/uninstall transaction
// (APP_LIFECYCLE.md). Docker driver is the `docker compose` CLI. The brain
// holds the author's compose verbatim and layers a generated
// compose.override.yml for isolation + appliance behavior.
package lifecycle

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/onmoose/os/internal/admission"
	"github.com/onmoose/os/internal/auth"
	"github.com/onmoose/os/internal/caddy"
	"github.com/onmoose/os/internal/catalog"
	"github.com/onmoose/os/internal/events"
	"github.com/onmoose/os/internal/hostclient"
	"github.com/onmoose/os/internal/manifest"
	"github.com/onmoose/os/internal/profile"
	"github.com/onmoose/os/internal/protocol"
	"github.com/onmoose/os/internal/store"

	"gopkg.in/yaml.v3"
)

// ingressNetwork is the control-plane network: the brain, Caddy, moose-ui and
// the Docker socket proxy. No app container joins it (#608).
const ingressNetwork = "moose-ingress"

// caddyContainer is the box Caddy's container name, the same in the
// control-plane compose and the dev compose. Caddy reaches an app by joining
// that app's own network, which the brain attaches it to (# connectCaddy), so
// no app ever shares a network with the brain, the socket proxy or Caddy's
// admin API (CONTROL_PLANE.md # Caddy is moose substrate).
const caddyContainer = "moose-caddy"

// controlPlaneProject is the fixed compose project name for the brain-owned
// control-plane stack (Caddy + moose-ui). A constant, not configurable: there
// is exactly one control-plane stack per box.
const controlPlaneProject = "moose-control-plane"

// Folder-source election values (the installer's per-folder choice). Mirrors
// the api package's source constants; kept local so lifecycle doesn't import
// the API layer.
const (
	sourcePersonal = "personal"
	sourceShared   = "shared"
)

// defaultSharedRoot is the production household shared tree (STORAGE.md # user
// content): /srv/moose/shared, owned root:moose-shared, mode 02770 (setgid).
// Held as a Manager field (overridable in tests) so a shared source's bind path
// and its on-disk preparation resolve under a temp root in hermetic tests rather
// than the real /srv.
const defaultSharedRoot = protocol.SharedRoot

// folderDir maps a taxonomy folder name to its capitalized on-disk directory
// (STORAGE.md # user content). Personal source binds <home>/<dir>, shared binds
// /srv/moose/shared/<dir>.
var folderDir = map[string]string{
	"photos": "Photos", "documents": "Documents", "movies": "Movies",
	"music": "Music", "notes": "Notes", "downloads": "Downloads",
	"projects": "Projects",
}

// FolderDir is the capitalized folder a folder name suggests, such as
// "Documents" for documents ("" for a name not in the list).
func FolderDir(folder string) string { return folderDir[folder] }

// SuggestedFolderPath is where a declared folder points when the user does
// not choose: the folder, plus the manifest's default subfolder under it
// (APP_MANIFEST.md # folders). It is relative to the top of the home or the
// shared tree, such as "Notes/Obsidian". Install and an update that adds a
// folder both use it, so the two cannot differ.
func SuggestedFolderPath(f manifest.Folder) string {
	p := folderDir[f.Folder]
	if f.Default != "" {
		p += "/" + f.Default
	}
	return p
}

// ErrFolderAlreadyThere is returned by an install when a new folder (the
// election's new: true) turned out to be in the owner's home already when
// host-agent went to make it (#658). The words are the user's: the job error
// shows them.
var ErrFolderAlreadyThere = errors.New("a folder with this name is already in your home, and moose can only use a new folder it made itself. Choose another name")

// FolderMount is one resolved per-folder election the override generator binds.
// The manifest declares the folder + mode; the installer elects Source
// (personal|shared) and Path, where the folder points (#655). Built and
// validated by the API layer (internal/api resolveElections) — lifecycle treats
// it as authoritative and only cross-references the manifest for the mount mode.
type FolderMount struct {
	Folder string // the declared folder name (lowercase): photos|...|projects; "" for an extra folder
	Source string // sourcePersonal | sourceShared

	// Path is where the folder points, relative to the top of the owner's home
	// (personal) or of the shared tree (shared), such as "Notes/Obsidian" or
	// "Recipes". The API has checked it against the folder limit
	// (APP_ISOLATION.md # User content). Empty means the whole folder that
	// Folder names.
	Path string

	// Extra is the <Name> of an extra folder (APP_MANIFEST.md # folders,
	// extra_folders): it mounts at /moose/extra/<Name>, with the manifest's
	// extra_folders mode. Empty for a declared folder.
	Extra string

	// NewFolder says the first level of Path is a folder the user asked moose
	// to make (the election's new: true). Once host-agent has made it, the
	// brain stores the row that lets it be chosen again (STORAGE.md # Folders
	// made through moose).
	NewFolder bool

	// Target is the in-container destination for a Door-2 grant — the path the
	// admin typed because a pasted compose has no author to map MOOSE_FOLDER_<NAME>
	// (DASHBOARD.md # Folder grants carry an explicit destination path). Empty for
	// a store (Door-1) mount, which keeps the fixed `/moose/<folder>` convention.
	Target string

	// hostPath is the host path an app update read back from the old override
	// (update.go # mountsFromOverride). When set it is the bind source as it
	// is, so an update binds exactly what the install bound.
	hostPath string
}

// isolation is the resolved per-instance identity + folder binds writeOverride
// and writeEnv stamp onto every service. Every instance carries one: folder apps
// run as the owner's UID/GID with mounts populated; folderless apps run as the
// brain's own effective identity with mounts empty (folder-bind paths are no-ops).
type isolation struct {
	uid, gid   int    // container runtime identity (compose user:)
	sharedGID  int    // moose-shared GID for group_add on shared-source mounts
	sharedBase string // household shared tree root (Manager.sharedRoot); base for a shared source's host path
	home       string // owner home dir (personal scope); "" for household
	mounts     []FolderMount
	// gpu is the host's GPU capability report, queried (and Present enforced)
	// by the install gate only when the manifest declares gpu: true; the zero
	// value means "no GPU declared" and writeOverride emits no GPU stanza.
	gpu protocol.SystemGPU
	// tier is the instance's user-namespace tier (store.UsernsTier*), and
	// remapBase the first host id of the daemon's remap range, 0 when the
	// daemon runs no remap (userns.go). Together they decide the override's
	// userns_mode and cap_add and the host owner of each bind dir.
	tier      string
	remapBase int
	// imageIDs is each service's image user as in-container ids, read from
	// the pulled images for the image tier only (imageuser.go). The owner of
	// a service's bind dirs follows it.
	imageIDs map[string]imageIDs
	// kept are the image's VOLUME paths a built app keeps (kept.go).
	kept []string
}

// hostSource resolves the host path bound for one mount: <home>/<Path> for a
// personal source, <sharedBase>/<Path> (the household shared tree,
// /srv/moose/shared in production) for a shared source.
func (it *isolation) hostSource(mt FolderMount) string {
	if mt.hostPath != "" {
		return mt.hostPath
	}
	root := it.sharedBase
	if mt.Source == sourcePersonal {
		root = it.home
	}
	return filepath.Join(root, filepath.FromSlash(mt.relPath()))
}

// relPath is the mount's Path, or the whole folder when Path is empty.
func (mt FolderMount) relPath() string {
	if mt.Path != "" {
		return mt.Path
	}
	return folderDir[mt.Folder]
}

// extraDir is the folder in the container that holds the extra folders, and
// the value of MOOSE_FOLDER_EXTRA (APP_MANIFEST.md # folders).
const extraDir = "/moose/extra"

// containerDest is where a mount lands inside the container: the admin-typed
// Door-2 `target` when set, /moose/extra/<Name> for an extra folder, else the
// fixed `/moose/<folder>` a store app's author maps via MOOSE_FOLDER_<NAME>
// (DASHBOARD.md # Folder grants carry an explicit destination path).
func containerDest(mt FolderMount) string {
	switch {
	case mt.Target != "":
		return mt.Target
	case mt.Extra != "":
		return extraDir + "/" + mt.Extra
	}
	return "/moose/" + mt.Folder
}

var reservedSlugs = map[string]bool{
	"api": true, "admin": true, "dashboard": true, "moose": true,
	"host": true, "setup": true,
}

type Manager struct {
	store    *store.Store
	catalog  *catalog.Catalog
	host     HostDriver
	caddy    CaddyDriver
	docker   DockerDriver
	admit    Admitter
	bus      *events.Bus
	stateDir string // e.g. ./.dev/state -> instances under <stateDir>/instances/<id>

	// sharedRoot is the household shared tree root (defaultSharedRoot in
	// production; a temp dir in tests). Base for shared-source bind paths and
	// their on-disk preparation.
	sharedRoot string

	// offlineInstall trusts the catalog-promised digest of a locally-present
	// image when its pull fails, rather than treating the failure as fatal. Set
	// on a baked, air-gapped box where the offline bundle docker-loaded every
	// image and there is no registry to pull from (CONTROL_PLANE.md # First-boot
	// brain bootstrap). Off by default — a box with a registry pulls and
	// verifies against it as usual. See resolveImages.
	offlineInstall bool
	// managed is the inference service the moose AI account asks its keys from
	// (managedai.go). Nil on a box that has none.
	managed ManagedAI

	// allowHostedOnly lets a box that is not hosted install a hosted_only app.
	// Only make dev-app sets it (MOOSE_DEV_ALLOW_HOSTED_ONLY), so a curator can
	// boot a terminal app on the appliance profile. See placementProfile.
	allowHostedOnly bool

	// chown sets the host owner of a bind dir or a managed-service data path.
	// os.Lchown in production; tests record the calls, since an unprivileged
	// test cannot give a path to another uid.
	chown func(path string, uid, gid int) error

	// diskSpace reports the free and total bytes of the filesystem holding a
	// path. statDiskSpace (statfs) in production; tests set a full disk to see
	// the pre-update snapshot refuse (snapshot.go).
	diskSpace func(path string) (free, total uint64, err error)

	// healthWait is overridable in tests; production uses healthWaitTimeout.
	healthWait time.Duration
	// healthPoll is the inter-poll interval; production uses 2s.
	healthPoll time.Duration
	// serviceReadyWait bounds the managed-service readiness poll; production uses
	// serviceReadyTimeout. Overridable in tests (mirrors healthWait).
	serviceReadyWait time.Duration

	// profile + boxID select the per-app URL scheme. On hosted with a non-empty
	// box-id, routes are keyed on (and surfaced URLs use)
	// "<slug>.<box-id>.onmoose.io" and no mDNS is published — there is no LAN
	// to multicast on (ENVIRONMENT.md # Networking & discovery). Appliance leaves
	// both zero-valued and keeps the ".local"/Avahi path unchanged. profile also
	// gates resource-limit CPU capping (hosted only — APP_ISOLATION.md # Resource
	// limits says CPU is never capped on the appliance). Set once at startup via
	// SetEnvironment; the empty default means appliance behavior.
	profile profile.Profile
	boxID   string

	// brainUpstream is the brain's own address the box Caddy dials for the per-app
	// forward_auth verify subrequest of a restricted hosted app (#306) — the same
	// upstream the dashboard route proxies /api + /_moose to. cmd/brain wires it
	// from MOOSE_DASHBOARD_BRAIN_UPSTREAM via SetBrainUpstream; the default matches
	// the compose service name so hosted route building works in tests unwired.
	brainUpstream string

	// instLocks serializes lifecycle ops on a single existing instance
	// (APP_LIFECYCLE.md # concurrency — one op at a time per instance). Stop,
	// Start, and Uninstall all take the per-id lock so a stop can't race an
	// uninstall (or each other). Install allocates a fresh id, so it has nothing
	// to contend with and skips the lock.
	locksMu   sync.Mutex
	instLocks map[string]*sync.Mutex

	// remap caches what RemapState last read, so the store lists do not call
	// host-agent and docker info on every request (remapstate.go).
	remap remapCache

	// caddyOff holds the running apps whose network the last
	// EnsureCaddyNetworks pass left Caddy off (CaddyOffNetwork).
	caddyNetMu sync.Mutex
	caddyOff   map[string]bool

	// caddyAdminWait replaces the wait for Caddy's admin API on the socket in
	// MigrateCaddyAdminSocket (caddysocket.go). nil in production, where it
	// is caddy.Client.WaitReady.
	caddyAdminWait func(ctx context.Context, addr string) error

	// notifier tells people about app update outcomes (#634). nil means no
	// notifications (a Manager built by hand in a test).
	notifier UpdateNotifier

	// Building apps from their owner's files (deploy.go, #727). All zero on a
	// box where it is off.
	appDomain string
	builder   AppBuilder
	buildHost BuildHost
	answers   AnswerFunc
	deploys   deployQueue
	// deployEnded is told how each deploy ended (OnDeployEnd).
	deployEnded func(store.Deploy, store.Instance)

	// heavy is the global limit on installs and updates running at once
	// (APP_LIFECYCLE.md # concurrency): each takes a slot for its whole run.
	// nil means no limit (a Manager built by hand in a test).
	heavy chan struct{}

	// updateMargin and defaultStartPeriod make the health budget of an
	// update: the app's health_probe start_period (defaultStartPeriod when it
	// declares none) plus updateMargin, and never less than healthWait
	// (update.go # updateHealthBudget). Tests set both to 0 so the budget is
	// healthWait.
	updateMargin       time.Duration
	defaultStartPeriod time.Duration

	// catalogEntry and catalogLoad read the catalog for the update check and
	// the update (updatecheck.go). The catalog's own Entry and Load in
	// production; tests count the loads and script what they return.
	catalogEntry func(id string) (catalog.Entry, error)
	catalogLoad  func(ctx context.Context, id string) (*manifest.Manifest, []byte, error)
	// catalogDetail reads a running app's current recommendation for the
	// fit check (fit.go # runningRecommended). The catalog's own Detail in
	// production: it reads the synced snapshot, with no network call.
	catalogDetail func(id string) (catalog.Detail, error)
	// aiProviders reads the catalog's AI providers, for the Antler entry
	// (managedai.go).
	aiProviders func() ([]catalog.AIProvider, error)

	// checkMu guards checkRunning and checkAgain: one update check runs at a
	// time, and a check asked for while one runs makes it run once more.
	checkMu      sync.Mutex
	checkRunning bool
	checkAgain   bool
	// parkedSeen is, per instance, the version this brain run already found
	// it cannot read. Only the running check touches it.
	parkedSeen map[string]string

	// moveMu guards moveNames: the database and role names a database move
	// holds on its new major, by "<kind>/<version>/<name>", with the instance
	// that holds them (#635). The store holds them only once the grant
	// points there, so this keeps two updates that run at once from taking,
	// dropping or filling the same names. Released when the update ends.
	// A new Valkey grant holds its database number here the same way, until
	// the install or update that made it ends (allocateValkeyDB, #675).
	moveMu    sync.Mutex
	moveNames map[string]string
}

// maxHeavyOps is how many installs and updates may run at once
// (APP_LIFECYCLE.md # concurrency), to bound the load on a small box.
const maxHeavyOps = 3

// acquireHeavy takes one of the maxHeavyOps slots, waiting for one to free
// up. The returned func gives it back.
func (m *Manager) acquireHeavy(ctx context.Context) (func(), error) {
	if m.heavy == nil {
		return func() {}, nil
	}
	select {
	case m.heavy <- struct{}{}:
		return func() { <-m.heavy }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func NewManager(st *store.Store, cat *catalog.Catalog, host HostDriver, cd CaddyDriver, docker DockerDriver, bus *events.Bus, stateDir string) *Manager {
	m := &Manager{
		store: st, catalog: cat, host: host, caddy: cd, docker: docker,
		admit: admission.Check, bus: bus, stateDir: stateDir,
		sharedRoot: defaultSharedRoot,
		chown:      os.Lchown,
		diskSpace:  statDiskSpace,
		healthWait: healthWaitTimeout, healthPoll: 2 * time.Second,
		serviceReadyWait:   serviceReadyTimeout,
		instLocks:          map[string]*sync.Mutex{},
		profile:            profile.Appliance,
		brainUpstream:      defaultBrainUpstream,
		heavy:              make(chan struct{}, maxHeavyOps),
		updateMargin:       updateHealthMargin,
		defaultStartPeriod: manifest.DefaultStartPeriod,
	}
	if cat != nil {
		m.catalogEntry, m.catalogLoad, m.catalogDetail = cat.Entry, cat.Load, cat.Detail
		m.aiProviders = cat.AIProviders
	}
	return m
}

// defaultBrainUpstream is the compose service address the box Caddy dials for the
// hosted forward_auth verify subrequest, matching config.go's
// MOOSE_DASHBOARD_BRAIN_UPSTREAM default. cmd/brain overrides it via
// SetBrainUpstream; the constant only matters for tests that don't wire it.
const defaultBrainUpstream = "moose-brain:8080"

// SetOfflineInstall enables (or disables) the air-gapped install fallback —
// trusting the catalog-promised digest of a locally-present image when its pull
// fails. cmd/brain wires this from MOOSE_OFFLINE_INSTALL; it is a box-level mode
// (a baked, registry-less box), not a per-install option. See offlineInstall.
func (m *Manager) SetOfflineInstall(v bool) { m.offlineInstall = v }

// SetAllowHostedOnly turns off the hosted_only refusal on a box that is not
// hosted. cmd/brain wires it from MOOSE_DEV_ALLOW_HOSTED_ONLY, which only
// make dev-app sets. personal_only stays enforced.
func (m *Manager) SetAllowHostedOnly(v bool) { m.allowHostedOnly = v }

// placementProfile is the profile the placement check reads. With
// allowHostedOnly it reads as hosted, so hosted_only passes. Nothing else
// reads it: routes, forward-auth and the owner-only lock still follow
// m.profile.
func (m *Manager) placementProfile() profile.Profile {
	if m.allowHostedOnly {
		return profile.Hosted
	}
	return m.profile
}

// SetEnvironment records the environment profile and (on hosted) the box-id, so
// per-app route hosts and surfaced URLs use the hosted "<slug>.<box-id>.onmoose.io"
// scheme. cmd/brain wires this from the resolved profile + the ingested seed.
// Appliance passes an empty box-id and the lifecycle keeps its ".local"/mDNS path.
func (m *Manager) SetEnvironment(prof profile.Profile, boxID string) {
	m.profile = prof
	m.boxID = boxID
}

// SetCaddy replaces the Caddy client. cmd/brain calls it once, at startup,
// when MigrateCaddyAdminSocket moved the box's admin API to the socket after
// the manager was built, and before anything has used the old client.
func (m *Manager) SetCaddy(cd CaddyDriver) { m.caddy = cd }

// hosted reports whether per-app routing should use the public
// "<slug>.<box-id>.onmoose.io" scheme: the hosted profile with a resolved
// box-id. A hosted box that hasn't ingested its seed yet (no box-id) has no apps
// installed anyway, so falling back to the appliance path is harmless.
func (m *Manager) hosted() bool {
	return m.profile == profile.Hosted && m.boxID != ""
}

// SetBrainUpstream overrides the address the box Caddy dials for the hosted
// forward_auth verify subrequest (#306). cmd/brain wires it from the same config
// value it gives the dashboard route's brain leg; an empty value keeps the
// default so a misconfiguration can't blank the upstream.
func (m *Manager) SetBrainUpstream(addr string) {
	if addr != "" {
		m.brainUpstream = addr
	}
}

// defaultExposure is the exposure a fresh install is created with: restricted
// (owner-only) on a hosted box — the box login gates every new app by default
// (ENVIRONMENT.md # Public-by-default, the #306 flip of the old public default) —
// and public everywhere else. The owner opts an individual app out to public via
// the dashboard toggle (#307); the appliance has no forward-auth, so its apps are
// always public.
func (m *Manager) defaultExposure() string {
	if m.hosted() {
		return store.ExposureRestricted
	}
	return store.ExposurePublic
}

// buildRouteConfig resolves the Caddy route policy for an app from the profile
// and the instance's exposure. This is the single central route builder the spec
// calls the "safety boundary" (ENVIRONMENT.md #306): the forward-auth gate and
// the Cookie strip are decided in exactly one place. Appliance returns a bare
// reverse_proxy — no strip, no gate — byte-for-byte the route it has always
// emitted. Hosted strips the box's Domain-scoped forward-auth cookie from every
// app route (restricted or public: the browser sends it to both) and wraps a
// restricted app in the forward_auth gate at the brain verify endpoint.
//
// Only that one cookie is stripped. The app's own cookies must reach it, or a
// third-party app with a cookie login cannot authenticate at all (#335).
//
// Two things follow from the manifest rather than the instance row (#415):
// the identity headers are scrubbed from every hosted app route, and a
// restricted app's declared `access.public_paths` are carved out of its gate.
func (m *Manager) buildRouteConfig(inst store.Instance, man *manifest.Manifest, host, upstream string) caddy.RouteConfig {
	cfg := caddy.RouteConfig{InstanceID: inst.ID, Host: host, Upstream: upstream}
	if !m.hosted() {
		return cfg
	}
	cfg.StripCookieName = auth.ForwardAuthCookieName
	// Scrubbed on EVERY hosted route, not only where the gate runs. A restricted
	// app that learns to trust X-Moose-User keeps trusting it after the owner
	// flips it to Public, or on one of its own public paths — and there the gate
	// is not there to overwrite a forged header (#415).
	cfg.ScrubHeaders = identityHeaders
	// An owner_only app is gated whatever the row says (#660), so a row left
	// public by any path still never serves it to anyone.
	if inst.Exposure == store.ExposureRestricted || m.ownerOnly(man) {
		cfg.ForwardAuth = &caddy.ForwardAuthConfig{
			Upstream:    m.brainUpstream,
			VerifyPath:  profile.ForwardAuthVerifyPath,
			CopyHeaders: identityHeaders,
			LoginURL:    profile.HostedLoginURL(m.boxID),
		}
		if man != nil {
			cfg.PublicPaths = man.Access.PublicPaths
		}
	}
	return cfg
}

// identityHeaders are the request headers the brain vouches for on an allowed
// forward-auth request, and the same set scrubbed from every inbound request so
// a caller can never forge them (ENVIRONMENT.md # Per-app owner-only access).
var identityHeaders = []string{"X-Moose-User", "X-Moose-User-Id"}

// tryLockInstance takes the per-instance lock only when it is free. ok is
// false when another lifecycle path holds it; the caller skips the instance.
func (m *Manager) tryLockInstance(id string) (unlock func(), ok bool) {
	m.locksMu.Lock()
	lk, found := m.instLocks[id]
	if !found {
		lk = &sync.Mutex{}
		m.instLocks[id] = lk
	}
	m.locksMu.Unlock()
	if !lk.TryLock() {
		return nil, false
	}
	return lk.Unlock, true
}

// lockInstance acquires the per-instance lock (creating it on first use) and
// returns the unlock func. Callers `defer unlock()`. See instLocks.
func (m *Manager) lockInstance(id string) func() {
	m.locksMu.Lock()
	lk, ok := m.instLocks[id]
	if !ok {
		lk = &sync.Mutex{}
		m.instLocks[id] = lk
	}
	m.locksMu.Unlock()
	lk.Lock()
	return lk.Unlock
}

// SetAdmitter overrides the default compose admitter (admission.Check). Tests
// use admission.CheckStructure to skip `docker compose config -q`.
func (m *Manager) SetAdmitter(a Admitter) { m.admit = a }

// SetHealthTiming overrides the default 120s wait / 2s poll cadence. Tests use
// short timings to keep scenarios fast.
func (m *Manager) SetHealthTiming(wait, poll time.Duration) {
	m.healthWait, m.healthPoll = wait, poll
}

// EnsureIngress creates the shared ingress network and the Caddy server block.
// Called once at brain startup. Best-effort: dev runs without Docker/Caddy
// should still let the API come up.
func (m *Manager) EnsureIngress(ctx context.Context) {
	if err := m.docker.NetworkCreate(ctx, ingressNetwork, false); err != nil {
		slog.Warn("ensure ingress network", "err", err)
	}
	if err := m.caddy.EnsureServer(ctx); err != nil {
		slog.Warn("ensure caddy server (routes will retry)", "err", err)
	}
}

// EnsureControlPlane brings up the control-plane stack (Caddy + moose-ui) from
// the compose project staged at dir, on every brain startup (CONTROL_PLANE.md #
// Caddy is moose substrate). It is the production path: the containerized brain
// reconciles Caddy + the dashboard UI the same way it reconciles app containers,
// reaching Docker only through the host-agent-seeded socket-proxy. dir is empty
// in dev (the brain runs natively, Caddy is a standalone dev container and the
// UI is Vite) — callers skip this entirely then. compose up -d is idempotent, so
// a stack that is already up converges to a no-op.
//
// STARTUP-ONLY, AND IT MUST STAY THAT WAY. Do not call this on a timer, from a
// retry loop, or from a watchdog. host-agent's control-plane update runs compose
// on this SAME project (UPDATES.md # 3 step 3c), and two compose runs on one
// project interleave the rename dance compose does to recreate a service: they
// collide on the backup container name and can leave the box with no moose-ui
// container at all. That is a real failure, seen on a booted box, not a
// theoretical one (docs/progress/cloud-update-boot-proof.md). The updater avoids
// it by starting the brain LAST, so its compose runs while no brain exists — but
// a UI-only update still runs compose with the brain up, so that ordering is
// only safe while the brain touches the project exactly once, in its own first
// seconds. Making this periodic brings the collision back in a shape the
// ordering does not fix; it would need a real lock between the two actors.
func (m *Manager) EnsureControlPlane(ctx context.Context, dir string) error {
	out, err := m.docker.ControlPlaneUp(ctx, dir, controlPlaneProject)
	if err != nil {
		return fmt.Errorf("control-plane compose up: %w\n%s", err, out)
	}
	slog.Info("control-plane stack up", "dir", dir, "project", controlPlaneProject)
	return nil
}

func (m *Manager) instanceDir(id string) string {
	return filepath.Join(m.stateDir, "instances", id)
}

// Owner identifies the user an instance is installed for. Username is the
// trailing label in a personal instance's `<slug>--<user>` slug; UserID is the
// stable owner reference persisted on the row.
type Owner struct {
	UserID   string
	Username string
}

// CatalogApp is one catalog app's install payload: the parsed manifest and the
// verbatim compose, loaded together and carried as ONE value from validation
// through to the install transaction.
//
// It exists because those two documents are now two separate fetches (#434), and
// an install reads them twice — once in the request, to validate the folder,
// mail and config elections against the manifest, and once in the async job that
// runs the transaction. Loading twice means the job can install a payload the
// request never validated: an app republished between the two reads could drop a
// folder the elections still name, add a required config field the request never
// asked for, or pair one publication's manifest with another's compose. Loading
// once and passing the pair down closes that window.
type CatalogApp struct {
	Manifest *manifest.Manifest
	Compose  []byte
}

// LoadCatalogApp fetches an app's install payload. Call it ONCE per install, in
// the request, and hand the result to Install — see CatalogApp on why.
func (m *Manager) LoadCatalogApp(ctx context.Context, manifestID string) (CatalogApp, error) {
	man, composeBytes, err := m.catalog.Load(ctx, manifestID)
	if err != nil {
		return CatalogApp{}, err
	}
	return CatalogApp{Manifest: man, Compose: composeBytes}, nil
}

// Install runs the install transaction for an already-loaded catalog (Door-1)
// app. It takes the payload rather than an id so the manifest it installs is
// byte-for-byte the one the caller validated the elections against.
//
// aiBindings are the AI slots the API filled from the installer's accounts
// (INSTALL_SETUP.md # 5). The values they resolved to are already in config;
// the bindings are stored so a later edit knows which account fills which slot.
func (m *Manager) Install(ctx context.Context, app CatalogApp, owner Owner, scope string, mounts []FolderMount, mailProviderID string, config []store.InstanceConfig, aiBindings []store.AIBinding, progress func(step string)) (store.Instance, error) {
	return m.install(ctx, app.Manifest, app.Compose, owner, scope, mounts, mailProviderID, config, aiBindings, progress)
}

// CustomSpec is a user-pasted (Door-2) app: a raw compose plus the bits the
// brain can't infer — the elected permission set (DASHBOARD.md # Permissions),
// which the API layer resolves from the form (or the Edit-as-YAML overlay)
// before it reaches here.
type CustomSpec struct {
	Name        string
	Compose     string
	MainService string // optional if the compose has exactly one service
	MainPort    int
	Permissions manifest.Permissions
}

// InstallCustom synthesizes a manifest from a pasted compose (APP_MANIFEST.md #
// Custom container — synthetic manifest) and installs it through the same
// transaction as catalog apps. The synthetic manifest carries the admin-elected
// permissions verbatim, so the folder grants it declares drive the same
// isolation/bind machinery a store app uses.
func (m *Manager) InstallCustom(ctx context.Context, spec CustomSpec, owner Owner, scope string, progress func(step string)) (store.Instance, error) {
	man, composeBytes, err := manifest.Synthesize(spec.Name, []byte(spec.Compose), spec.MainService, spec.MainPort, spec.Permissions)
	if err != nil {
		return store.Instance{}, err
	}
	// Door-2 pastes have no config: block (APP_MANIFEST.md # D4) — pass nil.
	return m.install(ctx, man, composeBytes, owner, scope, customMounts(man.Permissions.Folders, scope), "", nil, nil, progress)
}

// customMounts resolves a Door-2 manifest's folder grants into FolderMounts.
// Unlike the catalog path, where the installer elects each folder's source per
// folder (internal/api resolveElections), a Door-2 paste has no per-folder
// election UI: the source follows the install scope — a personal install reads
// the owner's `~/<Folder>/`, a household install the shared tree. The grant's
// admin-typed `target` is the in-container destination the bind lands at.
func customMounts(folders []manifest.Folder, scope string) []FolderMount {
	src := sourceShared
	if scope == store.ScopePersonal {
		src = sourcePersonal
	}
	mounts := make([]FolderMount, len(folders))
	for i, f := range folders {
		mounts[i] = FolderMount{Folder: f.Folder, Source: src, Target: f.Target}
	}
	return mounts
}

// install is the shared transaction both doors converge on (APP_MANIFEST.md #
// one model, two doors): a manifest + verbatim compose pair, whether loaded
// from the catalog or synthesized from a pasted compose.
// prepareFolderSources makes each folder source in mounts ready before the
// app binds it. Install calls it for every folder, and an update for each
// folder bind that is new (#633). owner is the app's owner, for a personal
// source.
func (m *Manager) prepareFolderSources(ctx context.Context, id string, owner Owner, iso isolation, mounts []FolderMount) error {
	// Prepare each elected PERSONAL folder source so the app can write user
	// content into it. A docker-created bind source is root:root (the same
	// daemon behavior as the private bind dirs of the app), so a folder that does not
	// exist yet, such as ~/Documents on a new account or the pick-subfolder
	// ~/Documents/Notebooks for Jupyter, would land root-owned, and the
	// cap_drop:ALL container, running as the owner UID, could not write it.
	//
	// host-agent does this, not the brain (#519). The brain runs in a container
	// that does not mount /home, so a MkdirAll + chown here made the folder in
	// the container's own filesystem and never on the host. Mounting /home into
	// the brain would give the LAN-facing brain every user's private files; a
	// narrow named op keeps home access in host-agent, where
	// BRAIN_HOST_PROTOCOL.md already puts it. host-agent creates each missing
	// level owned by the owner, sets the owner of the last level, and never
	// follows a symlink. Under the fake host-agent (make dev) it creates the
	// folder in the operator's own home. SHARED sources are prepared below, by
	// a different rule.
	madeNow := map[string]bool{}
	for _, mt := range mounts {
		if mt.Source != sourcePersonal {
			continue
		}
		rel := mt.relPath()
		madeTop, err := m.host.PrepareUserFolder(ctx, owner.Username, rel)
		if err != nil {
			return fmt.Errorf("prepare folder source %q: %w", iso.hostSource(mt), err)
		}
		// A new top-level folder gets its row once host-agent has made it, so
		// the user can choose it again (STORAGE.md # Folders made through
		// moose). The row stays if the install fails later: the folder is
		// the user's now, like any other folder in their home. This is the
		// reverse of "brain commits first" on purpose: the row only means
		// "moose made this folder", so it is written once the folder exists.
		if mt.NewFolder {
			top, _, _ := strings.Cut(rel, "/")
			if madeTop {
				madeNow[top] = true
			}
			// The API refused a name that was already in the home before the
			// install started (#658). A folder that appeared since, made by
			// hand, is refused here, and gets no row: only a folder moose made
			// may be given to an app (APP_ISOLATION.md # User content). Two
			// folders of one install under the same new name are fine: the
			// first one made it.
			if !madeNow[top] {
				return fmt.Errorf("%w: %q", ErrFolderAlreadyThere, top)
			}
			if err := m.store.AddMadeFolder(owner.UserID, top); err != nil {
				return fmt.Errorf("record the new folder %q: %w", top, err)
			}
			slog.Info("folder made through moose", "instance_id", id, "user_id", owner.UserID, "dir", top)
		}
	}

	// Prepare each elected SHARED folder source (#156). Unlike a personal source,
	// owned by the runtime UID so that MkdirAll + chown is enough, the household
	// shared tree is root:moose-shared, mode 02770 setgid (STORAGE.md # user
	// content): the brain creates the elected <Folder>[/<subfolder>] beneath the
	// shared root, owning each NEW dir to the moose-shared group with the setgid
	// bit, never chowning to a runtime UID and never re-owning a pre-existing
	// parent. The moose-app container reaches it through its moose-shared
	// group_add (writeOverride), with no per-UID ownership. Writing under the shared
	// tree needs root, so this runs only under the production brain (euid 0); the
	// unprivileged native dev brain can't create the shared tree, so household
	// shared-folder apps are out of the inner loop: skip with a warning, leaving
	// dev behavior unchanged (APP_ISOLATION.md # User content).
	for _, mt := range mounts {
		if mt.Source != sourceShared {
			continue
		}
		src := iso.hostSource(mt)
		if os.Geteuid() != 0 {
			slog.Warn("shared folder source prep skipped under unprivileged brain (out-of-inner-loop, #156)",
				"instance_id", id, "src", src)
			continue
		}
		if err := prepareSharedSource(iso.sharedBase, src, iso.sharedGID); err != nil {
			return fmt.Errorf("prepare shared source %q: %w", src, err)
		}
	}
	return nil
}

// ErrNoGPU is the `gpu: true` install capacity refusal (APP_ISOLATION.md #
// GPU): the manifest requires a GPU and the host reports none. Raised before
// the instance row, any Docker work, or the override exist — nothing to roll
// back — and surfaced as the failed install job's message. Unlike
// resources.recommended this is a hard gate, not advice: without the device
// the app's core function cannot run, so there is no "proceed anyway".
var ErrNoGPU = errors.New("this app needs a GPU, and no usable GPU was detected on this box")

func (m *Manager) install(ctx context.Context, man *manifest.Manifest, composeBytes []byte, owner Owner, scope string, mounts []FolderMount, mailProviderID string, config []store.InstanceConfig, aiBindings []store.AIBinding, progress func(step string)) (store.Instance, error) {
	step := func(s string) {
		if progress != nil {
			progress(s)
		}
	}
	// At most maxHeavyOps installs and updates run at once.
	release, err := m.acquireHeavy(ctx)
	if err != nil {
		return store.Instance{}, err
	}
	defer release()

	// personal_only and hosted_only (placement.go): the API refuses first and
	// the install plan says so; this is the backstop, before any state.
	if err := placementAllowed(man, scope, m.placementProfile()); err != nil {
		return store.Instance{}, err
	}

	// A mail-provider election is only meaningful for an app that declares
	// mail support — the API validates this against the install plan, so this
	// is the transaction owner's backstop, checked before any state is written.
	if mailProviderID != "" && man.Mail == nil {
		return store.Instance{}, fmt.Errorf("app %q does not declare mail support", man.ID)
	}

	// An app that recommends more memory or CPU cores than the box has is
	// refused here, before any state is written (#599). It is the backstop for
	// the store page and the install plan, which already say so.
	if err := m.checkInstallFit(ctx, man); err != nil {
		return store.Instance{}, err
	}

	// A config field may target a non-main compose service (APP_MANIFEST.md # D4);
	// verify each named service exists before any state is written. The manifest
	// validator can't check this (it has no compose), so this is the transaction
	// owner's backstop, fail-fast like the GPU/mail gates above.
	if err := validateConfigServices(man, composeBytes); err != nil {
		return store.Instance{}, err
	}

	// 1-2. Manifest validated by the caller; admit the compose + the manifest's
	// isolation declarations. Admission runs for BOTH doors and writes no state
	// on rejection (APP_LIFECYCLE.md # admission policy). CheckManifest is pure,
	// so it doesn't go through the Admitter seam (which exists only to skip the
	// docker-CLI syntax pass in tests).
	step("admitting_compose")
	if err := m.admit(ctx, composeBytes); err != nil {
		return store.Instance{}, err
	}
	if err := admission.CheckManifest(man); err != nil {
		return store.Instance{}, err
	}
	if err := admission.CheckManifestCompose(man, composeBytes); err != nil {
		return store.Instance{}, err
	}

	// 2b. GPU capacity gate (APP_ISOLATION.md # GPU). One Pattern A probe
	// answers both install-time questions: presence — refused right here,
	// before the instance row and any Docker work, never a late `docker
	// compose up` failure on a half-built instance — and the render GID the
	// override stanza group_adds in step 7. A host error is a real fault, not
	// a silent CPU fallback: the brain can't tell "no GPU" from "host
	// unreachable", and silently dropping the permission is what this gate
	// exists to prevent.
	var gpu protocol.SystemGPU
	if man.Permissions.GPU {
		step("checking_gpu")
		g, err := m.host.SystemGPU(ctx)
		if err != nil {
			return store.Instance{}, fmt.Errorf("query host GPU capability: %w", err)
		}
		if !g.Present {
			return store.Instance{}, ErrNoGPU
		}
		// A present GPU must carry a real render group: the protocol contract is
		// render_gid is 0 only when present is false (protocol.SystemGPU). A
		// present:true / render_gid:0 report is a malformed host answer — fail
		// it as a host fault here rather than group_add GID 0 (the root group)
		// onto the cap_drop:ALL container in writeOverride.
		if g.RenderGID <= 0 {
			return store.Instance{}, fmt.Errorf("host reported a GPU with no render group (render_gid=%d)", g.RenderGID)
		}
		gpu = g
	}

	// 2c. User-namespace tier (APP_ISOLATION.md # User-namespace tiers). Read
	// the remap from host-agent and check that Docker agrees, then pick the
	// tier from the manifest's grants. Refused here, before any state: an
	// install while the two disagree, and a root_setup or image_user app on a
	// daemon with no remap. The same read gives the well-known identities a
	// folder app needs.
	wk, remapBase, err := m.hostIdentity(ctx)
	if err != nil {
		return store.Instance{}, err
	}
	tier, err := pickTier(man, remapBase)
	if err != nil {
		return store.Instance{}, err
	}

	// 3. Allocate slug, write SQLite row (state: installing). Household instances
	// take the bare slug; personal instances take `<slug>--<user>`
	// (DASHBOARD.md # instance naming).
	step("allocating_slug")
	slug, err := m.allocateSlug(man, scope, owner.Username)
	if err != nil {
		return store.Instance{}, err
	}
	id := newInstanceID(man.ID)
	inst := store.Instance{
		ID: id, ManifestID: man.ID, Name: man.Name, Slug: slug,
		Version: man.Version, State: "installing",
		OwnerUserID: owner.UserID, Scope: scope,
		Exposure: m.defaultExposure(), UsernsTier: tier, CreatedAt: time.Now(),
	}
	if err := m.store.Create(inst); err != nil {
		return store.Instance{}, fmt.Errorf("write instance row: %w", err)
	}
	m.emitState(inst, "absent")

	// issuedKey is the id of the moose AI key this install asked for, so a
	// rollback can revoke it.
	var issuedKey string

	// From here, failures roll back.
	rollback := func(cause error) (store.Instance, error) {
		slog.Warn("install failed, rolling back",
			"instance_id", id, "manifest_id", man.ID, "err", cause)
		if issuedKey != "" && m.managed != nil {
			m.managed.RevokeKey(context.Background(), issuedKey)
		}
		_ = m.teardown(context.Background(), inst, true)
		// Drop any managed-service db/role provisioned before the failure, while
		// the grant rows still exist (Delete cascades them away). Empty for a
		// rollback that fires before step 5c.
		if grants, err := m.store.GetServiceGrants(id); err == nil && len(grants) > 0 {
			m.dropServiceGrants(context.Background(), id, grants)
		}
		// Return any allocated app-service identity to the host's band, read
		// back from the row before Delete erases it. Zero for a rollback that
		// fires before step 6 (or for any non-service_user instance).
		if row, err := m.store.Get(id); err == nil && row.ServiceUID != 0 {
			m.releaseServiceIdentity(context.Background(), id, row.ServiceUID)
		}
		_ = m.store.Delete(id)
		return store.Instance{}, cause
	}

	// 4. Create instance dir tree (manifest + compose verbatim, data/).
	step("writing_instance_dir")
	if err := m.writeInstanceDir(id, man, composeBytes); err != nil {
		return rollback(fmt.Errorf("instance dir: %w", err))
	}

	// 5. Pull images, resolve digests, verify against the catalog promise
	// (Door-1) or TOFU (Door-2), and persist (APP_LIFECYCLE.md # image digest
	// pinning). Runs before the override is written so we generate it once
	// with `image: name@sha256:…` pins rather than write-then-rewrite.
	step("resolving_digests")
	pins, err := resolveImages(ctx, m.docker, man, composeBytes, m.offlineInstall)
	if err != nil {
		return rollback(fmt.Errorf("resolve digests: %w", err))
	}
	if err := m.store.SetInstanceImages(id, toInstanceImages(pins)); err != nil {
		return rollback(fmt.Errorf("persist digests: %w", err))
	}

	// 5b. Generate the manifest's declared per-app secrets once and persist them
	// (SERVICE_PROVISIONING.md # Env-var injection). Generated before the .env is
	// written so writeEnv can re-emit them from the store; persisting (not just
	// writing .env) is what keeps a token-signing secret stable if the instance
	// dir is later regenerated. Folderless/Door-2 manifests declare none.
	step("generating_secrets")
	secrets, err := generateSecrets(man.Secrets)
	if err != nil {
		return rollback(fmt.Errorf("generate secrets: %w", err))
	}
	if err := m.store.SetInstanceSecrets(id, secrets); err != nil {
		return rollback(fmt.Errorf("persist secrets: %w", err))
	}

	// 5b'. Persist the user-supplied config values (APP_MANIFEST.md # D4) before
	// the override is written, so writeOverride stamps each one under its own
	// app_env into the target service's environment. The API validated them
	// against the manifest. On a later rollback the instance Delete cascades them
	// away. Door-2 / config-less apps pass none.
	// A binding to the box-level moose account has no key until now: the key is
	// asked for per instance, and the instance exists since step 3.
	config, aiBindings, mooseKey, err := m.bindManagedAtInstall(ctx, id, man, config, aiBindings)
	if err != nil {
		return rollback(err)
	}
	if mooseKey != nil {
		issuedKey = mooseKey.KeyID
	}
	if err := m.store.SetInstanceConfig(id, config); err != nil {
		return rollback(fmt.Errorf("persist config: %w", err))
	}
	if mooseKey != nil {
		if err := m.store.PutInferenceKey(managedKeyRow(id, *mooseKey)); err != nil {
			return rollback(fmt.Errorf("persist inference key: %w", err))
		}
	}

	// 5c. Provision the manifest's declared managed services (Postgres in v1):
	// ensure the shared instance is running and create a per-app database+role in
	// it (SERVICE_PROVISIONING.md # Provisioning protocol). Persisted before the
	// override+env so writeOverride can attach the app to the service network and
	// writeEnv can re-emit the credentials as MOOSE_SERVICE_<NAME>_*. On a later
	// rollback the created db/role is dropped (rollback reads grants from store).
	step("provisioning_services")
	// A new Valkey grant holds its database number in moveNames until the
	// grant is in the store (allocateValkeyDB).
	defer m.releaseMoveNames(id)
	grants, err := m.provisionServices(ctx, id, man.ID, man.Services, remapBase)
	if err != nil {
		return rollback(fmt.Errorf("provision services: %w", err))
	}
	if err := m.store.SetServiceGrants(id, grants); err != nil {
		m.dropServiceGrants(context.Background(), id, grants)
		return rollback(fmt.Errorf("persist service grants: %w", err))
	}

	// 5d. Bind the elected outgoing-mail provider before writeEnv reads it
	// (SERVICE_PROVISIONING.md # BYO outgoing mail). The FK catches a provider
	// deleted between the API's validation and here; rollback's instance
	// Delete cascades the binding away. No election ⇒ no row ⇒ no MOOSE_MAIL_*.
	if mailProviderID != "" {
		step("binding_mail_provider")
		if err := m.store.SetInstanceMailBinding(id, mailProviderID); err != nil {
			return rollback(fmt.Errorf("bind mail provider: %w", err))
		}
	}

	// 5e. Record which AI account fills which slot (INSTALL_SETUP.md # 5). The
	// resolved values were persisted with the config above; this row is what a
	// later edit or key change reads. The FK catches an account deleted between
	// the API's validation and here, and rollback's instance Delete cascades the
	// rows away.
	if len(aiBindings) > 0 {
		step("binding_ai_accounts")
		if err := m.store.SetInstanceAIBindings(id, aiBindings); err != nil {
			return rollback(fmt.Errorf("bind ai accounts: %w", err))
		}
	}

	// 6. Resolve the per-instance isolation (container identity + folder binds).
	// EVERY instance runs as a resolved UID/GID via the compose `user:` field,
	// because a cap_drop:ALL container has no CAP_DAC_OVERRIDE and can only write
	// its private ./data bind when it runs as that dir's owner (APP_ISOLATION.md
	// # User content). Folder apps run as the owner's UID/GID (personal) or the
	// shared moose-app identity (household) and additionally bind use-case
	// folders. Folderless apps (and Door-2 custom apps) run as the brain's own
	// effective UID/GID — the owner of the ./data dir writeInstanceDir just
	// created (root under the production brain; the dev user under the native
	// inner-loop brain, so the bind stays writable there too) — unless the
	// manifest declares service_user: true, which swaps in a dedicated
	// host-allocated identity (APP_ISOLATION.md # Runtime identity & data
	// ownership).
	iso := isolation{uid: os.Geteuid(), gid: os.Getegid(), gpu: gpu, sharedBase: m.sharedRoot, tier: tier, remapBase: remapBase}
	if man.Permissions.FolderApp() {
		iso.sharedGID, iso.mounts = wk.MooseSharedGID, mounts
		if scope == store.ScopeHousehold {
			iso.uid, iso.gid = wk.MooseAppUID, wk.MooseAppGID
		} else {
			rh, err := m.host.ResolveHome(ctx, owner.Username)
			if errors.Is(err, hostclient.ErrUnknownUser) {
				// The owner was deleted between the install-plan call and the
				// commit — a terminal install error, not a retryable host fault.
				return rollback(fmt.Errorf("owner account %q no longer exists", owner.Username))
			}
			if err != nil {
				return rollback(fmt.Errorf("resolve owner home: %w", err))
			}
			iso.uid, iso.gid, iso.home = rh.UID, rh.GID, rh.HomePath
		}
	} else if man.ServiceUser {
		// Folderless app that writes its data as a non-root user: allocate a
		// dedicated identity from the host's app-service band and persist it on
		// the instance row — stable for the life of the instance (recreations
		// reuse the row + override; nothing re-allocates), released at
		// uninstall. Persisted before the chown/override so every later failure
		// path can read it back for release.
		alloc, err := m.host.AllocateAppServiceIdentity(ctx, id)
		if err != nil {
			return rollback(fmt.Errorf("allocate app-service identity: %w", err))
		}
		if err := m.store.SetServiceIdentity(id, alloc.UID, alloc.GID); err != nil {
			// The row never carried the allocation, so rollback can't see it —
			// release directly (mirrors the service-grants persist-failure path).
			m.releaseServiceIdentity(context.Background(), id, alloc.UID)
			return rollback(fmt.Errorf("persist app-service identity: %w", err))
		}
		inst.ServiceUID, inst.ServiceGID = alloc.UID, alloc.GID
		iso.uid, iso.gid = alloc.UID, alloc.GID
	} else if tier == store.UsernsTierImage {
		// Folderless app that runs as its image's own user (image_user: true):
		// read each service's user from the image pulled in step 5, so its
		// bind dirs get the right owner below. The override pins no user:.
		// A user the brain cannot resolve refuses the install here, and the
		// rollback removes the row and what step 5 did.
		ids, err := m.resolveImageUsers(ctx, id, pins)
		if err != nil {
			return rollback(err)
		}
		iso.imageIDs = ids
	}

	// Create + align ownership of every *private* bind dir the app declares so
	// the cap_drop:ALL container can write its own state. Docker creates a
	// missing bind source as root:root, so any declared `./…` dir the brain
	// doesn't prepare is unwritable to the non-root runtime UID (#147) — this
	// covers not just the top-level ./data but every relative bind (./data/media,
	// ./config, …). No-op chown when the runtime UID already owns the dir
	// (default folderless apps run as the brain's euid, which created it). Under
	// the production brain (euid 0) a chown failure is a real fault; under the
	// unprivileged native dev brain it cannot chown to a host-agent-assigned UID
	// it does not own — folder or service_user identities alike — so that case is
	// downgraded to a warning (default folderless apps, the common dev path,
	// resolve to the brain's own euid and are unaffected). Absolute use-case
	// folder binds are excluded by construction — they're user-owned and managed
	// by the election logic, never re-chowned here.
	//
	// On a remapped daemon the owner follows the tier (APP_ISOLATION.md # Data
	// ownership follows the tier): base+uid for the default tier, where the
	// container runs as uid inside, and base for the caps tier, the
	// container's own root. In the image tier each service's dirs go to base
	// plus its image user's ids. The host tier keeps the real ids.
	if err := m.prepareBindDirs(id, composeBytes, iso); err != nil {
		return rollback(err)
	}

	if err := m.prepareFolderSources(ctx, id, owner, iso, iso.mounts); err != nil {
		return rollback(err)
	}

	// 7. Generate override (with pins + isolation + any resource policy) + .env.
	step("generating_override")
	lim, limErr := m.store.GetResourceLimits(id)
	if limErr != nil {
		return rollback(fmt.Errorf("get resource limits: %w", limErr))
	}
	if err := m.writeOverride(id, man, composeBytes, pins, iso, lim); err != nil {
		return rollback(fmt.Errorf("override: %w", err))
	}
	if err := m.writeEnv(id, slug, iso, man.Mail); err != nil {
		return rollback(fmt.Errorf("env: %w", err))
	}
	// Pin each folder source by inode and write compose.pins.yml, so the up
	// below binds the pin, not the real path (#604).
	if err := m.refreshFolderPins(ctx, id, owner.Username); err != nil {
		return rollback(err)
	}

	// 8. Create per-app network.
	step("creating_network")
	appNet := "moose-app-" + id
	if err := m.docker.NetworkCreate(ctx, appNet, !man.Permissions.Internet); err != nil {
		return rollback(fmt.Errorf("create network: %w", err))
	}
	m.connectCaddy(ctx, id)

	// 9. Publish mDNS + register the Caddy route pointing at a splash page, so
	// the hostname is reachable immediately (APP_LIFECYCLE.md # register early,
	// with a splash) instead of returning connection-refused for ~120s.
	//
	// On hosted there is no LAN and no Avahi: the route host is the public
	// "<slug>.<box-id>.onmoose.io" and nothing is multicast (ENVIRONMENT.md #
	// Networking & discovery). On appliance the published name is authoritative:
	// Publish may return a box-qualified collision-fallback ("<slug>-<box>.local")
	// that differs from the primary "<slug>.local", so the Caddy route and the
	// displayed URL must follow pub.Name. We reconstruct the primary name only if
	// publish failed, so the route still exists (host-header routing keeps working
	// even when mDNS resolution doesn't).
	host := slug + protocol.AppHostSuffix
	if m.hosted() {
		host = profile.HostedAppHost(m.boxID, slug)
	} else {
		step("publishing_mdns")
		pub, err := m.host.Publish(ctx, slug)
		if err != nil {
			slog.Warn("mDNS publish failed (continuing)",
				"instance_id", id, "slug", slug, "err", err)
		} else {
			host = pub.Name
			if err := m.store.SetMDNSName(id, pub.Name); err != nil {
				slog.Warn("mDNS name persist failed (continuing)",
					"instance_id", id, "name", pub.Name, "err", err)
			}
			inst.MDNSName = pub.Name
		}
	}
	step("registering_route")
	if err := m.caddy.AddSplashRoute(ctx, id, host, man.Name, "starting"); err != nil {
		slog.Warn("caddy splash route failed (continuing)",
			"instance_id", id, "host", host, "err", err)
	}

	// 10. docker compose up -d, bounded by the health-wait budget. A buggy app
	// whose completion gate never completes makes `compose up -d` block forever
	// (#92); the timeout turns that into a clean install failure + rollback
	// instead of a wedged brain, independent of the layer-1 job detection.
	step("compose_up")
	upCtx, cancelUp := context.WithTimeout(ctx, m.healthWait)
	out, upErr := m.docker.ComposeUp(upCtx, m.instanceDir(id), "moose-"+id)
	cancelUp()
	if upErr != nil {
		return rollback(fmt.Errorf("compose up: %w\n%s", upErr, out))
	}

	// 11. Wait for main_service healthy. Failures here do NOT roll back: the
	// instance dir is kept for inspection and the route flips to a "failed"
	// splash (APP_LIFECYCLE.md install transaction, steps 10-11 failure).
	step("waiting_healthy")
	if err := m.waitHealthy(ctx, id, man.MainService, m.healthWait); err != nil {
		_ = m.caddy.AddSplashRoute(ctx, id, host, man.Name, "failed")
		_ = m.store.SetState(id, "failed")
		inst.State = "failed"
		m.emitState(inst, "installing")
		slog.Warn("main_service not healthy",
			"instance_id", id, "service", man.MainService, "err", err)
		return store.Instance{}, fmt.Errorf("%s did not become healthy: %w", man.Name, err)
	}

	// 12. Flip the Caddy upstream from splash to the real container.
	step("flipping_route")
	upstream := fmt.Sprintf("moose-%s-%s:%d", id, man.MainService, man.MainPort)
	if err := m.caddy.AddRoute(ctx, m.buildRouteConfig(inst, man, host, upstream)); err != nil {
		slog.Warn("caddy upstream flip failed (continuing)",
			"instance_id", id, "host", host, "upstream", upstream, "err", err)
	}

	// 13. Mark running.
	if err := m.store.SetState(id, "running"); err != nil {
		return rollback(err)
	}
	inst.State = "running"
	m.emitState(inst, "installing")
	// Hosted serves apps over HTTPS at the wildcard host; appliance is HTTP on
	// ".local" (ENVIRONMENT.md # Networking & discovery). host already carries the
	// right host for the scheme, so only the scheme itself differs.
	url := "http://" + host
	if m.hosted() {
		url = profile.HostedAppURL(m.boxID, slug)
	}
	m.bus.Publish(events.AppInstalled, map[string]any{
		"instance_id": id, "name": man.Name, "slug": slug, "url": url,
	})
	slog.Info("app installed",
		"instance_id", id, "name", man.Name, "url", url, "upstream", upstream, "tier", tier)
	return inst, nil
}

const healthWaitTimeout = 120 * time.Second

// waitHealthy blocks until the instance's main_service container is ready or
// the timeout elapses. "Ready" = container Running and, if it declares a Docker
// healthcheck, health status "healthy". Containers without a healthcheck are
// ready as soon as they're Running (APP_LIFECYCLE.md default-120s wait).
func (m *Manager) waitHealthy(ctx context.Context, id, mainService string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var last string
	for {
		running, health, err := m.docker.Inspect(ctx, id, mainService)
		if err == nil {
			last = health
			if running && (health == "none" || health == "healthy") {
				return nil
			}
			if health == "unhealthy" {
				return fmt.Errorf("container reported unhealthy")
			}
		} else {
			last = err.Error()
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s (last: %s)", timeout, last)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(m.healthPoll):
		}
	}
}

// Uninstall tears down an instance (APP_LIFECYCLE.md: compose down -v, remove
// route + mDNS, rm instance dir). Skeleton always deletes data.
func (m *Manager) Uninstall(ctx context.Context, id string) error {
	// Before the lock: a publish holds it, and one that only builds must stop.
	if inst, err := m.store.Get(id); err == nil && inst.Built() {
		m.dropDeploys(id)
	}
	defer m.lockInstance(id)()
	inst, err := m.store.Get(id)
	if err != nil {
		return err
	}
	// Capture the pinned images before Delete cascades the instance_images rows
	// away; the reclaim runs after the row is gone (best-effort, never fatal).
	images, err := m.store.GetInstanceImages(id)
	if err != nil {
		slog.Warn("uninstall: read pinned images for reclaim", "instance_id", id, "err", err)
	}
	// The previous generation an update kept goes too (#631).
	prevImages, err := m.store.GetInstancePrevImages(id)
	if err != nil {
		slog.Warn("uninstall: read previous image pins for reclaim", "instance_id", id, "err", err)
	}
	images = append(images, prevImages...)
	// Same for managed-service grants: capture before the cascade so the per-app
	// database+role can be dropped after the app's containers are down
	// (SERVICE_PROVISIONING.md # At app uninstall). The shared service instance is
	// left running — grace-shutdown is deferred (NEXT.md).
	grants, err := m.store.GetServiceGrants(id)
	if err != nil {
		slog.Warn("uninstall: read service grants for drop", "instance_id", id, "err", err)
	}
	// And the old databases an update moved off, kept for the rollback by
	// hand (#635).
	retired, err := m.store.GetRetiredServiceGrants(id)
	if err != nil {
		slog.Warn("uninstall: read retired service grants for drop", "instance_id", id, "err", err)
	}
	for _, r := range retired {
		grants = append(grants, r.ServiceGrant)
	}
	// Hold the Valkey database numbers until they are emptied: once the rows
	// are gone, an install could take a number before its FLUSHDB runs.
	m.holdValkeyDBs(id, grants)
	defer m.releaseMoveNames(id)
	// The inference key, read before Delete cascades its row away.
	managedKey, keyErr := m.store.GetInferenceKey(id)
	if keyErr != nil && !errors.Is(keyErr, store.ErrNotFound) {
		// Going on would delete the row and leave the key live with nobody to
		// revoke it, so the uninstall stops before it changes anything.
		return fmt.Errorf("read the app's AI key before uninstalling: %w", keyErr)
	}
	_ = m.store.SetState(id, "uninstalling")
	m.emitState(inst, inst.State)
	if err := m.teardown(ctx, inst, true); err != nil {
		return err
	}
	if err := m.store.Delete(id); err != nil {
		return err
	}
	if managedKey.KeyID != "" && m.managed != nil {
		m.managed.RevokeKey(ctx, managedKey.KeyID)
	}
	m.dropServiceGrants(ctx, id, grants)
	// Return the instance's allocated app-service identity to the host's band
	// (captured in inst before the row was deleted; zero for non-service_user
	// instances). After teardown, so no container is still running as the UID.
	if inst.ServiceUID != 0 {
		m.releaseServiceIdentity(ctx, id, inst.ServiceUID)
	}
	m.bus.Publish(events.AppUninstalled, map[string]any{"instance_id": id})
	slog.Info("app uninstalled", "instance_id", id, "name", inst.Name)
	m.reclaimImages(ctx, id, images)
	return nil
}

// ErrNotRunning / ErrNotStartable are returned by Stop/Start when the instance
// is not in the state the transition requires. The API maps them to 409 so the
// UI can tell "illegal transition" apart from a missing app (404) or a host
// fault (500). State guards are the only place lifecycle discriminates a
// conflict, so these are the only conflict sentinels. ErrNoMailSupport is
// RebindMail's parallel: binding a provider to an app whose manifest has no
// mail block, mapped to 422. ErrNoGPU (the install capacity refusal, declared
// at the gate) is the one non-conflict sentinel declared elsewhere.
var (
	ErrNotRunning    = errors.New("app is not running")
	ErrNotStartable  = errors.New("app is not stopped or failed")
	ErrNoMailSupport = errors.New("app does not declare mail support")
)

// Stop halts an instance's containers without removing them
// (APP_LIFECYCLE.md # stop, start, uninstall): `docker compose stop`, never
// `down` — data, network, Caddy route, and mDNS all stay in place. The Caddy
// route flips to the "stopped" splash so the hostname serves a styled page
// instead of a connection error. Legal only from `running`.
func (m *Manager) Stop(ctx context.Context, id string) error {
	defer m.lockInstance(id)()
	inst, err := m.store.Get(id)
	if err != nil {
		return err
	}
	if inst.State != "running" {
		return fmt.Errorf("%w (state=%s)", ErrNotRunning, inst.State)
	}
	// Commit desired state FIRST (brain-commits-first, same as Start). If
	// ComposeStop then fails, the row already reads `stopped`, so the reconcile
	// pass sees "stopped but containers up" and retries the stop — converging on
	// the user's intent. The reverse order (stop, then write) would leave a
	// `running` row on a write failure, and reconcile would *restart* the
	// containers, silently undoing the stop.
	if err := m.store.SetState(id, "stopped"); err != nil {
		return fmt.Errorf("set state stopped: %w", err)
	}
	inst.State = "stopped"
	if out, err := m.docker.ComposeStop(ctx, m.instanceDir(id), "moose-"+id); err != nil {
		return fmt.Errorf("compose stop: %w\n%s", err, out)
	}
	// Best-effort splash flip — the route already exists; a failure here leaves
	// the real upstream pointing at now-stopped containers (which Caddy will fail
	// to reach), so it's degraded UX, not a reason to fail the stop.
	host := m.routeHost(inst)
	man, err := m.loadInstanceManifest(id)
	appName := inst.Name
	if err == nil {
		appName = man.Name
	}
	if err := m.caddy.AddSplashRoute(ctx, id, host, appName, "stopped"); err != nil {
		slog.Warn("stop: caddy splash flip failed (continuing)",
			"instance_id", id, "host", host, "err", err)
	}
	m.emitState(inst, "running")
	slog.Info("app stopped", "instance_id", id, "name", inst.Name)
	return nil
}

// Start brings a stopped instance back up (APP_LIFECYCLE.md # stop, start,
// uninstall). It uses `docker compose up -d` rather than `compose start` — the
// same op the reconcile pass uses — so dependency ordering and one-shot
// completion-gate jobs (#92) behave exactly as on install, and the op is
// idempotent. Legal from `stopped` or `failed`: the same path is the click-to-
// retry recovery for a failed instance (#154), since a retry is just a Start —
// `compose up -d` + waitHealthy + Caddy flip + the #153 mDNS re-publish — that
// lands in `running` on success and back in `failed` (via startFailed) if the
// app still won't come healthy.
//
// State is written to `running` BEFORE the docker op (brain-commits-first): a
// crash mid-start leaves a `running` row the reconcile pass finishes, the same
// recovery path a reboot takes. The Caddy route flips to the "starting" splash,
// then to the real upstream once main_service is healthy.
//
// A person's Start also gives the app a fresh hour of automatic restarts: the
// count the brain gave up at is reset (#620, HEALTH.md # Automatic restart).
func (m *Manager) Start(ctx context.Context, id string) error {
	defer m.lockInstance(id)()
	inst, err := m.store.Get(id)
	if err != nil {
		return err
	}
	if inst.State != "stopped" && inst.State != "failed" && inst.State != "update_failed" || inst.Unpublished() {
		return fmt.Errorf("%w (state=%s)", ErrNotStartable, inst.State)
	}
	// An update whose rollback failed left its record: finish the rollback
	// first, so the retry starts the old version on its old data (update.go).
	if inst.State == "update_failed" {
		if err := m.finishRollback(ctx, inst); err != nil {
			return err
		}
		// A rollback by hand changes the version and the name (#634).
		if inst, err = m.store.Get(id); err != nil {
			return err
		}
		inst.State = "update_failed"
	}
	if inst.AutoRestarts > 0 || !inst.LastAutoRestart.IsZero() {
		if err := m.store.ResetInstanceAutoRestarts(id, true); err != nil {
			return fmt.Errorf("reset automatic restarts: %w", err)
		}
		inst.AutoRestarts = 0
		inst.LastAutoRestart = time.Time{}
	}
	return m.startLocked(ctx, inst, inst.State)
}

// startLocked is Start's work, after the caller took the per-instance lock
// and checked the state: Start, and Restart once it has stopped the app.
func (m *Manager) startLocked(ctx context.Context, inst store.Instance, prevState string) error {
	id := inst.ID
	man, err := m.loadInstanceManifest(id)
	if err != nil {
		return fmt.Errorf("load manifest: %w", err)
	}
	// Re-assert the mDNS name, not just the Caddy route (#153). Start is a
	// recovery path: the name may be dark — the host-agent restarted and lost its
	// process-local Avahi entry groups, or the prior install/start failed before
	// publishing — in which case re-asserting Caddy alone (as Start used to) left
	// <slug>.local unresolvable until the next brain reboot's reconcile pass.
	// Publish up-front, like install's step 9 and unlike a passive routeHost
	// lookup, so the name resolves to the "starting" splash immediately and the
	// same host keys the splash, the final upstream, and any failed-splash flip.
	// Keeping the name announced throughout Start matches the lifecycle model
	// (Stop deliberately keeps the name pointing at its splash); the publish is
	// idempotent, so re-running it on every Start is a host-side no-op.
	host, _ := m.publishHost(ctx, inst)

	// Commit desired state first, then flip the route to the starting splash so
	// the hostname stops serving the "stopped" page the moment the user acts.
	// An automatic restart's row already reads running: no write, so no write
	// that can fail after its compose stop and leave the app down.
	if inst.State != "running" {
		if err := m.store.SetState(id, "running"); err != nil {
			return fmt.Errorf("set state running: %w", err)
		}
		inst.State = "running"
	}
	if err := m.caddy.AddSplashRoute(ctx, id, host, man.Name, "starting"); err != nil {
		slog.Warn("start: caddy splash flip failed (continuing)",
			"instance_id", id, "host", host, "err", err)
	}

	// Two serial budgets, matching the install transaction (steps 10-11): the
	// `up -d` is bounded by healthWait so a never-completing completion gate (#92)
	// fails cleanly instead of wedging, then waitHealthy spends a fresh healthWait
	// on the health poll. Worst-case wall time is therefore ~2×healthWait — the
	// same as install, deliberately so the two paths behave identically.
	upCtx, cancelUp := context.WithTimeout(ctx, m.healthWait)
	out, upErr := m.composeUpInstance(upCtx, id, pullRetryDelays)
	cancelUp()
	if upErr != nil {
		// A swapped folder source is the person's to fix, so show the plain
		// reason instead of a compose prefix (#604).
		var refusal *folderRefusal
		if errors.As(upErr, &refusal) {
			return m.startFailed(ctx, inst, host, man.Name, refusal)
		}
		return m.startFailed(ctx, inst, host, man.Name, fmt.Errorf("compose up: %w\n%s", upErr, out))
	}
	// This ComposeUp applied whatever the override/.env currently hold, so it
	// also satisfies any recreate owed by a prior failed config/mail edit (#268)
	// — clear the marker rather than leaving it for reconcile to redundantly
	// retry against an already-converged container.
	m.clearPendingRecreate(inst)
	// Caddy keeps its app networks across a stop, but it may have been
	// recreated since, which drops them.
	m.connectCaddy(ctx, id)
	if err := m.waitHealthy(ctx, id, man.MainService, m.healthWait); err != nil {
		return m.startFailed(ctx, inst, host, man.Name, fmt.Errorf("%s did not become healthy: %w", man.Name, err))
	}

	// Healthy — flip the splash to the real container.
	upstream := fmt.Sprintf("moose-%s-%s:%d", id, man.MainService, man.MainPort)
	if err := m.caddy.AddRoute(ctx, m.buildRouteConfig(inst, man, host, upstream)); err != nil {
		slog.Warn("start: caddy upstream flip failed (continuing)",
			"instance_id", id, "host", host, "upstream", upstream, "err", err)
	}
	m.emitState(inst, prevState)
	slog.Info("app started", "instance_id", id, "name", inst.Name, "upstream", upstream)
	return nil
}

// ErrBusy is returned by BeginRestart when another lifecycle operation holds
// the instance (an install's last steps, a stop, a start, an uninstall, a
// config or mail edit). The automatic restart (#598) skips the app then: it
// never runs into an operation the user started.
var ErrBusy = errors.New("app has a lifecycle operation in flight")

// ErrAutoRestartOff is returned by BeginRestart when the app's owner turned
// the automatic restart off (#598). It is read under the app's lock from the
// fresh row, so a switch flipped during a slow health tick still holds.
var ErrAutoRestartOff = errors.New("automatic restart is off for this app")

// BeginRestart starts an automatic restart of a running app (#598,
// APP_LIFECYCLE.md # Automatic restart). It takes the per-instance lock only
// if it is free (ErrBusy otherwise) and checks the app is running
// (ErrNotRunning otherwise), both before it returns, so the caller knows at
// once whether a restart will happen. The returned run does the work and
// releases the lock; the caller must call it exactly once, usually on its own
// goroutine, since it can take as long as a start.
//
// The work is a manual Stop then Start, under one lock: `compose stop`, then
// the same steps Start runs (mDNS re-publish, the starting splash, `compose up
// -d`, Caddy's networks, the health wait, the flip to the real upstream), so
// the route, limits and env are applied the same way. The one difference is
// that the row stays `running` the whole time, so a brain that dies halfway
// leaves an app the reconcile pass brings back up, never one it keeps stopped.
// A start that does not come healthy lands in `failed`, as with Start.
//
// Once the checks pass, the restart is counted in the app's row, begun at at,
// before the work runs (#620): the count is what makes the brain give up, so
// it must survive a brain that dies halfway. A failed write refuses the
// restart. It also returns the row as it read it under the lock, before the
// count: a person may have reset the count since the caller read it.
func (m *Manager) BeginRestart(id string, at time.Time) (run func(context.Context) error, row store.Instance, err error) {
	unlock, ok := m.tryLockInstance(id)
	if !ok {
		return nil, store.Instance{}, ErrBusy
	}
	inst, err := m.store.Get(id)
	if err != nil {
		unlock()
		return nil, store.Instance{}, err
	}
	if inst.State != "running" {
		unlock()
		return nil, store.Instance{}, fmt.Errorf("%w (state=%s)", ErrNotRunning, inst.State)
	}
	if inst.AutoRestartOff {
		unlock()
		return nil, store.Instance{}, ErrAutoRestartOff
	}
	if err := m.store.RecordInstanceAutoRestart(id, at); err != nil {
		unlock()
		return nil, store.Instance{}, fmt.Errorf("count the automatic restart: %w", err)
	}
	return func(ctx context.Context) error {
		defer unlock()
		// The start needs the manifest. Read it before the stop, so a
		// failure here leaves the app running, not stopped with nothing to
		// start it.
		if _, err := m.loadInstanceManifest(id); err != nil {
			return fmt.Errorf("load manifest: %w", err)
		}
		if out, err := m.docker.ComposeStop(ctx, m.instanceDir(id), "moose-"+id); err != nil {
			return fmt.Errorf("compose stop: %w\n%s", err, out)
		}
		slog.Info("app stopped for an automatic restart", "instance_id", id, "name", inst.Name)
		return m.startLocked(ctx, inst, "running")
	}, inst, nil
}

// SetExposure flips an app between public and owner-only (restricted) access and
// re-applies its Caddy route so the change takes effect immediately (#306, the
// backend for #307's per-app Only-me / Public toggle). Desired state: the
// exposure is persisted first, then the running route is rebuilt from it through
// the same central builder install and reconcile use. A stopped/failed app has
// only a splash route (no upstream to gate), so persisting the column is enough —
// its next Start picks up the new exposure. Owner-only in v1 is enforced by the
// forward-auth verify endpoint (#305), not here; this just chooses the gate.
func (m *Manager) SetExposure(ctx context.Context, instanceID, exposure string) error {
	unlock := m.lockInstance(instanceID)
	defer unlock()

	inst, err := m.store.Get(instanceID)
	if err != nil {
		return err
	}
	man, err := m.loadInstanceManifest(instanceID)
	if err != nil {
		return err
	}
	if exposure == store.ExposurePublic && m.ownerOnly(man) {
		return ErrExposureLocked
	}
	if err := m.store.SetInstanceExposure(instanceID, exposure); err != nil {
		return err
	}
	inst.Exposure = exposure
	slog.Info("app exposure set", "instance_id", instanceID, "slug", inst.Slug, "exposure", exposure)
	if inst.State != "running" {
		return nil
	}
	host, _ := m.publishHost(ctx, inst)
	upstream := fmt.Sprintf("moose-%s-%s:%d", inst.ID, man.MainService, man.MainPort)
	return m.caddy.AddRoute(ctx, m.buildRouteConfig(inst, man, host, upstream))
}

// startFailed parks a start that came up but never went healthy in the same
// `failed` state install uses (APP_LIFECYCLE.md install transaction, steps
// 10-11 failure): instance dir kept for inspection, route flipped to the
// "failed" splash. The containers are left up — Docker keeps retrying — so the
// app can recover without a manual start.
func (m *Manager) startFailed(ctx context.Context, inst store.Instance, host, appName string, cause error) error {
	// Both flips are best-effort but must leave a trace — a silent failure here
	// strands the route on the "starting" splash (wrong page, no log) or leaves
	// the row at `running` while the app is down (reconcile retries, but the
	// operator gets no signal). Mirror the warn-and-continue pattern in Stop.
	if err := m.caddy.AddSplashRoute(ctx, inst.ID, host, appName, "failed"); err != nil {
		slog.Warn("startFailed: caddy splash flip failed", "instance_id", inst.ID, "host", host, "err", err)
	}
	if err := m.store.SetState(inst.ID, "failed"); err != nil {
		slog.Warn("startFailed: set state failed (row stays running; reconcile will retry)",
			"instance_id", inst.ID, "err", err)
	}
	inst.State = "failed"
	m.emitState(inst, "running")
	slog.Warn("app start failed", "instance_id", inst.ID, "name", inst.Name, "err", cause)
	return cause
}

// routeHost is the hostname an instance's Caddy route is keyed on. On hosted it
// is the public "<slug>.<box-id>.onmoose.io" (no mDNS, no collision fallback).
// On appliance it is the published mDNS name when we have one (it may be the
// box-qualified collision fallback), else the reconstructed primary
// `<slug>.local`. Mirrors the fallback chain in install + reassertRouting so the
// three never disagree. Used by the passive callers (Stop) that flip the splash
// without re-announcing the name; re-assertion paths (Start, reconcile) use
// publishHost instead.
func (m *Manager) routeHost(inst store.Instance) string {
	if m.hosted() {
		return m.hostOf(inst)
	}
	if inst.MDNSName != "" {
		return inst.MDNSName
	}
	return inst.Slug + protocol.AppHostSuffix
}

// hostOf is an app's public host on hosted. A store app is on the box's own
// domain, and a built app on the app domain (#727, APP_HOSTING.md # Public URLs
// and the app domain).
func (m *Manager) hostOf(inst store.Instance) string {
	if inst.Built() {
		return profile.BuiltAppHost(m.appDomain, m.boxID, inst.Slug)
	}
	return profile.HostedAppHost(m.boxID, inst.Slug)
}

// publishHost re-asserts the instance's mDNS name via host-agent and returns the
// hostname its Caddy route should key on, plus whether the Avahi publish
// succeeded. The published name is authoritative — Publish may return a
// box-qualified collision fallback ("<slug>-<box>.local") that differs from the
// primary "<slug>.local" — so a changed name is persisted. On publish failure it
// falls back to the stored name, then the reconstructed primary, so the route
// always exists even when mDNS resolution is down. Idempotent: re-publishing an
// already-announced name is a host-side no-op, which is what lets Start and the
// reconcile pass both call it freely. Shared by reassertRouting (reconcile) and
// Start so Caddy, Avahi, and the stored MDNSName never disagree.
func (m *Manager) publishHost(ctx context.Context, inst store.Instance) (string, bool) {
	// Hosted has no LAN and no Avahi (host-agent is the slim build): the route
	// host is the public "<slug>.<box-id>.onmoose.io" and nothing is
	// multicast. Report avahiOK=true — there is no mDNS leg that could fail.
	if m.hosted() {
		return m.hostOf(inst), true
	}
	host := inst.MDNSName
	avahiOK := true
	if pub, err := m.host.Publish(ctx, inst.Slug); err != nil {
		slog.Warn("mDNS publish failed (continuing)",
			"instance_id", inst.ID, "slug", inst.Slug, "err", err)
		avahiOK = false
	} else {
		host = pub.Name
		if pub.Name != inst.MDNSName {
			if err := m.store.SetMDNSName(inst.ID, pub.Name); err != nil {
				slog.Warn("mDNS name persist failed (continuing)",
					"instance_id", inst.ID, "name", pub.Name, "err", err)
			}
		}
	}
	if host == "" {
		host = inst.Slug + protocol.AppHostSuffix
	}
	return host, avahiOK
}

// prepareBindDirs creates every private bind dir of the compose and gives it
// the owner the instance's isolation calls for (install step 6, and the
// update). See the comment at its call in install for why.
func (m *Manager) prepareBindDirs(id string, composeBytes []byte, iso isolation) error {
	dirsBySvc, err := bindDirsByService(composeBytes)
	if err != nil {
		return fmt.Errorf("parse compose volumes: %w", err)
	}
	owners, err := iso.bindDirOwners(dirsBySvc)
	if err != nil {
		return fmt.Errorf("bind dir owner: %w", err)
	}
	relDirs := make([]string, 0, len(owners))
	for rel := range owners {
		relDirs = append(relDirs, rel)
	}
	sort.Strings(relDirs)
	for _, rel := range relDirs {
		ownUID, ownGID := owners[rel].uid, owners[rel].gid
		dir := filepath.Join(m.instanceDir(id), filepath.FromSlash(rel))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create bind dir %q: %w", rel, err)
		}
		if err := m.chown(dir, ownUID, ownGID); err != nil {
			if os.Geteuid() == 0 {
				return fmt.Errorf("chown bind dir %q: %w", rel, err)
			}
			slog.Warn("bind dir chown skipped under unprivileged brain",
				"instance_id", id, "dir", rel, "uid", ownUID, "gid", ownGID, "err", err)
		}
	}
	return nil
}

// releaseServiceIdentity returns an allocated app-service identity to the
// host's band. Best-effort like dropServiceGrants: a failed release leaks one
// band slot (the host-side moose-svc account stays for manual cleanup) and is
// logged, but never blocks an uninstall or rollback.
func (m *Manager) releaseServiceIdentity(ctx context.Context, id string, uid int) {
	if err := m.host.ReleaseAppServiceIdentity(ctx, uid); err != nil {
		slog.Warn("release app-service identity", "instance_id", id, "uid", uid, "err", err)
		return
	}
	slog.Info("released app-service identity", "instance_id", id, "uid", uid)
}

// reclaimImages removes the just-uninstalled instance's pinned images from the
// local Docker store, skipping any image another installed instance still
// references (APP_LIFECYCLE.md # stop, start, uninstall). Call AFTER the
// instance row is deleted, so "still referenced" is simply every remaining
// instance_images row. Best-effort: a held image (rmi refused) is logged, never
// fatal. Periodic / update-orphaned image GC is out of scope (NEXT.md #
// Container image cleanup).
func (m *Manager) reclaimImages(ctx context.Context, instanceID string, images []store.InstanceImage) {
	if len(images) == 0 {
		return
	}
	inUse, err := m.inUseImageRefs()
	if err != nil {
		slog.Warn("reclaim images: list in-use refs", "instance_id", instanceID, "err", err)
		return
	}
	done := map[string]bool{}
	for _, img := range images {
		ref := storedRef(img)
		// A built image has a tag for each deploy that made it, and Docker does
		// not remove an image by its ID while it has two. So the deploy's own
		// tag goes, and the image with its last one.
		if isBuiltTag(img.Image) && !inUse[img.Image] {
			if err := m.docker.RemoveImage(ctx, img.Image); err == nil {
				slog.Info("reclaimed image", "instance_id", instanceID, "image", img.Image)
				continue
			}
			// No tag yet, or a container still uses it: by its ID below.
		}
		if inUse[ref] || done[ref] {
			continue
		}
		done[ref] = true
		if err := m.docker.RemoveImage(ctx, ref); err != nil {
			slog.Warn("reclaim images: rmi", "instance_id", instanceID, "image", ref, "err", err)
			continue
		}
		slog.Info("reclaimed image", "instance_id", instanceID, "image", ref)
	}
}

// isBuiltTag reports whether an image name is one moose gave to an app it built.
func isBuiltTag(image string) bool { return strings.HasPrefix(image, builtTagPrefix) }

// inUseImageRefs is the set of pinned `repo@sha256:…` references held by all
// currently-installed instances, current and previous generation: the "don't
// remove" guard for reclaimImages.
func (m *Manager) inUseImageRefs() (map[string]bool, error) {
	insts, err := m.store.List()
	if err != nil {
		return nil, err
	}
	refs := map[string]bool{}
	for _, inst := range insts {
		imgs, err := m.store.GetInstanceImages(inst.ID)
		if err != nil {
			return nil, err
		}
		// The previous generation an update keeps is still in use: a rollback
		// puts it back (APP_LIFECYCLE.md # update + rollback).
		prev, err := m.store.GetInstancePrevImages(inst.ID)
		if err != nil {
			return nil, err
		}
		for _, img := range append(imgs, prev...) {
			refs[storedRef(img)] = true
			if isBuiltTag(img.Image) {
				refs[img.Image] = true
			}
		}
	}
	return refs, nil
}

// teardown reverses the resources install creates. Each step is best-effort so
// a partial install can always be cleaned up.
func (m *Manager) teardown(ctx context.Context, inst store.Instance, removeDir bool) error {
	// Caddy leaves the app network first. Docker does not remove a network a
	// container is still on, and Caddy is the one container compose down does
	// not take off it.
	m.disconnectCaddy(ctx, inst.ID)
	if _, err := os.Stat(m.composeFile(inst.ID)); err == nil {
		if out, err := m.docker.ComposeDown(ctx, m.instanceDir(inst.ID), "moose-"+inst.ID); err != nil {
			slog.Warn("teardown: compose down",
				"instance_id", inst.ID, "err", err, "output", out)
		}
	}
	// `down -v` removes only the volumes the current files name. A version that
	// was taken back can have left more.
	if inst.Built() {
		if err := m.docker.RemoveVolumes(ctx, inst.ID); err != nil {
			slog.Warn("teardown: remove the app's volumes", "instance_id", inst.ID, "err", err)
		}
	}
	if err := m.caddy.RemoveRoute(ctx, inst.ID); err != nil {
		slog.Warn("teardown: caddy remove route", "instance_id", inst.ID, "err", err)
	}
	if err := m.host.Unpublish(ctx, inst.Slug); err != nil {
		slog.Warn("teardown: mDNS unpublish", "slug", inst.Slug, "err", err)
	}
	_ = m.docker.NetworkRemove(ctx, "moose-app-"+inst.ID)
	if removeDir {
		_ = os.RemoveAll(m.instanceDir(inst.ID))
	}
	return nil
}

// recreateRunning applies an env-restamping edit (config or mail) to a running
// instance with `compose up -d` and reconciles its pending-recreate marker so a
// failed recreate self-heals. The brain has already committed the new
// override/.env (brain commits first; AGENTS.md # Load-bearing decisions): on a
// ComposeUp failure the instance is marked pending so the reconcile pass retries
// the recreate against the committed state, and on success the marker is cleared.
// This is what converges a container left on stale env by a failed edit (#268).
func (m *Manager) recreateRunning(ctx context.Context, inst store.Instance) error {
	upCtx, cancel := context.WithTimeout(ctx, m.healthWait)
	defer cancel()
	if out, err := m.composeUpInstance(upCtx, inst.ID, pullRetryDelays); err != nil {
		if !inst.PendingRecreate {
			if serr := m.store.SetInstancePendingRecreate(inst.ID, true); serr != nil {
				slog.Warn("mark pending recreate", "instance_id", inst.ID, "err", serr)
			}
		}
		return fmt.Errorf("compose up: %w\n%s", err, out)
	}
	m.clearPendingRecreate(inst)
	return nil
}

// clearPendingRecreate clears an instance's owed-recreate marker after a
// successful compose up has brought its container to the committed override/.env
// (#268). A no-op when the marker is already clear, so it never writes needlessly.
func (m *Manager) clearPendingRecreate(inst store.Instance) {
	if !inst.PendingRecreate {
		return
	}
	if err := m.store.SetInstancePendingRecreate(inst.ID, false); err != nil {
		slog.Warn("clear pending recreate", "instance_id", inst.ID, "err", err)
	}
}

// WaitDocker blocks until Docker answers the brain, or ctx is done. The brain
// reaches Docker only through the socket proxy, and after a reboot Docker
// starts the proxy and the brain together from their restart policy, so the
// brain can be up a moment before the proxy answers. The startup reconcile runs
// once, and it is what puts the app routes back after EnsureIngress reset them,
// so it must not run into that moment (#540). It probes with the docker ps
// Reconcile uses to list what runs, and returns the last error if ctx ends first.
func (m *Manager) WaitDocker(ctx context.Context, poll time.Duration) error {
	for {
		_, err := m.docker.PSManaged(ctx)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("docker not ready: %w", err)
		case <-time.After(poll):
		}
	}
}

// Reconcile is the brain-startup pass (APP_LIFECYCLE.md # reconciliation is
// imperative, with a startup pass). It walks SQLite (desired state), compares
// against Docker (actual state), and converges:
//   - running but no containers  -> compose up -d
//   - stopped but containers up  -> compose stop
//   - orphan containers (labeled, no SQLite row) -> tear down
//
// For every running instance it also re-asserts the Caddy route + mDNS, which
// is what fixes "brain restart drops routes" (EnsureServer resets the route
// list at startup, then this re-adds them). Idempotent: safe to run repeatedly.
//
// An interrupted update (an `updating` row) is put back to the old version
// first (recoverUpdates), and an update_failed row gets its "failed" splash.
// Interrupted installing/uninstalling states (crash mid-transaction) are left
// for the install-transaction rollback and a future dangerous-op-aware pass.
func (m *Manager) Reconcile(ctx context.Context) error {
	// Re-assert the shared managed-service instances first, so an app drifted to
	// "no containers" comes back up against a live database.
	m.reconcileServices(ctx)

	// An update the brain did not finish (it stopped in the middle) is put
	// back to the old version first, so the passes below see a running or an
	// update_failed row, never an updating one (update.go).
	m.recoverUpdates(ctx)

	desired, err := m.store.List()
	if err != nil {
		return fmt.Errorf("reconcile: list desired: %w", err)
	}
	actual, err := m.docker.PSManaged(ctx)
	if err != nil {
		return fmt.Errorf("reconcile: list actual: %w", err)
	}

	seen := map[string]bool{}
	var avahiTotal, avahiOK, avahiFail int
	var splashes []store.Instance // stopped and failed, written after the loop
	for _, inst := range desired {
		seen[inst.ID] = true
		// A built app with no working version yet has nothing to bring back.
		// The deploy worker goes on with it (RunDeploys).
		if inst.Unpublished() {
			continue
		}
		// An app installed before #608 is still on moose-ingress. Move it off
		// before anything below runs compose up on its override.
		if inst.State == "running" || inst.State == "stopped" || inst.State == "failed" || inst.State == "update_failed" {
			if _, err := m.migrateOffIngress(ctx, inst.ID); err != nil {
				slog.Warn("reconcile: move app off the control-plane network",
					"instance_id", inst.ID, "err", err)
			}
		}
		// A pin the boot restorer could not restore means Docker may have
		// started the container against an empty pin path. Try the up again:
		// it pins the source and recreates the container, so a folder that is
		// good again comes back without the person doing anything. A source
		// that is still bad refuses here, before the running path below leaves
		// the app alone because its containers are up.
		if inst.State == "running" {
			if failure, ok := readPinFailure(m.instanceDir(inst.ID)); ok {
				// Docker may have started the container before the pin existed,
				// and the pins file names the same path, so compose sees no
				// config change and would leave the empty mount in place. Stop
				// first, so the up recreates the container on the restored
				// mount.
				stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), splashBudget)
				out, err := m.docker.ComposeStop(stopCtx, m.instanceDir(inst.ID), "moose-"+inst.ID)
				cancel()
				if err != nil {
					slog.Warn("reconcile: stop before retrying a pin failure",
						"instance_id", inst.ID, "err", err, "output", out)
				} else {
					// The containers are down now. If the up below fails for
					// another reason, the running path then sees no containers
					// and brings the app up again (network included), instead
					// of trusting the list read before the stop.
					actual[inst.ID] = false
				}
				if out, err := m.composeUpInstance(ctx, inst.ID, nil); err == nil {
					actual[inst.ID] = true
				} else {
					var refusal *folderRefusal
					if errors.As(err, &refusal) {
						m.reconcileFolderRefusal(ctx, inst, refusal)
						inst.State = "failed"
						splashes = append(splashes, inst)
						continue
					}
					slog.Warn("reconcile: compose up after a pin failure",
						"instance_id", inst.ID, "err", err, "output", out, "path", failure.Path)
				}
			}
		}
		switch inst.State {
		case "running":
			if !actual[inst.ID] {
				// Patch in the current resource-limit policy before bringing a
				// drifted instance up, so the recreated container is bounded. This
				// path always runs ComposeUp below regardless of whether the file
				// changed, so it self-retries and needs no restore-on-failure.
				if _, _, err := m.reapplyResourceLimits(inst.ID); err != nil {
					slog.Warn("reconcile: re-apply resource limits",
						"instance_id", inst.ID, "err", err)
				}
				// Re-create the per-app network if it was removed while the brain
				// was down. The override declares it external, so compose up fails
				// without it. NetworkCreate treats "already exists" as success.
				man, manErr := m.loadInstanceManifest(inst.ID)
				if manErr != nil {
					slog.Warn("reconcile: load manifest, skipping drifted instance",
						"instance_id", inst.ID, "err", manErr)
					continue
				}
				appNet := "moose-app-" + inst.ID
				if err := m.docker.NetworkCreate(ctx, appNet, !man.Permissions.Internet); err != nil {
					slog.Warn("reconcile: ensure app network",
						"instance_id", inst.ID, "err", err)
					continue
				}
				slog.Info("reconcile: starting drifted instance",
					"instance_id", inst.ID, "reason", "no containers")
				if out, err := m.composeUpInstance(ctx, inst.ID, nil); err != nil {
					var refusal *folderRefusal
					if errors.As(err, &refusal) {
						m.reconcileFolderRefusal(ctx, inst, refusal)
						inst.State = "failed"
						splashes = append(splashes, inst)
						continue
					}
					slog.Warn("reconcile: compose up",
						"instance_id", inst.ID, "err", err, "output", out)
					continue
				}
				// The instance is up against the current override/.env now, so any
				// env recreate owed by a failed config/mail edit is satisfied (#268).
				m.clearPendingRecreate(inst)
			} else {
				// Containers already up: recreate the app when its resource-limit
				// policy drifted OR an env-restamping edit (config/mail) committed
				// the override/.env but its follow-up compose up failed, stranding
				// the container on stale env (#268). Either way one `compose up -d`
				// converges it — env is read at container-create — so a policy
				// change and a stranded edit both apply here without a reinstall
				// (ENVIRONMENT.md # Per-instance resource limits).
				changed, restore, err := m.reapplyResourceLimits(inst.ID)
				if err != nil {
					slog.Warn("reconcile: re-apply resource limits",
						"instance_id", inst.ID, "err", err)
				}
				if changed || inst.PendingRecreate {
					slog.Info("reconcile: recreating drifted running instance",
						"instance_id", inst.ID,
						"resource_drift", changed, "pending_recreate", inst.PendingRecreate)
					if out, err := m.composeUpInstance(ctx, inst.ID, nil); err != nil {
						var refusal *folderRefusal
						if errors.As(err, &refusal) {
							m.reconcileFolderRefusal(ctx, inst, refusal)
							inst.State = "failed"
							splashes = append(splashes, inst)
							continue
						}
						slog.Warn("reconcile: compose up",
							"instance_id", inst.ID, "err", err, "output", out)
						// ComposeUp failed. Rewind any resource-stanza patch so the
						// next reconcile re-detects it instead of treating the
						// patched-but-unapplied file as converged; the pending marker
						// stays set so the env recreate is retried too.
						if restore != nil {
							if rerr := restore(); rerr != nil {
								slog.Warn("reconcile: restore override after failed re-apply",
									"instance_id", inst.ID, "err", rerr)
							}
						}
						continue
					}
					m.clearPendingRecreate(inst)
				}
			}
			// Re-assert Caddy + mDNS. Track Avahi replay outcome for the
			// startup summary log (covers both "brain restart while host-agent
			// was running" and "both restart together" cases).
			avahiTotal++
			if ok := m.reassertRouting(ctx, inst); ok {
				avahiOK++
			} else {
				avahiFail++
			}
		case "stopped":
			if actual[inst.ID] {
				slog.Info("reconcile: stopping drifted instance",
					"instance_id", inst.ID, "reason", "containers up but state=stopped")
				if out, err := m.docker.ComposeStop(ctx, m.instanceDir(inst.ID), "moose-"+inst.ID); err != nil {
					slog.Warn("reconcile: compose stop",
						"instance_id", inst.ID, "err", err, "output", out)
				}
			}
			splashes = append(splashes, inst)
		case "failed", "update_failed":
			splashes = append(splashes, inst)
		}
	}
	// Splashes go last (#520). The whole pass runs under one startup deadline,
	// and a slow Caddy makes each route write cost time. A running app's route
	// and its compose up matter more than a stopped app's splash, so they must
	// not wait behind them. They get their own short budget, cut loose from the
	// caller's deadline: if the work above used it up, the splashes still get
	// a try instead of failing at once on an expired context.
	if len(splashes) > 0 {
		splashCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), splashBudget)
		for _, inst := range splashes {
			m.reassertSplash(splashCtx, inst)
		}
		cancel()
	}
	if avahiTotal > 0 {
		slog.Info("avahi replay", "total", avahiTotal, "ok", avahiOK, "failed", avahiFail)
	}

	for id := range actual {
		if !seen[id] {
			slog.Info("reconcile: tearing down orphan",
				"instance_id", id, "reason", "no SQLite row")
			m.teardownOrphan(ctx, id)
		}
	}
	// The control-plane compose up just before this pass may have recreated
	// Caddy, which drops every app network it was on.
	m.EnsureCaddyNetworks(ctx)
	return nil
}

// connectCaddy attaches Caddy to an app's own network, where the route
// upstream (the main service's moose-<id>-<service> alias) lives. A failure is
// logged and not returned: the route still serves its splash, and
// EnsureCaddyNetworks tries again on the next health-poll tick.
func (m *Manager) connectCaddy(ctx context.Context, id string) {
	if err := m.docker.NetworkConnect(ctx, "moose-app-"+id, caddyContainer); err != nil {
		slog.Warn("connect caddy to the app network (retried on the next health tick)",
			"instance_id", id, "err", err)
	}
}

// disconnectCaddy takes Caddy off an app's own network before the network is
// removed. Best-effort, like the rest of teardown.
func (m *Manager) disconnectCaddy(ctx context.Context, id string) {
	if err := m.docker.NetworkDisconnect(ctx, "moose-app-"+id, caddyContainer); err != nil {
		slog.Warn("teardown: disconnect caddy from the app network", "instance_id", id, "err", err)
	}
}

// EnsureCaddyNetworks puts Caddy back on the network of every running app it
// is not on. A Caddy restart keeps its networks, but a recreate drops them, and
// every app then answers 502. host-agent can recreate Caddy during a
// control-plane update while the brain keeps running (UPDATES.md # 8). So this
// runs after the startup reconcile and on every health-poll tick (#608).
//
// It reads Caddy's networks with one docker inspect and connects only what is
// missing. It never runs compose: the brain touches the control-plane project
// once, at startup (# EnsureControlPlane). An instance whose lock is held is
// skipped, because the install, start or uninstall holding it handles Caddy's
// network itself, and connecting during an uninstall would stop the network
// from being removed.
func (m *Manager) EnsureCaddyNetworks(ctx context.Context) {
	insts, err := m.store.List()
	if err != nil {
		slog.Warn("caddy networks: list instances", "err", err)
		return
	}
	var running []string
	for _, inst := range insts {
		if inst.State == "running" {
			running = append(running, inst.ID)
		}
	}
	off := map[string]bool{}
	defer func() {
		m.caddyNetMu.Lock()
		m.caddyOff = off
		m.caddyNetMu.Unlock()
	}()
	if len(running) == 0 {
		return
	}
	have, err := m.docker.ContainerNetworks(ctx, caddyContainer)
	if err != nil {
		slog.Warn("caddy networks: read the networks caddy is on", "err", err)
		// Unknown: keep what the last pass found.
		m.caddyNetMu.Lock()
		off = m.caddyOff
		m.caddyNetMu.Unlock()
		return
	}
	for _, id := range running {
		if have["moose-app-"+id] {
			continue
		}
		unlock, ok := m.tryLockInstance(id)
		if !ok {
			// The operation holding the app handles Caddy's network itself.
			// Until a pass sees Caddy on it, the app counts as off.
			off[id] = true
			continue
		}
		// Read the state again under the lock: the app may have been stopped
		// or uninstalled since the list above.
		if inst, err := m.store.Get(id); err == nil && inst.State == "running" {
			slog.Info("caddy networks: reconnecting caddy to an app network", "instance_id", id)
			if err := m.docker.NetworkConnect(ctx, "moose-app-"+id, caddyContainer); err != nil {
				slog.Warn("connect caddy to the app network (retried on the next health tick)",
					"instance_id", id, "err", err)
				off[id] = true
			}
		}
		unlock()
	}
}

// CaddyOffNetwork reports whether the last EnsureCaddyNetworks pass left
// Caddy off this running app's network: the connect failed, or the app was
// held by an operation. Caddy then cannot reach the app, so its route answers
// 502 whatever the app does, and the app-unresponsive probe must not read
// that as the app failing (#613): a route written again after a Caddy
// recreate would otherwise make a healthy app look down, and in time restart
// it (#598).
func (m *Manager) CaddyOffNetwork(id string) bool {
	m.caddyNetMu.Lock()
	defer m.caddyNetMu.Unlock()
	return m.caddyOff[id]
}

// RestoreRoutes writes the Caddy route of each app again, after Caddy lost
// its config while the brain runs (#613): a recreate starts Caddy from the
// staged caddy.json, with no app route. It writes what the startup pass
// writes: the app route of a running app and the splash of a stopped or
// failed one. Each write also writes the app's copy in the probe server.
// Unlike the startup pass it does not publish mDNS (Caddy losing its config
// does not touch Avahi) and runs no compose.
//
// only names the apps to write; nil means every app. It returns the apps it
// could not write, for the caller to pass back on the next health tick:
//   - an app whose lock is held. The install, start, stop, restart or edit
//     holding it may have written its route before the recreate and not
//     write it again, so the route is written once the lock is free;
//   - an app being installed or uninstalled. The install writes its own route
//     at its end, but may have done so before the recreate; once the row is
//     running or failed the route is written here. An app that is gone drops
//     out;
//   - an app whose route write failed.
//
// The lock is held for the write, so it never races the operation that
// writes the same route. err is set only when the app list could not be read.
func (m *Manager) RestoreRoutes(ctx context.Context, only map[string]bool) (owed map[string]bool, err error) {
	insts, err := m.store.List()
	if err != nil {
		return nil, fmt.Errorf("restore routes: list instances: %w", err)
	}
	owed = map[string]bool{}
	written := 0
	for _, inst := range insts {
		if only != nil && !only[inst.ID] {
			continue
		}
		if m.restoreRoute(ctx, inst.ID) {
			written++
		} else {
			owed[inst.ID] = true
		}
	}
	if written > 0 || only == nil {
		slog.Info("caddy: app routes written again", "count", written, "owed", len(owed))
	}
	return owed, nil
}

// restoreRoute is one app's part of RestoreRoutes. It reports whether the app
// needs nothing more: its route was written, or it has no route to write.
func (m *Manager) restoreRoute(ctx context.Context, id string) bool {
	unlock, ok := m.tryLockInstance(id)
	if !ok {
		return false
	}
	defer unlock()
	inst, err := m.store.Get(id)
	if errors.Is(err, store.ErrNotFound) {
		return true
	}
	if err != nil {
		slog.Warn("caddy restore: read the app", "instance_id", id, "err", err)
		return false
	}
	switch inst.State {
	case "running":
		man, err := m.loadInstanceManifest(id)
		if err != nil {
			// Trying again on every tick would not help. The startup pass
			// skips such an app the same way.
			slog.Warn("caddy restore: load manifest, skipping the route", "instance_id", id, "err", err)
			return true
		}
		host := m.routeHost(inst)
		upstream := fmt.Sprintf("moose-%s-%s:%d", inst.ID, man.MainService, man.MainPort)
		if err := m.caddy.AddRoute(ctx, m.buildRouteConfig(inst, man, host, upstream)); err != nil {
			slog.Warn("caddy restore: app route", "instance_id", id, "host", host, "upstream", upstream, "err", err)
			return false
		}
	case "stopped", "failed", "update_failed":
		host := m.routeHost(inst)
		appName := inst.Name
		if man, err := m.loadInstanceManifest(id); err == nil {
			appName = man.Name
		}
		if err := m.caddy.AddSplashRoute(ctx, id, host, appName, splashState(inst.State)); err != nil {
			slog.Warn("caddy restore: splash route", "instance_id", id, "host", host, "err", err)
			return false
		}
	default:
		return false
	}
	return true
}

// reassertRouting re-publishes mDNS and re-registers the Caddy route for a
// running instance. Returns true if the Avahi publish succeeded, false
// otherwise. Best-effort: failures are logged and do not block startup.
func (m *Manager) reassertRouting(ctx context.Context, inst store.Instance) bool {
	man, err := m.loadInstanceManifest(inst.ID)
	if err != nil {
		slog.Warn("reconcile: load manifest, skipping routing",
			"instance_id", inst.ID, "err", err)
		return false
	}
	host, avahiOK := m.publishHost(ctx, inst)
	upstream := fmt.Sprintf("moose-%s-%s:%d", inst.ID, man.MainService, man.MainPort)
	if err := m.caddy.AddRoute(ctx, m.buildRouteConfig(inst, man, host, upstream)); err != nil {
		slog.Warn("reconcile: caddy route",
			"instance_id", inst.ID, "host", host, "upstream", upstream, "err", err)
	}
	return avahiOK
}

// splashBudget bounds the time the startup pass spends writing splash routes
// for stopped and failed apps, apart from the caller's deadline (#520). A
// healthy Caddy answers each write in milliseconds.
const splashBudget = 10 * time.Second

// reconcileFolderRefusal turns a swapped folder source found at boot into the
// same failed state a Start leaves: the row is failed, the splash says so, and
// the log names the folder. The next pass leaves it alone because the row is
// no longer running, so a bad folder is not retried every reconcile.
func (m *Manager) reconcileFolderRefusal(ctx context.Context, inst store.Instance, refusal error) {
	// Docker may have already started the container at boot against the empty
	// pin path (the pin is not the real folder, so this is not an exposure, but
	// the app must not keep running with an empty folder). Stop it before the
	// row says failed. The stop gets its own short budget, cut loose from the
	// pass deadline: a stop that the deadline killed would leave the container
	// up on an empty folder with no later pass to fix it.
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), splashBudget)
	out, err := m.docker.ComposeStop(stopCtx, m.instanceDir(inst.ID), "moose-"+inst.ID)
	cancel()
	if err != nil {
		slog.Warn("reconcile: stop after a folder refusal",
			"instance_id", inst.ID, "err", err, "output", out)
	}
	if err := m.store.SetState(inst.ID, "failed"); err != nil {
		slog.Warn("reconcile: set state failed after a folder refusal",
			"instance_id", inst.ID, "err", err)
	}
	slog.Warn("reconcile: folder source refused", "instance_id", inst.ID, "err", refusal)
}

// reassertSplash re-registers the splash route of a stopped or failed
// instance, the way reassertRouting does for a running one (#520). The brain
// clears Caddy's route list on startup (EnsureIngress), so without this a
// stopped or failed app answered with the catch-all 404 after every restart,
// and a splash write that failed earlier stayed wrong until the user acted.
// Like Stop, it does not re-announce the mDNS name: it uses the stored host.
// Best-effort: a failure is logged and does not block startup.
func (m *Manager) reassertSplash(ctx context.Context, inst store.Instance) {
	host := m.routeHost(inst)
	appName := inst.Name
	if man, err := m.loadInstanceManifest(inst.ID); err == nil {
		appName = man.Name
	}
	if err := m.caddy.AddSplashRoute(ctx, inst.ID, host, appName, splashState(inst.State)); err != nil {
		slog.Warn("reconcile: caddy splash route",
			"instance_id", inst.ID, "host", host, "err", err)
	}
}

// splashState is the splash a stopped or failed row's route shows. An update
// whose rollback failed shows the "failed" page, as a failed install does.
func splashState(state string) string {
	if state == "update_failed" {
		return "failed"
	}
	return state
}

func (m *Manager) teardownOrphan(ctx context.Context, id string) {
	m.disconnectCaddy(ctx, id)
	// Prefer compose if the instance dir survived; otherwise remove containers
	// by label and drop the per-app network directly.
	if _, err := os.Stat(m.composeFile(id)); err == nil {
		if out, err := m.docker.ComposeDown(ctx, m.instanceDir(id), "moose-"+id); err != nil {
			slog.Warn("reconcile: compose down orphan",
				"instance_id", id, "err", err, "output", out)
		}
	} else {
		if err := m.docker.RemoveContainersByInstance(ctx, id); err != nil {
			slog.Warn("reconcile: remove orphan containers",
				"instance_id", id, "err", err)
		}
	}
	_ = m.caddy.RemoveRoute(ctx, id)
	_ = m.docker.NetworkRemove(ctx, "moose-app-"+id)
}

func (m *Manager) loadInstanceManifest(id string) (*manifest.Manifest, error) {
	b, err := os.ReadFile(filepath.Join(m.instanceDir(id), "manifest.yml"))
	if err != nil {
		return nil, err
	}
	return manifest.Parse(b)
}

// InstanceManifest returns the parsed manifest the installer persisted for an
// installed instance. Thin export so callers don't duplicate the instance-dir
// path layout.
func (m *Manager) InstanceManifest(id string) (*manifest.Manifest, error) {
	return m.loadInstanceManifest(id)
}

// RevealSecrets returns an instance's owner-visible generated secrets — those
// the manifest declared with `show: true` (APP_MANIFEST.md # D2) — as name+value
// pairs the owner reads on the app detail page to finish first sign-in (#152).
// Secrets without the flag (an internal DB password the user never needs) are
// omitted, so a single read can't expose every injected credential. The manifest
// is the instance-dir copy the installer persisted, so a later catalog
// withdrawal never changes what's revealable. Empty (nil) when nothing is
// declared owner-visible.
func (m *Manager) RevealSecrets(id string) ([]store.InstanceSecret, error) {
	man, err := m.loadInstanceManifest(id)
	if err != nil {
		return nil, fmt.Errorf("load manifest: %w", err)
	}
	show := make(map[string]bool, len(man.Secrets))
	for _, s := range man.Secrets {
		if s.Show {
			show[s.Name] = true
		}
	}
	if len(show) == 0 {
		return nil, nil
	}
	secrets, err := m.store.GetInstanceSecrets(id)
	if err != nil {
		return nil, fmt.Errorf("load secrets: %w", err)
	}
	out := make([]store.InstanceSecret, 0, len(show))
	for _, sec := range secrets {
		if show[sec.Name] {
			out = append(out, sec)
		}
	}
	return out, nil
}

// MainContainerName returns the container name of an instance's main service —
// "moose-<id>-<MainService>", the same project+service stem used for the Caddy
// upstream alias. The per-app Logs tail keys on it (the brain hands it to
// host-agent's journal follow, which matches Docker's journald CONTAINER_NAME).
// writeOverride pins the running container to exactly this name (no compose
// replica suffix), so the exact match holds on a real host.
func (m *Manager) MainContainerName(id string) (string, error) {
	man, err := m.loadInstanceManifest(id)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("moose-%s-%s", id, man.MainService), nil
}

// allocateSlug derives a free, routable slug from the manifest's preferred
// slugs. The hostname encodes *uniqueness, not ownership* (DASHBOARD.md #
// instance naming): the bare `<base>` is preferred by every instance regardless
// of scope, first-come-first-served — so a single-user box gets clean
// `photos.local`, not `photos--admin.local`. Only on a collision do we
// disambiguate: a personal instance trails the owner (`<base>--<user>`), and a
// household instance (no owner to name) falls back to a numeric suffix. The
// trailing numeric variants are the last-resort for the rare double collision.
func (m *Manager) allocateSlug(man *manifest.Manifest, scope, username string) (string, error) {
	bases := man.PreferredSlugs
	if len(bases) == 0 {
		bases = []string{man.ID}
	}
	for _, base := range bases {
		// Bare first (first-come). Then the owner-qualified form for personal
		// instances. Then numeric, covering household collisions and the same
		// owner installing the same app more than once.
		candidates := []string{base}
		if scope == store.ScopePersonal {
			candidates = append(candidates, base+"--"+username)
		}
		candidates = append(candidates, base+"-2", base+"-3")
		for _, slug := range candidates {
			if reservedSlugs[slug] {
				continue
			}
			taken, err := m.store.SlugTaken(slug)
			if err != nil {
				return "", err
			}
			if !taken {
				return slug, nil
			}
		}
	}
	return "", fmt.Errorf("no free slug for %s", man.ID)
}

func (m *Manager) emitState(inst store.Instance, prev string) {
	m.bus.Publish(events.AppStateChanged, map[string]any{
		"instance_id": inst.ID, "state": inst.State, "prev": prev,
	})
}

// --- on-disk + compose helpers -------------------------------------------

func (m *Manager) composeFile(id string) string {
	return filepath.Join(m.instanceDir(id), "compose.yml")
}

func (m *Manager) writeInstanceDir(id string, man *manifest.Manifest, composeBytes []byte) error {
	dir := m.instanceDir(id)
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		return err
	}
	manBytes, _ := yaml.Marshal(man)
	if err := os.WriteFile(filepath.Join(dir, "manifest.yml"), manBytes, 0o644); err != nil {
		return err
	}
	return os.WriteFile(m.composeFile(id), composeBytes, 0o644)
}

// writeOverride generates compose.override.yml per APP_LIFECYCLE.md "override
// file contents": cap_drop ALL, no-new-privileges, forced restart, network
// attachment, plus the `image: name@sha256:…` pin per service (digest pinning
// — APP_LIFECYCLE.md). main_service additionally gets a per-instance alias on
// the app's own network, which Caddy joins to reach exactly this instance. No
// service joins moose-ingress, the control-plane network (#608).
func (m *Manager) writeOverride(id string, man *manifest.Manifest, composeBytes []byte, pins []servicePin, iso isolation, lim store.ResourceLimits) error {
	svcs, err := parseComposeServices(composeBytes)
	if err != nil {
		return err
	}
	// Services the author designed to terminate must NOT be force-restarted: a
	// one-shot job that Docker restarts never reaches the "completed" state, so a
	// `service_completed_successfully` gate waiting on it hangs `compose up -d`
	// forever (#92). A job is detected from the union of two signals — see
	// isTerminatingJob. main_service is always forced long-running.
	gateTargets := completionGateTargets(svcs)
	pinBySvc := make(map[string]string, len(pins))
	for _, p := range pins {
		pinBySvc[p.Service] = p.PinnedRef()
	}
	// Mount mode is the manifest's say (read→:ro, write→:rw); the election only
	// chose the source and the path, never the mode. Every extra folder has
	// the manifest's extra_folders mode.
	modeByFolder := make(map[string]string, len(man.Permissions.Folders))
	for _, f := range man.Permissions.Folders {
		modeByFolder[f.Folder] = f.Mode
	}
	mountMode := func(mt FolderMount) string {
		if mt.Extra != "" {
			return man.Permissions.ExtraFolders
		}
		return modeByFolder[mt.Folder]
	}
	appNet := "moose-app-" + id
	// Managed-service networks the app's declared services must reach
	// (SERVICE_PROVISIONING.md # Network architecture). Every service in the app's
	// compose joins them — kan's `migrate` job and `web` both need the DSN — so
	// membership, not a software allowlist, is what gates reachability.
	grants, err := m.store.GetServiceGrants(id)
	if err != nil {
		return fmt.Errorf("load service grants: %w", err)
	}
	// Only the services the manifest still declares: an update that drops one
	// keeps its grant (for the rollback), not its network.
	var declared []store.ServiceGrant
	for _, g := range grants {
		if _, ok := man.Services[g.LogicalName]; ok {
			declared = append(declared, g)
		}
	}
	svcNets := serviceNetworkNames(declared)
	// User-supplied config values stamped into each target service's environment
	// under the app's own env-var name (APP_MANIFEST.md # D4). Read from the store
	// (persisted in install step 5b'); restampConfigEnv patches this same block on
	// a post-install edit.
	envByService, err := m.configEnvByService(id, man)
	if err != nil {
		return err
	}
	services := map[string]any{}
	for svc := range svcs {
		nets := map[string]any{appNet: nil}
		for _, sn := range svcNets {
			nets[sn] = nil
		}
		if svc == man.MainService {
			nets[appNet] = map[string]any{
				"aliases": []string{fmt.Sprintf("moose-%s-%s", id, man.MainService)},
			}
		}
		entry := map[string]any{
			"cap_drop": []string{"ALL"},
			"networks": nets,
			// Labels let the reconciler find managed containers and map them
			// back to instances (APP_LIFECYCLE.md # an app instance is a
			// compose project).
			"labels": map[string]string{
				"moose.managed":     "true",
				"moose.instance_id": id,
				"moose.manifest_id": man.ID,
			},
		}
		// Compose joins the two lists and refuses the same entry twice, so a
		// service that sets this one already is left alone.
		if !svcs[svc].NoNewPrivileges {
			entry["security_opt"] = []string{noNewPrivileges}
		}
		// Pin the main service's *running* container name to the same
		// moose-<id>-<service> stem as the app-network alias above — without the
		// pin compose appends a replica suffix ("-1"), and Docker's journald
		// driver tags log lines with that suffixed name, so the per-app Logs
		// tail's exact CONTAINER_NAME match (MainContainerName → journalsource)
		// finds nothing on a real host (#83). An explicit container_name makes
		// the service unscalable, which the single-replica main service already
		// is by design; sidecars stay unpinned so the constraint never lands on
		// an author's scalable workers. Same pattern as the managed services'
		// fixed exec handle (services.go).
		if svc == man.MainService {
			entry["container_name"] = fmt.Sprintf("moose-%s-%s", id, man.MainService)
			// Per-instance cgroup limits (ENVIRONMENT.md # Per-instance resource
			// limits) clamp the app's main container. Omitted when no policy is
			// set, so the app bursts freely by default (APP_ISOLATION.md #
			// Resource limits). reapplyResourceLimits patches this same stanza on
			// reconcile when the policy later changes.
			if stanza := resourceLimitsStanza(m.profile, lim); stanza != nil {
				entry["deploy"] = stanza
			}
		}
		// Forced restart, EXCEPT for author-declared terminating jobs and
		// completion-gate targets (#92). main_service is always forced — a paranoid
		// or buggy author can't accidentally exempt the actual app. For a real job
		// we omit `restart` from the override so the author's compose.yml value wins
		// verbatim (including the Compose default of "no" when they wrote none).
		if svc == man.MainService || !isTerminatingJob(svcs[svc], gateTargets[svc]) {
			entry["restart"] = "unless-stopped"
		}
		if ref, ok := pinBySvc[svc]; ok {
			entry["image"] = ref
			// Compose never pulls by itself (#588). Its default (`missing`)
			// would pull a missing image on `up` from the one ref above, which
			// may be a backup source, with no upstream first and no ladder. The
			// brain pulls instead: resolveImages at install, ensureImages
			// before every later `up`.
			entry["pull_policy"] = "never"
		}
		// Run as the resolved runtime identity (every instance — folderless apps
		// as the brain's euid). Folder apps additionally bind each declared folder
		// at /moose/<folder> from its elected source and join moose-shared when any
		// source is the household tree (APP_ISOLATION.md # User content).
		entry["user"] = fmt.Sprintf("%d:%d", iso.uid, iso.gid)
		volumes := make([]string, 0, len(iso.mounts))
		needShared := false
		for _, mt := range iso.mounts {
			mode := ":ro"
			if mountMode(mt) == "write" {
				mode = ":rw"
			}
			volumes = append(volumes, iso.hostSource(mt)+":"+containerDest(mt)+mode)
			if mt.Source == sourceShared {
				needShared = true
			}
		}
		if len(volumes) > 0 {
			entry["volumes"] = volumes
		}
		var groupAdd []string
		if needShared {
			groupAdd = append(groupAdd, strconv.Itoa(iso.sharedGID))
		}
		// Device passthrough (APP_ISOLATION.md # Devices). Each declared /dev path
		// is exposed at the same path inside the container. Host-side existence
		// validation is deferred (needs a host capability query).
		var devices []string
		for _, d := range man.Permissions.Devices {
			devices = append(devices, d+":"+d)
		}
		// GPU passthrough (APP_ISOLATION.md # GPU), main service only: bind the
		// DRI render nodes and group_add the host's render GID, so the
		// cap_drop:ALL container (no CAP_DAC_OVERRIDE) can open them. iso.gpu
		// is set only for a gpu: true manifest — the install gate queried the
		// host and refused on absence, so Present is a given here. v1 is the
		// Intel iGPU / VA-API path; the same stanza serves AMD later, NVIDIA
		// (a structurally different runtime) is a separate follow-on.
		if svc == man.MainService && iso.gpu.Present {
			devices = append(devices, "/dev/dri:/dev/dri")
			groupAdd = append(groupAdd, strconv.Itoa(iso.gpu.RenderGID))
		}
		if len(groupAdd) > 0 {
			entry["group_add"] = groupAdd
		}
		if len(devices) > 0 {
			entry["devices"] = devices
		}
		// User-supplied config (APP_MANIFEST.md # D4): inject each value verbatim
		// under its own app_env. The override wins over the base compose, so a
		// value the user set overrides any placeholder in the author's compose.
		if env := envByService[svc]; len(env) > 0 {
			entry["environment"] = env
		}
		// The user-namespace tier (APP_ISOLATION.md # User-namespace tiers):
		// userns_mode: host for the host tier, the five capabilities and no
		// user: for the caps tier, never both. Nothing on a daemon with no
		// remap, so the override is the same as before the tiers.
		if err := iso.applyTier(entry); err != nil {
			return err
		}
		services[svc] = entry
	}
	networks := map[string]any{
		appNet: map[string]any{"external": true},
	}
	for _, sn := range svcNets {
		networks[sn] = map[string]any{"external": true}
	}
	override := map[string]any{
		"services": services,
		"networks": networks,
	}
	if len(iso.kept) > 0 {
		if err := m.addKeptVolumes(id, override, services[man.MainService].(map[string]any), iso); err != nil {
			return err
		}
	}
	out, err := yaml.Marshal(override)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(m.instanceDir(id), "compose.override.yml"), out, 0o644)
}

func (m *Manager) writeEnv(id, slug string, iso isolation, mail *manifest.Mail) error {
	dataDir, _ := filepath.Abs(filepath.Join(m.instanceDir(id), "data"))
	// MOOSE_APP_URL is the app's own public URL (apps that build absolute links
	// read it). Hosted is HTTPS at "<slug>.<box-id>.onmoose.io"; appliance is
	// plain-HTTP "<slug>.local".
	appURL := "http://" + slug + protocol.AppHostSuffix
	if m.hosted() {
		inst, err := m.store.Get(id)
		if err != nil {
			return fmt.Errorf("read the app: %w", err)
		}
		appURL = profile.AppURL(m.hostOf(inst))
	}
	lines := []string{
		"MOOSE_INSTANCE_ID=" + id,
		"MOOSE_APP_URL=" + appURL,
		"MOOSE_DATA_DIR=" + dataDir,
	}
	// Inject the in-container path for each bound folder (APP_MANIFEST.md #
	// folders) — a store app's compose maps MOOSE_FOLDER_<NAME> to its library
	// path; a Door-2 grant already bound straight to its target, but the var still
	// reflects the real in-container path. Stable regardless of the elected source.
	// A skipped optional folder has no mount, so its variable is not set. The
	// extra folders share one variable, MOOSE_FOLDER_EXTRA, the folder that
	// holds them, set when there is at least one, so a set variable always
	// names a folder that is there (#655).
	extra := false
	for _, mt := range iso.mounts {
		if mt.Extra != "" {
			extra = true
			continue
		}
		lines = append(lines, "MOOSE_FOLDER_"+strings.ToUpper(mt.Folder)+"="+containerDest(mt))
	}
	if extra {
		lines = append(lines, "MOOSE_FOLDER_EXTRA="+extraDir)
	}
	// Re-emit the instance's generated secrets as MOOSE_SECRET_<NAME>
	// (SERVICE_PROVISIONING.md # Env-var injection). Read from the store rather
	// than regenerated, so the value is stable across every .env rewrite — a
	// token-signing secret that changed here would invalidate all live sessions.
	secrets, err := m.store.GetInstanceSecrets(id)
	if err != nil {
		return fmt.Errorf("load secrets: %w", err)
	}
	for _, sec := range secrets {
		lines = append(lines, "MOOSE_SECRET_"+strings.ToUpper(sec.Name)+"="+sec.Value)
	}
	// Re-emit provisioned managed-service credentials as MOOSE_SERVICE_<NAME>_*
	// (SERVICE_PROVISIONING.md # Env-var injection). HOST is the in-network DNS
	// alias; the app maps these (or the all-in-one DSN) to whatever it expects.
	grants, err := m.store.GetServiceGrants(id)
	if err != nil {
		return fmt.Errorf("load service grants: %w", err)
	}
	for _, g := range grants {
		prefix := "MOOSE_SERVICE_" + strings.ToUpper(g.LogicalName) + "_"
		host := serviceDNSAlias(g.Kind, g.Version)
		port := servicePort[g.Kind]
		// SQL engines carry a database name in the path; Valkey has none, so the DSN
		// is scheme://user:pw@host:port (clients default to logical DB 0).
		dsn := fmt.Sprintf("%s://%s:%s@%s:%d", serviceDSNScheme[g.Kind], g.RoleName, g.Password, host, port)
		if g.DBName != "" {
			dsn += "/" + g.DBName
		}
		lines = append(lines,
			prefix+"HOST="+host,
			prefix+"PORT="+strconv.Itoa(port),
			prefix+"NAME="+g.DBName,
			prefix+"USER="+g.RoleName,
			prefix+"PASSWORD="+g.Password,
			prefix+"DSN="+dsn,
		)
	}
	// Re-emit the bound outgoing-mail provider as MOOSE_MAIL_*
	// (SERVICE_PROVISIONING.md # BYO outgoing mail). Unbound (ErrNotFound) is
	// the common case and injects nothing — a mail-capable app must run
	// without it (manifest validation enforces optional: true).
	mp, err := m.store.GetInstanceMailProvider(id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("load mail binding: %w", err)
	}
	var bound *store.MailProvider
	if err == nil {
		bound = &mp
		lines = append(lines, mailEnvLines(mp)...)
	}
	// Manifest-declared mail.env vars (#302) are emitted in both states. Unbound
	// resolves the none/unbound tokens, so an enum-driver app boots valid without
	// a provider bound, where the MOOSE_MAIL_* family injects nothing.
	lines = append(lines, mailAppEnvLines(mail, bound)...)
	env := strings.Join(append(lines, ""), "\n")
	return os.WriteFile(filepath.Join(m.instanceDir(id), ".env"), []byte(env), 0o644)
}

// generateSecrets draws a fresh CSPRNG value for each declared secret and
// base64url-encodes it (SERVICE_PROVISIONING.md # Env-var injection). Called
// once per install; the result is persisted and thereafter re-emitted verbatim.
// manifest validation has already normalized each Bytes to a safe floor.
func generateSecrets(decls []manifest.Secret) ([]store.InstanceSecret, error) {
	out := make([]store.InstanceSecret, 0, len(decls))
	for _, d := range decls {
		buf := make([]byte, d.Bytes)
		if _, err := rand.Read(buf); err != nil {
			return nil, fmt.Errorf("secret %q: %w", d.Name, err)
		}
		out = append(out, store.InstanceSecret{
			Name:  d.Name,
			Value: base64.RawURLEncoding.EncodeToString(buf),
		})
	}
	return out, nil
}

// composeService is the subset of an author compose service the override
// generator needs: its declared restart policy (to decide whether the forced
// `unless-stopped` is safe), its depends_on conditions (to find which services
// are completion-gate targets — #92), and the host-side sources of its declared
// bind mounts (so the brain can pre-create + chown the app's private bind dirs
// before `compose up` — #147).
type composeService struct {
	Restart     string
	DependsOn   map[string]string // dep service name → condition (long-form only)
	BindSources []string          // host-side source of each declared volume
	// NoNewPrivileges: the author's compose already sets noNewPrivileges.
	NoNewPrivileges bool
}

// noNewPrivileges is the security_opt entry the override puts on every service.
const noNewPrivileges = "no-new-privileges:true"

// parseComposeServices extracts each author service's restart policy and
// depends_on conditions. depends_on has two shapes in Compose: the short list
// form (`[a, b]`, no conditions) and the long map form
// (`{a: {condition: …}}`). Only the long form can carry
// service_completed_successfully, so the short form is parsed to nothing.
func parseComposeServices(composeBytes []byte) (map[string]composeService, error) {
	var doc struct {
		Services map[string]yaml.Node `yaml:"services"`
	}
	if err := yaml.Unmarshal(composeBytes, &doc); err != nil {
		return nil, fmt.Errorf("parse compose services: %w", err)
	}
	if len(doc.Services) == 0 {
		return nil, fmt.Errorf("compose has no services")
	}
	out := make(map[string]composeService, len(doc.Services))
	for name, node := range doc.Services {
		var raw struct {
			Restart     string      `yaml:"restart"`
			DependsOn   yaml.Node   `yaml:"depends_on"`
			Volumes     []yaml.Node `yaml:"volumes"`
			SecurityOpt []string    `yaml:"security_opt"`
		}
		if err := node.Decode(&raw); err != nil {
			return nil, fmt.Errorf("parse service %q: %w", name, err)
		}
		svc := composeService{Restart: raw.Restart}
		svc.NoNewPrivileges = slices.Contains(raw.SecurityOpt, noNewPrivileges)
		for _, v := range raw.Volumes {
			src, err := bindSource(v)
			if err != nil {
				return nil, fmt.Errorf("parse service %q volume: %w", name, err)
			}
			if src != "" {
				svc.BindSources = append(svc.BindSources, src)
			}
		}
		if raw.DependsOn.Kind == yaml.MappingNode {
			var deps map[string]struct {
				Condition string `yaml:"condition"`
			}
			if err := raw.DependsOn.Decode(&deps); err != nil {
				return nil, fmt.Errorf("parse service %q depends_on: %w", name, err)
			}
			svc.DependsOn = make(map[string]string, len(deps))
			for dep, d := range deps {
				svc.DependsOn[dep] = d.Condition
			}
		}
		out[name] = svc
	}
	return out, nil
}

// bindSource extracts the host-side source from a single compose volume entry,
// in either the short string form (`source:target[:mode]`) or the long mapping
// form (`{type: bind, source: …, target: …}`). Returns "" for entries that
// declare no host source the brain should prepare: anonymous volumes (a bare
// in-container path, no colon) and non-bind long-form mounts (named volumes,
// tmpfs). Named volumes in the short form (`name:/path`, no leading slash or
// dot) are returned here but filtered later by relativeBindDirs.
func bindSource(n yaml.Node) (string, error) {
	switch n.Kind {
	case yaml.ScalarNode:
		var s string
		if err := n.Decode(&s); err != nil {
			return "", err
		}
		// Anonymous volume (`/var/lib/data`) has no `source:target` colon.
		src, _, ok := strings.Cut(s, ":")
		if !ok {
			return "", nil
		}
		return src, nil
	case yaml.MappingNode:
		var m struct {
			Type   string `yaml:"type"`
			Source string `yaml:"source"`
		}
		if err := n.Decode(&m); err != nil {
			return "", err
		}
		// Only bind mounts carry a host directory; volume/tmpfs do not.
		if m.Type != "" && m.Type != "bind" {
			return "", nil
		}
		return m.Source, nil
	}
	return "", nil
}

// relativeBindDirs returns the deduplicated, sorted set of relative (`./`)
// bind-mount host sources declared across the compose's services, as
// slash-separated paths relative to the instance dir (e.g. "data/media"). These
// are the app's *private* bind dirs the brain must create + chown before
// `compose up`: docker creates a missing bind source as root:root, so a
// cap_drop:ALL container running as the non-root runtime UID can't write a dir
// the brain didn't prepare (#147). Absolute sources (the use-case folder binds
// the override injects, which are user-owned and managed by the election logic)
// and named volumes are excluded by construction — only "./"-prefixed sources
// qualify, and any that would escape the instance dir are dropped.
func relativeBindDirs(composeBytes []byte) ([]string, error) {
	bySvc, err := bindDirsByService(composeBytes)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var dirs []string
	for _, svcDirs := range bySvc {
		for _, rel := range svcDirs {
			if !seen[rel] {
				seen[rel] = true
				dirs = append(dirs, rel)
			}
		}
	}
	sort.Strings(dirs)
	return dirs, nil
}

// bindDirsByService is relativeBindDirs per service: each service's own
// relative bind dirs, cleaned, sorted and without duplicates. A service with
// none is left out. The image tier needs it, since each service's dirs go to
// that service's image user.
func bindDirsByService(composeBytes []byte) (map[string][]string, error) {
	svcs, err := parseComposeServices(composeBytes)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for name, svc := range svcs {
		seen := map[string]bool{}
		for _, src := range svc.BindSources {
			if !strings.HasPrefix(src, "./") {
				continue
			}
			rel := path.Clean(strings.TrimPrefix(src, "./"))
			if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
				continue
			}
			if !seen[rel] {
				seen[rel] = true
				out[name] = append(out[name], rel)
			}
		}
		sort.Strings(out[name])
	}
	return out, nil
}

// sharedDirMode is the household shared tree's directory mode, 02770 — setgid
// (so a new child inherits the moose-shared group) + group rwx, no other access
// (STORAGE.md # user content). Expressed with os.ModeSetgid, not a raw 0o2000,
// because os.Mkdir/os.Chmod take an os.FileMode where the setgid bit is a named
// flag, not the octal bit.
const sharedDirMode = os.ModeSetgid | 0o770

// prepareSharedSource creates the elected household shared-source directory —
// the <Folder>[/<subfolder>] beneath the shared tree root — that does not yet
// exist, owning each NEWLY created level to the moose-shared group with mode
// 02770 (setgid, so descendants inherit the group) per STORAGE.md # user
// content. The shared tree is root:moose-shared and is NOT owned by any runtime
// UID: the moose-app container reaches it through its moose-shared group_add, so
// this never chowns to a runtime UID. Pre-existing levels are left untouched —
// a shared parent belongs to the storage setup, not to one install — and the
// shared root itself must already exist (its absence is a real fault). The
// owner of a created level stays the calling process (root under the production
// brain); only the group + mode are set. Intended to run only under euid 0; the
// caller skips it under the unprivileged dev brain.
func prepareSharedSource(root, src string, sharedGID int) error {
	rel, err := filepath.Rel(root, src)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("shared source %q is not under shared root %q", src, root)
	}
	if fi, err := os.Lstat(root); err != nil {
		return fmt.Errorf("shared root %q: %w", root, err)
	} else if !fi.IsDir() {
		return fmt.Errorf("shared root %q is not a directory", root)
	}
	cur := root
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		cur = filepath.Join(cur, part)
		// Lstat, not Stat: every household member can write the shared tree, so
		// any of them can put a symlink in it. Docker follows a symlink in a bind
		// source on the host, so Documents -> /var/lib/moose would hand the
		// brain's own state to a household app. Refuse it here, before compose
		// up, along with a file where a folder should be (#519).
		if fi, err := os.Lstat(cur); err == nil {
			if !fi.IsDir() {
				return fmt.Errorf("shared source level %q is not a real directory (a file or a symlink is in the way)", cur)
			}
			continue // pre-existing — never re-own a shared parent
		} else if !os.IsNotExist(err) {
			return err
		}
		if err := os.Mkdir(cur, sharedDirMode); err != nil {
			if os.IsExist(err) {
				continue // created concurrently after the Stat — treat as pre-existing, never re-own
			}
			return err
		}
		// Set the group to moose-shared, then chmod explicitly: Mkdir's mode is
		// masked by umask, so the setgid + group-rwx bits must be reasserted
		// regardless of the parent's bits or the process umask. Under euid 0
		// (the only caller path in production) both calls are infallible; if
		// either fails here, the directory is left with wrong permissions and
		// rollback at the call site removes the instance record but not the dir
		// — acceptable because this path is unreachable in production.
		if err := os.Chown(cur, -1, sharedGID); err != nil {
			return err
		}
		if err := os.Chmod(cur, sharedDirMode); err != nil {
			return err
		}
	}
	return nil
}

// isTerminatingJob reports whether a service was designed to run to completion
// rather than stay up, from the union of two signals (#92): (a) the author set a
// terminating restart policy ("no" or "on-failure"), or (b) the service is the
// target of another service's service_completed_successfully gate — which
// catches an author who omitted restart entirely (Compose default is "no"),
// the case signal (a) alone misses.
func isTerminatingJob(svc composeService, isGateTarget bool) bool {
	// "on-failure" may carry a retry count ("on-failure:5"); match the prefix.
	return svc.Restart == "no" || strings.HasPrefix(svc.Restart, "on-failure") || isGateTarget
}

// completionGateTargets is the set of services that some other service waits on
// with `depends_on: {condition: service_completed_successfully}` — i.e. jobs the
// author designed to run to completion, not stay up. Forcing restart on these
// wedges `compose up -d` forever on the gate (#92).
func completionGateTargets(svcs map[string]composeService) map[string]bool {
	targets := map[string]bool{}
	for _, svc := range svcs {
		for dep, cond := range svc.DependsOn {
			if cond == "service_completed_successfully" {
				targets[dep] = true
			}
		}
	}
	return targets
}

func newInstanceID(manifestID string) string {
	return fmt.Sprintf("%s-%s", manifestID, time.Now().Format("20060102t150405"))
}

// SharedRoot is the household shared tree root the brain binds shared folder
// sources from. The API lists it for the folder chooser (#658).
func (m *Manager) SharedRoot() string { return m.sharedRoot }
