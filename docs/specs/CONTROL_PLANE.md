# moose Control Plane

> Working spec for moose's control plane — the brain that orchestrates apps, routing, identity, storage, and the mesh. Companion to `SPEC.md`.
>
> **Topical specs that used to live here:**
> - App lifecycle (install, run, update, uninstall, reconciler, slug allocation, Caddy timing) → **`APP_LIFECYCLE.md`**
> - Brain ↔ UI API protocol (sync, jobs, SSE, errors, auth, versioning) → **`BRAIN_UI_PROTOCOL.md`**
> - Brain ↔ host-agent protocol → **`BRAIN_HOST_PROTOCOL.md`**
> - Web UI codebase, stack, deploy model → **`WEB_UI.md`**
>
> This doc stays at the architectural-overview level: what the control plane is, its layered shape, and the brain's deployment-time decisions.
>
> **Environment profiles.** The control plane described here is **Layer 1** — identical across the `appliance` and `hosted` profiles. Only Layer 2 (the base image and `host-agent`) diverges; the hosted profile ships a build-tagged slim cloud `host-agent` and leaves brain / Caddy / `moose-ui` / socket-proxy unchanged. See `ENVIRONMENT.md` # Two layers, treated differently.

## What the control plane is responsible for

- **App lifecycle** — install, start, stop, update, uninstall. Talks to Docker. Full spec in `APP_LIFECYCLE.md`.
- **Routing** — dynamically configures the reverse proxy as apps come and go (`photos.local` → container).
- **mDNS publishing** — registers each app's hostname with Avahi (via `host-agent`).
- **API + UI** — HTTP + SSE + (future) WebSocket API for the web UI; ships the UI. Wire spec in `BRAIN_UI_PROTOCOL.md`; client-side stack in `WEB_UI.md`.
- **Identity** — user accounts, sessions, admin/root account, sharing/ACLs. See `AUTH.md`.
- **Managed services** — runs shared Postgres / Redis / etc., provisions databases on app install, handles backups + upgrades. See `SERVICE_PROVISIONING.md`.
- **Storage** — manages the data drive (mergerfs union, ext4+LUKS+TPM unlock), bind mounts for `/home/` and `/var/lib/moose/`, app data directories. See `STORAGE.md`.
- **Mesh** — integrates with Headscale, registers the box, manages pairing tokens, surfaces people/devices UI. See `MOOSE_NETWORK.md`.
- **Backups** — orchestrates app backup hooks, schedules, restores.
- **Auto-updates** — apps, the OS itself, and the control plane. See `UPDATES.md`.

## Layered architecture

```
┌─────────────────────────────────────────────────────────┐
│                       Host (Debian)                     │
│                                                         │
│   ┌─────────────────┐                                   │
│   │ host-agent      │ ← tiny native binary, systemd     │
│   │ (Go, static)    │   • mounts disks / mergerfs pool  │
│   └────────┬────────┘   • bootstraps the brain          │
│            │            • OS-level updates              │
│            ▼                                            │
│   ┌──────────────────────────────────────────────┐      │
│   │           Docker (containerd under)          │      │
│   │                                              │      │
│   │  ┌──────────────┐  ┌──────────────────────┐  │      │
│   │  │ moose-brain  │  │ Caddy (reverse proxy)│  │      │
│   │  │ (Go daemon)  │◄─┤ config via admin API │  │      │
│   │  │  + SQLite    │  └──────────────────────┘  │      │
│   │  │              │  ┌──────────────────────┐  │      │
│   │  │              │  │  managed Postgres    │  │      │
│   │  │              │◄─┤  (per major version) │  │      │
│   │  │              │  └──────────────────────┘  │      │
│   │  │              │  ┌──────────────────────┐  │      │
│   │  │              │  │  managed Redis       │  │      │
│   │  │              │◄─┤                      │  │      │
│   │  │              │  └──────────────────────┘  │      │
│   │  │              │  ┌──────────────────────┐  │      │
│   │  │              │  │  user apps           │  │      │
│   │  │              │◄─┤  (Photos, Grocery…)  │  │      │
│   │  │              │  └──────────────────────┘  │      │
│   │  └──────┬───────┘                            │      │
│   │         │ Docker API (via socket proxy)      │      │
│   └─────────┼────────────────────────────────────┘      │
│             ▼                                           │
│   ┌─────────────┐  ┌─────────────┐                      │
│   │   Avahi     │  │  Headscale  │                      │
│   │ (mDNS host) │  │   client    │                      │
│   └─────────────┘  └─────────────┘                      │
└─────────────────────────────────────────────────────────┘
```

### Layer 1 — `host-agent` (native, tiny)

A small native Go binary running as a systemd service. **Does as little as possible.**

- Bootstrap the system at boot — unlock and mount the data drive(s), assemble the mergerfs union, check disks, start Docker.
- Pull and start the `moose-brain`.
- Apply OS-level updates: A/B image swaps (`UPDATES.md` # 1, planned #486).
- Recover the brain if it crashes.

With the A/B OS image (`BUILD.md` # 1b), this is the only moose piece that's *part of* the OS image. It's small, changes rarely. **This positioning makes the future immutable migration painless.**

For v1, host-agent could be a few hundred lines of Go. Deliberately boring.

The brain ↔ host-agent wire-level contract is specified in **`BRAIN_HOST_PROTOCOL.md`** (HTTP/JSON over UNIX socket, two API patterns, SSE for streams, lockstep versioning). Anything that crosses this boundary — mDNS publish/unpublish, OS updates, Tier-2 systemd/config ops — runs on that protocol.

### Layer 2 — `moose-brain` (where 95% of logic lives)

A single Go process holding all orchestration logic. Internal packages:
- App manager — install / lifecycle / updates (spec: `APP_LIFECYCLE.md`)
- Proxy manager — talks to Caddy admin API
- Mesh manager — talks to Headscale
- Service manager — provisions DBs in managed Postgres / Redis
- Storage manager — mergerfs, tiers, app data dirs
- Identity — accounts, sessions, ACLs
- API server — serves the dashboard API (spec: `BRAIN_UI_PROTOCOL.md`)
- Backup orchestrator
- **Health manager** — owns the typed set of active health issues, consults them to gate write/app/user operations, surfaces them via the API + SSE channel. The brain runs in *degraded mode* when any issue is active. Spec: `HEALTH.md`.

Persists its own state in **SQLite** (single file, no separate DB process for moose's own data; managed Postgres is for *apps*, SQLite is for *moose*).

**Why Go:** every adjacent tool is in Go (Docker, containerd, Headscale, Caddy, Traefik, Avahi bindings). Static binary, mature concurrency model, the lingua franca of the ecosystem.

**Why one binary, not microservices:** single-node home appliance, microservices are pure overhead. Internal modularity via clean Go packages is enough.

### Layer 3 — managed sidecars

- **Caddy** as the reverse proxy. Brain calls its admin API to add/remove routes when apps install. Built for dynamic config; native Let's Encrypt.
- **`moose-ui`** — the dashboard's static file server (`caddy:alpine` + the built UI bundle baked in). A brain-launched control-plane container; Caddy routes all non-API traffic to it. Stack and deploy model in `WEB_UI.md`.
- **Managed Postgres** — one shared instance per major version users depend on. Brain is the only DB creator. Apps get scoped credentials.
- **Managed Redis** similarly.
- **User apps** — each its own compose stack, brain manages lifecycle.

The brain runs *next to* these and orchestrates them — not inside them.

## Decisions

### Locked: brain runs as a container

- The `moose-brain` ships as a Docker image, run by Docker, supervised by `host-agent`.
- **Why:** atomic production updates (pull new tag, recreate container, trivial rollback by reverting tag). No partial-install failure modes the way `apt`-based deploys produce. Same image runs in dev, staging, prod. Future migration to A/B immutable OS updates becomes a host-agent change, not a brain change — the brain doesn't move.
- **Cost we accept:** marginally slower dev loop than `go run` on the host. Mitigated with bind-mount + `air` (or equivalent) hot-reload during development. Production wins are worth the dev tax.
- Performance is a non-factor — container overhead for a long-running daemon is negligible.

### Locked: Docker socket exposure mitigated by socket proxy

- The brain does **not** mount `/var/run/docker.sock` directly. It talks to a `tecnativa/docker-socket-proxy` container at `tcp://docker-proxy:2375`. Brain config: one env var (`DOCKER_HOST=tcp://docker-proxy:2375`).
- The proxy is configured with an allowlist of Docker API endpoint families the brain actually needs (`CONTAINERS=1`, `IMAGES=1`, `NETWORKS=1`, `VOLUMES=1`, `POST=1`, plus `PING`/`VERSION`/`INFO`). Every family is load-bearing — measured against the real brain paths in #430 — so the list is already as narrow as it can be.
- **The allowlist filters by URL prefix and method only; the proxy never reads request bodies.** So `EXEC` is genuinely denied — it is a URL family the allowlist omits. But the body of an allowed `POST /containers/create` is not inspected: `Privileged: true` and `Binds: ["/:/host"]` pass through, and `CONTAINERS=1` also permits `/containers/<id>/start` (the pinned `v0.4.2` has no separate `ALLOW_START`). Granting `CONTAINERS` + `POST` therefore lets any caller that can reach `:2375` start a host-root container — a full container escape, **measured on a real box in #430**. This is *not* closed by the allowlist (the brain genuinely needs `CONTAINERS`+`POST`); the only control is **network reachability**: nothing but the brain may reach the proxy. **As built (#608):** no app container joins `moose-ingress`, the network the proxy sits on. Caddy reaches each app by joining that app's own network instead (# Locked: Caddy is moose substrate). The booted hosted image proves it: from inside an app, `docker-proxy:2375` refuses, by name and by its `moose-ingress` address. Anything that does get onto `moose-ingress` is host root, so nothing untrusted may ever join it. See `THREAT_MODEL.md` B2.
- **Why the proxy at all:** the brain has the largest attack surface (HTTP API exposed to the LAN, third-party app manifests we evaluate). If it's ever compromised, the proxy keeps `EXEC` and the raw socket file off its transport. It is defense in depth — one extra container, one env var, ~5MB RAM — **not** a body-level guard: it does not stop a compromised *brain* from asking Docker for a privileged container. What bounds that is who can reach the brain and the proxy, not the allowlist.
- **Operational rule:** when the brain needs a new Docker API endpoint family, that's an explicit config change to the proxy. Forces conscious thought about what privileges the brain holds.
- **host-agent seeds the proxy (M1b, #165).** The proxy is the brain's *only* path to Docker, and a process cannot bring up its own sole transport — so the proxy is **not** in the brain's control-plane compose. host-agent, which holds the raw socket, creates the `moose-ingress` network and launches the `docker-socket-proxy` (raw socket bind-mounted read-only, the one place it is exposed to a container) *before* launching the brain, then sets the brain's `DOCKER_HOST`. The proxy is brain transport *infrastructure*, seeded by host-agent; Caddy + `moose-ui` are *services* the brain owns and reconciles (`lifecycle.EnsureControlPlane`). The brain reaches the proxy by the `docker-proxy` network alias regardless of the container's own (`moose-`-prefixed) name. See `socket-proxy-compose-validation.md` and `DECISIONS.md` 2026-06-14.
- **`EXEC` stays denied; managed-DB provisioning runs in a one-shot container instead.** Managed databases (`internal/lifecycle/services.go`) provision per-app roles/databases by running the engine's client (`psql`/`mysql`/`valkey-cli`) in a throwaway `docker run --rm` container joined to the service network, connecting over TCP — *not* by `docker exec`'ing the long-running service container (`DECISIONS.md` 2026-06-15). This was the re-architecture the 2026-06-14 call gated managed-DB-in-production on: it keeps `EXEC` denied (the `docker run` family uses `POST /containers/create` + `/start` + `/attach`, all under the allowed `CONTAINERS`/`POST` families) and the brain off the service network (only the ephemeral container joins it). Readiness polls the service's compose healthcheck via `docker inspect` (`CONTAINERS`), not an exec'd probe. Managed DB therefore works under the proxy in production; dev (native raw socket) was never affected.

### Locked: control-plane images start by ID or digest

- **On a hosted box, no control-plane container starts from a local tag** (#688). `docker load` moves a tag to whatever image the tar names, and a box that builds a user's app loads a tar it does not trust. A moved `moose-caddy-acmedns:dev` would run that image as Caddy at the next recreate.
- **host-agent pins the images at every start, before it launches anything** (`internal/hostagent/brainlaunch/pins.go`). It looks up the image ID behind each local tag once, keeps it in `image-pins.json` beside the ledger, and from then on uses the ID: for the brain and the socket proxy it runs, for Caddy through `MOOSE_CADDY_IMAGE`, and for `moose-ui` in the staged compose. An image that a control-plane update brought is named by digest already and is left alone.
- **The IDs are not baked into the OS image.** A box loads its bundled images once, at first boot. An OS update that named newer IDs would name images the box does not have.
- **A pin wins over its tag,** also when Docker does not answer. When a pinned image is gone, the brain and the proxy are loaded from the box's own tarball again. An image that cannot be pinned keeps its tag and is logged, so a pin never stops a boot.
- **Where it does not hold yet.** The appliance starts Caddy from `caddy:2-alpine`, so builds must not be allowed there before that is pinned too. On a hosted box made before this, the brain container keeps the Caddy tag in its environment until a control-plane update makes a new one.
- **Every cloud boot checks it** (`cloud-assertions.sh` step 5f).

### Locked: host-agent runs under systemd as `Type=notify`

- Unit type **`Type=notify`**, not `simple`. host-agent calls `sd_notify(READY=1)` only after its UNIX socket is bound and accepting connections. Anything ordered `After=host-agent.service` (brain container, downstream services) sees a ready socket on first try — no startup races.
- **`Restart=always`**, `RestartSec=2s`, `StartLimitBurst=5` / `StartLimitIntervalSec=60s`. Crash → restart fast, but a sustained crashloop (5 in 60s) stops and surfaces failure. On stop, `OnFailure=moose-recovery.target` routes the box into recovery boot — host-agent itself broken means the brain can't run, so the dashboard isn't reachable and a separate rescue page is the only option (see `BOOT.md` # Failure → recovery target — the narrow cases).
- **Watchdog enabled.** `WatchdogSec=30s`; host-agent pings `sd_notify(WATCHDOG=1)` every ~10s from a dedicated goroutine. Converts a hung process into a restart. Conservative interval avoids false positives during long legitimate operations (backup tarball walks, large image pulls).
- **Ordering**: `After=moose-storage-ready.target docker.service network-online.target`, `Wants=network-online.target moose-storage-ready.target`, `Requires=docker.service`. host-agent starts even if storage assembly partially failed — it reads `/run/moose/health/storage.json` and forwards findings to the brain, which raises health issues per `HEALTH.md`. The brain is the single source of truth for "is it safe to write right now"; systemd ordering is best-effort, not strict-gate. Full boot-chain context in `BOOT.md`.
- **The runtime directory is preserved across a stop**: `RuntimeDirectory=moose` with **`RuntimeDirectoryPreserve=yes`**. The second line is load-bearing and not a tidiness choice. systemd deletes a `RuntimeDirectory=` when the unit stops and makes a **new inode** on start; the brain reaches the socket through a bind mount of that *directory*, and Docker resolves a bind mount when the container starts, not per call. So without `Preserve` a plain `systemctl restart host-agent` leaves the brain looking at the deleted inode with no `agent.sock` in it — every host-backed call fails, **login included** (the brain holds no password hash, `AUTH.md` # Identity primitive), and nothing closes the window, since the brain runs `restart=unless-stopped` and host-agent does not touch a running brain. The box then looks healthy from outside and nobody can log in until a reboot (#447). Preserving the directory also stops host-agent's own stop from deleting `/run/moose/health/storage.json`, which `moose-storage-verify` writes once at boot and never regenerates (`BOOT.md` # The storage-ready target). Nothing is leaked by keeping it: `/run` is a tmpfs, so a reboot clears it regardless, and host-agent unlinks a stale `agent.sock` before it binds.
- **Socket activation is deliberately deferred** — extra complexity with no win on an always-on appliance. Tracked in `NEXT.md` if we ever revisit. It is the canonical answer to "the socket must outlive the service", and it would additionally let connections queue in the kernel backlog through a restart rather than fail; `RuntimeDirectoryPreserve=yes` above buys the ~2s restart window instead of the permanent outage, which is the part that mattered (#447).

### Locked: host-agent hardening directives

host-agent is root, and its job is "do root things on the box": mount, useradd, write `/etc`, drive systemd. systemd constrains only what it can without getting in the way of that job (#667, `DECISIONS.md` 2026-11-13):

```
NoNewPrivileges=yes
LockPersonality=yes
```

These two are in `dist/systemd/host-agent.service`, and every cloud boot checks them on the running process (`dev/cloud/cloud-assertions.sh` step 1a), so PAM verify, `useradd`, the control-plane update, the OS update through RAUC and the folder pins all run under them in CI. The OS image installs no AppArmor profiles, so `NoNewPrivileges=` blocks no profile change on exec. host-agent is already root, so it gains nothing from a setuid binary in the first place.

**host-agent must mount in the host's mount namespace.** It bind-mounts each folder source at `/run/moose/folder-pins/<dev>-<ino>`, and Docker binds that pin into the app (`APP_ISOLATION.md` # Folder source pins). Docker can only see a mount made in the namespace it runs in, which is the host's. Any systemd line that gives the service its own mount namespace also stops its mounts from reaching the host, and `MountFlags=shared` does not bring that back. A pin made there would leave Docker an empty directory at the pin path. The app would then start on an empty folder with no error, and host-agent's own device and inode check of the pin would pass, because it runs inside the same private namespace. So the unit sets none of these lines. `cmd/host-agent-real/unit_test.go` fails if one is added, and the cloud `access` boot fails if a pin is not a mount in the host namespace or the app cannot read a file the host put in the folder.

This drops eight of the ten lines the section used to lock:

| Line | Why it is not set |
|---|---|
| `ProtectSystem=strict` | Makes a mount namespace. It would also make `/etc` read-only, and `useradd`, `chpasswd`, the time zone and the SSH and Samba config all write there. |
| `ProtectHome=true` | Makes a mount namespace, and hides `/home`. `prepare-folder`, the folder listing, the pins and making a user's home all need it. |
| `ReadWritePaths=` | Makes a mount namespace. With nothing read-only it has no job. |
| `PrivateTmp=true` | Makes a mount namespace. |
| `ProtectKernelTunables=true` | Makes a mount namespace (a read-only `/proc/sys` and `/sys`). |
| `ProtectKernelModules=true` | Makes a mount namespace (it hides `/usr/lib/modules`). |
| `ProtectControlGroups=true` | Makes a mount namespace (a read-only `/sys/fs/cgroup`). |
| `RestrictSUIDSGID=true` | No namespace, but it refuses any setgid bit, and host-agent makes the shared tree `/srv/moose/shared` setgid `02770` on every start (`brainlaunch.EnsureSharedTree`, `STORAGE.md` # Permissions). |

**`/home` stays narrow by API, not by systemd.** host-agent has no general filesystem-read API over `/home`. Any operation that touches a user's home directory is a narrow, named operation in `BRAIN_HOST_PROTOCOL.md`, not a generic file-read primitive. This is a deliberate constraint, not an oversight. `ProtectHome=` used to be named as what enforced it. It never shipped, and it cannot ship next to the ops that need `/home`, so the rule is held by the protocol and by review.

**What this costs.** A bug in host-agent can write anywhere a root process can. That is a limit on how far a bug reaches, not a breach control: host-agent can already start any unit through systemd, so a compromised host-agent is host compromise with or without these lines. Keeping the namespace lines by doing the pin mounts through a helper outside the unit was turned down for the same reason. It would split one root process into two, for a gain that only covers bugs.

Capability dropping (`CapabilityBoundingSet=`) is **not** used, for the same reason: host-agent's job needs the full root set (mount, cryptsetup, useradd, systemctl).

### Locked: host-agent launches the brain container

- During its own startup, after Docker is ready, host-agent pulls (if needed) and starts the brain container with Docker restart policy `unless-stopped`. After that, Docker keeps brain alive across host-agent restarts; host-agent does not actively supervise brain during steady-state operation.
- **One chain of custody.** host-agent owns every container on the box (apps, managed services, *and* brain). The reconciler pattern from `APP_LIFECYCLE.md` extends to brain naturally.
- **Lockstep version check happens at launch.** host-agent refuses to start a brain whose major protocol version it doesn't speak (per `BRAIN_HOST_PROTOCOL.md`). One actor owns both endpoints' lifecycles, so the check is a function call, not an out-of-band reconciliation. Concretely (#164): the brain image declares its wire-protocol major in the `moose.protocol.major` OCI label, and host-agent reads it (`docker image inspect`) and compares against its own `protocol.Major` before `docker run` — a mismatch, or a missing label, is a refused launch with a clear error, not a first-request failure.
- **What the brain container mounts** (`internal/hostagent/brainlaunch` `runSpec`), each at the same path it has on the host, because the Docker daemon resolves every bind source the brain writes into an app's compose as a host path:
  - the host-agent socket directory (`/run/moose`), to reach host-agent;
  - `/var/lib/moose`, the brain's state and the staged control-plane compose (`STORAGE.md` # What apps and users actually see);
  - `/etc/moose/profile`, read-only, when it exists, so the brain resolves appliance vs hosted (`ENVIRONMENT.md`);
  - **`/srv/moose/shared`**, read-write, the household shared tree (#519). Before a household folder app installs, the brain creates the elected `<Folder>[/<subfolder>]` under it, `root:moose-shared` `02770` (`APP_ISOLATION.md` # Volumes). host-agent makes sure the tree exists with that group and mode on every start, before the launch, on both profiles, and mounts it only if that worked: a bind of a missing source would make Docker create it `root:root` `0755`.
  - **Not `/home`**, and not the raw Docker socket. Personal folder sources are prepared by host-agent (`POST /v1/users/{username}/prepare-folder`, `BRAIN_HOST_PROTOCOL.md` # User info endpoints). A compromised brain is host compromise anyway (`THREAT_MODEL.md` B8), so this is not a breach control. It keeps a bug or a bad path in the large, LAN-facing brain from reaching into every user's `0750` home, and keeps home access a narrow named host-agent op (# Locked: host-agent hardening directives).
- A brain container's mounts are fixed when it is created, and host-agent leaves an existing brain container alone. So a new mount reaches a box when its brain is next created: a first boot, or a control-plane update, which recreates the brain from the same `RunSpecFor` (`UPDATES.md` # 8).
- The alternative — a separate `moose-brain.service` systemd unit — was rejected because it splits the update flow (host-agent already owns the brain+UI update stream per `UPDATES.md`) and moves the lockstep version check out-of-band into first-request failure.

### Locked: Caddy is moose substrate, runs as a container

- Caddy is **not a Tier-2 OS integration**. It needs no NET_ADMIN, no external auth flow, has no user-facing settings page; it's moose's own machinery, in the same bucket as the brain itself.
- Runs as a container, started by the brain alongside other moose-managed containers. Joins the moose Docker network and publishes host ports 80 and 443.
- Configured via Caddy's **admin API**: no Caddyfile on disk, no `caddy reload` shell-out. Atomic reloads, no file I/O. **Network-isolation invariant:** Caddy's admin API has no auth, so its only protection is that nothing untrusted can reach it. **App containers never join the control-plane network** (`moose-ingress`: the brain, Caddy, `moose-ui`, the socket proxy). Caddy reaches app upstreams by joining each app's own network (Caddy connects outward). An app that reached the admin API could rewrite the entire route table, including the owner-only gate on hosted.
- **As built (#608), on a box:**
  - **The admin API is a unix socket, not TCP.** Caddy is on every app's network, so anything it binds on TCP `0.0.0.0` is reachable from each app. The staged `caddy.json` sets `"admin": {"listen": "unix//run/moose-caddy/admin.sock"}`, and the control-plane compose binds `<MOOSE_CONTROL_PLANE_DIR>/caddy/` there (`protocol.CaddySocketDir`). No app mounts that dir. The brain reaches the socket by its host path, `/var/lib/moose/control-plane/caddy/admin.sock`, through its `/var/lib/moose` mount, and as real root it can open it whatever the mode. So Caddy listens on TCP only on `:80` and `:443`, the front door the internet gets too.
  - **host-agent creates the socket dir** on every start, before it launches the brain: mode `0700`, owned by the host id Caddy's root maps to (the `moose-remap` base when Docker runs the remap, else 0, `brainlaunch.EnsureCaddySocketDir`). Caddy runs with every capability dropped (# Locked: control-plane container hardening), so it can create its socket only in a dir it owns. Without this step Docker would create the bind source as host root, and Caddy's admin API would not start. The dir is named for Caddy, not for the admin API, so another brain-only listener can sit beside the socket: the probe socket does (#610, below).
  - **The brain reads the admin address from the staged `caddy.json`** (`lifecycle.ControlPlaneCaddyAdmin`), not from `MOOSE_CADDY_ADMIN`. The staged files are copied to a box once, at first boot, and an OS update never replaces them (`BUILD.md` # As built). So a box made before #608 has a TCP admin API on `0.0.0.0:2019` until it is moved (next bullet). host-agent still sets `MOOSE_CADDY_ADMIN=http://moose-caddy:2019` for a brain from before #608.
  - **The brain moves a box made before #608 to the socket (#612).** At its startup, before its compose up, a brain that finds TCP in the staged `caddy.json` makes `caddy/` (owned by the remap base from host-agent, checked against Docker), adds the `./caddy:/run/moose-caddy` bind to the compose, points `admin.listen` at the socket, force-recreates Caddy and waits for the socket (`lifecycle.MigrateCaddyAdminSocket`). If the socket does not answer, it puts both files back, Caddy goes back to TCP, and the next brain start tries again. It moves the box at once, without waiting for the revert window, and it is the one place the brain writes the staged compose (`UPDATES.md` # 8.3, `DECISIONS.md` 2026-10-13). Until a box takes a control-plane release with this, its apps can reach the admin API through Caddy's address on their own network (`THREAT_MODEL.md` B2).
  - **Apps installed before #608 are moved off `moose-ingress` at brain startup.** Their saved override still named it, so the startup reconcile rewrites it (the alias moves to the app network) and disconnects the main container from `moose-ingress` at once (`lifecycle.migrateOffIngress`). This covers every box, old or new. The disconnect does not depend on the override: every start asks the main container whether it is still on the network, running or not, and takes it off if it is. So a failed disconnect is logged as a warning and tried again at the next start. The one exception: an app with a clean override and a manifest the brain cannot read has no container name to ask for, so its check waits until the manifest reads.
  - **The brain attaches Caddy to each app's network** with `docker network connect` (the proxy allows `NETWORKS` + `POST`): after the network is created on install, and again on start. On uninstall it disconnects Caddy first, because Docker will not remove a network a container is still on. A Caddy **restart** keeps its networks; a **recreate** drops them. So after the startup reconcile, and on every health-poll tick (60s), the brain reads Caddy's networks with one `docker inspect` and reconnects any running app it is not on (`Manager.EnsureCaddyNetworks`). It never runs compose for this: the control-plane project is the brain's once, at startup (`EnsureControlPlane`). A recreate also starts Caddy from the bootstrap `caddy.json`, so its routes are gone too; the next bullet puts them back.
  - **The brain writes Caddy's config again when Caddy loses it (#613).** Caddy keeps no config across a recreate (`/config` is a `tmpfs`, below), and the staged `caddy.json` already holds the moose server, its trusted proxies and a catch-all with the brain's own `@id`, so none of those tells a fresh Caddy from a configured one. The brain therefore puts a mark of its own on the config once its startup writes are done: the `@id` `moose-configured` on the server's `trusted_proxies` object (Caddy strips `@id` keys before it reads a config, so the mark changes nothing in how Caddy runs). The mark is tied to the Caddy that got the writes: a full write starts by putting a `moose-configuring` `@id` on that object and reading its ETag (`caddy.Client.BeginConfig`), and the mark is a `POST` with `If-Match` on that ETag. Caddy computes the ETag from that one path, so the brain's other writes leave it alone, but a Caddy recreated in the middle answers `412` and gets no mark. At startup the mark is also skipped when any startup write failed. On every health-poll tick, just after the network check above, the brain asks `GET /id/moose-configured`. A `404` means Caddy runs on the staged file alone (a recreate, or a restart), and the brain writes the config again in the startup's order: the trusted proxies (`BeginConfig`), the probe server and the catch-all (`caddy.Client.RestoreServer`, which never resets the route list, because installs and starts may be writing routes at the same moment), on a hosted box the PROXY protocol listener for the default gateway (`ENVIRONMENT.md` # Shared ingress, #685), the hosted TLS policy and `:443`, the dashboard route, every app's route (the app for a running app, the splash for a stopped or failed one, each with its probe copy, `Manager.RestoreRoutes`), then the mark. A failed step stops there with no mark, so the next tick starts again. An app whose lock is held, or that is being installed or uninstalled, or whose write failed, is written on a later tick, under its lock, once it is free; the mark goes on before that, so a second recreate is still seen. So after a recreate every app answers again within one tick, with no brain restart. Until Caddy is back on an app's network its route answers `502` whatever the app does, so the `app-unresponsive` probe skips an app the last network pass left Caddy off (`Manager.CaddyOffNetwork`); a route written again cannot make a healthy app look down. Any other answer than `200` or `404` changes nothing. host-agent's updater still starts the brain last (`UPDATES.md` # 8), and the brain's startup writes everything anyway.
  - **The probe server (#610).** A second Caddy server, `moose-probe`, listens only on `unix//run/moose-caddy/probe.sock`, next to the admin socket, with `automatic_https` off. It holds a copy of every app route with no forward-auth gate, so the `app-unresponsive` probe can reach an owner-only app (`HEALTH.md` # Detector catalog). Like the admin socket, only the brain (through its `/var/lib/moose` mount) and host root can reach it; no app mounts the dir and it is on no network. That matters more here: the server serves every app with no owner-only gate. **The brain writes it through the admin API**, not in the staged `caddy.json`, because that file is copied to a box once and no update replaces it, so a server declared there would reach new boxes only. The brain writes it only when its admin API is on the socket, because only then is the dir bound into Caddy, and Caddy refuses a config with a listener it cannot open. `EnsureServer` writes the whole server at startup (listener, empty route list, a catch-all that answers `404` with `X-Moose-Probe: no-route`). Every app route write also writes the app's copy (`moose-probe-<instance_id>`), after the app route lands, and a removal removes both. A splash copy carries `X-Moose-Probe: splash`, so the probe reads it as no sample. A Caddy recreate loses the server with every route. The health tick that finds the brain's mark gone writes it again with every copy (#613, the bullet above), an app route write that finds the server missing writes it again before the copy (one lock over all probe copy writes, so two such writes cannot drop each other's copy), and a brain restart writes it with every route. Until then the probe reads a missing server or route as no sample.
- **In dev (`make dev`)** the admin API stays on TCP `:2019`, published to the host for the native brain (`dev/docker-compose.yml`). A unix socket does not cross a Docker Desktop bind mount on macOS, and dev runs no outside apps. The brain attaches the dev Caddy (`moose-caddy`) to app networks the same way.
- **The certificate store persists; the config does not.** Caddy's `/data` is a named Docker volume (`moose-caddy-data`, declared in the control-plane compose), so the ACME account key and any issued certificate survive a container recreate. Config is the opposite by design: the brain re-asserts every route and the hosted TLS policy through the admin API on its own startup, and again on the health tick that finds Caddy lost them (#613), so `/config` (Caddy's autosave of the last admin config, never read back — the container loads `caddy.json` explicitly and does not `--resume`) is a `tmpfs`. The split matters most on hosted, where a lost `/data` means a **new** Let's Encrypt order rather than a renewal: new orders get no ARI rate-limit exemption, and every hosted box lives under one registered domain (`onmoose.io`) whose "50 new certificates per 7 days" budget the whole fleet shares (#433). On the appliance `/data` holds only Caddy's local CA and instance id — no ACME runs there yet — so persisting it is free rather than load-bearing.
- **Catch-all 404 invariant.** Caddy's `moose` server always has a final route at the end of `routes[]` with `@id=moose-catchall` and no matcher, returning HTML 404 ("No app at this hostname"). The brain inserts dynamic per-app routes at index 0 (`PUT /config/apps/http/servers/moose/routes/0`, which inserts; a `POST` there appends) so the catch-all stays last. After that it changes a route only in place, by its `@id` (`PATCH /id/<id>`), so the route keeps its place ahead of the catch-all and a failed change leaves the old route serving (#520). On startup, and when it writes Caddy's config again after a recreate (#613), the brain calls `EnsureCatchAll` which re-installs the catch-all if missing — survives Caddy state loss, hand-edits, or config drift. Returning 200 empty for unmatched routes is a UX failure and breaks tests that can't distinguish "routed" from "no-match".
- **Updates ride the brain+UI stream**, not the Debian base stream — image tag in the release manifest, pulled and reconciled by host-agent + brain. Decouples Caddy version from Debian's release cadence.
- **Performance is a non-issue for the household workload.** Docker bridge networking adds microseconds per connection — invisible at household scale. The heaviest "big file" path (SMB transfers of media to/from laptops) bypasses Caddy entirely: SMB is a Tier-2 host service on port 445. DLNA likewise. Caddy carries HTTP app traffic only (Jellyfin/Plex/Immich streaming, dashboards, app UIs); even a household of 4K streamers is well below containerized Caddy's ceiling.
- **Memory overhead from containerization is negligible.** Containers are not VMs — same process, same RSS, no extra kernel or libc.
- **Escape hatch if needed:** `--network=host` recovers host-level networking at the cost of internal-DNS service-name routing. We don't expect to need it.

### Locked: the dashboard UI is a brain-launched container

- The dashboard ships as its own `moose-ui` container (`caddy:alpine` + the built UI bundle baked in — full deploy model in `WEB_UI.md`). It is **launched by the brain**, alongside Caddy and the docker-socket-proxy, as part of bringing up the control-plane stack — *not* by host-agent. host-agent's chain of custody stops at the brain (# Locked: host-agent launches the brain container); the brain owns every container downstream of itself, the UI included.
- **Why the brain and not host-agent:** the UI version is bound to the brain's API version (the bundle declares the API minor it requires; `WEB_UI.md` # deploy model), and brain+UI update as one stream (`UPDATES.md`). Keeping both launches under the brain means the version pairing is enforced by the actor that already owns it, not split across the host-agent boundary.
- The LAN-facing Caddy routes `/api/v1/*` (and the SSE/log streams) to `moose-brain` and everything else to `moose-ui` (`WEB_UI.md` # deploy model). Both are reconciled by the brain on startup the same way app containers are.

### Locked: control-plane container hardening

Every **app** container gets the same sandbox with no opt-out — `cap_drop: ALL`, `no-new-privileges`, a pinned `user:` — written by the brain into its override file (`APP_LIFECYCLE.md` # Locked: override file contents, `APP_ISOLATION.md` # Capabilities & privilege). The control plane's own containers had none of it until #431, which is backwards: Caddy terminates TLS, holds the hosted wildcard's private key, and carries an unauthenticated admin API. What each container runs now, and why:

- **`caddy` and `moose-ui`** (declared in `dev/control-plane/compose.yml`): `cap_drop: ALL` plus `cap_add: [NET_BIND_SERVICE]` — both are a Caddy binding `:80` (Caddy also `:443`), which is the one capability either needs — `security_opt: [no-new-privileges:true]`, and `read_only: true`. A read-only root costs Caddy nothing since #433 gave both its write paths somewhere to go: `/data` is the `moose-caddy-data` volume and `/config` a `tmpfs` (# Locked: Caddy is moose substrate). The certificate store still works under it — Caddy writes its keys to the volume, not the image layer.
- **`moose-docker-proxy`** (launched by host-agent, `internal/hostagent/brainlaunch`): `cap_drop: ALL` + `no-new-privileges`. It needs no capability at all: haproxy binds `:2375`, above the privileged range. This is the container holding the raw Docker socket, so it is where a bug is worth the most. `read_only` is **deliberately not set**: the upstream image's entrypoint writes its generated config to `/tmp` and haproxy writes `/run` and `/var/lib/haproxy`, so a read-only root would mean three `tmpfs` mounts pinned to another project's internal paths, which break silently on an image bump. Capability dropping is the part that carries the value here. Under the daemon-wide remap (`APP_ISOLATION.md` # User-namespace tiers) it also gets `--userns=host` and `--tmpfs /run`, below.
- **`moose-brain`**: no capability sandbox. The brain `chown`s app data directories to the uid it elects for an app (`APP_ISOLATION.md` # Runtime identity & data ownership), so `CAP_CHOWN` is load-bearing and `cap_drop: ALL` would break an install. Hardening it means naming the capabilities it does need and proving that set on a booted box. Until then the residual is recorded in `THREAT_MODEL.md` B2.

**Under the daemon-wide userns-remap.** The box's Docker daemon runs with `userns-remap` (`APP_ISOLATION.md` # User-namespace tiers, `DECISIONS.md` 2026-09-29). Both images turn the remap on (#530). The two host-agent flags below, `--userns=host` and the proxy's `--tmpfs /run`, are built and always passed (#526), so they also hold on a box built before #530, where the remap is off. The control plane splits like this:

- **The socket proxy and the brain run with `--userns=host`**, set by host-agent in `brainlaunch`. The proxy holds the raw Docker socket, which a remapped root could not use. The brain `chown`s app data to real host ids and writes the host's `/var/lib/moose` and shared tree as real root. host-agent always passes `--userns=host`, without asking Docker whether the remap is on: on a daemon without the remap the flag changes nothing, so it cannot drift from `daemon.json` and needs no extra Docker call. The control-plane update builds the brain from the same `RunSpecFor`, so a brain an update recreates keeps it.
- **The proxy also gets `--tmpfs /run`.** Docker keeps a host-userns container's image files owned by the remapped root, so on a remapped daemon the proxy's `/run` belongs to `base`, not to real root. With every capability dropped, real root has no `DAC_OVERRIDE` there, so haproxy cannot create `/run/haproxy.pid` and exits. A fresh tmpfs is owned by real root, so the pid file works. **No capability is given back.** `/tmp` is `1777`, so the entrypoint's generated config still works, and haproxy only reads `/var/lib/haproxy`.
- **The brain needs no change beyond `--userns=host`.** It keeps Docker's default capabilities (the residual above, #442), so the remapped owner of its own image files does not stop it. If #442 later drops its capabilities, any path the brain writes in its own image needs the same check the proxy needed.
- **Caddy and `moose-ui` stay remapped**, with the sandbox above. They need no host identity, and Caddy's `/data` volume is a named volume Docker creates in the remapped range. Their root inside is host uid `base`, which is the uid most remapped apps also run as (`THREAT_MODEL.md` B2).

All of this was proved on the booted hosted image in `../progress/userns-remap-ci-proofs.md`.

A container's capability set is fixed when the container is **created**, so declaring the sandbox is not enough to put an existing box under it — a restart does not re-apply the flags. Compose handles that for `caddy` and `moose-ui` (it recreates a service whose config changed). Nothing recreates the proxy, so `EnsureTransport` reads the existing container's capability set and **recreates it once** if it predates the sandbox, before the brain is launched. If that read fails, the box keeps the container it has and boots: a hardening check must not be the thing that stops a box starting. The recreate takes the proxy away before it can put the new one back, and nothing retries it later in the same boot, so the relaunch is retried a few times — a daemon that is briefly busy must not cost the box its only path to Docker.

What this does not do: it does not make a Caddy or haproxy bug harmless. It lowers what one is worth.

### Locked: implementation specifics

- **Language:** Go. Single binary. Static.
- **Internal structure:** clean packages (app manager, proxy manager, mesh manager, service manager, storage manager, identity, API server, backup orchestrator). Single process — no microservices.
- **State:** SQLite, single file in a persistent volume, for moose's own state. *Managed Postgres is for apps; SQLite is for moose.*
- **Reverse proxy:** Caddy, controlled via its admin API.
- **`host-agent` is and stays minimal** — bootstrap, brain supervision, OS-level updates. Anything that changes frequently lives in the brain, not here.

## Open questions

Tracked centrally in [`NEXT.md`](NEXT.md). Resolutions land back here (or in the relevant topical doc) plus `DECISIONS.md` if they flip a position.
