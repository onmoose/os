# Architecture (as built)

What exists in this repo today and how the pieces are wired. This doc is the
**current state** — design intent lives in [`specs/`](specs/), per-change history
lives in [`progress/`](progress/). When the code changes, this doc changes in
the same PR.

## Components

Five real processes/artifacts make up a running moose right now. Three are Go,
one is JavaScript, one is a container we don't write.

| Component | Lives in | What it is | Status |
|---|---|---|---|
| **`moose-brain`** | `cmd/brain/`, `internal/` | The control-plane daemon. Owns SQLite state, the REST+SSE API, the app lifecycle, and the Caddy config. One Go binary. | Real |
| **`host-agent` (fake)** | `cmd/host-agent/` | Privileged side used in the inner dev loop. Speaks the real `BRAIN_HOST_PROTOCOL.md` wire format over a UNIX socket; the host operations themselves (Avahi, LUKS, PAM, apt) are stubbed in memory. | **Fake** (real wire, canned ops) |
| **`host-agent-real`** | `cmd/host-agent-real/`, `internal/hostagent/` | The real privileged binary. Seam-injected reporters: PAM password verify (`pamverifier`), `/proc` system sampling (`procsource`), disk usage, RAM pressure, journal streaming, service health, reboot-required flag, user manager, system time-zone setter (`timezone`, `timedatectl set-timezone` — the first-run wizard's Step 3, wired in both build profiles), per-account SSH access (`sshaccess`, #463 — renders `sshd_config.d/moose-allowed.conf` whole from the enabled set, validates with `sshd -t`, and starts or stops sshd so :22 is open only while someone has SSH on; also writes the hosted owner's no-password sudo rule `/etc/sudoers.d/moose-owner` while the brain asks for it, checked with `visudo -cf`, and removes a stale one at every start, #602; wired in both build profiles). Discovery is real: per-LAN-interface Avahi announcements (`avahipublisher`) driven by the NetworkManager LAN set (`netstate`), with an avahi-daemon.conf allowlist sync and IP-change replay. Seeds the brain's Docker transport then launches the brain container on startup (`brainlaunch`: `EnsureTransport` creates `moose-ingress` + runs the `docker-socket-proxy`; `EnsureCaddySocketDir` makes `/var/lib/moose/control-plane/caddy/` mode `0700`, owned by the uid Caddy's root maps to, for Caddy's admin socket, #608; `Launch` docker-loads the bundled image if absent, lockstep `moose.protocol.major` OCI-label check, `docker run --restart unless-stopped` on the ingress net with `DOCKER_HOST` at the proxy). Before the launch it makes sure the household shared tree `/srv/moose/shared` exists as `root:moose-shared` `02770` (`brainlaunch.EnsureSharedTree`) and mounts it into the brain at the same path, so the brain can prepare shared folder sources (#519). Personal folder sources are prepared by host-agent itself, over `POST /v1/users/{username}/prepare-folder` (`usermgr`, a walk that never follows a symlink), so the brain never mounts `/home`. Since #657 that op takes any path with no dot level and a first level other than `bin` (`hostagent.ValidUserFolderPath`, shared by the real and the fake agent); the rest of the folder limit is the brain's check. Since #658 the op answers `made_top` (whether it made the first level), and `GET /v1/users/{username}/folders` lists one level of folders for the folder chooser (`usermgr.listUnder`, the same `O_NOFOLLOW` walk, names only). The A/B OS update on the hosted build (`osupdate`, #563: RAUC install into the other slot, switch in the window, trial boot, revert). On the hosted build, the IPv4 default gateway behind `GET /v1/network/gateway` (`defaultgw`, #685: the kernel's default route, which the brain writes into Caddy as the one address it takes a PROXY protocol header from, `ENVIRONMENT.md` # Shared ingress), and the host side of building a user's app (`buildbox`, #727: the copy of the folder, the build disk, the swap and the memory slice; it refuses a build when `moose-build-sandbox.service` did not load the builder's AppArmor profile and firewall rules). Host ops not yet wired: LUKS/TPM, NM configuration (WiFi setup, `/v1/network/*`). A build-tagged slim **`hosted`** profile (`go build -tags hosted`, #204/C1c) compiles the discovery/NetworkManager stack out for the cloud image — `avahipublisher`/`netstate` unwired, no-op publisher, nil `Net` — keeping the same PAM/user-mgmt/health-system/brain-launch seams (`cmd/host-agent-real/wiring_appliance.go` vs `wiring_hosted.go`). | Partial — see "What is not built yet" |
| **Caddy** | `dev/caddy.json`, `dev/docker-compose.yml` | Reverse proxy. Terminates `*.local` (appliance) or `*.<box-id>.onmoose.io` over real Let's Encrypt HTTPS (hosted, via a custom acme-dns build) and routes to app containers + the brain. Configured live by the brain via Caddy's admin API. | Real (container) |
| **`web-ui`** | `web-ui/` | Vue 3 + Vite + TanStack Query dashboard. Talks only to the brain. Tailwind 4 with the `@theme` tokens of `specs/DESIGN.md`; `reka-ui` + `cn()` are present as shadcn-vue scaffolding, but the owned components in `components/ui/` (`Button`, `Heading`) are hand-written, not pulled through the shadcn CLI (#261). The catalog install is a set of steps, one need per step with the saved accounts listed and one picked, and the last step installs; an app with no steps installs from the App page (`INSTALL_STEPS.md`, `DASHBOARD.md` # Install authorization). Internal code architecture: [`dev/web-ui.md`](dev/web-ui.md). | Real |
| **SQLite** | `$STATE_DIR/moose.db` | The brain's only persistent store. Schema + queries in `internal/store/`. | Real |

Plus the **Docker daemon** on the host, which the brain drives with the
`docker compose` CLI (`internal/lifecycle/docker.go`). Each app runs on its own
`moose-app-<id>` network, and the brain attaches Caddy to that network
(`docker network connect`) so Caddy reaches the app's `main_service` by its
`moose-<id>-<service>` alias. No app joins `moose-ingress`, the control-plane
network of the brain, Caddy, `moose-ui` and the socket proxy (#608). On a box,
Caddy's admin API is a unix socket in `/var/lib/moose/control-plane/caddy/`,
which only the brain mounts; in dev it is TCP `:2019`.

## How the wires connect

```
                           ┌─────────────────────┐
        browser ─────────► │      web-ui         │
                           │ (Vue, TanStack Q.)  │
                           └──────────┬──────────┘
                                      │ HTTP + SSE
                                      ▼
                           ┌─────────────────────┐    docker compose CLI
                           │     moose-brain     │ ──────────────────────► Docker daemon
                           │                     │                                │
                           │  api / lifecycle    │ ─── Caddy admin API ──► Caddy ─┘
                           │  store / catalog    │  (unix socket on a box)  │
                           │  auth / audit       │                          ▼
                           │  caddy / events     │                       app containers
                           └──────────┬──────────┘                (each on its own moose-app-<id>
                                      │                            net, which Caddy joins)
                                      │ HTTP/JSON over UNIX socket
                                      ▼
                           ┌─────────────────────┐
                           │  host-agent (fake)  │
                           │  in-memory state    │
                           └─────────────────────┘
```

**Each arrow, in one line:**

- **browser → web-ui:** Vite dev server in dev; the brain serves the built
  bundle in prod (planned). The UI is plain SPA, no SSR.
- **web-ui → brain:** REST under `/v1/*` (OpenAPI generated by huma) for
  reads/mutations; SSE under `/v1/events` for install/lifecycle progress. Auth
  is an opaque cookie minted by `internal/auth`; the middleware in
  `internal/api` gates every mutation. See `specs/BRAIN_UI_PROTOCOL.md`.
- **brain → Docker:** the brain shells out to `docker compose` per
  instance. The compose file is held verbatim from the manifest — the brain
  never rewrites it. Driver interface lives in `internal/lifecycle/` (the
  consumer), implementation in the same package.
- **brain → Caddy:** the brain POSTs JSON to Caddy's admin API to add/remove
  site blocks per app. On a box the API is a unix socket, and the brain reads
  its address from the staged `caddy.json` (`lifecycle.ControlPlaneCaddyAdmin`),
  so a box made before #608 keeps its TCP `:2019` until the brain moves it: at
  startup, before its compose up, the brain edits one line each of the staged
  `caddy.json` and `compose.yml`, recreates Caddy and checks the socket, and puts
  the files back if it does not answer (`Manager.MigrateCaddyAdminSocket`, #612).
  The brain also attaches Caddy
  to each app's network on install and start, takes it off before uninstall
  removes the network, and puts it back after the startup reconcile and on
  every health tick if a Caddy recreate dropped it (`Manager.EnsureCaddyNetworks`).
  On a box whose admin API is on the socket, the brain also writes a second Caddy server, `moose-probe`, on `caddy/probe.sock` next to the admin socket, with a copy of every app route and no forward-auth gate, and the `app-unresponsive` probe dials it (#610). When that issue stays raised for 5 minutes, the same detector restarts the app through `lifecycle.BeginRestart` (`cmd/brain/autorestart.go`, #598): the wait doubles with each restart (5, 10, 20 minutes), never for an app that is not running, has an operation in flight or has its per-app `auto_restart` setting off, and each restart is an `app.restart.auto` audit record. After 3 restarts that did not help, the brain gives up on the app for good (#620): the count is in the app's row (`instances.auto_restarts`, written by `BeginRestart`), and only a real healthy sample, a person's Start or a change of the setting resets it. An app that recovers between restarts is also capped at 3 restarts in any hour, in memory. The brain writes it through the admin API, so every box gets it with a control-plane release, and an app route write that finds it missing (a Caddy recreate) writes it again. A Caddy recreate while the brain runs loses all of Caddy's config, and the brain writes it again on the next health tick, before the probe runs (#613, `cmd/brain/caddyrestore.go`): once its startup writes are done the brain puts a mark on Caddy's config (the `@id` `moose-configured`, `caddy.Client.MarkConfigured`, with `If-Match` on the ETag `BeginConfig` read, so a Caddy recreated in the middle is not marked), and a tick that finds it gone writes the trusted proxies, the probe server and the catch-all (`caddy.Client.RestoreServer`), the hosted TLS policy, the dashboard route and every app's route or splash with its probe copy (`Manager.RestoreRoutes`), then the mark. An app whose lock is held, or that is mid-install, gets its route on a later tick. The probe skips an app the last network pass left Caddy off (`Manager.CaddyOffNetwork`), since its route answers `502` from Caddy. A splash route covers `<slug>.local` until the
  container's health check passes, then flips to the real upstream. Each flip replaces the route in place by its `@id` in one admin call, so a failed call leaves the old route serving (#520). The startup pass writes every app's route again: the app for a running one, the splash for a stopped or failed one. It first waits up to 15s for Docker to answer through the proxy (`Manager.WaitDocker`), since after a reboot the brain can start before the proxy does (#540).
- **brain → host-agent:** HTTP/JSON over `MOOSE_AGENT_SOCK`. Two patterns,
  sync request/response and SSE-streamed jobs (`internal/protocol/host.go`
  defines the types; `internal/hostclient/` is the brain-side client). The routes
  the brain calls today, from `internal/hostclient/`:
  `/v1/auth/{verify-password,set-password,set-role,delete-user}`,
  `/v1/users/{username}/home`,
  `/v1/identity/{well-known,app-service,app-service/release}`,
  `/v1/discovery/{publish,unpublish}`,
  `/v1/system/{status,resources,gpu,set-timezone,update-target}`,
  `PUT`/`DELETE /v1/system/update-hold` (#632),
  `/v1/health/system`, `/v1/journal/follow`, and the job routes
  `/v1/jobs/system-update`, `/v1/jobs/system-update-target` (#488) +
  `/v1/jobs/{id}`. `specs/BRAIN_HOST_PROTOCOL.md`
  owns the wire and also lists the routes that are specced but not built yet
  (files, network, terminal, drive jobs).

## Inside the brain

Packages under `internal/` and what each owns. Layer rules come from
[`../AGENTS.md`](../AGENTS.md) # Go code discipline; only the directional rules
are stated below. The table is the whole of `internal/`'s top level; the
host-side implementation packages under `internal/hostagent/…` are covered by
the `host-agent-real` row in # Components and by # What is not built yet.

| Package | Owns | Imported by |
|---|---|---|
| `api` | HTTP handlers (huma), auth middleware, request/response shapes. The only package that knows about HTTP. The folder chooser's read, `GET /api/v1/me/folders` (`folders.go`, #658): the caller's own home through host-agent, the shared tree listed by the brain, the top level filtered to the use-case folders and the folders made through moose; an install that asks for a new folder lists the top of the home first and refuses a name already there. Changing an app's folders after install, `GET`/`PUT /api/v1/apps/{id}/folders` (`appfolders.go`, #659): `GET` has the app-control gate, `PUT` the gate of an update's yes (`approverOK`), the same `resolveElections` checks as install, `204` when nothing changes, and a job `app-folders` audited as `app.folders_change`. | `cmd/brain` |
| `folderlist` | One level of folders, by the folder chooser's rules (#658): real directories only, no dot name, no symlink, sorted, at most 1000. `List` walks inside an `os.Root` with `Lstat` per level; `Filter` is shared with the real host-agent's `O_NOFOLLOW` walk. | `api`, `hostagent`, `hostagent/usermgr` |
| `lifecycle` | The install transaction: door-1 (catalog) and door-2 (paste-a-compose), digest pinning (upstream first, then the catalog's backup image sources, #588), reconcile pass, health-wait, Caddy timing, uninstall. Apps built from their owner's folder (`deploy.go`, #727): the copy, the queue in `app_deploys` with one worker (`RunDeploys`), the first publish, and Publish again through `applyGeneration`, the half of the update path every app shares. Off while `profile.AppDomain` is empty. The values its owner types are in `built_settings`. A publish keeps the set it was built with on its `app_deploys` row, and `instance_config` holds the set of the version that runs. A built app also keeps each `VOLUME` of its image in `kept/` in its instance dir, and `AtRisk` reads `docker diff` for data it wrote elsewhere (`kept.go`). Owns the **one central route builder** (`buildRouteConfig`) that resolves each app's `caddy.RouteConfig` from profile + per-instance `exposure` (hosted owner-only default, `SetExposure` toggle, #306) + the manifest's `access.public_paths` carve-out and the always-on identity-header scrub (#415). Moves a box made before #608 to Caddy's admin socket at startup (`caddysocket.go`, #612: one line each of the staged `caddy.json` and `compose.yml`, the socket dir, a check, the files put back on failure). Also re-stamps the apps an email or AI account change reaches (`restamp.go`: new slot values, a rewritten override or `.env`, a recreate of the running apps, one app's failure not stopping the others). `RestoreRoutes` writes every app's route or splash again, under each app's lock, after Caddy lost its config (#613). `BeginRestart` is the automatic restart of an unresponsive app (#598): it takes the app's lock only when it is free and only for a `running` app, counts the restart in the app's row (#620), then a Stop and a Start under that one lock with the row left `running`. `Start` resets that count. The pre-update snapshot (`snapshot.go`, #347): `TakeSnapshot` writes a tar of the manifest's `data_volumes` minus its `cache_volumes` (or all bind dirs when none are declared) and a dump of each Postgres or MySQL-family grant, streamed through the one-shot client container (`DockerDriver.RunOneOffStream`); `RestoreSnapshot` puts the data and the databases back exactly; `PruneSnapshots` removes sets older than 7 days, once at startup and hourly from `cmd/brain`. The caller holds the lock and has stopped the app. **The app update** (`update.go`, `updatecheck.go`, #631): `CheckUpdates` runs once at startup and after every catalog sync that reached the catalog service, a 304 included, so a check that failed is tried again (`catalog.OnSync`, wired in `cmd/brain`). It stores a result only under the instance's lock, after reading the row again, so it never writes over an update that finished while it loaded. It compares each instance's version with the catalog entry's, never digests, loads each new version's manifest once, and stores its class on the row (`available`, `needs_approval`, `needs_newer_moose`, `blocked`, with a plain reason; `service_major` from a brain before #635 is classified again). `Update` runs one update under the instance's lock and one of 3 shared install/update slots (`Manager.heavy`): pull while the old version runs, keep the previous generation (`*.prev` files and `instance_images_prev`), stop, `TakeSnapshot`, write the new files, `up -d`, wait `max(120s, start_period + 60s)`. A failure after the stop restores the snapshot and the previous generation; the row ends `running` with the failure on it, or `update_failed` when the old version cannot come back. `update.json` records the progress, so `Reconcile` puts back an update the brain did not finish (`recoverUpdates`) and a `Start` from `update_failed` finishes a rollback. **The nightly window** (`nightly.go`, #632, started from `cmd/brain`): a loop that wakes every minute, reads the window and the zone from host-agent's update-target read (the zone database is built into the brain), and inside tonight's window updates the apps whose toggle is on and whose update is `available`, one at a time, oldest install first, through `Update`. It holds the OS switch on host-agent from 15 minutes before the window while it has work (`PUT /v1/system/update-hold`, renewed every minute, a lease of at most 10 minutes), starts nothing until host-agent's `control_plane_done_night` names tonight, starts nothing in the last 20 minutes of the window, and clears the hold when no work is left. The try is stored before each update, so a brain restart does not try the same version twice in one night; 3 failures in a row on one version pause it. `UpdateByPerson` is a person's Update: it sets the count back to 0 first. **The owner's yes** (#633): `widenedAccess` lists what a new version asks for as data (stored with every class), `classifyUpdate` makes an update `available` when the yes on the row covers it, and `ApproveUpdate` checks the version and the list again under the lock and stores the yes. An allowed update binds a new folder with the install default and the whole folder for one that widens from `pick-subfolder`, and every update makes the app network again when its `--internal` flag does not match the new `internet` value (`remakeAppNetwork`, then `compose create --force-recreate`; a rollback puts the old flag back). **The database major move** (`servicemove.go`, #635): an update whose new version wants a managed database on a newer major of the same engine moves it after the snapshot: it starts the new major, makes the role and the database there with the same names and password, restores the snapshot's dump with the new major's tools, and points the grant at it (`store.MoveServiceGrant`). The old database stays 7 days in `service_grants_retired` for the rollback by hand, then `PruneSnapshots` drops it (`pruneRetiredGrants`). A failed update or a rollback by hand drops the new one and points the grant back (`moveServicesBack`). Another engine, an older major and a name another grant holds on the new major are refused. **The rollback by hand and its cleanup** (`rollback.go`, #634): `Rollback` puts an app back on the version before its last good update, for 7 days, from the snapshot, the previous generation and the update's kept record (`update.prev.json`), as the undo of a failed update run later, with `update.json` marked `rollback` so the startup pass and Start finish it; it turns the app's automatic update off. An update that does not go through keeps the generation before it (`<name>.old`) and puts it back. `PruneSnapshots` also removes the previous generation and its images once the 7 days are over (`pruneRollbackPoint`). The nightly loop and the update check tell the owner through `UpdateNotifier` (applied, failed, paused, a pending yes). Folders the user chooses (#657, `APP_MANIFEST.md` # `folders`): a `FolderMount` binds a chosen `Path` under the home or the shared tree, an extra folder at `/moose/extra/<Name>` (with `MOOSE_FOLDER_EXTRA` when there is one), and a skipped optional folder not at all; a new top-level folder gets its `made_folders` row once host-agent made it. An update keeps every bound folder, binds the suggestion (`SuggestedFolderPath`) for a new required folder, and leaves a new optional one off (`mountsFromOverride`, `widenedAccess`). Defines `DockerDriver`, `NightlyHost` and `UpdateNotifier` consumer-side. Changing an app's folders after install (`folders.go`, #659): `InstanceFolders` reads the current choice back from the override, and `SetFolders` prepares new sources, rewrites the folder binds, the shared group and the folder variables, and recreates a running app (the pins refresh at that compose up). | `api`, `cmd/brain` |
| `store` | SQLite schema + queries. Sole persistence boundary. `ErrNotFound` is the only typed error. App updates (`updates.go`, #631): per instance, the `auto_update_off` setting (on by default), what the last update check found (`update_version`, `update_status`, `update_reason`), the last update that did not go through (`update_failed_*`), and the previous generation's pins in `instance_images_prev`. The nightly window's try (`update_tried_version`, `update_tried_night`) and the count of failures in a row on one version (`update_failed_count`, #632); `Instance.UpdatePaused` is true at 3. The owner's yes (#633): what a new version asks for (`update_wants`, JSON), the yes (`update_approved_version`, `update_approved_access`, `update_approved_by`, `update_approved_at`) and the "Keep current version" (`update_declined_version`), all cleared by a good update; and on `sessions`, `update_prompt_dismissed`. The top-level folders made for a user through moose (`made_folders`, `madefolders.go`, #657). | `api`, `lifecycle`, `auth`, `audit`, `cmd/brain` |
| `catalog` | Door-1 source behind one facade (`Catalog`). Production (every profile) uses the remote thin client against the catalog service (`NewRemote`, `MOOSE_CATALOG_URL`): fetches `GET /catalog?env=<profile>` for browse data, checks its schema version, holds it in memory only (no catalog on disk), proxies+caches assets with a 24h expiry (an asset URL is absolute and today points at an object-storage origin, not at the catalog host). An app's install payload is a separate per-app fetch at install time (`Load(ctx, id)` follows the record's `manifest_url` / `compose_url`); every published URL is opaque. Environment filtering is the catalog service's (the `?env=` on the fetch), and there is no index digest: `version` is an opaque ETag token the box never recomputes (#434). The payload also carries the store's authored landing page as typed sections (search, discover, updated, popular, intents, packs, categories) with apps and packs named by id, the authored packs (a named set of apps, with keywords), the older spotlight + category groups, and the authored category vocabulary (id + display `label`, in authored order). `Home()` resolves the sections against the apps the box holds: a missing id drops out of its slot, a pack with any missing app drops whole, and an empty slide list, group or section drops whole (#591). An `updated` section names no apps: the box picks the ones with the newest `updated_at` and cuts to the section's limit after the remap filter. `CoverPath` proxies and caches an app's cover like its icon. `Pack(id)` serves one pack, `Search` returns matching apps then matching packs (title or keywords), and `IllustrationPath` proxies and caches slide and pack art like an icon, keyed by a hash of its published URL (`docs/specs/APP_STORE.md` # Landing page, # Category labels). Category display text is always the authored label, never derived from the id. The payload also carries the AI provider data (`ai_providers`, `INSTALL_SETUP.md` # 4), read leniently once per load (`aiproviders.go`: an unknown model type or flag, a default naming a missing model, or a provider with no id is dropped and logged, never a reason to refuse the snapshot) and projected by `AIProviders()` with logo URLs on the box's own routes; `AIProviderLogoPath` proxies and caches a logo like an app icon. `WithoutRemapApps()` is a view that leaves the apps needing the userns-remap (`root_setup` or `image_user`, read from the browse record or, on disk, the manifest) out of the lists, the landing (its sections too) and search, drops every pack that holds one, and passes every by-id lookup through; the API uses it only when `lifecycle.Manager.RemapState` says the box runs no remap (`APP_STORE.md` # Apps this box cannot run). The disk reader (`New`) is retained only as a test constructor; no catalog is baked into the image. | `lifecycle`, `api`, `cmd/brain` |
| `manifest` | `manifest.yml` schema (parse + validate), and the synthesizer that wraps a pasted compose into a door-2 manifest. Also the `moose.yml` of a user's own project (`project.go`, #688), a small type of its own, parsed strictly. Also the role vocabulary on config fields and the `requires` groups (`roles.go`), read leniently so `Parse` never refuses a manifest over them, and their strict rules (`lint.go`), which only the `moose manifest` CLI runs (`APP_MANIFEST.md` # D4 # Roles and requires). The lint also refuses a `requires` group that mixes a kind or slot with a plain field, because the install flow asks those on different pages. The model-type list there is the one the catalog's AI provider reader uses too. Folders (#657): the seven folder names with `projects`, `optional`, `extra_folders` (`Permissions.FolderApp`), `default` with no `scope`, and the lint warnings for what a brain from before #655 refuses (`OlderBrainWarnings`). | `catalog`, `lifecycle`, `api` |
| `admission` | The single compose admission policy applied to both doors (image pinning rules, forbidden constructs, etc.), and the manifest-side rules (`CheckManifest`: `service_user`, `root_setup`, `image_user`, and the `storage.data_volumes` / `cache_volumes` paths, which must stay in the app's folder and may overlap only as a cache inside a data folder, #347). | `lifecycle`, `cmd/moose` |
| `caddy` | Client for Caddy's admin API. Site-block JSON generation lives here (per-app route via `AddRoute(RouteConfig)` — optional hosted `forward_auth` gate, a strip of the single `RouteConfig.StripCookieName` cookie from the `Cookie` header, never the whole header, #306/#335, an unconditional `RouteConfig.ScrubHeaders` delete, and a `subroute` that carves `RouteConfig.PublicPaths` out of the gate, #415), the `moose-probe` server and an ungated copy of every app route in it when `EnableProbeServer` is on (#610), the question to a new version of a built app over that server, before a visitor can reach it (`AskApp`, #727), the `moose-configured` mark that tells the brain's config from the staged one and the restore of the server-wide parts that never resets the routes (`BeginConfig`, `MarkConfigured`, `Configured`, `RestoreServer`, #613), plus the hosted wildcard-TLS automation policy (`EnsureWildcardTLS`: ACME DNS-01 via the `acmedns` provider for `*.<box-id>.onmoose.io`) and the hosted shared-ingress listener (`EnsureProxyProtocol`: a `proxy_protocol` wrapper that takes a PROXY header from the default gateway only, #685). Profile-agnostic: the strip/gate policy is resolved by the caller. | `lifecycle`, `cmd/brain` |
| `profile` | The environment-profile marker (`appliance`\|`hosted`) + the first-boot seed reader, and the hosted URL-shape helpers (`HostedAppHost`/`HostedAppURL`/`HostedDashboardHost`/`CertSubjects` — the single place `<slug>.<box-id>.onmoose.io` is named). Leaf package. | `api`, `lifecycle`, `cmd/brain` |
| `fit` | Whether an app fits the box's memory and CPU (#599, `APP_ISOLATION.md` # Resource limits): `Check` turns the box figures (MemTotal, memory in use, cores, the running apps' recommended memory) and one app's `resources.recommended` into `fits`, `tight` or `too-big`. Pure arithmetic, leaf package. `lifecycle.FitBox` gathers the figures, the detail handler sets `catalog.Detail.Fit` from `Detail.Recommended`, the install plan carries it, and the install transaction refuses `too-big`. | `lifecycle`, `catalog`, `api` |
| `mailpreset` | The built-in outgoing-mail provider presets (host, port, encryption and the username rule per provider), in display order: Gmail and iCloud first, marked `Personal` with numbered steps for their app passwords, then the sending services, then custom. Plus `List`/`Get`/`Valid`/`LabelFor`. Hardcoded rather than catalog-served: the catalog is an app-distribution channel, these constants change roughly never, and the credential broker's per-provider logic has to be Go (`DECISIONS.md` 2026-08-27). Leaf package, no moose imports. | `api`, `store` |
| `builder` | Builds a user's own app from its Dockerfile (#727): runs rootless BuildKit in a fresh container per build, through the socket proxy, with its own seccomp profile. Reads the image from the container's stdout, writes a new tar with only the blobs and a manifest with no names, and loads it (`cleanImage`). It passes the build's values into the builder through the environment and hides the secret ones in the log (`values.go`). It also reads a built image's config and runs `docker diff` on a built app. Knows no store and no app: `lifecycle/deploy.go` owns the deploy around it, and `hostagent/buildbox` the host side. | `lifecycle`, `cmd/brain` |
| `recipe` | Works out how to run a user's project that has no Dockerfile, and writes the text of one (#688): Node, a nitro server, Vite, plain pages, Flask, FastAPI and Django. It only reads the copy of the project, through an `os.Root`, and returns bytes. Only `lifecycle` uses it, and does the writing. |
| `hostclient` | Brain-side client for `host-agent`. Mirrors the routes in `protocol`. | `lifecycle`, `api`, `auth`, `cmd/brain` |
| `protocol` | Wire types shared with `cmd/host-agent`. Source of truth for the host protocol. | `hostclient`, `cmd/host-agent` |
| `auth` | First-admin bootstrap, password verification (delegates to host-agent), opaque cookie sessions, plus the hosted per-app forward-auth credential (a second, lower-privilege `Domain`-scoped cookie on the session row that the box Caddy's `forward_auth` verifies against the brain, #305). Owns `ForwardAuthCookieName`, the one source of truth for the cookie name the route builder strips (#335). No password hashes on the brain side. | `api`, `lifecycle`, `cmd/brain` |
| `inference` | The box side of Antler (moose's AI) on a hosted box (`SERVICE_PROVISIONING.md` # The box-level moose account (hosted)): the signing key, one registration at the box's cloud origin with retry, signed key requests and revokes, the retry list for revokes that failed, the periodic check that finds a revoked or unknown app key, the read of the box's subscription (the plan, the extras and the use, kept with the time it was read; the Antler account is made from it), and the plain-words messages for the service's error codes. It knows no store: state goes through a small key-value interface the brain wires. | `cmd/brain`, `api` (messages, status) |
| `assertion` | Verifies the portal's short-lived Ed25519 ownership assertion for the hosted portal-to-box SSO handshake (`Verify`: signature + expiry; box-id/issuer/replay are the handler's policy). Minimal signed token, not a JWT. Mirrors the cloud signer's wire format. Leaf package. | `api` |
| `audit` | Append-only `audit_events` table writes. Every elevation-class mutation calls `audit.Record` on success **and** failure. | `api` |
| `events` | In-memory pub-sub bus for SSE. Lifecycle stages publish; the SSE handler subscribes. | `lifecycle`, `api`, `cmd/brain` |
| `health` | The brain's typed-issue registry (`HEALTH.md`). The taxonomy is registered in code — a stable string ID binds severity / category / tier / `blocks_*` at registration, never redeclared per raise. Writes through to SQLite on every raise/clear so issues survive a brain restart. | `api`, `notify`, `store`, `cmd/brain` |
| `notify` | Routing + derivation for the dashboard notification center (`NOTIFICATIONS.md`). Notifications are *derived* from events that already exist — today, health raise/clear transitions through a code-registered allowlist — never a parallel taxonomy. Coalesces by `dedup_key`, and emits the member-transparency variant for box-blocking storage issues. Also the update outcomes: the OS update's (#563, to admins) and the app updates' (#634: applied, failed, paused and a pending yes, to the owner of a personal app or the admins for a household app, never to everyone). | `api`, `store`, `lifecycle`, `cmd/brain` |
| `applog` | Per-app log fan-out (`BRAIN_UI_PROTOCOL.md` Pattern C, `LOGGING.md` # Per-app logs). Sits between host-agent's single upstream follow per instance and the dashboard's many SSE readers, and owns the reconnect contract host-agent deliberately does not: a ~256 KiB ring buffer, replay from `Last-Event-ID`, one `{"lost":true}` marker when a position was evicted, and a linger so a quick reconnect reuses the warm buffer. One ref-counted `Hub` per instance — zero idle cost when nobody is watching. | `api`, `cmd/brain` |
| `systemlive` | The live system-resources stream (`BRAIN_UI_PROTOCOL.md` Pattern C stream 3, `LOCAL_ANALYTICS.md`). Ref-counted upstream poller: the first SSE subscriber starts a 1 Hz poll of host-agent's raw cumulative counters, each poll is diffed into rates and fanned out, the last unsubscribe stops it. Same zero-idle-cost shape as `applog`. | `api`, `cmd/brain` |
| `storageverify` | The canary + enrollment-marker check behind the `moose-storage-verify` reporter (`BOOT.md` # The storage-ready target, `STORAGE.md` # Storage canary). Split out of `cmd/` only so the check is unit-testable against a tempdir root; the binary is a thin shell that writes findings to `/run/moose/health/storage.json`. **Not a brain package** — it is imported by `cmd/moose-storage-verify` alone. | `cmd/moose-storage-verify` |
| `version` | A binary's build identity: `Version` (its release line's version file) and `Commit` (git sha), stamped at build time via `-ldflags -X` (`Makefile`, `cmd/brain/Dockerfile`, `BUILD.md` # Versioning). host-agent is stamped from `VERSION` (the moose OS release), the brain from `CONTROL_PLANE_VERSION`. Dumb: vars, `String()` (OS form) and `ControlPlaneString()` (brain form), no logic. | `api`, `hostagent`, `cmd/brain`, `cmd/host-agent`, `cmd/host-agent-real` |

**Cross-cutting invariants:**

- **Brain commits first, host is reconstructible.** Mutations that span SQLite
  + host-agent commit to the brain first, then call the host. On host failure,
  the brain row is rolled back. Established by `/setup`, `createUser`,
  `updateUserRole`, `deleteUser`. See [`../AGENTS.md`](../AGENTS.md).
- **Single logger.** `slog.Default()` everywhere; no `*slog.Logger` threading,
  no `log` package, no `fmt.Println` for diagnostics. Standard field names are
  listed in AGENTS.md.
- **Audit on success and failure.** Elevation-class handlers emit
  `audit.Record(..., success=false)` on every observable failure path (host
  502, store 500, conflict 409, guard rejection), mirroring `login.failure`.

## On-disk layout (dev)

```
.dev/
  agent.sock          UNIX socket the brain dials the fake host-agent on
  state/
    moose.db          brain's SQLite (schema in internal/store)
    instances/        per-app state (compose file, .env, digests, snapshots/)
    services/         managed-service data (postgres-<v>/, valkey-<v>/, …)
  catalog-cache/      proxied catalog icons, screenshots, AI provider logos (24h expiry)
  host-agent          built binary
  brain               built binary
dev/
  caddy.json          Caddy bootstrap config (replaced live via admin API)
  docker-compose.yml  brings up the dev Caddy + moose-ingress network
```

`MOOSE_STATE_DIR` and `MOOSE_AGENT_SOCK` are set by the Makefile so the brain
and host-agent agree on paths.

## Dev orchestration

`make dev` runs the four foreground processes — Caddy (container), host-agent,
brain, Vite — in one terminal. `make help` lists the per-process targets for
the four-terminal layout. See [`dev/running-locally.md`](dev/running-locally.md)
for the full inner loop. The VM-based outer loop for host-integrated parts
(boot, LUKS, systemd) is not wired into the native dev loop — it lives in the
QEMU lanes (`specs/TESTING.md`).

## What is **not** built yet

So this doc isn't read as a claim about the finished product:

- **Full real host-agent.** `cmd/host-agent-real` is partially real: PAM password verify, `/proc` system sampling, disk usage, RAM pressure, journal streaming, service health, reboot-required, discovery (per-LAN-interface Avahi announcements from the NetworkManager LAN set, allowlist sync, IP-change replay), and the first-boot brain launch (#164: load-if-absent, lockstep label check, `docker run --restart unless-stopped`) are wired. LUKS/TPM, apt, and the NM configuration surface (WiFi setup, `/v1/network/*`) are not yet wired — those ops are still no-ops or stubs.
- **Control-plane stack bring-up — built (M1b, #165), VM-boot acceptance pending.** host-agent seeds the brain's Docker transport (the `moose-ingress` network + the `docker-socket-proxy`, raw socket `:ro`, `EXEC` denied) before launching the brain, and points it at `DOCKER_HOST=tcp://docker-proxy:2375`; the brain then reconciles Caddy + `moose-ui` from the staged control-plane compose (`lifecycle.EnsureControlPlane`) and installs the dashboard route (`/api/v1/* → brain`, else → `moose-ui`). All of it is **production-gated** on `MOOSE_CONTROL_PLANE_DIR`/`MOOSE_DASHBOARD_UI_UPSTREAM`, so the natively-run dev brain is unchanged (standalone dev Caddy, Vite UI, raw socket). Managed DB in production is **no longer blocked**. #185 moved provisioning off `docker exec` onto a one-shot `--rm` client container. So `EXEC` stays denied, and the brain stays off the app-reachable `moose-svc-*` network (`DECISIONS.md` 2026-06-15, which lifts the 2026-06-14 gate). The bring-up is proven on a booted box by the **hosted** cloud lane, which runs in CI. The **appliance** medium-lane run (`sudo make test-medium-qemu`) is still outstanding.
- **User-namespace remap: built, and on in both images (#526, #527, #528, #529, #537, #530, lane proof #531).** Both images set `"userns-remap": "moose-remap"` in `/etc/docker/daemon.json`, make the `moose-remap` system account, write `moose-remap:1000000:65536` to `/etc/subuid` and `/etc/subgid`, and set `SUB_UID_COUNT 0` and `SUB_GID_COUNT 0` in `/etc/login.defs` (`dev/cloud/mkosi.postinst.chroot`, `dev/test-qemu/mkosi.postinst.chroot`). A box built before #530 keeps the remap off; nothing on a box replaces `daemon.json` today (`BUILD.md` # User-namespace remap). Every boot of the cloud lane and the appliance medium lane checks that `docker info` lists `name=userns` and the `overlay2` store. The cloud lane's two `remap` boots (#531) install one synthetic app per tier and check its userns mode, capabilities and host data owner, then reboot the same disk and check them all again (`TESTING.md` # Hosted cloud variant). host-agent launches the socket proxy and the brain with `--userns=host`, and the proxy also with `--tmpfs /run` (`brainlaunch.RunSpec.UsernsMode` and `Tmpfs`). Both are always passed, and on a daemon with no remap they change nothing. The real host-agent also reports `remap_base` on `GET /v1/identity/well-known`, read from the `moose-remap` lines of `/etc/subuid` and `/etc/subgid` (`usermgr.LinuxUserManager.RemapBase`); on a box with no such lines the field is absent. The fake host-agent reads the same lines with the same code (`usermgr.ReadRemapBase`, #548), so on a normal dev machine it sends no field, and on one with a hand-made range it sends that range. The manifest field `root_setup` is parsed, and `admission.CheckManifest` (at install and in `moose manifest check`) refuses it with `folders`, `gpu: true`, `devices` or `service_user: true`. The field `image_user` is parsed too, refused the same way and also with `root_setup`, and `admission.CheckManifestCompose` refuses it with a `user:` in the compose. **The brain's tiers** (`internal/lifecycle/userns.go`): before every install it reads `remap_base` and checks `docker info` for `name=userns` (`DockerDriver.UsernsRemap`). It refuses every install while the two disagree, and a `root_setup` or `image_user` install when there is no remap. On a remapped daemon the override gets `userns_mode: host` for an app with `folders`, `gpu` or `devices` (host tier), and `cap_add` of five capabilities with no `user:` for a `root_setup` app (caps tier), never both; for an `image_user` app it writes no `user:` and no `cap_add` (image tier); every other app stays remapped with today's sandbox (default tier). Bind dirs are owned by `base+uid` (default) or `base` (caps). In the image tier each service's dirs go to `base` plus the ids of its image's user: after the pull the brain reads `Config.User` (`DockerDriver.ImageUser`) and, for a name or a bare uid, the image's own `/etc/passwd` and `/etc/group`, copied one by one out of a container that is created and never started, then removed with its volumes (`DockerDriver.ImageUserFiles`, `imageuser.go`). A new managed service's data goes to `base`. The tier is stored on the instance row (`instances.userns_tier`, default `host`, the value every instance gets on a daemon with no remap). With no remap the override is byte for byte what it was (`TestOverrideUnchangedWithoutRemap`, golden files written by the code from before the tiers), and one golden per tier pins the remapped overrides (`TestOverrideRemappedTiers`). The app update (#631) refuses a new version that would change the tier or turn `service_user` on or off, and, for the image tier, one whose new images run as another user (`checkImageUsersKept`, after the pull and before the old version stops). See `APP_ISOLATION.md` # User-namespace tiers. **The store on a box with no remap** (#544): `Manager.RemapState` makes the same two reads, cached (ten minutes when known, thirty seconds when not, `remapstate.go`). When it is a known "no remap", the store lists leave out `root_setup` and `image_user` apps, and the install plan of such an app carries `unavailable: "needs-remap"`, which the detail page and the install pages show as one plain sentence in place of Install. An unknown state hides nothing. The browse record carries the two fields only once the catalog publisher sends them; until then only the install plan knows (`APP_STORE.md` # Apps this box cannot run).
- **Storage subsystem — the boot half exists, the pooling half does not.** The
  userspace boot chain is real and shipped in `dist/systemd/`
  (`moose-storage-ready.target`, `moose-storage-verify.service`,
  `moose-recovery.target`) with the reporter in `cmd/moose-storage-verify` and
  the health wiring in `internal/health`
  ([`progress/boot-pipeline-units.md`](progress/boot-pipeline-units.md)), and
  **LUKS root + first-boot TPM enrollment + unseal is proven end to end** in the
  QEMU medium lane against a real kernel and a software TPM
  ([`progress/luks-tpm-enrollment.md`](progress/luks-tpm-enrollment.md)). What
  does **not** exist: the data-drive half — no mergerfs assembly, no `/srv/moose`
  pool (the path appears only as the storage-verify canary), no UI or host-agent
  surface for adding a drive or unlocking one. On a dev box apps still write to
  wherever Docker puts volumes.
- **Boot, install ISO, updates.** The `mkosi` image build (`BUILD.md` # 2;
  proven in the test lane, not yet the production ISO) and stream A
  (an A/B OS image with RAUC and GRUB, `UPDATES.md` # 1 and `BUILD.md`
  # 1b, #486) is half built. **The hosted image is in the A/B layout (#561):**
  the 128 MiB ESP, a BIOS boot partition and slot A, a read-only 1 GiB
  squashfs (xz) holding the kernel and initramfs, in the image; slot B (1 GiB)
  and a state partition (the rest of the disk, grown on every boot) made by
  `systemd-repart` in the initramfs at first boot. The OS reserves 5.7% of a
  40 GB disk, and the build fails when the squashfs fills more than 60% of its
  slot (`dev/cloud/slotbudget`). GRUB on both firmwares from one `grub.cfg`
  and `grubenv`; the `/etc` overlay, the four pinned files and the bind mounts
  set up by an initramfs-tools hook (`dev/cloud/mkosi.extra/usr/lib/moose/state-setup`);
  `rauc` and `rauc-service` with the slot config and a keyring
  (`/etc/rauc/keyring.pem`). **Every OS release builds a signed RAUC bundle
  (#562):** slot A of the image that ships, in the verity format, built by
  `dev/cloud/build-bundle.sh` and checked against the keyring read back out of
  the slot, re-signed in a `sign` job of its own (the only job that enters the
  `os-release` environment, `dev/release/sign-bundle.sh`; an offline root CA,
  `docs/dev/rauc-signing.md`) and attached beside the image. host-agent's
  hosted build reports the state partition as its "System" volume
  (`diskusage.NewHosted`). **A hosted box updates its OS (#563):**
  `internal/hostagent/osupdate` downloads the bundle the update target names,
  checks its sha256 against the target, has RAUC install it into the other
  slot ahead of the window, switches and reboots inside it (`os-install` and
  `os-switch` jobs under the one job lock, after stream B), and on the next
  boot marks the slot good once the brain answers, or reboots back. An image
  timer (`moose-os-trial.timer`) reboots a slot whose host-agent never
  started. Only the first boot after a switch is on trial. The brain reports
  `os_version`/`os_slot` and stream A's decision, and raises one admin
  notification per outcome. Proven by the `os-update` and `os-revert` boots
  under both firmwares, and `os-revert` also proves that GRUB skips a slot
  whose kernel panics before userspace (#575). **A Debian major tidies the
  `/etc` upper layer** (`BUILD.md` # 1b, rule 4): `state-setup` keeps the
  files on `/usr/lib/moose/etc-keep.list`, merges the account files, takes the
  pinned files again from the slot when the remap stays, and moves the rest to
  an attic, in both directions; the `os-update` boot fakes a major, and every
  boot fails on an upper-layer file no rule covers. The image's accounts are a
  generated `sysusers.d` file whose ids the build checks against
  `dev/os-lock/cloud-accounts.lock`, and host-agent turns sshd back on once,
  at its first start after a tidy-up, when the drop-in names an account
  (`sshaccess.EnsureOnAtStart`, gated by `/state/etc/.moose-major-tidied`). systemd
  feeds the hardware watchdog of a QEMU `q35` VM (ICH9 TCO), checked on every
  boot of the CI lane. Not built: the OS part of the private control plane's
  answer (described in `docs/progress/host-agent-os-update.md`), so no
  production box moves its OS yet, and the appliance layout (#564). **The OS
  package lock is built (#560)** for the hosted image: `dev/os-lock/` holds a
  snapshot.debian.org timestamp, exact Docker pins and the resolved package
  list, both cloud builds fail when they resolve to a different list, and
  `os-lock-bump.yml` moves it forward daily. The appliance lane is not locked
  yet (`BUILD.md` # 1b # The OS package lock). **An OS-only release bakes
  the last released control plane (#566):** the brain and UI of
  `v<CONTROL_PLANE_VERSION>`, pulled from ghcr by digest
  (`make control-plane-released`); a control-plane release and every run
  that publishes nothing bake a build of the commit. The image records the
  pair in `/usr/lib/moose/control-plane.env`, and every boot checks the
  running brain and UI against it (`BUILD.md` # Versioning). **Stream B — the
  control-plane update — is half built.** A box declares its brain/UI pair in
  two files (`internal/hostagent/controlplane`: the staged compose plus an
  `images.json` ledger), the apply/health-check/revert transaction exists
  (`internal/hostagent/cpupdate`), and an admin can start one:
  `POST /api/v1/system/update` with two explicit image refs → the
  `system-update` job on the host socket (`internal/hostagent/jobs.go`), polled
  via `GET /api/v1/system/update/{job_id}`. That path **is proven on a booted
  box**: the hosted cloud lane's `update` boot drives a real update and a real
  failed-update-then-revert against a real Docker daemon and a registry inside
  the guest (#382/#388), and it runs on PRs that touch the updater (#389).
  **What picks the target is one seam** (`internal/hostagent/updatetarget`,
  #401), consumed once by host-agent: it asks a source, validates the answer,
  compares it with the pair the box declares, and starts the same job an admin
  would. On **hosted** the source is the control plane's public update-target
  URL, asked with the box's own `box_id` (#408) so the answer can be per box,
  and the box applies without a prompt, inside the window the answer names or
  the 03:00–04:00 default; on
  **appliance** the source is the signed release manifest and the box only
  learns its target, because the control plane there is admin-prompted. Every
  answer must name both images pinned to a digest in an expected repository, or
  it is refused with nothing pulled. The hosted half is proven on a booted box
  (the `update` boot also drives the loop and its refusal path).
  The appliance trigger is **half built**: `internal/hostagent/relmanifest`
  verifies, parses and caches the signed release manifest and polls it hourly
  (#395/#397). What is still missing is the rest of picking a target: **no
  signing key and no `releases.onmoose.io`** (so every build refuses every
  manifest and does not poll — the deliberate inert state), **no digests in the
  manifest** (it names versions, so the appliance source can only refuse —
  `NEXT.md`), no per-box targeting or report-back on hosted (blocked on the
  box↔cloud credential, `NEXT.md` Tier 1), and no notification for a
  control-plane update (the OS update has one, #563). **What the seam decided
  is now readable** (#443):
  `GET /v1/system/update-target` on the host socket, re-served admin-only as
  `GET /api/v1/system/update-target`, answering what the box runs, what it could
  run, where the target and the window came from, when it last checked and why
  the last check produced nothing. One `state` field carries the whole answer,
  and it keeps "nothing on offer", "could not ask", "answer refused" and "this
  box has no update loop at all" apart. **Settings → System reads it**
  (#488, `SystemSection.vue`): every user sees the moose (OS) version and the
  control-plane version; an admin on a box that updates itself also sees the
  window in the box's time zone (`zone`, read from `/etc/localtime` on every
  tick), the state as a sentence, the last control-plane update (`last`, kept
  on disk in `last-update.json` beside the ledger) and **Update now**:
  `POST /api/v1/system/update-target/apply`, no body, which applies the target
  the loop already checked (`updatetarget.Loop.ApplyNow`) through
  `POST /v1/jobs/system-update-target`. Since #509 it also switches to an OS
  release already installed in the other slot (`osupdate.Applier.SwitchNow`),
  after the control plane, and the box restarts; the screen says so first and
  follows the restart through `os.last`. The `426` path is not built; the tab
  that pressed Update now reloads itself when the UI changed. **The brain's
  hold on the OS switch** (#632, `updatetarget/hold.go`): while the brain has
  app updates to run tonight it holds the switch with a lease
  (`PUT /v1/system/update-hold`), which host-agent cuts to 10 minutes from now
  and to the window's end minus 5 minutes. While it is live the loop installs
  but does not switch, Update now's switch waits, a control-plane target that
  shows up after stream B was done waits for the next night, and the read
  carries `hold_until`. Clearing it wakes the loop. The read also carries
  `control_plane_done_night`, which the brain waits for before its app updates.
- **File manager.** `FILES.md` is written, and `/files` is a real top-level
  route. Nothing behind it is built. The brain registers no `/api/v1/files/*`
  handlers, and host-agent implements none of the `/v1/files/*` ops the protocol
  reserves. `FilesView.vue` is a "coming soon" stub.
- **Telemetry — we record consent, and send nothing.** The first-run consent
  choice is stored (`POST /api/v1/system/telemetry` → `box_meta`). Nothing goes
  anywhere after that: there is no telemetry client, and no endpoint to send to
  (`TELEMETRY.md`). Health, notifications, time and discovery used to sit in
  this bullet too. They are built now: `internal/health` raises typed issues
  that show on `GET /api/v1/health` and in the dashboard's `HealthBanner`; the
  notification centre and its bell work (`internal/notify`,
  `NotificationBell.vue`, mute per category); the `clock-not-synced` detector
  reads real `chronyc tracking` (`internal/hostagent/clockhealth`); the time
  zone can be set through host-agent; and Avahi discovery is listed as real in
  # Components above.
- **Off-box notification transports.** The bell is dashboard-only. No email and
  no push, so a box that needs attention while nobody is looking at the
  dashboard cannot say so (`NOTIFICATIONS.md`, `specs/NEXT.md` Tier 2).
- **Login UI — it renders, but it is not a route.** `Login.vue` is real and
  users reach it. `App.vue` chooses between `Setup`, `Login` and the dashboard
  based on auth state, so a logged-out appliance box shows the login screen with
  no route change. There is no `/login` route: the logged-out screens are app
  state, not router entries. `/recover` is the one exception. Cookie sessions
  and the auth pipeline behind the screen are real.
- **App store.** Every box syncs browse data from the catalog service (`GET /catalog?env=`) and fetches an app's manifest + compose per install, then persists them next to the installation; TLS is the trust story, with no integrity digest and no Ed25519 signature (`DECISIONS.md` 2026-07-02, 2026-09-04). No catalog is baked into the image and the box keeps no browse copy on disk (`DECISIONS.md` 2026-08-17). What remains is store-side: `onmoose/store` is the authoring surface, and it publishes and serves the catalog. The door-1 app-authoring how-to (`docs/dev/authoring-apps-with-an-agent.md`) is reconciled with that — it authors into `store:apps/<id>/` and keeps the schema, tooling, and gap ledger here.
- **App updates: built (#631 to #635 of #630), with gaps.** The box finds a new catalog version, classifies it, updates one instance when a person presses Update, applies the updates it may in the nightly window and holds the OS switch for them, and asks the owner before an update that asks for more access (the prompt, Allow & update, Keep current version, the admin's read-only view in Settings → Users), with the snapshot rollback and crash recovery (the `lifecycle` row above). The tile banner for a failed update, the overnight toast, the update notifications (applied, failed, paused, a pending yes) and the 7-day rollback button on the app's settings page are built (#634, `lifecycle/rollback.go`); there is no Settings → Updates page and no tile badge for an available version (`DECISIONS.md` 2026-11-07); the hourly prune removes the previous generation and its images with the snapshot. A managed database that a new version wants on a newer major is moved during the update (#635). Proven on a booted box, with the socket proxy, the remap and a real managed Postgres, by the `app-update` cloud boot (#630, `specs/TESTING.md`): an update by hand, a rollback from the snapshot, an update that waits for a yes, Go back, and a nightly update that the OS switch waits for. Not built: the "What's new" panel and `changelog_url`, and the shutdown of a database major once its last app moved off (the grace shutdown, `NEXT.md`).
- **Install steps, step 4.** The `recommends` need level (a page with Skip) is not built, so a need is required or optional (`INSTALL_STEPS.md` # 5). The key picked in advance is the newest usable one, not the one another app used most recently.
- **App hosting: the first slice is built (#727), and off on every box.** `profile.AppDomain` is empty until the app domain exists (its cert, its DNS record and the sign-in on it). A project can bring a `moose.yml` with databases and settings, and the brain has the routes for them, but the app page does not ask for or show settings or the address yet. Repos, the `Dockerfile` moose writes, publish on push and Public are not built (`APP_HOSTING.md` # The order of the work).

For where each of these is planned, see the matching `specs/` doc.

## Reading order for a new contributor

1. This file.
2. [`specs/SPEC.md`](specs/SPEC.md) and [`specs/CONTROL_PLANE.md`](specs/CONTROL_PLANE.md)
   — the design vocabulary the code uses.
3. [`dev/running-locally.md`](dev/running-locally.md) — get the stack up.
4. [`progress/walking-skeleton.md`](progress/walking-skeleton.md)
   through the latest entry — the order things were built, with the why.
5. `cmd/brain/main.go` — 100 lines, names every package and how they wire.
