# App lifecycle

> How the brain actually controls apps — install, run, update, uninstall — on top of Docker. Companion to `CONTROL_PLANE.md` (architecture context), `APP_MANIFEST.md` (the contract being installed), `APP_ISOLATION.md` (the runtime enforcement of permissions), `BRAIN_HOST_PROTOCOL.md` (the reconciler pattern's host-side surface), and `MOOSE_NETWORK.md` (Caddy route registration for `.onmoose.io`).

## Locked: an app instance is a Docker Compose project

The brain's unit of management is a **compose project**, not an individual container.

- Project name: `moose-<instance-id>`.
- Every container the brain manages carries labels: `moose.managed=true`, `moose.instance_id=<id>`, `moose.manifest_id=<id>`.
- `main_service` (from the manifest) is the service the brain routes to and watches for health. Other services in the compose are siblings managed by the same lifecycle ops.
- Tier-3 per-user apps are N independent compose projects pointing at the same manifest+compose. Each has its own instance id, data dir, and slug.
- **Slug derivation (locked, see `DASHBOARD.md` # instance naming):** the bare manifest slug `<slug>` is first-come for any scope — the first instance installed wins the clean name. On a collision, a personal instance appends the owner (`<slug>--<user>`, double-dash separator); a household instance (no owner to name) gets a numeric suffix (`<slug>-2`, `<slug>-3`). Flat and single-label so it fits the one wildcard cert `*.<box-id>.onmoose.io` and resolves cleanly over mDNS. Slugs and usernames may not contain `--` or produce an `xn--` label prefix.

Door-1 (store) and Door-2 (custom compose) converge here: both produce a manifest+compose pair that the brain installs identically. The Door-2 path just synthesizes the manifest first.

## Locked: Docker driver is the `docker compose` CLI

Brain shells out to `docker compose` for lifecycle ops (`up`, `down`, `pull`, `stop`, `start`, `config`). The `compose` plugin binary ships in the brain image.

The Docker HTTP API (via the socket proxy) is used directly only for things the CLI handles poorly:

- `/events` stream for crash detection and health changes.
- Log streaming to the UI WebSocket.
- Image GC.
- Network creation (`moose-ingress` at brain startup, per-app `moose-app-<id>` on install, with Caddy attached to it).

**Why CLI for v1:** fastest path to a working system. Compose semantics stay upstream's problem; we don't reimplement them. The dev-loop and behavior match what app authors run locally with `docker compose up`. We can swap in the SDK later for hot paths if profiling demands it.

## Locked: on-disk layout per instance

```
/var/lib/moose/state/instances/<instance-id>/
├── manifest.yml              # author's, verbatim
├── compose.yml               # author's, verbatim
├── compose.override.yml      # moose-generated, regenerated on update
├── compose.pins.yml          # moose-generated folder pins, merged after the override (#604)
├── folder-pins.json          # what moose-folder-pins.service restores at boot (#604)
├── .env                      # moose-injected variables
├── manifest.yml.prev         # the previous generation an update keeps (# update + rollback):
├── compose.yml.prev          #   copies of the four files above as they were before the
├── compose.override.yml.prev #   last update; its image pins are in SQLite,
├── .env.prev                 #   instance_images_prev
├── update.json               # only while an update runs, or after a rollback that failed
├── data/                     # bind-mount root for all app data
│   └── ...                   # subdirs per the compose's bind mounts
└── snapshots/                # pre-update snapshot sets, kept 7 days (UPDATES.md # Pre-update snapshot)
    ├── pre-update-<old-version>.tar               # data_volumes minus cache_volumes
    ├── pre-update-<old-version>.<service>.pgdump  # a Postgres dump (.sql for MySQL/MariaDB)
    └── pre-update-<old-version>.json              # what the set holds; written last
```

The brain's install command is literally:

```
docker compose \
  -f compose.yml -f compose.override.yml \
  --env-file .env \
  -p moose-<instance-id> \
  up -d
```

All app data lives under `data/` via bind mounts. **No Docker named volumes for app data.** Authors write `./data/pgdata:/var/lib/postgresql/data` (admission refuses a variable in a bind source, `${MOOSE_DATA_DIR}` included). One backup root, one disk-usage view, one mental model.

## Locked: reconciliation is imperative, with a startup pass

The brain does **not** run a k8s-style reconciler loop. Each user action is a sequenced set of idempotent ops with explicit rollback. SQLite is the desired-state source of truth.

On brain startup, a reconciliation pass walks SQLite, lists containers with `moose.managed=true`, and fixes drift:
- `state=running` but no containers: `docker compose up -d`.
- `state=running` with containers up but the instance is flagged *pending-recreate* (a config/mail edit committed the override/.env, then its `compose up` failed): `docker compose up -d` to apply the committed env, then clear the flag (#268). The brain sets the flag at the failed edit (brain-commits-first), so a container left running on stale env converges on the next startup pass instead of waiting for the user to retry.
- `state=stopped` but containers running: `docker compose stop`.
- `state=updating`: the brain stopped in the middle of an update. Before anything else, the pass puts the old version back (# update + rollback # Crash recovery): the row becomes `running` with the failure recorded, or `update_failed` when the old version cannot be put back. No row is left `updating`.
- Every instance gets its Caddy route written again, because the brain clears Caddy's route list on startup. A `running` instance gets its real upstream (and its mDNS name re-published). A `stopped`, `failed` or `update_failed` instance gets its splash (`update_failed` shows the "failed" one), keyed on the stored host, with no mDNS re-publish, as in Stop. The splashes are written after every running instance's work, so a slow Caddy cannot spend the startup deadline on them first. They have their own short budget, so they still get a try if that work used the deadline up. This is also what repairs a route that a failed admin call left stale (#520).
- Orphan containers (labeled but no SQLite row, e.g. crash mid-install): tear them down.

The pass runs once, so it first waits for Docker to answer, for up to 15 seconds. The brain reaches Docker only through the socket proxy, and after a reboot Docker starts the proxy and the brain together, so the brain can be up a few seconds before the proxy answers. Without the wait the pass failed at its first `docker ps`, and every app answered 404 until someone stopped and started it (#540).

**Why imperative:** single-node appliance, one user clicking at a time. A reconciler is overkill. The startup pass plus per-step rollback covers every realistic failure mode.

## Locked: same reconciler pattern extends to all host-managed state

The startup-pass + idempotent-ops pattern above applies to apps (Docker containers). It applies **identically** to everything the brain manages on the host via `host-agent`:

- Tier-2 services (Tailscale enable/disable + sign-in state, Samba enable + share config, DLNA on/off).
- mDNS publications.
- Per-user SSH-access state and `authorized_keys`.
- Network configuration (DHCP vs. static IP, primary interface).

Each of these has a row (or rows) in SQLite expressing **desired state**. host-agent exposes `GET /v1/state/summary` returning **actual state** for all the same things. Brain reconciles at three triggers:

1. **On brain startup** — full reconcile pass before serving requests (same as the app pass above).
2. **On a 60-second heartbeat** — brain polls the summary, diffs against desired, surfaces or fixes mismatches.
3. **After every state-changing op** — verify the change took effect; if not, the op is `failed`, not `completed`.

**Drift policy — two cases, two responses:**

| Disagreement                                                              | Response                                                                                       |
|---------------------------------------------------------------------------|------------------------------------------------------------------------------------------------|
| Desired says X, actual says Y, **brain made the last change** (crash mid-step) | **Auto-reconcile.** Re-apply desired. Handles "brain crashed halfway through enrolling Tailscale" cleanly. |
| Desired says X, actual says Y, **something else changed state** (drift)   | **Surface, don't auto-fix.** Settings shows "SMB is disabled — your settings say it should be on. [Fix] [Update settings]" |

How brain distinguishes: every state-changing op records "I am about to apply this change" before issuing it. If reconciliation sees a mismatch where the last-recorded intent matches desired, the user (or another process) drifted it. If it matches neither desired nor actual, an in-flight op was interrupted — re-apply.

**Dangerous ops are excluded from auto-reconcile.** A `mkfs` or `apt dist-upgrade` interrupted halfway is not safe to re-run; the UI surfaces "an operation was interrupted while doing X — verify state before retrying." The `Dangerous` flag comes from the job-kind declaration (`BRAIN_HOST_PROTOCOL.md` # Failure semantics).

**Why same pattern for everything:** the discipline cost of "model desired state, make ops idempotent" is paid once per state-managing surface. Two reconciliation models would double the surface area for bugs without adding power.

## Locked: per-instance state machine

```
absent → installing → running ⇄ stopped
              ↓        ↓    ↑
            failed   updating ─→ running   (new version healthy, or rolled back
                        ↓                    to the old version on its old data)
                   update_failed            (the rollback could not bring the old
                        ↓                    version back)
                     running               (Start: finish the rollback, then start)
```

`failed` and `update_failed` are user-visible recoverable states with a "retry" / "view logs" / "uninstall" action, not dead ends. **`failed → running` is a retry**: the same Start op (# stop, start, uninstall), reachable straight from the dashboard tile (`DASHBOARD.md` # Tile, issue #154), with no uninstall/reinstall or SQLite surgery. The state is written to SQLite *before* the corresponding Docker op begins, so a crash mid-op leaves a known-recoverable state.

**After an update the row is `running` both when the new version is healthy and when the update was rolled back** and the old version runs again on its old data (#631, `DECISIONS.md` 2026-11-06). Many paths read `running` as "the containers are up": the startup pass brings a `running` app back after a reboot, Stop is legal only from `running`, the health and automatic-restart loops watch `running` apps, and the dashboard opens them. A rolled-back app is up, so it must stay in that set. The failure is kept apart from the state, in the instance's update-failure columns: the version that failed, the step (`pull`, `snapshot`, `start`, `health`, `refused`, `snapshot_restore`, `interrupted`), a short message and the time. A later good update to any version clears it. **`update_failed` means the old version is not running**: the rollback could not restore the data or the files, or the old version did not start again. It is treated like `failed`: the "failed" splash, and Start is the retry. A Start from `update_failed` first finishes a rollback that did not finish (it reads `update.json`), then runs as usual; a retry that still does not come healthy lands in `failed`, as any Start does.

## Locked: override file contents

The brain-generated `compose.override.yml` applies isolation and appliance behavior. **Locked contents, for every service in the compose:**

- Networks: attach to `moose-app-<instance-id>` (per-app bridge), where `main_service` also gets the `moose-<instance-id>-<service>` alias the route upstream dials. No service joins `moose-ingress`, the control-plane network. The brain attaches Caddy to the per-app network instead (`CONTROL_PLANE.md` # Locked: Caddy is moose substrate, #608).
- `container_name: moose-<instance-id>-<main-service>` pinned on `main_service` **only**. Without the pin compose names the running container with a replica suffix (`…-1`), and Docker's journald driver tags log lines with that suffixed name — breaking the per-app Logs tail's exact `CONTAINER_NAME` match (`LOGGING.md` # Per-app logs) while the network alias kept Caddy working. The pin makes the running container's name the same `moose-<id>-<service>` stem the brain already computes for the Caddy upstream and ingress alias. An explicit `container_name` makes the service unscalable; the main service is single-replica by design, and sidecars stay unpinned so the constraint never lands on an author's scalable workers. Same pattern as the managed services' fixed exec handle.
- `cap_drop: [ALL]`. No `cap_add` from an author, ever. The one `cap_add` the override carries is the brain's own fixed set for a `root_setup` app, on a remapped daemon only (`CHOWN`, `SETUID`, `SETGID`, `DAC_OVERRIDE`, `FOWNER`), and such a service also gets no `user:` pin (`APP_ISOLATION.md` # User-namespace tiers).
- `user:` pinned on every service, with two exceptions, both on a remapped daemon only: a `root_setup` app (above) and an `image_user` app. An `image_user` service gets no `user:` pin and no `cap_add`, so the image's own `USER` applies, remapped (`APP_ISOLATION.md` # User-namespace tiers).
- `userns_mode: host` on every service of an app in the host tier (a `folders` grant, `gpu: true` or `devices`), on a remapped daemon. Never together with `cap_add`, and never without a `user:` pin. An author's own `userns_mode: host` is still an admission rejection (below).
- `security_opt: [no-new-privileges:true]`, left out for a service whose compose already has that exact entry: Compose joins the two lists and refuses a repeat.
- `restart: unless-stopped` (forced — this is a home appliance, apps must survive reboots), **except for author-declared terminating jobs**, whose `restart:` is preserved verbatim. A "terminating job" is detected from the union of two signals: (a) the author set `restart: "no"` or `restart: "on-failure"` on the service, or (b) the service is the target of another service's `depends_on: {condition: service_completed_successfully}` — which catches the common case where the author omitted `restart:` entirely (Compose's default is `no`) and signal (a) alone would miss. Forcing `unless-stopped` on a one-shot init/migrate/seed job is catastrophic: the job exits 0, Docker restarts it, it never reaches the "completed" terminal state, and a completion-gate `depends_on` blocks `docker compose up -d` forever (`DECISIONS.md` 2026-06-05). **`main_service` is always forced long-running** regardless of these signals — a paranoid or buggy author can't accidentally exempt the actual app. Every service not detected as a job still gets forced `unless-stopped`.
- `devices:` mirroring `permissions.devices` from the manifest. Empty if not declared.
- The `moose-app-<id>` network is created with `internal: true` if `permissions.internet: false`.

The override **does not** touch images, env, command, entrypoint, healthcheck, ports, depends_on. It is purely additive-isolation, not a rewrite.

**`compose.pins.yml` is the folder-source companion.** It is generated before every `compose up` and `compose create` and merged after the override, so a `volumes` entry with the same container target replaces the override's real path with a pinned path. It carries only folder-source volumes; every other key still comes from the override. The override is never rewritten for a pin, so update, rollback and source detection keep reading the real path (`APP_ISOLATION.md` # Folder source pins, #604).

## Locked: admission policy

Admission is an **allowlist** (`DECISIONS.md` 2026-12-29). A compose may use the keys below and no other. A key that Compose adds later is refused until someone decides it is safe. A key belongs on the list when it changes nothing outside the app's containers, or when a rule checks its value. `x-` keys are always allowed. After these rules pass, the brain runs `docker compose config` to check the syntax.

**Allowed keys.**

- Top level: `services`, `networks`, `configs`, `name`, `version`.
- A service, what runs and when: `image`, `command`, `entrypoint`, `environment`, `working_dir`, `labels`, `healthcheck`, `depends_on`, `restart`, `init`, `tty`, `stdin_open`, `stop_signal`, `stop_grace_period`, `profiles`, `platform`, `pull_policy`, `expose`, `configs`.
- A service, its own memory, files and limits, or less than the default: `read_only`, `tmpfs`, `shm_size`, `ulimits` (not `rtprio`, `nice` or `rttime`), `cap_drop`, `mem_limit`, `mem_reservation`, `cpus`, `pids_limit`.
- A service, checked by a rule below: `volumes`, `volumes_from`, `env_file`, `networks`, `container_name`, `hostname`, `domainname`, `user`, `security_opt`, `deploy`.
- A `configs` entry: `content` only.
- A long volume entry: `type` (`bind` or `tmpfs`), `source`, `target`, `read_only`, `consistency`, `bind` (`create_host_path`), `tmpfs` (`size`, `mode`).
- `deploy`: `replicas`, `resources.limits` (`cpus`, `memory`, `pids`), `resources.reservations` (`cpus`, `memory`).
- A top-level network: `driver`, `internal`, `labels`, `attachable`, `enable_ipv6`, `external`.
- A service's `networks:` entry: `aliases`, `priority`, `gw_priority`.

So, among others, `ports`, `privileged`, `cap_add`, `build`, `extends`, `include`, `network_mode`, `pid`, `ipc`, `userns_mode`, `devices`, `logging`, `post_start`, `pre_stop`, `secrets` and a top-level `volumes` block are refused. For the keys people often paste, the message says what to do instead.

**Rules on the values.**

- `volumes:` must stay in the app's own folder. A bind source is a relative path that stays inside the instance dir after it is cleaned, like `./data/…`. Refused: an absolute host path, a path that leaves the folder, the folder itself (`.`, `./`, an empty bind source: it holds moose's compose files, `.env` and snapshots), a file or folder moose keeps there (the same list as `APP_MANIFEST.md` # C), a named volume, and a variable (`${X}`, `$X`) in the source or the type. Compose fills a variable in after this check, so `${MOOSE_DATA_DIR}/…` is refused too: write `./data/…`.
- A bind source inside another bind source of the same compose, in one service or across services (`./data` with `./data/sub`), is refused. The same source in several places is fine.
- A top-level network is the app's own: `driver` is `bridge` or left out, `external` is `false` or left out, and no value holds a variable.
- A service name, `container_name`, `hostname`, `domainname` or network alias must not start with `moose-`, or have a dot, or hold a variable.
- With `permissions.internet: false`, a service may list only networks marked `internal: true`.
- `user:` must not be numeric (`APP_ISOLATION.md` # Runtime identity & data ownership).
- `security_opt` may hold `no-new-privileges` (also `:true`) and nothing else.
- `env_file:` may name only the app's own `.env`.
- `volumes_from:` names a service of the same file, never `container:…`.
- `deploy.replicas` is at most 1. moose is a single-node appliance: a second replica buys no availability, Caddy routes to one upstream alias per instance, and the main service's `container_name` is pinned for the per-app Logs tail (# Locked: override file contents), which compose refuses to scale.
- The file holds one YAML document, and no tag such as `!reset` or `!override`. Compose would read either one differently from these rules.

Rejection messages name the exact field that failed. Catalog CI runs the same checks before publish.

**The checks run at install and at update, not at start.** An app installed before a rule was added keeps its compose and keeps running, and its data is not touched. A new version of it must pass.

**The policy is door-symmetric** — it runs identically for Door-1 (catalog) and Door-2 (custom paste). Door 2 differs only in its *manifest* (permissive defaults, synthesized, TOFU-pinned image), never in its *sandbox*; the host-rooting primitives above are refused for both, because on a multi-user box a container escape hits every member, not just the installer (`APP_ISOLATION.md` # Trust tiers, `DECISIONS.md` 2026-06-02). **Door 2 is admin-only**: `POST /api/v1/apps/custom` requires admin (members install store apps, personal scope only). A future door-asymmetric relaxation is parked in `NEXT.md`.

## Locked: env-var injection

Brain writes a `.env` file in the instance dir; compose auto-loads it. MVP variable set:

- `MOOSE_INSTANCE_ID` — opaque instance identifier.
- `MOOSE_APP_URL` — the routable URL for this instance (e.g. `http://photos.local`).
- `MOOSE_DATA_DIR` — absolute path to the instance's `data/` dir, for compose to reference in bind mounts.

The app's compose maps these to whatever variable names the app expects. No auto-rewrite.

Managed-service variables (`MOOSE_SERVICE_*`) and per-instance secrets (`MOOSE_SECRET_*`) are deferred — see `SERVICE_PROVISIONING.md`.

## Locked: image digest pinning

All app installs end up running against a `compose.override.yml` that pins every image as `image: name@sha256:...`. From the second `up` onward, the compose is byte-deterministic.

**For store (Door-1) apps, the digest comes from the published catalog** (`APP_STORE.md` # Trust model — catalog's `images` map). The promised digest is the *address the brain pulls*: it fetches `name@sha256:…` and never consults the tag. That is the binding from "the moose store promised this version" to specific bytes — a content-addressed pull cannot return anything else, so there is nothing to compare afterwards.

The tag in the manifest is a human-readable label, not a lookup key. This matters because tags are mutable in practice, not just in theory: a registry rebuilds the same version tag whenever the image's base is patched, so `nextcloud:34.0.1-apache` can name different bytes on different days. Pulling the tag would make the bytes a box runs depend on *when* it installed, and would turn every routine upstream rebuild into a failed install. Pulling the promised digest makes an upstream rebuild a non-event, and makes two boxes installing the same catalog version byte-identical. Whether a promise should be updated to newer upstream bytes is a curation decision, made where the catalog is built — never by the box, and never implicitly by the clock.

The one hard failure left on this path is the catalog contradicting *itself*: a compose pinned to `name@sha256:…` whose digest disagrees with the promise in the `images` map. That is a curation bug with no safe pick between the two, so the install fails and rolls back.

**For custom (Door-2) apps, the brain falls back to TOFU**: pull, resolve the digest via `docker inspect`, write it into the override. No external authority to compare against; the user pasted the compose themselves.

**A rate-limited pull is retried before the install fails.** A box pulls without logging in, so a registry counts its requests against a source IP that other traffic may share, and a short spike can answer 429 to one pull. When the pull error is a rate limit (`toomanyrequests`, or `429 Too Many Requests`), the brain waits and pulls again, with exponential backoff over about 30 seconds: 2, 4, 8 and 16 seconds (#586).

**When upstream fails, the brain tries the image's backup sources** (#588, `APP_STORE.md` # Backup image sources). A Door-1 image may list, next to its digest, an ordered list of other places that serve the same bytes. The pull step is, per image:

1. Pull `<upstream repo>@<digest>`.
2. On a rate limit, wait 2 seconds and pull upstream again. If it is still rate-limited, try each source in order, as `<source ref>@<digest>`. If every source fails, finish the backoff ladder on upstream.
3. On any other error from the registry or the network (unreachable, DNS, timeout, a 5xx, `manifest unknown`, 401, 403), try the sources at once.
4. Never move on a local error (the Docker daemon or its socket proxy is not reachable, the disk is full, the image store is read-only), on a cancelled install, or in offline mode. A source cannot fix these.
5. When every source fails, the install fails with **upstream's** error. Each source failure is in the brain log.

With no sources the step is the same as before: the backoff ladder on a rate limit, and any other error at once. Door-2 installs have no catalog entry and so no sources.

**The override names the reference that was pulled.** Docker refuses to tag a digest reference under another name (`refusing to create a tag with a digest reference`), so after a source pull the image exists only under the source's name. The override then pins `image: <source ref>@sha256:…`, and the stored pin keeps that reference too, so uninstall removes the image under the right name. The digest is the same either way, so the bytes are the same.

**Compose never pulls an app image by itself.** The override sets `pull_policy: never` on every service it pins. Compose's default (`missing`) would pull a missing image on `up` from the one reference in the override, which may be a source, with no upstream first and no backoff. Instead, before every `compose up` after install (start, the reconcile pass, and a recreate after a config or mail edit), the brain checks that each pinned image is in the local store and pulls any missing one through the same step as above. The reconcile pass at boot skips the backoff waits: it shares one short budget across every app, so on a rate limit it tries the sources at once and then leaves the app for a later start. If the bytes then come from somewhere else (upstream is back, or a different source), it rewrites the override and the stored pin to that reference. Instances installed before #588 have no `pull_policy` in their override, so compose may still pull for them, but the brain pulls first anyway.

Updates re-resolve (catalog for Door-1, fresh inspect for Door-2). The previous digest is kept in SQLite to power one-generation rollback.

**Offline (air-gapped) installs trust the catalog promise directly.** A baked box with no registry — the first-boot bootstrap, and the air-gapped QEMU full-stack lane (`TESTING.md` # Full-stack control-plane integration) — `docker load`s every image from the offline bundle and cannot `docker pull`. In this mode (the brain's `MOOSE_OFFLINE_INSTALL`), a pull failure is not fatal: if the image is already present locally, the **catalog-promised digest is the pin** — the offline bundle stands in for the registry as the trust anchor (a `docker save`/`load` image carries no `RepoDigest`, so the normal inspect-against-registry path can't resolve one). Two cases still hard-fail, to keep the air-gap honest: an image that is genuinely absent (the bundle is incomplete — the missing-image hard-fail the lane exists to catch), and a Door-2 install (no catalog promise to trust offline). Off by default: a box with a reachable registry pulls the promised digest from it as usual.

## Locked: install transaction

```
1.  Parse + validate manifest                 (no state)
2.  Parse + admit compose                     (no state)
2b. Read the remap, pick the userns tier      (no state; APP_ISOLATION.md # User-namespace tiers)
3.  Allocate slug, write SQLite row           (state: installing; the row carries the tier)
4.  Create instance dir tree
5.  Generate override + .env
6.  Pull images, resolve digests, rewrite override
7.  Create per-app network
8.  Register Caddy route (splash) + publish mDNS
9.  docker compose up -d                      (bounded by the health-wait budget)
10. Wait for main_service healthy             (default 120s; manifest may override)
11. Flip Caddy upstream from splash to main_service
12. Mark state: running
```

Failure handling:
- **Steps 1–2b:** clean fail, no state written. Step 2b refuses every install while Docker and host-agent disagree about the remap, and a `root_setup` or `image_user` install on a daemon with no remap.
- **An `image_user` app's image user** is read after the pull (step 6), because it comes from the image: each service's `Config.User`, a name looked up in the image's own `/etc/passwd` and `/etc/group` (`APP_ISOLATION.md` # User-namespace tiers). A user the brain cannot resolve, an id outside the remap range, or one bind dir that two services with different users share is refused there, with a plain message, and rolled back like any failure in steps 3 to 9.
- **Steps 3–9:** full rollback — unpublish mDNS, drop Caddy route, `compose down -v`, drop network, remove instance dir, delete SQLite row. Step 9's `compose up -d` runs under a context bounded by the health-wait budget (the same default 120s as step 10), so a pathological app whose completion gate never completes **fails the install cleanly** instead of wedging the brain indefinitely — a containment backstop independent of the terminating-job detection above.
- **Steps 10–11:** keep the instance dir (so the user can inspect logs). Caddy route stays registered but in "failed" splash mode. State: `failed`. The UI surfaces the failing step and last 50 lines of logs.

## Locked: update + rollback

Built in #631 (`internal/lifecycle/update.go`), in this order:

```
1.  Fetch the new package (manifest + compose), classify it      (no state; UPDATES.md # 4 As built)
2.  Re-run admission on the new manifest + compose                (no state)
3.  Write the row: updating; write update.json                    (state: updating)
4.  Pull the new images, resolve digests                          (the old version still runs)
4b. Image tier only: read the new images' users, refuse a change  (APP_ISOLATION.md # User-namespace tiers)
5.  Keep the previous generation: manifest.yml, compose.yml,
    compose.override.yml, .env → <name>.prev; current pins → instance_images_prev
6.  "updating" splash; docker compose stop                        (the old version stops here)
7.  Snapshot data_volumes + managed-service DBs → snapshots/pre-update-<old-version>.*
    (UPDATES.md # Pre-update snapshot)
8.  Write the new manifest, compose and pins; new secrets; provision a new
    managed service; bind dirs; make a new folder source ready; new
    override + .env; make the app network again when its internal flag
    does not match the new internet permission (then compose create
    --force-recreate)
9.  docker compose up -d                                          (bounded by the health budget)
10. Wait healthy                                                  (the health budget)
11. Flip Caddy to the real upstream; one row write: version, name, running,
    no known update, no failure
```

The order is set by the snapshot (#347, `UPDATES.md` # Pre-update snapshot # As built): it needs the app stopped, and it reads the manifest **on disk** to find the data volumes. So the old version stops at step 6, after the pull (the downtime is only the switch, not the download), the snapshot comes next, and nothing new is written before it.

**The folder binds of step 8** (#633) keep the host path the old override binds for every folder both versions declare, so an update binds exactly the source the installer elected. Only an update the owner allowed (`UPDATES.md` # Who gets prompted # As built (#633)) can change them: a folder the new version adds is bound with the install default (the owner's own folder for a personal app, the household's shared folder for a household app, the manifest's `default` subfolder for `pick-subfolder`) and made ready the way install does it (`prepareFolderSources`), and a `pick-subfolder` folder that becomes `whole` binds the whole folder from the same source. Since #657 (#655) `scope` means nothing, so the `whole` case is gone: a folder both versions declare always keeps its bind, a new required folder (or a skipped one that became required) gets its suggestion, a new optional one is left off, and the extra folders are kept while the new version declares `extra_folders` (`UPDATES.md` # What an allowed update turns on).

**The network of step 8** (#633). Docker cannot change the `--internal` flag of a network that exists, so when the flag of `moose-app-<id>` does not match the new version's `internet` permission (in either direction), the brain takes the containers on it now off it (Caddy), removes it, creates it with the new flag, puts them back, and makes the app's stopped containers again from the files on disk with `docker compose create --force-recreate`. That is needed because a container on a removed network cannot start, and compose does not see the change; `create` keeps their anonymous volumes and starts nothing. `update.json` records it first (`network_remade`), and a rollback, after it puts the previous files back, makes the network and the containers again for the old version's flag.

**The health budget** of steps 9 and 10 is `max(120s, health_probe.start_period + 60s)`, with the 60s default `start_period` when the manifest declares no `health_probe` (`APP_MANIFEST.md` # B). With the defaults it is 120s, as for install. A slow app is not rolled back for being slow.

**What a failure does depends on how far the update got:**

- **Steps 1 and 2** (a class the box does not apply, admission): nothing changes; the reason is stored for the tile (`UPDATES.md` # 4 As built).
- **Steps 3 to 5** (the pull, the image-user check, keeping the previous generation): the old version never stopped. The row goes back to `running` and the failure is recorded. The new images are removed when nothing uses them.
- **Steps 6 and 7** (the stop, the snapshot): nothing new was written. The old version is started again on its own files and data, and the failure is recorded. This is "no snapshot, no update": `ErrSnapshotNoSpace` gets its own message, so the user knows to free space.
- **Steps 8 to 11**: the rollback. Stop the new containers (nothing below runs until Docker says none is left, `UPDATES.md` # As built (#631)), **restore the snapshot from step 7** (untar the data volumes, restore each managed-service DB from its dump), put the `.prev` files and the previous pins back, drop a managed service and the secrets the new version added, then `up -d` the old version with its pinned digests and wait for it healthy. The row is `running` with the failure recorded (# per-instance state machine). If the restore or the old version's start fails, the row is `update_failed`.

One generation of rollback history: step 5 replaces any older previous generation, and its images are removed when nothing uses them. After a rollback the previous generation is dropped, since it is the current one again. The previous generation of a good update stays for the rollback button, with the update's record as `update.prev.json` (what it added). An update that does not go through keeps the generation before it: it copies the `.prev` files and `update.prev.json` to `<name>.old` first, and puts them back with the previous pins when it fails, so the way back to the version before is not lost (#634). A **rollback by hand** (`UPDATES.md` # 4 As built (#634)) is steps 8 to 11's rollback run later from that record: stop, restore the snapshot, put the previous generation back, drop what the update added, start the old version, with `update.json` marked `rollback` so the startup pass and Start finish it. Snapshots are removed after 7 days (`PruneSnapshots`), and the same pass removes the previous generation and its images (#634). Uninstall removes the previous generation's images with the current ones (`reclaimImages` counts `instance_images_prev` as in use while the instance exists).

**The previous generation and the record live in the instance dir** (# on-disk layout per instance). `update.json` says how far the update got: the two versions, whether the previous generation is complete, whether the snapshot is complete, whether new files may be on disk, what the new version added (managed services, secrets), and the image pins to remove later. It is written before each step a rollback must undo, and removed when the update or its rollback ends. It stays only after a rollback that failed, so a Start can finish it.

**Crash recovery.** The startup pass (# reconciliation) looks for `updating` rows before anything else. With no `update.json` the update had changed nothing: the row is `running` again. With one, the pass stops the containers, restores the snapshot if it was complete, puts the previous generation back if new files may have been written, drops what the new version added, brings the old version up, and records the failure as `interrupted`. If that cannot be done, the row is `update_failed`. A restore can run again, so a brain that stops during the recovery is safe too.

**Isolation is the install's.** The tier and the runtime identity are fixed for the life of the instance (`APP_ISOLATION.md` # User-namespace tiers), so an update writes its override with the instance's stored tier, its allocated service identity, its owner's home, and the folder sources the installer elected, read back from the old override. An update that would change any of them is refused at step 1 (or 4b for the image tier's users).

## Locked: stop, start, uninstall

- **Stop:** `docker compose -p moose-<id> stop` (never `down` — containers, per-app network, Caddy route, and mDNS name all stay in place; only the running processes halt, freeing CPU/RAM). The Caddy route flips to the moose-styled "this app is stopped" splash. State: `stopped`. Legal only from `running`; any other state is a 409. Note this frees the *app's* footprint only — a shared Tier-1 managed service (Postgres/MySQL) the app uses stays running, since it's brain-owned and shared (`SERVICE_PROVISIONING.md`).
- **Start:** `docker compose -p moose-<id> up -d`, **not** `compose start` (`DECISIONS.md` 2026-06-10). `start` only restarts the existing stopped containers: it re-runs already-completed one-shot jobs and ignores `depends_on` ordering; `up -d` is the same op the reconcile pass uses, so dependency ordering and completion-gate jobs (# override file contents) behave exactly as on install, and it's idempotent. State is written `running` **before** the docker op (brain-commits-first), so a crash mid-start leaves a `running` row the reconcile pass finishes, the same recovery path a reboot takes. Start also **re-asserts the mDNS name, not just the Caddy route** (the same idempotent `host.Publish` install and the reconcile pass use), so an app recovered via Start after its `<slug>.local` went dark (a mid-life host-agent restart that dropped the process-local Avahi entry group, or a prior install that failed before publishing) resolves by name again without waiting for a brain reboot; the published name keys the starting splash, the real upstream, and the failed splash alike. Stop, by contrast, never re-publishes: the stopped splash keeps resolving on the install-time announcement, which is intended. The route flips to the "starting" splash, then to the real upstream once `main_service` is healthy; a start that comes up but never goes healthy lands in `failed` with the "failed" splash, exactly like an install health-timeout. Legal from `stopped` (start), **`failed`** (the click-to-retry recovery, `DASHBOARD.md` # Tile, issue #154) **or `update_failed`** (an update whose rollback did not bring the old version back, # update + rollback, #631); any other state is a 409. Retrying a failed app is *exactly* a Start (same `compose up -d`, health-wait, splash→upstream flip, and mDNS re-publish), so it lands in `running` on success or back in `failed` (via the same failed-splash path) if it still won't come healthy, giving a `failed` instance a UI recovery path that needs neither uninstall/reinstall nor hand-editing SQLite.
- **Uninstall:** confirm dialog with a "keep data" checkbox (default: delete).
  - **Delete:** `compose down -v`, remove route + mDNS, `rm -rf` instance dir, then **reclaim images** — `docker rmi` each `repo@sha256:…` the instance ran, skipping any image another installed instance still references (cross-checked against the `instance_images` table *after* the SQLite row is deleted, so "still referenced" is just every remaining row). Best-effort: an image docker refuses to drop (held by another tag or a stopped container) is logged, never fatal — images stay pinned-and-tagged, so a plain `docker image prune` would not reclaim them, which is why the targeted `rmi`-by-digest is needed. Scope is the *uninstall* case only; a recurring sweep for **update**-orphaned images (the previous image kept 7 days under # update + rollback, `UPDATES.md`) needs a scheduler seam the brain lacks and stays deferred (`NEXT.md` # Container image cleanup).
  - **Keep:** same, but move instance dir to `/var/lib/moose/archive/<id>-<timestamp>/` first. SQLite retains a tombstone row. Re-import path is a follow-up.

## Locked: automatic restart of an unresponsive app

When an app's `app-unresponsive` health issue stays raised long enough, the brain restarts it by itself (`HEALTH.md` # Automatic restart, #598). The wait, the limits and the opt-out live there. The mechanism lives here:

- **It is a Stop then a Start, under one lock.** `compose stop`, then the same steps Start runs: the mDNS re-publish, the "starting" splash, `compose up -d`, Caddy's app networks, the health wait and the flip to the real upstream. So the route, the limits and the env are applied exactly as when a person stops and starts the app.
- **The row stays `running`.** Unlike a manual Stop, the restart never writes `stopped`. A brain that dies halfway leaves a `running` row, so the reconcile pass brings the app back up instead of keeping it stopped. A restart that does not come healthy lands in `failed` with the "failed" splash, like a Start.
- **It never waits for another operation.** It takes the per-instance lock only when it is free (# concurrency). If an install, a stop, a start, an uninstall or a config or mail edit holds it, the restart is skipped for that tick. It also refuses any app that is not `running`, and any app whose per-app setting is off, read from the row under the lock so a switch flipped during a slow health tick still holds. These checks happen before the brain counts the restart. The restart reads the manifest before it stops anything, and writes no state, so it cannot fail between the stop and the start on a store or file error and leave the app down.
- **It is counted before it runs.** Once the checks pass, the restart is counted in the app's row (`auto_restarts`, with the time it began), still under the lock and before any work. That count is how the brain gives up after 3 restarts that did not help (`HEALTH.md` # Automatic restart, #620), and it must survive a brain that dies halfway. A failed write refuses the restart. A person's Start sets the count back to 0, so the app gets a fresh hour.
- **It runs off the health tick.** The restart can take as long as a start, so it runs on its own goroutine, and the health poll keeps its pace.

## Locked: crash detection

Docker's own `restart: unless-stopped` (forced by the override) handles transient crashes — the brain does not intervene.

The brain subscribes to Docker's `/events` stream filtered by `moose.managed=true`. Container die / health_status / restart events update the per-instance health view. If `main_service` dies more than 5 times in 60 seconds, the brain marks the instance `unhealthy` in the UI (state stays `running` — Docker will keep trying — but the dashboard shows a "needs attention" badge with a logs link).

## Locked: reboot behavior

Host reboots → Docker starts → containers with the forced `restart: unless-stopped` come back → brain starts → reconciliation pass corrects any drift. Apps that were `running` before reboot are `running` after; apps that were `stopped` get stopped again by the reconciliation pass if Docker brought them up.

## Locked: slug allocation

The manifest lists `preferred_slugs` in priority order. The brain picks the first one that's free, where "free" means: not used by another installed instance, and not in the reserved list.

Reserved (cannot be used by apps): `api`, `admin`, `dashboard`, `moose`, `host`, `setup`, plus any name the brain itself serves.

If every preferred slug is taken (rare — two apps both wanting `photos`), append a numeric suffix: `photos-2`, `photos-3`, … The chosen slug is persisted in SQLite and never changes for the lifetime of the instance.

Per-user disambiguation (when `multi_user: per_user` apps ship) is deferred until that feature is built.

## Locked: mDNS ownership — host-agent owns Avahi

Avahi runs on the host as a normal Debian service (`avahi-daemon`). It needs host networking for multicast on UDP 5353; running it in a container is awkward.

The `host-agent` owns the Avahi integration and exposes a narrow `publish/unpublish hostname` RPC over the host-agent ↔ brain channel. The brain calls this RPC during install (publish) and uninstall (unpublish). The brain never talks to Avahi directly.

**Mechanism:** `publish` calls Avahi's DBus API (`EntryGroupNew` → `AddAddress` → `Commit`) to announce an A record for `<slug>.local` pointing at the box's LAN IP; on a name collision it retries once with the box-qualified `<slug>-<box>.local` and returns whichever name won. `unpublish` frees the entry group. (An earlier static-service-file approach was abandoned — Avahi static files announce *services*, not bare A-record aliases; see `DISCOVERY.md` # Per-app A records and `DECISIONS.md` 2026-05-24.) The brain uses the **returned** name for both the Caddy route and the displayed URL, so the two never disagree. The full mechanism (record types, interface scoping, conflict handling, single-label rationale) lives in `DISCOVERY.md`.

**Readiness gate:** `publish` is a Pattern-B job (`BRAIN_HOST_PROTOCOL.md`) — host-agent writes the file, then waits on Avahi's DBus for `EntryGroup.StateChanged → ESTABLISHED` (typically <1s, but a real propagation step) before returning success. The brain does not mark the app `ready` until publish completes; an unannounced name behind a live Caddy route is a confusing "browser timeout" failure mode we structurally prevent.

**Why:** matches the layering principle — host-agent owns host resources, brain owns app logic. The alternative (bind-mounting Avahi's D-Bus socket into the brain container) would expand the brain's host attack surface for no real benefit. The brain has the most code and the broadest exposure; keeping it sandboxed from host services is worth a small RPC.

Side benefit: host-agent already needs a brain-facing channel for OS updates and storage management. Avahi publish/unpublish is one more method on the same interface, not a new dependency.

## Locked: Caddy route registration timing — register early, with a splash

When the install transaction reaches step 8, the brain registers the Caddy route immediately, pointing at a moose-served splash page ("Photos is starting up…", auto-refreshing). Once `main_service` is healthy, the brain flips the Caddy upstream from the splash to the real container (step 11).

**Why:** registering only after the container is healthy leaves `photos.local` returning *connection refused* (or NXDOMAIN, since mDNS isn't published yet) for up to 120 seconds after the user clicks install. That looks broken; the splash looks intentional.

The same splash machinery serves three user-visible states with consistent vocabulary:

- **Starting** — during install or first start.
- **Stopped** — for manually stopped apps.
- **Failed** — install or update failure, with a "view logs" link.

Mechanically: the brain owns two route variants in Caddy's config per instance and swaps between them on state transitions. A swap is one admin call that replaces the route in place by its `@id` (`PATCH /id/moose-app-<id>`), so it lands whole or changes nothing: if the call fails, the old variant keeps serving and the caller gets the error (#520). A call that got no answer at all (a reset or refused connection) is tried again a few times. A timed-out call is not. Only when no route has the `@id` yet is the route inserted, at index 0. The brain never removes the old route before it writes the new one, because a failed write would then leave the app with no route and every request would fall through to the catch-all. mDNS publish happens at the same moment as the splash registration — both make the hostname reachable.

If the box is enrolled with onmoose.io, the brain registers **two hostnames** per app (a `.local` HTTP route and a `<slug>.<box-id>.onmoose.io` HTTPS route). Both go through the same splash → real-upstream flip. Dashboard tile-clicks default to the `.local` URL; apps with `requires_https: true` in the manifest open the `.onmoose.io` URL instead. See `MOOSE_NETWORK.md` for why `.local` is the canonical user-facing URL.

## Locked: concurrency

- **Per-instance mutex:** one lifecycle operation at a time per instance. An update holds it for its whole run, rollback included.
- **Global semaphore:** at most 3 concurrent installs or updates, to bound system load on small boxes. Built in #631: one limit of 3 (`Manager.heavy`) that an install and an update each take for their whole run. A fourth waits for a slot. The nightly window runs app updates one at a time anyway (`UPDATES.md` # 4 Update window, #632); the limit is for installs and updates people start.
- **Image pulls:** deduplicated by the Docker daemon itself; the brain doesn't coordinate.

## Deferred: lifecycle hooks

The manifest's `hooks:` block (`post_install`, `pre_update`, `pre_backup`, etc.) is **not in MVP.** Apps run their own migrations on container start; the **pre-update snapshot** (`UPDATES.md` # Pre-update snapshot) is the v1 safety net for app-driven schema migrations that go wrong.

When hooks return, they will be designed as **one-shot container images**, not in-container scripts. The manifest will reference a hook image (e.g. `pre_update: { image: photoprism/migrator:2.4.1 }`); the brain runs it as a transient container with the app's volumes attached. This respects closed-source images natively and removes the "main_service needs a shell" constraint.

The author-provided `pre_update` hook, when it returns, *replaces* the brute-force tar for apps that ship one. The brain's snapshot stays the safety net for apps that don't. A `post_update_rollback` hook fired only when `post_update` fails is sketched in `APP_MANIFEST.md` # F for apps that need bespoke recovery — also deferred.

## Open questions

Tracked centrally in [`NEXT.md`](NEXT.md).
