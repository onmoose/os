# Brain ↔ host-agent protocol

> The wire-level contract between the moose brain (in a container) and `host-agent` (running on the host with root). Companion to `CONTROL_PLANE.md`, `AUTH.md`, `SERVICE_PROVISIONING.md`.
>
> Covers transport, wire format, patterns, auth, versioning, and failure semantics. The reconciler pattern (desired-vs-actual state) that goes with this protocol is in `APP_LIFECYCLE.md` # "same reconciler pattern extends to all host-managed state."

## Scope

`host-agent` exists because the brain runs in a container and can't safely touch the host. host-agent does the host-side work the brain asks for:

- **mDNS / Avahi** publishing (per-app hostnames on the LAN).
- **Tier-2 native ops** — `systemctl` toggles, write `/etc/samba/smb.conf`, run `tailscale up`, edit `authorized_keys`, run `passwd`.
- **Disk / LUKS / TPM** — mount, format, smartctl probe, recovery-passphrase operations.
- **System updates** — the OS update: today the control-plane update (`UPDATES.md` # 8.3); with the A/B OS image, writing the next image into the inactive slot and switching to it (`UPDATES.md` # 1, planned #486). There is no `apt` on the update path.
- **Network configuration** — NetworkManager-backed: list/scan/connect/forget WiFi networks, DHCP vs. static IP per connection, primary-connection pinning, active-interface state. host-agent talks to NetworkManager over DBus; the brain talks to host-agent over this protocol.
- **Power** — shutdown, reboot.
- **Misc host state** — time zone, hostname, system summary.

Things that **don't** cross this protocol:

- **Docker daemon.** Brain talks to Docker directly via `docker-socket-proxy` (a separate sidecar that restricts the API surface). host-agent is not in the Docker path.
- **Caddy.** Runs as a container; brain manages it like any other container.
- **App-facing services** (Postgres, Redis, future background-job runner). Those are Tier-1 services apps consume; orthogonal to host-agent.

If a host capability isn't in the list above, it doesn't live behind host-agent. The boundary is *"touches the host's root filesystem, systemd, or the OS slots."*

## Transport: UNIX socket

host-agent listens on a UNIX socket:

| Path        | `/var/run/moose/agent.sock`          |
|-------------|--------------------------------------|
| Owner       | `root`                               |
| Group       | `moose`                              |
| Mode        | `0660`                               |

The brain's container UID is a member of the `moose` group. The socket is mounted into the brain's container; nothing else on the host can connect. The `moose` group is **unrelated to `moose-shared`** (the household-content group) — see `USERS_AND_GROUPS.md` # Group reference.

**Why UNIX socket over loopback TCP:**
- File-permission access control is kernel-enforced and stronger than any app-level token.
- No port allocation, no "what if something else binds to it first," no firewall config.
- Same Go HTTP-server stack works on it — `net.Listen("unix", ...)`.

## Wire format: HTTP/1.1 + JSON

Plain HTTP over the socket, with JSON request and response bodies. Versioned URL prefix: `/v1/...`.

**Why HTTP/JSON, not gRPC or custom binary:**

- **Debuggability is a first-class goal.** From any shell on the host:
  ```
  curl --unix-socket /var/run/moose/agent.sock http://localhost/v1/system/status
  curl --unix-socket /var/run/moose/agent.sock -X POST http://localhost/v1/system/reboot
  ```
  This is invaluable during spec/early-implementation iteration, for incident response, and for any future tinkerer-facing tooling.
- Brain already runs an HTTP server (for the dashboard); reusing the HTTP client stack on the brain side is trivial.
- No code-generation step; iterate on schemas at the speed of editing a struct.
- Stream-friendly via SSE (below) and upgradeable to WebSocket where bidirectional is needed (future — see "Web terminal").
- Performance at home-server scale is a non-issue. host-agent is not a hot path.

The tradeoff we accept: no automatic schema enforcement at the wire. We hand-write request/response Go structs and JSON-tagged fields. Acceptable for two binaries shipped together.

## API patterns

The protocol uses **two patterns**, with a clear rule for when each applies.

### Pattern A — Sync request/response

For anything that typically completes in **under ~5 seconds** and doesn't need progress reporting:

```
POST /v1/services/tailscale/enable
→ 200 OK
  { "enabled": true, "running": true }
```

```
GET /v1/system/status
→ 200 OK
  { "hostname": "cindy-zx9", "uptime_s": 84021, "disk_pressure": false,
    "data_disk_free_bytes": 442381180928, "data_disk_total_bytes": 1099511627776,
    "disks": [ { "label": "System", "free_bytes": 19327352832, "total_bytes": 68719476736 },
               { "label": "Data",   "free_bytes": 442381180928, "total_bytes": 1099511627776 } ], ... }
  # disks is the per-volume fullness view for the resources panel's Storage bars
  # (LOCAL_ANALYTICS.md): the OS drive (/) always, the data drive (/srv/moose)
  # only when it's a distinct mount (a Level-0 box has no data drive, so it's
  # omitted, not zero-filled). data_disk_* are kept for the install-plan
  # footprint (DECISIONS.md 2026-06-13). The brain re-serves disks to the UI at
  # GET /api/v1/system/storage (BRAIN_UI_PROTOCOL.md).
  # os_version and os_slot (#563, optional): the OS release this box runs and
  # the A/B slot it booted ("A" or "B"). Set on a box in the A/B layout (the
  # hosted build); left out elsewhere. The brain re-serves them on
  # GET /api/v1/system/version.

GET /v1/system/resources
→ 200 OK
  {
    "ts_ns": 84021000000000,
    "cpu": { "total_jiffies": 12044910, "idle_jiffies": 9881233 },
    "loadavg": [0.42, 0.51, 0.48],
    "mem": { "total_bytes": 16728338432, "available_bytes": 9214455808, "used_bytes": 7513882624 },
    "net":  [ { "iface": "enp3s0", "rx_bytes": 99201234, "tx_bytes": 41200934 } ],
    "disk": [ { "dev": "sda", "read_bytes": 81002496, "write_bytes": 12300288 } ],
    "uptime_s": 84021
  }
```

**Live system-resources sample (`GET /v1/system/resources`).** Pattern A; the host source for the all-users live-resources view (`LOCAL_ANALYTICS.md` # Real-time system resources). Returns the **raw cumulative counters** from `/proc/stat`, `/proc/meminfo`, `/proc/loadavg`, `/proc/net/dev`, `/proc/diskstats` plus a monotonic `ts_ns`. host-agent is stateless — it reads on request and computes no rates; the brain polls once per second *while a UI is watching*, diffs successive samples (rate denominator = `ts_ns` delta), and fans the derived rates out over its own SSE channel. host-agent applies the interface/device allowlist — physical LAN NICs + mesh, excluding `lo`/`docker0`/`veth*`/`br-*`, whole-disk devices only — so the brain never sees container-bridge noise. Distinct from `GET /v1/health/system`, which is a coarse 60s health poll, not a 1 Hz live feed. `cpu.cores` is the number of online CPUs, one per `cpuN` line of `/proc/stat`. The brain also reads this route, once per store request, to say whether an app fits the box (`mem.total_bytes`, `mem.used_bytes`, `cpu.cores`; `APP_ISOLATION.md` # Resource limits). A host-agent older than #599 sends no `cores`, which the brain reads as unknown and skips the CPU check.

**Update-target read (`GET /v1/system/update-target`, as built #443).** Pattern A, and a **read**. The triggers are `POST /v1/jobs/system-update` and, since #488, `POST /v1/jobs/system-update-target`. It answers one question the box asks itself every 15 minutes and used to answer only in the journal (`UPDATES.md` # 8.4): what am I running, what could I be running, and why is the difference not closed yet. Without it the appliance prompt `UPDATES.md` # 3 promises has nothing to read.

```
GET /v1/system/update-target
→ 200 OK
  { "state": "available",
    "running": { "brain": "ghcr.io/onmoose/brain@sha256:…", "ui": "ghcr.io/onmoose/ui@sha256:…" },
    "target":  { "version": "v0.8.0", "brain_image": "…@sha256:…", "ui_image": "…@sha256:…",
                 "published_at": "2026-09-01T10:00:00Z" },
    "checked_at": "2026-09-07T02:45:00Z",
    "from": "seed", "window": "03:00-04:00", "window_from": "answer",
    "auto_apply": true, "profile": "hosted" }
```

`state` is the whole answer in one word, and the seven values stay apart on purpose:

- **`current`** — the target is what the box already runs. The healthy answer.
- **`available`** — a different control plane is on offer. Hosted applies it in the window on its own; appliance waits for an admin (# 8.2).
- **`none`** — the source is up and has nothing to offer. Normal, not a failure: most boxes are here.
- **`unreachable`** — the check could not be completed (the source could not be read, or the box could not read its own running pair). The box keeps running what it runs.
- **`refused`** — the source answered and the box rejected the answer: a tag, an unexpected repository, half an answer. Nothing was pulled. A source stuck on a bad answer is a fleet problem; a source that is down is not, so these two never collapse into one.
- **`disabled`** — this box has no update loop at all, because its configured target is unusable and host-agent refused it rather than falling back (`UPDATES.md` # 8.4). The only state here that needs a human, and the reason it is not folded into `unknown`.
- **`unknown`** — nothing measured yet: the loop has not finished its first tick, or no reporter is wired (the fake binary's default). Never "you are up to date".

Three things about the payload:

- **`running` is read when the request arrives**, from the box's own declaration (`images.json` for the brain, the staged `compose.yml` for the UI). It is not carried from the last tick, because a tick that ended early never read it and host-agent outlives an update.
- **`from` and `window_from` are two different settings** whose values only look alike. `from` is where the box's update-target URL came from (`seed`, `env`, `default`) and is absent on an appliance, which has no such URL. `window_from` is where the update window came from (`answer`, `env`, `default`). A window can come from the source's answer; a URL never can. The URL itself is deliberately not on the wire — `from` carries the fact worth showing, and a hand-edited URL is the one place a credential could turn up in a payload the dashboard renders.
- **`detail`** (omitted above) is the underlying error text for `unreachable`, `refused` and `disabled`. It is a diagnostic, not UI copy: the dashboard writes its sentence from `state`.

**200 always**, like `/v1/health/system`. Every way this can go wrong is a state in the payload, so an HTTP error would tell the brain "ask again later" about facts that are not going to change on their own. The brain re-serves it at `GET /api/v1/system/update-target`, admin-only.

**Stream A on the same read (`os`, as built #563).** Beside stream B's fields, the payload carries an `os` object, so one read says what both streams decided:

```
  "os": { "state": "installed", "running": "0.15.0", "slot": "A",
          "target": { "version": "0.15.1", "bundle_url": "https://github.com/onmoose/os/releases/download/v0.15.1/moose-v0.15.1-amd64.raucb",
                      "bundle_sha256": "…64 hex…" },
          "detail": "…",
          "last": { "id": "os-0.15.1-1790000000", "outcome": "good", "version": "0.15.1", "from": "0.15.0", "at": "2026-10-03T03:12:00Z" } }
```

- **`state`**: `unsupported` (this box cannot update its OS: the appliance until #564, the fake), `none` (the answer names no OS release), `refused` (its OS part was refused, nothing downloaded), `current`, `installing`, `installed` (in the other slot, waiting for the window), `waiting` (another job holds the lock), `rebooting`, `held` (already tried tonight), `failed` (the last download or install failed; `detail` says why).
- **`running`** is `host-agent`'s own version, the version of the slot it ships in. **`target`** is the release the box picked: the next step on the way to the answer's target, or the target itself (`UPDATES.md` # 1).
- **`trial`** (#509) is true while the booted slot is on trial: just switched to, not yet marked good or given up. It is read from the slot's trial marker, not from the loop's last decision, so a dashboard waiting for an OS update can rely on it.
- **`last`** is the last switch's outcome, `good` or `reverted`, kept on the state partition across reboots. **`id`** names it once: the brain raises one admin notification per id (`NOTIFICATIONS.md` # Updates).
- The loop decides once per tick; between ticks host-agent refreshes `installing`, `installed`, `waiting` and `failed` from the job and its record, so a finished install is reported at once.

**The zone and the last control-plane update (`zone`, `last`, as built #488).** Two more fields, for Settings → System:

```
  "zone": "Europe/Stockholm",
  "last": { "id": "j_a4f7b2", "outcome": "failed", "version": "0.18.0", "from": "0.17.0",
            "at": "2026-10-12T03:04:00Z", "started_at": "2026-10-12T03:03:00Z",
            "brain_changed": true, "ui_changed": true, "failure_mode": "health", "reverted": true }
```

- **`zone`** is the IANA time zone the window is read in. host-agent reads it from the `/etc/localtime` link on every tick and on every read, so the window follows a zone that first-run sets after host-agent started (`TIME.md`, `UPDATES.md` # 8.4). Absent when the link names no zone host-agent knows; the loop then uses Go's `time.Local`.
- **`last`** is what the last control-plane update did (stream B). Its first five fields have the shape of `os.last`. **`id`** is the update's job id, so a caller that started a job knows when its outcome has landed. **`outcome`** is `good` or `failed`; **`reverted`** says the box had been changed and was put back, and a failure without it never changed the box (a failed download). **`failure_mode`** is the step that broke (`read`, `pull`, `snapshot`, `declare`, `recreate`, `health`), **`revert_error`** is set when the way back failed too, and **`version`** and **`from`** come from the images' `org.opencontainers.image.version` label (`version` falls back to the target's version when the new image never arrived). host-agent writes it to `last-update.json` beside the ledger (`MOOSE_CONTROL_PLANE_DIR`) before it closes the job, so it outlives the brain the update replaced. Scheduled updates, Update now, and `POST /v1/jobs/system-update` all write it. An update that changed nothing writes nothing. Absent before the first update.

**Stream B done for the night, and the brain's hold (`control_plane_done_night`, `hold_until`, as built #632).** Two more fields, for the brain's nightly app updates (`UPDATES.md` # 4 Update window, # 7 Reboots):

```
  "control_plane_done_night": "2026-11-07",
  "hold_until": "2026-11-07T02:20:00Z"
```

- **`control_plane_done_night`** is the night stream B is finished for, as `YYYY-MM-DD`, the date the window opened on in the box's zone, or `""`. It names tonight when the window is open, the loop checked its source inside this window, and stream B will do nothing more tonight: nothing to do (`current`, `none`, `refused`, `unreachable`, `disabled`, or the appliance, which never applies in the window), or tonight's one attempt is over and its update job no longer runs. The running pair and the job are read when the request arrives. A host-agent that knows the field **always sends it**, `""` included; a host-agent from before #632 leaves it out, and the brain then falls back to its own reading of `state` and `checked_at` (`UPDATES.md` # 4 As built (#632)). The brain starts the night's app updates only when it names tonight.
- **`hold_until`** is when the brain's hold on the OS switch ends, RFC3339 in UTC, while one is live; absent otherwise. While it is set, an installed OS release reports `os.state: installed` with `os.detail` "the switch waits for app updates to finish".

**The hold on the OS switch (`PUT` / `DELETE /v1/system/update-hold`, as built #632).** Pattern A. The brain holds the OS switch, which reboots the box, while it has app updates to run tonight (`UPDATES.md` # 7 Reboots). The hold is a lease kept in host-agent's memory:

```
PUT /v1/system/update-hold
  { "until": "2026-11-07T02:30:00Z" }
→ 200 OK
  { "until": "2026-11-07T02:20:00Z" }

DELETE /v1/system/update-hold
→ 204 No Content
```

- **host-agent cuts every hold**, whatever the brain asks: to at most 10 minutes from now (`protocol.UpdateHoldLease`) and to the update window's end minus 5 minutes (`protocol.UpdateHoldCapBeforeEnd`, the window that is open now or opens next). The answer's `until` is the end it kept, or `""` when the hold is not live after the cuts (an `until` in the past, or a call after the cap), which also clears a live one. So a brain that stops renewing lets the hold end within 10 minutes, and no hold reaches past the cap.
- **The brain renews it about every minute** while it has work, and sends `DELETE` as soon as it has none. `DELETE` answers `204` also when there was no hold. A cleared or ended hold wakes host-agent's update loop, so the switch does not wait for the next 15-minute tick.
- **While a hold is live** the loop does not start `os-switch`, in the window or for Update now (`POST /v1/jobs/system-update-target` below). The download and the install into the other slot still run.
- **`400`** for an `until` that is not RFC3339 or a body that is not JSON. **`501`** with code `hold-unsupported` when this host-agent has no update loop to hold (`disabled`). A host-agent from before #632 answers `404` or `405`. The brain reads those three answers as "this host-agent cannot hold the switch at all" (`hostclient.ErrHoldUnsupported`), logs it once, and runs its app updates without a hold. Any other failure (a socket error, a 500) is a hold that failed this time: the brain starts no app update on that wake and tries again a minute later, because the OS switch could otherwise reboot the box in the middle of one.
- The hold is in memory only. A host-agent restart forgets it, and the brain sets it again within a minute.

**Health findings report (`GET /v1/health/system`).** The brain can't read host hardware directly (it's containerized behind the socket-proxy), so all *physical* health detection — SMART, `statfs`, mount flags, `systemctl is-active`, memory pressure, the pending-reboot flag (`/var/run/reboot-required`) — is host-agent's job. host-agent samples on its own cadence and the brain polls this one report on the 60s heartbeat, reconciling findings into typed health issues (`HEALTH.md` # Detector catalog, locus B). It returns findings across domains (storage, drives, services, resources, time, system) in one payload — **not** a proliferation of per-domain endpoints — so the brain's `ApplyFindings(category, …)` reconcile can clear-absent / raise-present per category atomically. This supersedes the slice-1 single-purpose storage report (`/run/moose/health/storage.json` boot reporter stays; the polled endpoint generalizes). See `DECISIONS.md` 2026-05-29.

```
POST /v1/auth/verify-password
  { "user": "cindy", "password": "..." }
→ 200 OK
  { "valid": true }
```

Plain HTTP. The brain blocks on the response. Errors come back as HTTP status + JSON body with `code` and `message`.

**`/v1/auth/verify-password` is hit on every dashboard login** (brain delegates PAM verification rather than storing a password hash itself — see `AUTH.md` # Identity primitive). Implementation: host-agent runs PAM `authenticate()` with the supplied credentials, returns `valid: true|false`. The endpoint never reveals *why* a verification failed (wrong password vs. unknown user vs. locked account) — only the binary result, mirroring PAM's own posture. Rate-limiting lives in the brain; this endpoint just answers truthfully.

**Credential mutation endpoints** — siblings to `verify-password`, used by the dashboard's user-management flows (`/v1/setup`, password reset, remove member). Pattern A, same `user` field naming:

```
POST /v1/auth/set-password
  { "user": "cindy", "password": "..." }
  → 200 OK  {}
```

```
POST /v1/auth/set-role
  { "user": "cindy", "role": "admin" }   # role ∈ {"admin","member"}
  → 200 OK  {}
  → 400 Bad Request  { "code": "bad-request", "message": "role must be admin or member" }
```

```
POST /v1/auth/delete-user
  { "user": "cindy" }
  → 200 OK  {}
```

`set-password` is **upsert**: it creates the user if missing (real impl: `useradd` + `passwd` + Samba sync as one atomic op via `AUTH.md` # Password change) and otherwise just updates the password. The brain stays oblivious to "is this a create or an update" — single endpoint, single round-trip during `/v1/setup`. `set-role` updates Linux group membership in the `sudo` group to match the new role — admin → in `sudo`, member → not in `sudo` (real impl: `gpasswd -a`/`-d`; idempotent on both ends); see `USERS_AND_GROUPS.md` # Roles for the owning policy. The fake host-agent stores the role in memory only. `delete-user` is idempotent: unknown user returns 200 (real impl: `userdel -r -f` — `-r` removes the home dir, `-f` forces removal even with a live session; see `docs/progress/host-agent-delete-user.md` for the session-termination matrix). None of these endpoints return credential material; the brain holds no password material.

**User info endpoints.** The brain runs containerized and has no access to `/etc/passwd`. When installing a personal-scope app, the brain needs the owner's home directory path and POSIX UID/GID to emit a correct bind-mount source and `user:` directive in the compose override. Pattern A:

```
GET /v1/users/{username}/home
→ 200 OK  { "home_path": "/home/alex", "uid": 3001, "gid": 3001 }
→ 404     { "code": "unknown-user", "message": "user not found" }
```

The brain maps `unknown-user` to an installation error (not a 500 retry) — the user was deleted between the install-plan call and the install commit. The fake host-agent returns a deterministic result derived from the username (UID in [3000, 3999]) so the dev loop is coherent without a real `/etc/passwd`. See `APP_ISOLATION.md` # User content for the personal-scope bind-mount contract this feeds.

**Personal folder source preparation.** Before a personal folder source is bound into an app, it has to exist on the host and be owned by the user, or Docker creates it `root:root` and the app, running as the owner, cannot write it. The brain cannot make it: its container does not mount `/home` (`CONTROL_PLANE.md` # Locked: host-agent launches the brain container). So the brain asks host-agent, once per personal folder, during the install (#519). Pattern A:

```
POST /v1/users/{username}/prepare-folder
  { "path": "Documents/Notebooks" }
→ 200 OK  {}
→ 400     { "code": "bad-path", ... }
→ 404     { "code": "unknown-user", ... }
→ 409     { "code": "not-a-directory", "message": "a file or link is in the way of the folder" }
```

`path` is relative to the home. From #519 to #657 its first level had to be one of the six use-case folders, so the op could never touch anything else in a home, such as `~/.ssh`.

**As built (#657):** the user may point a folder at any path inside the folder limit (`APP_ISOLATION.md` # User content), which includes `Projects` and folders made through moose. host-agent cannot see which folders moose made (that is a brain row), so its check is the part of the limit it can see: the path has at least one level, no level is empty or starts with a dot (so `.` and `..` are out too), and the first level is not `bin`. Any other path is `400 bad-path`. The real and the fake host-agent share this check (`hostagent.ValidUserFolderPath`), and the real walk checks the dot and `bin` rules again before it touches the home. The first-level rule (a use-case folder or a folder moose made) is the brain's, checked before it sends the request. This is also how a new folder is made: the brain sends its path and records the row once the op succeeds. host-agent resolves the home from the username, never from a path the brain sends. It creates each missing level owned by the user, sets the owner of the last level (which a Docker bind may have left `root:root` before this op existed), and leaves every other existing level alone. It never follows a symlink: each level is opened relative to the one before with `O_NOFOLLOW`, because the user owns the home and a root process that followed `~/Documents -> /etc` would hand `/etc` to them. A symlink or a file on the way is the 409. The op is idempotent. The fake host-agent creates the path under the dev operator's own home, the one its `home` route hands out, with no chown.

**Folder source pins (#604).** `prepare-folder` runs once, at install or when a folder is added. The bind is resolved later, by Docker, at every container start, and Docker follows host symlinks. A check at install therefore cannot stop a terminal app from swapping the source for a symlink between two starts. The brain pins the inode before every `compose up` and `compose create`. Pattern A:

```
POST /v1/folders/pin
  { "username": "alex", "shared": false, "path": "Documents/Notebooks" }
→ 200 OK  { "path": "/run/moose/folder-pins/8-12345" }
→ 400     { "code": "bad-path", ... }
→ 404     { "code": "unknown-user", ... }
→ 409     { "code": "not-a-directory", "message": "a file or link is in the way of the folder" }
```

`path` is relative to the user's home, or to `SharedRoot` when `shared` is true; the brain never names a root. host-agent walks it with `O_NOFOLLOW`, bind-mounts the walked directory at `/run/moose/folder-pins/<dev>-<ino>`, and checks the mount's device and inode against the walked fd. A file, a symlink or a missing level is the 409. The returned path is the pin. The brain writes it into `compose.pins.yml`, which compose merges after the override and replaces by container target. The override keeps the real path. A second pin of the same inode reuses the existing mount. The fake host-agent walks the same way with `Lstat`, refuses a link or a file, and returns the real path: it cannot mount, and the dev loop does not need it.

**Boot restore.** A pin is a bind mount under `/run`, so a reboot clears it. The brain writes each instance's pins to `folder-pins.json` beside its `compose.pins.yml`. `moose-folder-pins.service` runs `host-agent-real --restore-folder-pins` with `Before=docker.service`. It reads each record, walks the source again, mounts only when the walked inode still matches the pin's name (the device can change when a data drive is remounted), and prunes pins no record references. A source swapped while the box was off is left unpinned: Docker then creates the empty pin path, and the restorer writes `folder-pins.failed` beside the record. The brain's startup pass reads that marker, stops the container Docker started, and marks the app failed with the same plain refusal a Start uses. A successful restore, or a successful pin, removes the marker. An old host-agent has no pin op (404); the brain falls back to `prepare-folder` and raises `folder-pin-unsupported` (`HEALTH.md` # Version).

**Listing folders for the folder chooser (#655, built in #658).** The dashboard's folder chooser (`DASHBOARD.md` # Folder chooser) shows one level of folders at a time. The brain cannot read `/home`, so it asks host-agent. Pattern A:

```
GET /v1/users/{username}/folders?path=Documents
→ 200 OK  { "folders": ["Notebooks", "Taxes 2026"], "truncated": false }
→ 400     { "code": "bad-path", ... }
→ 404     { "code": "unknown-user", ... }
→ 404     { "code": "not-found", "message": "the folder does not exist" }
→ 409     { "code": "not-a-directory", "message": "a file or link is in the way of the folder" }
```

`path` is relative to the home, with the same level rules as `prepare-folder` (no empty, `.` or `..` level, no level that starts with a dot); an empty `path` lists the top of the home. host-agent opens each level relative to the one before with `O_NOFOLLOW`, as `prepare-folder` does, so a symlink on the way is the 409. It returns only the names of real directories, sorted, and leaves out every name that starts with a dot and every symlink. It returns at most 1000 names, with `truncated: true` when there were more. It reads only names: no sizes, no file names, no content. The brain filters the top level further (use-case folders and folders moose made, `APP_ISOLATION.md` # User content) before the dashboard sees it. The shared tree needs no host-agent op: the brain has it mounted (`CONTROL_PLANE.md` # Locked: host-agent launches the brain container) and lists it itself with the same rules. The fake host-agent lists the dev operator's own home, the one its `home` route hands out. The future Files page (`FILES.md`) has a fuller list of its own; this op stays the narrow one, the same way `prepare-folder` stays narrow. As built (#658): the real op walks the levels with `O_NOFOLLOW` (`usermgr.listUnder`) and takes the entry types from the directory, so a symlink is never listed as a folder. A first level of `bin` may be listed (only names are read, and the brain filters the top). The fake and the brain's shared listing use `internal/folderlist`.

**`prepare-folder` reports what it made (#658).** The 200 body is `{ "made_top": true }` when the call made the first level of `path`, and `false` when that level was already there, even if something else made it a moment before. The brain needs it for a new folder: a first level that was already there is a folder the user made by hand, which may not be given to an app, so the brain fails the install and writes no `made_folders` row. A host-agent from before #658 answers `{}`, which reads as `false`, so on such a box every new folder is refused rather than recorded wrongly. The chooser itself needs the listing op, which such a host-agent does not have either.

**Account-name existence probe.** The brain derives a Linux account name from the display name a person types (`FIRST_RUN.md` # Identity & display names), and has to know whether a candidate name is already on the host before it settles on one. Pattern A:

```
GET /v1/users/{username}/exists
→ 200 OK  { "exists": true }
```

It answers about the whole of `/etc/passwd`, not just moose's own users, because the collision that matters is a daemon account an app package added. `set-password` is an upsert, so a name that already exists would get a password set on it rather than being created, and a person called Plex on a box running Plex would be handed the Plex daemon's account.

Three properties are load-bearing and should not be relaxed:

- **It is a boolean probe for one name, never a listing.** An enumerate op would leak the host's whole system-account layout for no gain.
- **Nothing proxies it to the browser.** Doing so would hand an unprivileged caller an oracle for which system accounts exist. The brain calls it; the dashboard never does.
- **A lookup failure that is not "unknown user" is an error, not "free".** Reading a broken NSS as an empty passwd file is how somebody ends up owning a system account.

It is a route of its own rather than a read of `/v1/users/{username}/home` because of the fake: the fake host-agent resolves *every* name to the dev operator's own home, so as an existence probe it would report every name taken and the derivation would never terminate. The fake answers this route from the accounts it has itself created, which is the right answer for a dev loop with no real `/etc/passwd` to collide with.

For a **household-scope** app the owner's UID doesn't apply — the instance runs as a shared service identity (`moose-app`) and any folder electing a shared source is added to the `moose-shared` group. The brain learns those fixed identities through a companion Pattern A endpoint:

```
GET /v1/identity/well-known
→ 200 OK  { "moose_app_uid": 2000, "moose_app_gid": 2000, "moose_shared_gid": 2001 }
```

`moose_app_uid`/`moose_app_gid` is the shared service identity stamped as the compose `user:` for household instances; `moose_shared_gid` is the GID added via `group_add` whenever any folder elects the shared source (`/srv/moose/shared/<Folder>/`), in either scope. The real host-agent resolves these from `/etc/passwd` and `/etc/group` (`os/user.Lookup("moose-app")`, `os/user.LookupGroup("moose-shared")`); these accounts are provisioned by the box build, not by host-agent. The fake host-agent returns fixed dev constants (`2000`/`2000`/`2001`) that sit below the per-user `[3000, 3999]` range so service identities never collide with hashed user UIDs. See `APP_ISOLATION.md` # User content and `USERS_AND_GROUPS.md` # Group reference.

**The remap base.** On a box whose Docker runs the daemon-wide `userns-remap` (`APP_ISOLATION.md` # User-namespace tiers), the same response carries one more field, `remap_base`: the first host id of the `moose-remap` range, which the brain adds to an in-container id to get the host owner of a remapped bind dir.

```
GET /v1/identity/well-known
→ 200 OK  { "moose_app_uid": 2000, "moose_app_gid": 2000, "moose_shared_gid": 2001, "remap_base": 1000000 }
```

The real host-agent reads it from the `moose-remap` lines of `/etc/subuid` and `/etc/subgid`. The two must name the same range, start and count, or it answers an error rather than a guess. The range must hold at least 65536 ids, the whole id space a container expects, or an in-container id such as 65534 would not map. With no `moose-remap` line the field is absent, and the brain treats that as no remap. The field is additive: a brain that does not know it ignores it. The brain does not trust it alone: it also checks that `docker info` lists `name=userns`, and it refuses app installs when the two disagree. The fake host-agent reads the same two files with the same code (#548): on a normal dev machine there is no `moose-remap` line and the field is absent, which matches its un-remapped Docker, and on a machine where someone set up the remap by hand it reports that range, with the same errors. A `moose-remap` line must be `name:start:count` with a start and a count above zero, and there must be at most one per file; anything else is an error too, since a start of 0 would map a container's root to real root. A missing file counts as no line. host-agent reports the field (#527), and the brain reads it before every app install (#529), so every install now calls this endpoint, not only a folder install.

**App-service identity allocation.** A folderless app declaring `service_user: true` runs as a dedicated, moose-allocated non-root identity (`APP_ISOLATION.md` # Runtime identity & data ownership). host-agent owns the reserved **app-service band [2100, 2999]** — below the moose user floor (`UID_MIN` 3000), above the fixed 2000/2001 well-knowns, with 2002–2099 left as headroom for future fixed identities — and exposes allocation as a sibling of the well-known endpoint:

```
POST /v1/identity/app-service
  { "instance_id": "navidrome-20260610t101500" }
  → 200 OK  { "uid": 2100, "gid": 2100 }

POST /v1/identity/app-service/release
  { "uid": 2100 }
  → 200 OK
```

The brain calls allocate once during install, persists the pair on the instance row, and never re-requests it — the identity is stable for the life of the instance. Release runs at uninstall (and on install rollback); it is idempotent, and a UID outside the band is a 400 — the endpoint must never be usable to delete an arbitrary account. The real host-agent reserves the number by creating a real system account + group named `moose-svc-<uid>` (`useradd --system`, nologin shell, no home; the instance ID goes in the GECOS comment), so the `/etc/passwd` entry is the durable reservation and the band's state survives restarts with no side state; allocation is idempotent per instance via the GECOS label. The fake host-agent allocates from an in-memory map (not persisted — the brain stores the pair, and the unprivileged dev brain can't chown to it anyway).

**GPU capability query (`GET /v1/system/gpu`).** When a manifest declares `permissions.gpu: true`, the brain needs two host facts before it can install: *is there a usable GPU* (the capacity gate — no GPU is a hard install refusal, `APP_ISOLATION.md` # GPU) and *which render group grants access to it* (so it can `group_add` the container onto `/dev/dri`). One Pattern A probe answers both:

```
GET /v1/system/gpu
→ 200 OK  { "present": true,  "vendor": "intel", "render_gid": 104 }   # iGPU detected
→ 200 OK  { "present": false, "vendor": "",      "render_gid": 0 }     # no usable GPU
```

- `present` — a usable GPU was detected. `false` is what the brain turns into the specced capacity refusal (`APP_ISOLATION.md` # GPU), **before** it generates the compose override — not a late `docker compose up` failure.
- `vendor` — `"intel"` in v1, the only supported runtime (`APP_ISOLATION.md` # GPU scopes the first slice to the Intel iGPU / VA-API path). `"amd"` and `"nvidia"` are reserved for the follow-on runtimes and not emitted yet. Empty when `present` is false.
- `render_gid` — the GID of the host `render` group, which owns the `/dev/dri/renderD*` nodes. The brain `group_add`s it onto the main service so a `cap_drop: [ALL]` container (which lacks `CAP_DAC_OVERRIDE`) can still open the render node. Only meaningful when `present`.

The real host-agent detects the GPU by scanning `/dev/dri/renderD*` and reading each node's PCI vendor (`/sys/class/drm/renderD*/device/vendor`; `0x8086` → `intel`), and resolves the render GID via `os/user.LookupGroup("render")` — the same way `/v1/identity/well-known` resolves `moose-shared`. The `render` group and the udev rules binding the DRI nodes to it are provisioned by the box build's media stack, not by host-agent (the OS-image half is tracked separately — see issue #125). The fake host-agent returns a synthetic Intel iGPU (`present: true, vendor: "intel"`, a fixed dev `render_gid`) so the override path is exercisable under `make dev`, with a toggle to report `present: false` so the capacity-refusal path is testable without real hardware. This is the brain's only GPU host query — vendor→runtime selection is entirely the brain's job; the manifest stays vendor-agnostic `gpu: true` (`APP_MANIFEST.md` # E).

**Default gateway (`GET /v1/network/gateway`, #685).** The hosted box's shared ingress (`ENVIRONMENT.md` # Shared ingress): the host proxy in front of the box connects from the box's default gateway, and Caddy takes a PROXY protocol header from that address alone. The brain runs in a container and cannot see the host's routes, so it asks. Pattern A, a read:

```
GET /v1/network/gateway
→ 200 OK  { "ipv4": "10.75.71.1" }   # the IPv4 default route's gateway
→ 200 OK  { "ipv4": "" }             # not known
```

- **The real host-agent reads the kernel's IPv4 default route** (`/proc/net/route`, `internal/hostagent/defaultgw`), the lowest metric one when there are several. systemd-networkd installs it from the DHCP lease's router and replaces it when the lease changes, so the answer follows the lease with no cache. The lease file itself is not read: networkd marks it as private data.
- **200 always.** No default route yet, a read error (logged on the host) and an agent with no reader wired all answer an empty `ipv4`. Only the hosted build wires the reader; the appliance and the fake answer empty.
- **The brain asks only on a hosted box**, at startup, on every health tick and when it writes Caddy's config again (`CONTROL_PLANE.md`, #613). An empty answer, or a 404 from a host-agent older than the route, changes nothing: Caddy keeps what it has.
- The route sits under `/v1/network/` beside the NetworkManager routes below, but needs no NetworkManager, which the hosted image does not have.

**System time zone (`POST /v1/system/set-timezone`).** The only write in the "misc host state" group. It is the host op behind the first-run wizard's time-zone step (`FIRST_RUN.md`) and behind Settings → System → Time (`SETTINGS.md`). Pattern A, no response body:

```
POST /v1/system/set-timezone   { "zone": "Europe/Stockholm" }
  → 200 OK
```

- `zone` is an IANA tz database name, like `"Europe/Stockholm"` or `"UTC"`. **The brain checks it before calling.** host-agent does not check it.
- The real host-agent runs `timedatectl set-timezone <zone>`. That is what re-points `/etc/localtime` (`TIME.md` # System TZ). Both build profiles have it, so a hosted box sets its time zone the same way an appliance does.
- Clock **sync** is a different thing, and it is not a write. The `clock-not-synced` detector reads `chronyc tracking` and reports it through `GET /v1/health/system` (# Health). Nothing in this protocol sets the time.

**SSH access (`POST /v1/ssh/set-access`, `GET /v1/ssh/state`).** The host ops behind Settings → My account → Device access (`AUTH.md` # Device access). Pattern A.

```
POST /v1/ssh/set-access  { "user": "alex", "enabled": true,
                           "authorized_keys": ["ssh-ed25519 AAAA... alex@laptop"],
                           "require_password": false,
                           "passwordless_sudo": true }
  → 200 OK

GET  /v1/ssh/state
  → 200 OK { "daemon_running": true,
             "users": [ { "username": "alex", "key_count": 1, "require_password": false } ] }
```

- **The write carries one account's full desired state, not a delta.** `authorized_keys` replaces that account's file; an empty list with `enabled: false` is how an account is removed. Full-state means a retry after a partial failure converges instead of compounding, which matters because the brain commits first and calls host second.
- **host-agent renders the whole drop-in, never line-edits it.** `sshd_config.d/moose-allowed.conf` is regenerated from the enabled set on every call: a global `AllowUsers`, then one `Match User` block per account carrying that account's `AuthenticationMethods`. Validation happens twice, because the two checks catch different things: the candidate is tested on its own **before** it is installed, and the combined config is tested **after**, since our fragment can only be seen alongside the box's own `sshd_config` once it is in place. A failure in the second check restores the previous file, so a rejected render is never left on disk to fail the next start.
- **Every failure undoes its own writes, including the daemon step.** The call writes in a fixed order — key file, then drop-in, then the systemd call — and each step can fail after the ones before it have committed. All three now put the host back: a rejected render restores the previous drop-in and the previous key file, and a failed `enable`, `disable` or `reload` restores both files and then brings the daemon to the state those restored files describe. The daemon half of that undo is not optional, because a failed call can still have changed the run state, which would leave sshd serving a set that no longer exists on disk. This is what the brain's rollback depends on: the brain rolls its own row back on any error from here, so a host that kept half a change would leave the two sides disagreeing about who has a shell — and since the drop-in is what host-agent reads as truth on the next call, a stale entry would merge back in rather than be overwritten. The two file restores are independent and both are attempted, so one failing does not leave the other's write live; the daemon reconcile then splits by direction. **Stopping is unconditional**, because `systemctl disable --now` reads neither file and stopping is what closes `:22` — skipping it would leave the port open after a failed call whose previous state had nobody enabled, which on hosted is the only port control there is. **Starting or reloading is gated on both files being back**, because those read what is on disk: if either restore failed, what they would read is still this call's, so starting against it puts the failed change into effect. The key file counts as much as the drop-in there, since a restored drop-in points at the very path a failed key restore has left holding the new key set. If the undo itself fails, the error says so and a human has to look (issue #479).
- **The account's keys live in a root-owned file outside the home**, `/etc/ssh/moose-authorized-keys/<user>`, and the account's `Match` block names it alongside `.ssh/authorized_keys`. host-agent runs as root and `~/.ssh` is user-controlled, so writing keys there as root is a privilege-escalation path — a symlink swapped in between check and use redirects the write, or the `chown`. Owning the file removes the user from the path, and leaves keys they added from their own shell working and untouched.
- **Calls are serialised on the host.** Every write re-renders one drop-in holding the whole enabled set, so two concurrent calls read-modify-writing it would drop whichever account lost the race — silently revoking access, or stopping sshd while someone still has it on.
- **`require_password` adds a factor, it never substitutes for one.** True renders both methods for that account, so sshd demands both. Which method is mandatory is the **brain's** decision and depends on the profile — a key on hosted, the password on the appliance — and the brain refuses a hosted enable with no key before it ever calls here. host-agent does not know the profile and does not second-guess the brain, the same division as `set-timezone`, where the brain validates the zone.
- **`passwordless_sudo` lets the account run `sudo` with no password prompt while it is enabled** (#602, `DECISIONS.md` 2026-10-11). Optional, default false, and left out of the request when false. The brain sets it only for the hosted owner while they are an admin, whose password is random and unknown (`USERS_AND_GROUPS.md` # The hosted owner), and pushes the owner's SSH again on every role change of that account so a demotion removes it. host-agent does not check who the owner is or which profile it runs on, the same split as `require_password`. When `enabled` and `passwordless_sudo` are both true it renders `/etc/sudoers.d/moose-owner` whole (root, `0440`, one line `<user> ALL=(ALL) NOPASSWD: ALL`). Otherwise it removes that file, but only when the file names this account, so a call about someone else never removes the owner's rule. One file holds one account; a call that sets it for another account replaces it. The rule is written after the drop-in and before the daemon step. The candidate is checked with `visudo -cf` and only then renamed into place, because sudo reads every file in `sudoers.d` and a broken one would break `sudo` for every admin. It is part of the same undo set as the keys and the drop-in: a rule `visudo` refuses puts the key file and the drop-in back, and a failed daemon step puts the rule back too. The account name must match `^[a-z_][a-z0-9_-]{0,31}$`, because here it becomes sudoers syntax (`ALL` or `%sudo` would be valid syntax with another meaning). **At every start** host-agent removes the rule unless the account it names is enabled in the drop-in, and removes a leftover candidate. It fails closed: when the drop-in cannot be read, the rule goes. It never writes a rule at start, because only the brain knows who the owner is. An older host-agent ignores the field, so against it the owner simply keeps the prompt.
- **The daemon follows the enabled set.** host-agent starts sshd when the call leaves at least one account enabled and stops it when none is left, so :22 is closed on a box nobody uses SSH on (`BUILD.md` # SSH). On hosted this is the only control over that port.
- **`GET /v1/ssh/state` is the reconcile read**, reported alongside the rest of actual state on the 60-second heartbeat. Drift here is asymmetric like everything else (# B): the brain re-applies when it made the last change and surfaces when something else did, so an admin who hand-edited the drop-in over SSH is not fought.
- The fake host-agent keeps the same state in memory and reports a plausible `daemon_running`, so the whole flow is exercisable under `make dev`.

**Network endpoints (NetworkManager-backed).** host-agent exposes Pattern A routes that wrap NetworkManager's DBus surface:

```
GET  /v1/network/state
  → { "primary": "ethernet-1", "ethernet": [...], "wifi": [{ "ssid": "...", "connected": true, "signal": -52, "secured": true, "saved": true }, ...], "ipv4": {...}, "ipv6": {...} }

POST /v1/network/wifi/scan
  → { "networks": [{ "ssid": "...", "signal": -52, "secured": true, "freq_mhz": 5180 }, ...] }

POST /v1/network/wifi/connect
  { "ssid": "...", "password": "...", "hidden": false }
  → { "connection_id": "...", "state": "activated" }    (or error.code = "auth-failed" | "no-signal" | "timeout")

POST /v1/network/wifi/forget               { "connection_id": "..." }
POST /v1/network/connection/set-primary    { "connection_id": "..." }
POST /v1/network/connection/configure-ip
  { "connection_id": "...", "ipv4": { "mode": "dhcp" | "static", "address": "...", "gateway": "...", "dns": [...] } }
```

All network ops are Pattern A (NM DBus calls return promptly). State-change notifications from NM (signal level, connection drops, primary switch) flow as SSE on `GET /v1/network/events` so the dashboard can update live without polling. WiFi credentials are stored by NetworkManager itself (`/etc/NetworkManager/system-connections/`, mode `0600`, root-only) — the brain never sees the password after the `connect` call returns. The primary-connection pin (`connection.required-for-network-online=true`) is owned by `set-primary` — exactly one connection carries it at any time; see `BOOT.md` # NetworkManager.

**Discovery / mDNS endpoints (Avahi-backed).** host-agent owns the publisher; brain registers and unregisters per-app `.local` names. Pattern A:

```
POST /v1/discovery/publish
  { "slug": "photos" }
  → 200 OK  { "name": "photos.local", "state": "established" }
  (or error.code = "hostname-conflict" | "avahi-down" | "timeout")

POST /v1/discovery/unpublish
  { "slug": "photos" }
  → 200 OK

GET  /v1/discovery/state
  → { "publisher": "avahi", "host_name": "moose", "renamed_to": null,
      "published": [{ "slug": "photos", "name": "photos.local", "state": "established" }, ...],
      "interfaces": ["eth0", "wlan0"] }
```

Implementation: `publish` creates an Avahi DBus entry group and calls `EntryGroup.AddAddress` once per LAN interface — each call scoped to that interface's index with that interface's own IPv4, the set computed from NetworkManager (static service files were verified not to work for bare A records; see `DISCOVERY.md` # Per-app A records). `unpublish` frees the entry group. Both ops are idempotent — duplicate publish is a no-op, unpublish on an unknown slug returns 200. Avahi's RFC 6762 §9 conflict-resolution (host rename to `moose-2.local`) surfaces in `state.renamed_to` and the brain raises `hostname-conflict` (`HEALTH.md`). The Avahi interface allow-list (`allow-interfaces=` in `/etc/avahi/avahi-daemon.conf`) is computed by host-agent from NetworkManager state at boot and on interface change — eth/wlan in, `tailscale0` / `docker0` / `br-*` out — and host-agent re-publishes every entry group after any network change (committed groups hold literal addresses; an allowlist change additionally restarts avahi-daemon, which destroys them). See `DISCOVERY.md` for the full record model and gotchas.

**`enroll-drive` and `eject-drive` carry credentials inline** because host-agent verifies them via PAM as the first step of the job and uses them to authorize reading `/etc/moose/secrets/luks-recovery.key`. The brain does not cache or forward the password beyond the single request. On invalid credentials the job fails immediately with `error.code = "auth-failed"`; otherwise host-agent proceeds with format → LUKS → TPM enrollment → mount → mergerfs add (enroll) or stop apps → unmount → marker removal (eject). Declared attributes: `Dangerous: true`, `ResourceClass: "disk"`, `MaxDuration: 10m`. See `STORAGE.md` # Adding a data drive and # Ejecting a data drive for the user-facing flow; `AUTH.md` # Roles for the fresh-password requirement.

**Files endpoints (`/v1/files/*`).** Back the in-dashboard file manager (`FILES.md`). The brain is containerized and cannot touch `/home`. It does mount the household shared tree (`/srv/moose/shared`), but only to prepare shared folder sources for installs, so every file-manager operation still runs here, **with host-agent dropping to the requesting user's Linux UID/GID for the duration of the op** (`setresuid`/`setresgid` to the moose 3000+ UID, or a forked child). This makes POSIX `0750`/`02770` the kernel-enforced backstop — a member's op cannot read another user's `0750` home even past a brain-side bug — and gives created files correct ownership natively, the same contract the compose `user:` directive gives app instances (`APP_ISOLATION.md` # User content). host-agent owns logical-root resolution: `root` is `home` (→ the user's home, resolved as in `/v1/users/{username}/home`) or `shared` (→ `/srv/moose/shared/`); it re-validates path containment before acting. The brain passes `user` on every call; there is no "act as a different user" parameter.

Metadata ops are Pattern A:

```
POST /v1/files/list     { "user": "alex", "root": "home", "path": "Photos/2024" }
  → 200 OK  { "entries": [ { "name": "img.jpg", "dir": false, "size_bytes": 81002, "mtime": "...", "hidden": false }, ... ] }
POST /v1/files/mkdir    { "user": "alex", "root": "home", "path": "Photos/New" }   → 200 OK {}
POST /v1/files/move     { "user": "alex", "from": {...}, "to": {...} }             → 200 OK {}
POST /v1/files/copy     { "user": "alex", "from": {...}, "to": {...} }             → 200 OK {}
POST /v1/files/delete   { "user": "alex", "root": "home", "path": "Photos/old.jpg" } → 200 OK {}
```

Errors use the standard `{code, message}` — `permission-denied`, `not-found`, `exists`, `no-space` (`507`-class, ties to `disk-full`, `HEALTH.md`), `blocked-by-health-issue` when `data-drive-missing` is active (`HEALTH.md` # blocks_writes).

**Content transfer is a streamed binary body, not a job.** Download and upload carry file bytes as `application/octet-stream`; host-agent streams as the UID and the brain pipes bytes between the dashboard and host-agent without buffering whole files:

```
GET  /v1/files/content?user=alex&root=home&path=Movies/clip.mp4   → 200 OK, application/octet-stream (streamed)
PUT  /v1/files/content?user=alex&root=home&path=Photos/new.jpg    ← request body streamed; → 200 OK {}
```

This is a **deliberate exception to the ">5s = job" rule** — a transfer can take minutes, but it is pure I/O streaming with transport-native progress (the browser's own upload/download progress) and no server-side job state to poll, the same reasoning that exempts SSE log tails. See `FILES.md` # Transfers and `BRAIN_UI_PROTOCOL.md` # files for the dashboard-facing half.

#### Building a user's app (#727)

Three calls behind `APP_HOSTING.md` # Publish a folder. The brain runs the builder container itself; these do only what needs the host. The hosted host-agent has them. Another one, or an older one, answers 404 (`builds-unsupported`), and the brain says that the box cannot build apps. The types are in `internal/protocol/builds.go`.

| Call | Body | Answer |
|---|---|---|
| `POST /v1/builds/copy` | `build_id`, `username`, `path` | `dir`, `files`, `bytes` |
| `POST /v1/builds/start` | `build_id`, `user_id`, `empty_cache` | `state_dir`, `cgroup_parent`, `apparmor_profile` |
| `POST /v1/builds/finish` | `build_id` | `out_of_memory` |

- **copy** takes `path` relative to the home, with the rules of `prepare-folder`, and walks to it like `folders/pin`, so a symlink on the way is 409 `not-a-directory`. The copy itself reads through a handle on the folder, so nothing in it can lead outside. Over the limits it answers 413 `too-big`.
- **start** answers 503 `sandbox-not-ready` when the builder's AppArmor profile or its firewall rules are not loaded. The brain runs one build at a time, so a build that still holds the build disk is one whose finish got lost, and the new one takes over from it.
- **copy and start** answer 507 `no-space` with `need_bytes` and `free_bytes`.
- **finish** can be sent twice, and for a build that never started. The brain sends one after every start, also a failed or cancelled one. For another build than the one that runs it answers 409 `busy`.

These calls can take minutes, so the brain's client gives them no 30 second limit.

### Pattern B — Jobs (long-running ops)

For anything that **may exceed 5 seconds** or that needs progress / cancel:

```
POST /v1/jobs/enroll-drive
  { "device": "/dev/sdb", "admin_user": "andrei", "admin_password": "..." }
→ 202 Accepted
  { "job_id": "j_77c1a3", "status": "running", "kind": "enroll-drive" }

POST /v1/jobs/eject-drive
  { "admin_user": "andrei", "admin_password": "..." }
→ 202 Accepted
  { "job_id": "j_88d2b4", "status": "running", "kind": "eject-drive" }

POST /v1/jobs/system-update
→ 202 Accepted
  { "job_id": "j_a4f7b2", "status": "running", "kind": "system-update" }

GET /v1/jobs/j_a4f7b2
→ 200 OK
  { "job_id": "j_a4f7b2", "status": "running", "progress": 0.42,
    "started_at": "...", "kind": "system-update" }

POST /v1/jobs/j_a4f7b2/cancel
→ 200 OK
  { "job_id": "j_a4f7b2", "status": "cancelling" }
```

Status values: `running`, `completed`, `failed`, `cancelled`, `cancelling`.

When `completed`, the response carries a `result` field with the operation's output. When `failed`, an `error` field with code and message.

**The rule:** *if a route can exceed ~5 seconds, it's a job.* Bias toward "make it a job" when uncertain — the job pattern is a strict superset (a caller can poll once with a long-poll if they want sync-ish semantics).

**Why not "everything is a job":** read-only / fast routes don't need the cognitive overhead of "is this done? where's the result?" and the extra JSON nesting. The dividing line is explicit per route and documented in the API contract.

**As built (#381): one kind, and a subset of the machinery.** (Since #563 there are three kinds under the same lock: `os-install` and `os-switch` run the OS update, started by host-agent's own update loop, never over the socket. They take the one lock, so no OS job ever overlaps a control-plane update or another OS job. They carry no `result`; a failure ends `failed` with the error text. The rest of this paragraph is as #381 built it.) `system-update` was the only job kind (`internal/hostagent/jobs.go`). The framework above — a kind registry with typed attributes, resource-class serialization with queue positions, cancel, and the SSE log stream of Pattern C — is **not built**, because it would be an abstraction with a single consumer (`AGENTS.md` # Go code discipline). What is built is the part one dangerous job needs:

- `POST /v1/jobs/system-update` with `{ "brain_image"?, "ui_image"? }` → `202` `{job_id, status, kind, started_at}`. An empty ref means "leave that component alone"; both empty is a `400`. `501` when this host-agent has no updater wired (the fake binary), the same degrade as `journal_follow`.
- `POST /v1/jobs/system-update-target` (#488), **no body** → `202` with the same job. It applies, now, the target the update-target loop already fetched and checked: the dashboard's Update now. Since #509 that covers both streams in the window's order: the control-plane update job, and an OS release already installed in the other slot, whose `os-switch` job restarts the box (with both, the switch waits for the update job to free the lock). The job returned is the first one started. The refs never come from the caller, so a button in a browser cannot name an image. `409` with code `job-running` when the lock is held (by an update, or by an OS install or switch) or the booted slot is still on trial, `409` with code `nothing-to-apply` when there is neither a control-plane target that differs from what the box runs (any state but `available`) nor an OS release in `os.state: installed` (and always on an appliance, which does not apply its own target), `501` when no loop is wired. It bypasses the loop's one-attempt-per-night guard and counts as the attempt for the coming window (`UPDATES.md` # 8.4). **While the brain's hold is live (#632)** an OS switch is not refused: it waits, the way it waits for the update job, and goes when the hold ends. When that switch is the only work, the `202` carries a job with kind `os-switch`, status `running` and an **empty `job_id`**: no job has started yet, and the caller follows the update-target read instead.
- `GET /v1/jobs/{id}` → the record: `status`, `started_at`, `finished_at`, plus `error` `{code, message}` and a `result` `{brain_changed, ui_changed, reverted, failure_mode, revert_error}` once it ends. `404` for an unknown id.
- **`MaxDuration` = 30m**, enforced by cancelling the run's context.
- **One global lock**, which is `Dangerous: true` ("never run two destructive ops concurrently") realized for a single kind. A second update while one runs is **refused with `409`**, not queued — an admin who clicks Update twice wants one update, and there is no second kind to serialize against.

Two deliberate differences from the text above:

- **No `stalled` status.** A run that passes `MaxDuration` is cancelled, and the transaction rolls the box back on a context of its own, so it lands on a known outcome. The job ends `failed` with `error.code = "job-timeout"`, which says both what happened and that it was the bound that fired. `stalled` ("we're not sure") describes a job with no rollback, which this one is not.
- **No cancel route, and no job log stream.** Nothing calls them yet. (#381 shipped the API only; the dashboard surface is Settings → System, #488, which starts updates through `POST /v1/jobs/system-update-target`.)

Job records live in host-agent memory and are lost on restart — matching "Dangerous: crash mid-flight = no auto-resume". That is also the right side of the socket for them: a control-plane update replaces the **brain** container, so a brain-side record would die halfway through the operation it was tracking.

**What would make us build the rest:** a second job kind. `enroll-drive` is the likely one, and it is the case that needs resource classes (`disk` vs `os-update`), the cross-class dangerous lock, and queueing rather than a flat refusal. Generalize then, not before.

### Pattern C — SSE (streaming log/progress output)

For one-way streams from host-agent to brain:

```
GET /v1/jobs/j_a4f7b2/log
→ 200 OK
  Content-Type: text/event-stream

  id: 1
  data: {"ts": "...", "stream": "stdout", "line": "Reading package lists..."}

  id: 2
  data: {"ts": "...", "stream": "stderr", "line": "..."}
```

Three primary uses:

1. **App container logs** (`docker logs -f` equivalents, surfaced in the app-details view in the dashboard).
2. **Long-running job output** — OS update progress, image pull progress, install/update logs.
3. **Tier-2 service logs** — `journalctl -u smbd -f` for the SMB admin page, etc.

Browsers speak SSE natively. When the dashboard surfaces these streams, the browser can subscribe through the brain to host-agent's SSE stream end-to-end with no translation.

**Reconnect resilience.** Each emitted event has a monotonic `id`. host-agent keeps a rolling per-job buffer of the last ~256 KB of log output. On reconnect, the client sends `Last-Event-ID: <n>`; host-agent replays from the buffer starting at `n+1`. If the gap exceeds the buffer, host-agent emits a single `data: {"lost": true}` event and resumes from current. This is standard SSE reconnect — uses spec-defined mechanisms only.

**`journal_follow` (`GET /v1/journal/follow?container=<name>`).** The first of the three journal operations `LOGGING.md` # Mechanisms calls for (`journal_query`, `journal_follow`, `journal_export_range`) — the live tail of one app container's stdout/stderr, surfaced as the dashboard's per-app Logs tab (`LOGGING.md` # Per-app logs, realized by the brain's `GET /api/v1/apps/{id}/log`). host-agent runs `journalctl CONTAINER_NAME=<name> -f -o json -n 100` (relying on Docker's daemon-wide `journald` log driver, `LOGGING.md` # Operational logs) and re-serialises each entry into a `JournalLine` frame — `{"ts","stream","line"}`, with `stream` derived from journald `PRIORITY` (≤3 → `stderr`, else `stdout`). `501` if host-agent has no log source wired, `400` if `container` is missing, otherwise `200` + `text/event-stream`. The brain passes the **main service's container name** (`moose-<id>-<main_service>`); only that container's logs are exposed, never an arbitrary unit. The operation is read-only — there is no journal write path over the socket.

**Two-tier replay split (deviation from the generic per-job buffer above).** For `journal_follow` the authoritative ~256 KB ring buffer, `Last-Event-ID` replay, and `{"lost":true}`-on-gap live in the **brain's** per-instance log hub, not in host-agent. host-agent is a thin **per-connection streamer**: it stamps its own monotonic `id` per connection and, if a reconnect arrives carrying `Last-Event-ID`, emits one `{"lost":true}` frame and resumes live (it has no cross-connection buffer to replay from). The brain re-stamps every frame with its own monotonic counter, owns the ring shared across all dashboard subscribers of one app, and is the side the browser's `EventSource` reconnects against. A host-side shared-follower buffer (so two brain consumers share one `journalctl`) is deferred until a second consumer exists. The sibling `journal_query` (paginated historical search) and `journal_export_range` (range dump for the diagnostic bundle) are likewise deferred — v1 is live-tail only.

### Pattern D — WebSocket (bidirectional, future)

Not in v1. Will be needed when the web terminal lands: an interactive PTY requires bidirectional I/O.

WebSocket is an HTTP upgrade. It runs over the same UNIX socket, the same Go HTTP server, with no new transport. When we build it:

```
POST /v1/terminal/sessions
→ 201 Created
  { "session_id": "t_abc", "ws_url": "/v1/terminal/sessions/t_abc/io" }

GET /v1/terminal/sessions/t_abc/io
→ HTTP/1.1 101 Switching Protocols
  Upgrade: websocket
  ← bidirectional frames carrying terminal I/O
```

The principle: **HTTP/JSON for ops, SSE for one-way streams, WebSocket for bidirectional.** Additive; no pre-design needed in v1.

A web terminal has independent security implications (root PTY = root on the host) that need their own design — tracked in `NEXT.md` and `AUTH.md`.

## Authentication & authorization

**Authentication = socket file permissions. There is no application-layer token.**

The kernel enforces it: anything not in the `moose` group can't connect. Anything in the `moose` group can do everything host-agent exposes. There's no per-caller authorization because the only caller is the brain.

**Test invariant (CI must assert):**

> The `moose` group on the running system contains exactly one member: the brain's container runtime UID. Any additional member is a configuration error and fails the test.

This is the entire authn/authz model for this boundary. If group membership is wrong, the security boundary is broken; the test is the safety net.

If a future tool ever needs host-agent access (a debug CLI, a recovery tool), we either add it explicitly to the test allowlist *and* the `moose` group, or it talks through the brain.

## Versioning: a compatibility floor, not lockstep

**The brain and host-agent are on two release lines** (`DECISIONS.md` 2026-10-01, `BUILD.md` # Versioning). `host-agent` ships inside the OS and carries the moose (OS) version from `VERSION`. The brain is a container on the control-plane line (`CONTROL_PLANE_VERSION`). They move on their own: a control-plane release needs no OS release, and an OS release never changes which brain a box runs (`UPDATES.md` # 3).

**What holds them together is one floor the brain declares:** `minimumAgentVersion` in `cmd/brain/main.go`, the oldest `host-agent` (so, the oldest moose OS release) this brain works with. A brain below a newer agent is fine. An agent below the floor raises a health issue (`HEALTH.md`), and the release manifest's `minimum_host_agent` keeps the same floor for appliance updates (`RELEASE_MANIFEST.md`). There is **no protocol-version negotiation** at connection.

**Why a floor and no negotiation:**

- The protocol grows additively, so a newer agent serves an older brain. The floor only has to say when a brain needs something an older agent lacks.
- No version-negotiation code to maintain or get wrong.
- An OS downgrade never goes below the running brain's floor (`UPDATES.md` # 1), and a control-plane update that needs a newer OS waits for it (`UPDATES.md` # 7 Compatibility matrix).

**History:** this section used to say "lockstep with OS release: brain version N talks to host-agent version N", from when one repo version covered both. That resolved an old `NEXT.md` item ("brain ↔ host-agent protocol versioning"); the floor keeps it resolved, with no negotiation surface.

## Failure semantics

Four categories, each with its own mechanism. They're not one problem.

### A. Per-job declared attributes

Every operation host-agent exposes as a job declares static metadata. Not user-visible config — registration-time properties enforced by host-agent uniformly.

```
JobKind {
  Name           "system-update" | "app-install" | "disk-format" | ...
  MaxDuration    e.g. 30m for system-update, 60s for systemctl ops
  Dangerous      bool — crash mid-flight = no auto-resume (see APP_LIFECYCLE)
  ResourceClass  "os-update" | "disk" | "systemd" | "network" | "none"
  StallPolicy    optional: "no progress for X = stalled"
}
```

**Timeouts.** host-agent enforces `MaxDuration` uniformly. Exceeded → status flips to `stalled` (distinct from `failed`). Cancellation runs SIGTERM → 10s grace → SIGKILL. Final result wins: if the op completes before SIGKILL, the job ends `completed` regardless of pending cancellation.

**Stalled vs. failed.** Distinct statuses. `stalled` means "we're not sure — it's running too long or producing no progress"; `failed` means "we know it broke." The UI surfaces these with different messaging — important for non-technical users.

**Resource-class serialization.** Two jobs sharing a `ResourceClass` cannot run concurrently. The second queues; job response carries queue position. Two OS updates can never race. `ResourceClass: "none"` ops have no serialization.

**Cross-class dangerous lock.** Any job with `Dangerous: true` waits for **all** running jobs (across resource classes) to drain before starting, and blocks any new jobs while it runs. Catches the case where, e.g., a disk format and an OS update are technically different resource classes but you really don't want both at once.

**Registration is required-by-construction.** host-agent's job-kind registration function takes these attributes as required Go-typed parameters. You can't register an op without declaring them.

### B. Reconciler pattern (desired vs. actual state)

The companion mechanism to this protocol, specified in `APP_LIFECYCLE.md` (extends the existing app-lifecycle reconciler to all host-managed state).

Brief shape: brain models desired state in SQLite; host-agent exposes `GET /v1/state/summary` returning actual state; brain reconciles at three triggers — on startup, on a 60-second heartbeat, after every state-changing op. Drift policy: brain auto-reconciles when *it* made the last change (handles crash-mid-step); brain surfaces (doesn't auto-fix) when something *else* changed state (respects manual user changes via SSH).

Dangerous ops are excluded from auto-reconcile — interrupted `mkfs` is not safely retryable.

### C. SSE reconnect

Covered in Pattern C above. Self-contained: monotonic event IDs, ~256 KB per-job rolling buffer, `Last-Event-ID` on reconnect, single `{"lost": true}` event when the gap exceeds buffer. Uses SSE spec mechanisms only.

### D. Orchestration rules

Protocol-shaped rules about *when and how* the protocol is exercised. Not new protocol surface.

**host-agent self-update.** `host-agent` ships inside the OS image, so a new `host-agent` only arrives with an OS update, and only takes effect on the reboot into the new slot (`UPDATES.md` # 1, planned #486). Nothing installs a new binary into a running box. Before that reboot:

1. Brain stops accepting new jobs.
2. Brain waits for running jobs to drain. Hard cap (5 minutes): if a job is still running, tonight's attempt ends **not applied**, with "an operation is still running". The box stays on its current slot, nothing reverts, and the next window tries again. It counts as tonight's one attempt (`UPDATES.md` # 1).
3. The box switches slots and reboots; the new slot's `host-agent` starts at boot.

**As built (#563):** steps 1 and 2 are host-agent's job lock, not a brain drain. The switch is a job under the one lock, so it never starts while a control-plane update runs, and stream B goes first in the window. The brain has no long-running job of its own that must finish first: app auto-update is not built. Steps 3 and 4 are as written.
4. Brain reconnects with backoff; resumes.

Brain treats "host-agent unreachable" during this window as expected, not as an error.

**FD limits.** host-agent's systemd unit sets `LimitNOFILE=16384`. Brain enforces ≤16 concurrent SSE streams at a time; host-agent enforces the same as a backstop.

**Concurrent dangerous ops.** Already covered by the cross-class dangerous lock in (A). Spelled out: never run two destructive ops concurrently. Ever. UI shows them as queued.

## Test invariants (CI)

Beyond the moose-group membership assertion (above), CI asserts:

- Every registered `JobKind` has non-zero `MaxDuration` and an explicit `Dangerous` value (no defaults).
- A round-trip test for SSE reconnect: kill the brain mid-stream, restart, verify resume with the same `Last-Event-ID` recovers continuity (or emits `lost: true` if the buffer was overrun).
- A reconciler test: write a desired state to brain SQLite, simulate brain restart, verify reconciliation converges actual → desired for non-dangerous ops only.

## Locked decisions

- **Transport:** UNIX socket at `/var/run/moose/agent.sock`, owner `root:moose`, mode `0660`.
- **Wire format:** HTTP/1.1 + JSON, versioned URL prefix (`/v1/...`).
- **API patterns:** sync request/response (Pattern A) for <5s ops; explicit `Job` objects (Pattern B) for anything that can exceed ~5s or needs progress/cancel; SSE (Pattern C) for one-way streams; WebSocket (Pattern D) reserved for future bidirectional needs (web terminal).
- **Authentication:** socket file permissions only; no app-layer token. CI test asserts `moose` group has exactly one member (brain's container UID).
- **Versioning:** lockstep with OS release. No protocol-version negotiation.
- **Out of scope for host-agent:** Docker daemon (brain talks to Docker via docker-socket-proxy), Caddy (managed container), Tier-1 app-facing services.
- **Debuggability is a first-class design constraint.** Choices that would make the protocol harder to debug from `curl` need an explicit justification.
- **Per-job declared attributes are mandatory.** Every `JobKind` declares `MaxDuration`, `Dangerous`, `ResourceClass`. Registration-time, type-enforced.
- **Stalled is distinct from failed.** Two job statuses, two UI tones.
- **Cancellation: SIGTERM → 10s grace → SIGKILL. Final result wins.**
- **Cross-class dangerous lock:** any `Dangerous: true` job blocks all other jobs while it runs and waits for all running jobs to drain before starting.
- **SSE reconnect: standard `Last-Event-ID` + ~256 KB rolling per-job buffer. Single `lost: true` event when the gap exceeds buffer.**
- **Reconciler pattern lives in `APP_LIFECYCLE.md`.** Drift policy: brain auto-reconciles when *it* made the last change; surfaces (doesn't auto-fix) when something else did. Dangerous ops excluded from auto-reconcile.
- **Heartbeat: 60 seconds.** Brain polls `GET /v1/state/summary`.
- **host-agent self-update drains all jobs first**; after a 5-minute hard cap, tonight's OS update ends not applied and is tried again in the next window.
- **Network endpoints wrap NetworkManager over DBus.** host-agent is the only thing on the box that talks to NM. WiFi credentials live in NM's connection store (`/etc/NetworkManager/system-connections/`, root-only); the brain never persists them. See `BOOT.md` # NetworkManager and `DECISIONS.md` 2026-05-18.
- **GPU capability is a host query, not a manifest fact.** `GET /v1/system/gpu` reports presence + vendor + the `render` group GID; the brain uses it for both the install-time capacity gate and the `/dev/dri` `group_add`. v1 detects the Intel iGPU only (`vendor: "intel"`); AMD/NVIDIA runtimes are follow-ons. See `APP_ISOLATION.md` # GPU.

## Knock-ons to other docs

- `CONTROL_PLANE.md` — points to this doc as the authoritative spec for the brain↔host-agent boundary.
- `AUTH.md` — the "Brain ↔ host-agent in the auth path" section is consistent with this protocol (private channel, no app-layer token); the moose-group test invariant is now documented here.
- `SERVICE_PROVISIONING.md` — Tier-2 ops (systemctl, config edits) flow through host-agent via this protocol's Pattern A and Pattern B.
- `UPDATES.md` — update operations are Pattern B (jobs with SSE log streams). The "brain ↔ host-agent protocol versioning" open item is resolved (a `minimumAgentVersion` floor, # Versioning).
- `NEXT.md` — carries the future web-terminal and app-facing-background-jobs items (failure semantics is now closed).
- `HEALTH.md` — the # Detector catalog owns the per-issue measurement/cadence/threshold contract; this doc owns the `GET /v1/health/system` transport that carries locus-B findings to the brain.
- `APP_ISOLATION.md` — # GPU owns the locked install-refusal-on-no-GPU behaviour and the `/dev/dri` + render-group override stanza; this doc owns the `GET /v1/system/gpu` transport that feeds both. The OS-image media stack and the real `/dev/dri` detection are tracked in issue #125.
