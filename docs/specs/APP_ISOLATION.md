# moose App Isolation

> Working spec for how the brain enforces what apps can do at runtime. Companion to `SPEC.md`, `CONTROL_PLANE.md`, `APP_MANIFEST.md`, `SERVICE_PROVISIONING.md`, `STORAGE.md`, `FIRST_RUN.md`.

The manifest declares *intent* (`internet: true`, `lan: false`, `folders: [{folder: photos}]`). This document describes what those declarations mean concretely — what Linux/Docker primitives back them, what the defaults are, and where the trust boundaries sit.

## Principles

- **The user owns the box.** Defaults are conservative, and an admin who genuinely needs an unsandboxable container has SSH (`AUTH.md` # SSH is rescue) — `docker run` over SSH is the escape hatch. We don't lock the user out of their own machine; we just don't put host-rooting one paste away in the UI.
- **Store apps carry a meaningful trust claim.** Things that can root the host are not allowed in the catalog. **Door-2 custom compose runs under the identical sandbox** — host-rooting primitives are refused for *both* doors. The reason is multi-user: moose's threat model names "a compromised app" as a top adversary, and a Door-2 app that roots the host doesn't just affect the (admin) installer — it exposes every other household member's data, none of whom consented. "The user owns the consequences" holds for a single-user box; on a multi-user box the consequences land on other principals, so the bright lines stay up in the UI path. (See `DECISIONS.md` 2026-06-02.)
- **Manifest declares intent. Brain enforces it.** Apps that lie about their permissions either fail (silently blocked at the kernel/Docker layer) or get pulled from the catalog.
- **Same enforcement everywhere.** Store apps and custom apps share the same runtime. Only the *defaults* and *catalog rules* differ.

## Trust tiers

| | Store apps (Door 1) | Custom apps (Door 2) |
|---|---|---|
| Who can install | Admin or member (members: personal scope only) | **Admin only** |
| Manifest source | Catalog repo, reviewed | User-supplied, synthesized from raw compose |
| Default permissions | Least-permissive (must declare what they need) | Permissive (`internet: true` on by default) |
| Image binding | Digest from the published catalog | TOFU — pull, pin the resolved digest |
| Forbidden primitives | `privileged`, docker socket, host ports, host bind mounts, `cap_add`, host namespaces | **Identical to store** — same admission policy runs for both |
| Enforcement mechanism | Identical to custom | Identical to store |

**What actually differs between the doors is the *manifest*, not the *sandbox*.** Door 2 is "you wrote the manifest instead of us, behind the same safety rails" — permissive defaults, a synthesized manifest, and TOFU digest pinning. The runtime envelope (`cap_drop: [ALL]`, no host access, Caddy-routed, runs as a UID) is byte-for-byte the same. An admin who needs a container that can't fit those rails (Portainer/Watchtower → docker socket; Tailscale/WireGuard → `NET_ADMIN` + host net) runs it over SSH, or it becomes a curated **Tier-2** OS integration (`SERVICE_PROVISIONING.md`). Relaxing the door asymmetrically is a future option, not v1 (`DECISIONS.md` 2026-06-02).

---

## Multi-user runtime

moose is multi-user (`FIRST_RUN.md`). Every user has private data; admins manage the box but cannot read other users' files through normal paths. App execution reflects this: **every app instance has an owner**, and a personal instance is scoped to its owner's data (`DASHBOARD.md` # instances are owner-scoped, `DECISIONS.md` 2026-05-29).

### Owner-scoped instances

Whether an instance is **household** (admin-owned, shared — one instance, the app's own internal multi-user separates people inside it) or **personal** (owned by one user, its own data, folders, and route) is **elected by the installing user**, not derived from a tier or declared in the manifest (`APP_MANIFEST.md` # G). Admins choose household or personal; members install personal only.

A personal instance is the per-owner compose-project shape locked in `APP_LIFECYCLE.md` # an app instance is a Docker Compose project: an independent project named `moose-<instance-id>`, with its own instance id, data dir, and slug (bare `<slug>` if it wins first-come, `<slug>--<user>` on collision — `DASHBOARD.md` # instance naming). If two users each install the same app personally, two independent instances run.

- A personal instance's main process runs as the **owner's Linux UID/GID** (assigned at user creation, in the moose-reserved 3000+ range). The brain enforces this via the compose `user:` field; we do not rely on `PUID`/`PGID` env-var conventions. (A household instance runs as a shared service identity, not a single member's UID.)
- The container sees only the bind-mounted use-case folders declared in the manifest (the owner's `/home/<user>/Photos/`, `Documents/`, etc., or a household `/srv/moose/shared/<Folder>/` when the installer elected the shared source — see `APP_MANIFEST.md` # `folders`), mounted at the fixed `/moose/<folder>` paths. Other users' homes are not bind-mounted; they're not even on the filesystem the container can reach.
- App authors write a single-user app. They do not need to know about users, sessions, or identity — moose runs one instance per owner.

### Tier-2 apps (always shared)

Tier-2 apps (Tailscale, SMB, DLNA, future entries — `SERVICE_PROVISIONING.md`) are inherently box-wide. One instance per box, admin-installed. They are not owner-scoped. Tier-2 ≠ Tier-3 from a runtime-isolation standpoint and most of the rules in this document apply differently. See `SERVICE_PROVISIONING.md` for their model.

### No `multi_user` field

Household-vs-personal is an install-time election, not a static property of the app, so **no manifest field expresses it** (an earlier draft's `multi_user.mode` was removed — `DECISIONS.md` 2026-05-29). Cross-user *awareness* inside a single instance (e.g., a future moose-built Photos app with its own sharing UI) is a separate, deferred concern, not a v1 manifest field.

### Routing per instance

Each instance has its own subdomain: `<slug>.local` for whichever instance won first-come; `<slug>--<user>.local` for a personal instance that collided with an existing bare name; `<slug>-2.local` for a household collision (`DASHBOARD.md` # instance naming). One wildcard cert covers every instance regardless of suffix. Scope and ownership are surfaced in the dashboard, not inferred from the hostname.

Consequence: a personal instance's URL is owner-specific — `immich--alex.local` is Alex's. Granular cross-user sharing (intentionally exposing one user's content to another) is a future feature; v1 sharing is "drop it in `~/Shared/`" only (`STORAGE.md`).

### User lifecycle

- **Login:** brain loads the user's session, ensures their per-user containers are running for the apps they have installed.
- **Logout:** containers stay running. Lifecycle is decoupled from session activity, so background work (sync, backups, scheduled jobs) keeps working.
- **User deletion:** admin is prompted. Default action is to **archive** the user's data — rename `/home/<slug>/` to `/home/.archived/<slug>-<date>/` (atomic rename within the same filesystem) and stop their app instances, not to delete. Admin can choose to delete instead. The archive can be cleaned up later from Settings.

### Privacy ceiling at v1

Per-user data lives at `/home/<user>/` with `0750` perms owned by the user (`STORAGE.md` # Permissions). Other moose users cannot read it through the filesystem. **The admin (or anyone with shell as root) can read everything**, because v1 only encrypts at the disk level (LUKS), not per user. Admin-resistant per-user encryption (fscrypt) is on the roadmap; see `STORAGE.md` "Future: per-user encryption" for the planned upgrade. v1 features that touch user data are designed as if that upgrade were already in place — backup is per-user-keyed, etc. — so the upgrade is data-only, not feature-redesign.

---

## Network model

### Per-app network

Every app gets its own Docker bridge network. Inter-container DNS works inside it (the app's own compose services resolve each other by name). Inter-*app* traffic is denied by default — apps live on separate networks.

The brain reaches the app's web port over this network for reverse-proxy routing. Apps **do not bind to host ports** — for *both* doors; the brain owns 80/443 for the subdomain proxy + TLS termination. Manifest declares `web.port: 8080` and the brain wires `myapp.local → container:8080`. A `ports:` host binding is an admission rejection regardless of door (`APP_LIFECYCLE.md` # admission policy).

### `internet: true` / `false`

- `true` (default for custom, opt-in for store): per-app bridge has NAT to the host's default route. Outbound works, inbound is blocked except via the reverse proxy.
- `false`: per-app bridge is created with `internal: true`. No NAT, no external route — kernel-level block, not iptables rules we maintain. External DNS fails. Internal DNS for inter-container resolution still works.

Applies to IPv4 and IPv6.

### `lan: true`

The container gets a **macvlan attachment** to the host's primary LAN interface in addition to its per-app bridge. From the LAN's perspective the container is its own device with its own IP and MAC.

This is the only mechanism that preserves the use cases that justify `lan: true`:

- mDNS / SSDP / Bonjour discovery (Home Assistant, Scrypted, Frigate, Chromecast, AirPlay, DLNA renderers)
- Direct unicast to LAN devices (smart bulbs, IP cameras, network printers)
- Pi-hole / AdGuard serving DNS to other LAN devices

Cost: each `lan: true` app burns one IP on the user's LAN. Tolerable — single-digit count of such apps on a typical box.

**Wi-Fi caveat.** Some Wi-Fi drivers reject macvlan. On Wi-Fi-only setups the brain falls back to bridge + LAN route, with a documented limitation: unicast to LAN devices works, multicast discovery does not. The first-run network wizard captures the primary LAN interface; if it's wireless, the user is warned at install time for `lan: true` apps.

### Inter-app traffic

Denied. Apps that need to share data go through:
- Managed services (`services: [postgres]`)
- A shared use-case folder (`folders: [...]` — two of the same user's apps pointed at the same source see the same `~/Photos/`, or the same `/srv/moose/shared/` tree)

A user who genuinely wants two apps wired directly together puts them in one Door-2 compose. Cross-app networking is not a v1 feature.

**How the network enforces it (#608).** Each app's services are on the app's own network (`moose-app-<id>`) and on the managed-service networks it declares, nothing else. No app joins `moose-ingress`, the control-plane network. Caddy joins every app's network to reach its `main_service`, but a container does not route between its networks, so app A cannot reach app B through Caddy except by Caddy's `:80`/`:443`, the same front door the internet uses, with any gate in front of B still applied. An app also cannot reach the brain, the Docker socket proxy or Caddy's admin API (`CONTROL_PLANE.md` # Locked: Caddy is moose substrate, `THREAT_MODEL.md` B2).

---

## Filesystem & devices

### Root filesystem

Writable by default (Docker default). Most existing images assume `/var/log`, `/var/cache`, `/run` are writable; enforcing read-only would break ~30% of catalog candidates and burn support cycles.

Opt-in hardening: `security.read_only_root: true` in the manifest enables read-only root + tmpfs for declared scratch paths. Recommended for security-sensitive apps; not the default.

The writable layer resets on container *recreation* (image update, uninstall/reinstall) but persists across restarts.

### Volumes

App state (indexes, configs, the app's own DB) lives under the instance dir at `/var/lib/moose/state/instances/<id>/data/`, via bind mounts only — no Docker named volumes (`APP_LIFECYCLE.md` # on-disk layout per instance). The author writes the bind mount against `${MOOSE_DATA_DIR}/foo:/foo` (or the relative `./data/foo:/foo`); the brain injects `MOOSE_DATA_DIR`, so authors reference a stable variable rather than a hardcoded host path.

`/tmp` is a size-capped tmpfs.

**Bind mounts to arbitrary host paths are forbidden for both doors.** Only relative bind mounts under the instance's `data/` dir are allowed; an absolute host source is an admission rejection (store or custom alike).

**Every instance runs as a resolved `user:`, and every private bind dir it declares is owned by that same UID.** A Tier-3 container has `cap_drop: [ALL]`, which removes `CAP_DAC_OVERRIDE`, so even a root-UID container can only write a bind dir when it is that dir's actual owner. The brain therefore pins `user:` on every instance and, before `compose up`, creates **and** chowns *every* declared relative (`./…`) bind source: not just the top-level `data/`, but each `./data/media`, `./config`, … the compose declares, to match. This is load-bearing: the docker daemon creates a missing bind source as **root:root** regardless of its parent's owner, so any private bind dir the brain doesn't pre-create is unwritable to the non-root runtime UID and crash-loops the app (the failure mode #147 fixed). Identity by app shape: a **folder app** runs as the owner's UID (personal) or the moose-app identity (household); a **folderless app** runs as the brain's own effective UID/GID, which is the creator and owner of the freshly-made bind dirs (root under the production brain, the operator's user under the native dev brain), or, when it declares `service_user: true`, a dedicated allocated non-root identity. Beyond the relative private bind dirs, each elected **personal** use-case folder source (an absolute bind the override injects, such as `~/Documents`, a subfolder like `~/Documents/Notebooks`, or a folder made through moose like `~/Recipes`) is prepared before `compose up`, for the same reason: an unprepared source would be docker-created root-owned and unwritable. **host-agent does this, not the brain** (#519). The brain's container does not mount `/home`, so a folder it made would land in the container's own filesystem and never reach the host. The brain asks with `POST /v1/users/{username}/prepare-folder` (`BRAIN_HOST_PROTOCOL.md` # User info endpoints). host-agent resolves the home from the username, creates each missing level owned by the owner, sets the owner of the last level, and never follows a symlink, because the user owns the home and could point `~/Documents` anywhere. The path keeps the parts of the folder limit host-agent can check (# User content: never the home itself, no dot level, no `bin` first level), so the op cannot touch `~/.ssh` or anything else outside what an app may be given. This is safe because a personal source's runtime identity *is* the owner. Mounting `/home` into the brain was the other option, and it was turned down. A compromised brain is host compromise either way (`THREAT_MODEL.md` B8), so this is not about a breach. It is about the everyday case: the brain is the large, LAN-facing process, and a bug or a bad path in it should not be able to create, chown or read inside every user's `0750` home (`STORAGE.md` # Permissions, `THREAT_MODEL.md` B6). Home access stays a narrow named host-agent op, as `CONTROL_PLANE.md` # Locked: host-agent hardening directives asks. **Shared** sources (`/srv/moose/shared/…`) are prepared by a *different* rule, because that tree is group-owned, not UID-owned: the brain creates the elected `<Folder>[/<subfolder>]` beneath the shared root, owning each **newly created** level `root:moose-shared`, mode `02770` (setgid, so descendants inherit the group; `STORAGE.md` # user content). It **never** chowns a shared dir to a runtime UID and **never** re-owns a pre-existing parent (a shared dir belongs to the storage setup, not to one install). The household `moose-app` container reaches it through its `moose-shared` `group_add`, so no per-UID ownership is needed. The brain sees the shared tree because host-agent mounts `/srv/moose/shared` into the brain container at the same path, after making sure it exists as `root:moose-shared` `02770` (`CONTROL_PLANE.md` # Locked: host-agent launches the brain container, #519). The brain refuses a level that is a symlink or a file: every household member can write the shared tree, and Docker follows a symlink in a bind source on the host, so `Documents -> /var/lib/moose` would hand the brain's own state to a household app. Because writing under `/srv/moose` needs root, this preparation runs **only under the production brain** (euid 0); the unprivileged native dev brain can't create the shared tree, so household shared-folder apps are out of the inner loop (#156; a dev-rooted shared base via the host seam, mirroring the dev-rooted personal home, is the follow-up if dev parity is wanted). The full source-of-identity table and the `service_user` rule are in # Runtime identity & data ownership. On a remapped box the owner the brain gives a private bind dir is shifted into the remap range for the default and caps tiers, as # User-namespace tiers says; host-tier sources keep real host ids. This is why a folderless app does not "just run as root by default": relying on the image's default user breaks the moment the brain is not itself root (the native inner loop) or the image's default user is non-root.

### User content (use-case folders)

Apps reach user content by **bind-mounting use-case folders** declared in the manifest (`APP_MANIFEST.md` # `folders`):

```yaml
permissions:
  folders:
    - { folder: photos, mode: write }
    - { folder: documents, mode: read }
```

Each declared folder is bind-mounted at a fixed in-container path `/moose/<folder>` and the absolute path injected as `MOOSE_FOLDER_<NAME>`; the app's compose maps that variable to its own library path (`APP_MANIFEST.md` # `folders`). `mode` defaults to `read` if unspecified — least privilege, and `write` is a deliberate choice the catalog reviewer notices.

Folder names (fixed list, grows only by a spec change): `photos`, `documents`, `movies`, `music`, `notes`, `downloads`, `projects`, mapped to capitalized directories (`Photos/`, `Documents/`, `Projects/` and so on, per `STORAGE.md`). The name is what the app sees. Where the folder points on the host is the user's choice, within the limit below (#655).

**The folder limit (#655, `DECISIONS.md` 2026-11-10).** For a **personal source**, the user may point a folder, or add an extra folder (`APP_MANIFEST.md` # `folders`), at a path that keeps all of these rules:

- It is in the owner's own home, and it is never the home itself: the path has at least one level.
- Its first level is a use-case folder (`Photos`, `Music`, `Movies`, `Documents`, `Notes`, `Downloads`, `Projects`), or a folder the brain made for this user through moose (the folder chooser's **New folder**, `DASHBOARD.md` # Folder chooser). The brain keeps a row for each folder it made, and only a folder with a row counts. A folder the user made over SSH does not, until they make it through moose.
- No level starts with a dot, so `~/.ssh`, `~/.config` and `~/Projects/app/.git` are all out. moose never makes a folder whose name starts with a dot, or a first-level folder named `bin`.
- No level is a symlink. `~/Shared`, a symlink to the shared tree, is not a personal folder.

Why each rule: a folder app runs as the owner's UID, so a folder it can write is a folder the owner's own shell trusts. Dot folders hold keys and the shell's startup files. `~/bin` holds no dot, but Debian's default `~/.profile` puts it on the owner's `PATH` when it exists, so an app that could write there could plant a command the owner runs at their next SSH login, which on hosted is root (# Invariant below). The first-level rule closes the rest of the home in one step: a folder the user made by hand at the top of the home may be wired into their shell in a way moose cannot see, while a use-case folder or a folder moose made is plain content. The limit protects the user from an app. It does not protect the user from themselves: a user who puts `~/Projects/tools` on their own `PATH` has chosen that.

The brain checks these rules when it accepts the choice, and host-agent checks the parts it can see again when it prepares the folder (no home root, no dot level, no `bin` first level, no symlink; `BRAIN_HOST_PROTOCOL.md` # User info endpoints). host-agent cannot see the brain's rows, so the first-level rule is the brain's alone. A **shared source** keeps today's rule: the shared `<Folder>` or a folder inside it, with no symlinked level. As built (#657), any shared use-case folder counts as `<Folder>`, not only the one the app's folder is named after, the same set the chooser's shared listing shows. The brain also refuses a level with a colon or a dollar sign in it: the bind it writes is `<host path>:<container path>:<mode>`, and compose reads `$X` as a variable, so an unset one would turn the bind into the whole home.

**The host source is the installer's per-folder election, not the manifest's.** A declared folder binds one of two sources, chosen at install:

- **Personal source** — the owner's `/home/<user>/<Folder>/`, owned by that user (UID in the moose 3000+ range), with `/home/<user>/` mode `0750` (`STORAGE.md` # Permissions). The container runs as the owner's UID and reaches no other user's home. This is the default offered for a personal instance.
- **Shared source** — `/srv/moose/shared/<Folder>/`, the household tree every member can already reach via the `moose-shared` group (`STORAGE.md`, `USERS_AND_GROUPS.md`). The brain adds the container to `moose-shared` (compose `group_add`) so it has exactly that group's access — no new privilege. When the elected `<Folder>[/<subfolder>]` doesn't pre-exist, the brain creates it `root:moose-shared` mode `02770` (setgid) before `compose up` — see the bind-source preparation rule under # Runtime identity & data ownership. Always used by a household instance; offered to a personal instance when the installer elects it.

A personal instance reading the shared tree (the "my own Jellyfin on the family library" case) is now a supported election — **this supersedes the earlier MVP carve-out** that forbade Tier-3 per-user apps from crossing the per-user/shared boundary (`DECISIONS.md` 2026-05-30). The boundary still holds in the one direction that matters: a household (shared) instance never binds a single member's private `~/`, because there is no one owner to scope it to.

The `PUID`/`PGID` env-var pattern from earlier drafts is gone — we set the container's runtime UID directly via the compose `user:` field, so file ownership lines up natively. Apps that hardcode an internal UID and ignore the runtime user override will hit permission errors and get pulled from the catalog.

### Devices

`permissions.devices` lists explicit device paths or shorthand categories:

```yaml
permissions:
  devices:
    - /dev/ttyUSB0          # Zigbee/Z-Wave dongle
    - /dev/video0           # webcam
```

Nothing else under `/dev` is exposed. The brain validates that requested devices exist before starting the app.

### GPU

Separate field, because driver wiring is platform-specific (NVIDIA runtime, Intel/AMD `/dev/dri`) and the brain has to do real work, not just pass a device through:

```yaml
permissions:
  gpu: true
```

The OS handles drivers, runtime selection, and device exposure. The app sees whatever GPU is present and can introspect model, memory, and capabilities through standard tooling (e.g., `nvidia-smi`, `/dev/dri`). App author requests access; the OS makes it work. The manifest stays **vendor-agnostic** — `gpu: true`, never a vendor or a device path — because vendor→runtime selection is the brain's job, not the author's.

**What the brain emits (Intel iGPU, v1).** The first slice targets the "old laptop in the pantry" — overwhelmingly an Intel integrated GPU exposed as `/dev/dri` (VA-API), which needs no proprietary driver or container toolkit. The brain learns the host's GPU through one query, `GET /v1/system/gpu` (`BRAIN_HOST_PROTOCOL.md` # GPU capability query: presence + vendor + the `render` group GID). When the manifest declares `gpu: true` and the host reports an Intel iGPU, the brain adds to the **main service** in the compose override: a `/dev/dri` device bind, and a `group_add` of the render GID from that query — the same `devices` / `group_add` machinery a shared-folder grant already uses, so a `cap_drop: [ALL]` container (no `CAP_DAC_OVERRIDE`) can still open the render node. **AMD** is a near-identical follow-on (also `/dev/dri`, integrated *and* discrete — only the image driver stack and vendor reporting differ); **NVIDIA** is structurally different (proprietary driver + NVIDIA Container Toolkit + `deploy.resources.reservations.devices`) and is a separate follow-on. The split is **DRI/VA-API path vs NVIDIA path**, not integrated-vs-discrete.

**No GPU is a hard refusal, not advice.** If `gpu: true` and the host reports no usable GPU (`present: false`), the brain refuses the install at capacity-check time, **before** generating the override — never a late `docker compose up` failure on a half-built instance. This is a **hard gate**, and the distinction matters: it is *not* the same posture as a tight `resources.recommended`, which is advice the user can knowingly proceed past (`APP_MANIFEST.md` # B2: recommended specs are never a cap, and the install-footprint free-space figure is likewise advisory, `BRAIN_HOST_PROTOCOL.md` # `GET /v1/system/status`). Since #599 a recommendation larger than the whole box is a hard gate too, for the same reason: see # Resource limits. A declared GPU permission means the app's core function (transcoding, ML thumbnails) **cannot run at all** without the device, so the brain stops the install rather than silently dropping to CPU. Because an install is a Pattern-B job (`BRAIN_HOST_PROTOCOL.md` # Pattern B — Jobs), the refusal surfaces as a **failed install job** carrying a clear no-GPU message (a typed `lifecycle` error the brain raises before any Docker work); the advisory install-plan may additionally report GPU availability so the dashboard can warn before the user commits, the way it already surfaces the free-space figure.

A `gpu: true` app runs in the host tier of # User-namespace tiers, because the render node belongs to a real host group. So does an app with `devices`.

The OS-image media stack (`/dev/dri` + mesa + `intel-media-va-driver`, the `render` group and its udev rules) and the real `/dev/dri` detection in `cmd/host-agent-real` ship separately and need on-hardware verification — tracked in issue #125. The brain-side override + capacity gate above are built and unit-tested against the fake host-agent.

---

## Runtime identity & data ownership

Every Tier-3 instance runs as a **resolved, moose-managed UID/GID** (the compose `user:` field), and every private bind dir it declares is created + chowned to match — the invariant that lets a `cap_drop: [ALL]` container, which has no `CAP_DAC_OVERRIDE`, write its own state (# Volumes). The identity is not the image's choice; it is one of four moose-owned sources. The one exception is `image_user: true` on a remapped box, the last row below: there the image's own user applies, and it can only land inside the remap range (# User-namespace tiers).

| App shape | Runtime identity | Drawn from |
|---|---|---|
| Folder app, personal source | the **owner's** UID/GID | the moose user range (≥ 3000, `STORAGE.md` # Permissions) |
| Folder app, shared source | the **moose-app** shared service identity (+ `moose-shared` group) | fixed well-known (`/v1/identity/well-known`: 2000/2001) |
| Folderless app (default) | the **brain's own euid/gid** — root in production, the operator's user in the native dev brain | n/a (it is the creator of the bind dirs) |
| Folderless app, `service_user: true` | a **dedicated per-instance service identity** | the moose-reserved app-service band (below 3000, distinct from the fixed 2000/2001) |
| Folderless app, `image_user: true`, remapped box only | the **image's own `USER`**, with no `user:` pin | the pulled image's `Config.User`, remapped into the range (# User-namespace tiers) |

### Invariant: the owner's UID never runs app code outside a container

**Nothing an app controls may run as the owner's UID outside a container, and no app may be granted the home directory itself, any dot folder or dotfile in it, or `~/bin`.** A folder app runs as the owner's UID (the table above), but only inside its container, and it sees only the folders it was granted, each inside the folder limit (# User content): a use-case folder, a folder made through moose, or a folder inside one of those. It never sees `/home/<user>/` itself, `~/.ssh`, `~/.bashrc`, any other dot folder or dotfile, or `~/bin`. Before #655 the grant stopped at the six use-case folders; #655 widened it to the folder limit, and `DECISIONS.md` 2026-11-10 is the decision this paragraph asks for.

This matters on hosted in particular. There the owner gets `sudo` with no password while their SSH is on (`USERS_AND_GROUPS.md` # The hosted owner, `DECISIONS.md` 2026-10-11). The rule covers every session of that account. So app code that could run as the owner on the host, or write a file the owner's shell runs at login, or add a key to `~/.ssh/authorized_keys`, would be root. The container has no host `sudo` and no host `/etc/sudoers` to read, and the bind surface is meant to stop at the folder limit. A future feature that widens it (a grant of the home itself, a dotfile, a host-side hook that runs as the user) breaks this invariant and needs its own decision first.

### Folder source pins (#604)

A folder source is a host path the container binds. Docker resolves that path when the container starts, not when the override is written, and it follows host symlinks. A check at install or update therefore leaves a window: a terminal app can swap the source for a symlink between two starts and win against any check-then-bind. The fix is to pin the inode, not to check the path again.

Before every `compose up` and `compose create`, the brain asks host-agent to pin each folder source (`POST /v1/folders/pin`, `BRAIN_HOST_PROTOCOL.md` # Folder pins). host-agent walks the source from the owner's home, or from `SharedRoot`, one level at a time with `O_NOFOLLOW`, so a file, a symlink or a missing level on the way is refused. It bind-mounts the walked directory at `/run/moose/folder-pins/<dev>-<ino>`, checks that the pin's device and inode are the walked directory's, and returns the pin path. The bind is the inode: a swap after the walk changes the path, not what the pin holds. The brain writes the pin path into `compose.pins.yml`, which compose merges after the override and replaces by container target. The override keeps the real path, so update, rollback and source detection keep reading the file they always read.

A source that is a file, a symlink or missing is a 409. The brain refuses the start, the row goes `failed`, and the failed splash and the start job say which folder is in the way and what to do. It does not bind a different folder. A bind in the override whose source is under neither the owner's home, the shared tree nor the app's own folder is refused the same way (fail closed): the override only ever binds folder sources, and admission refuses an absolute host path in the author's compose, so such a bind would only be bound unpinned. host-agent makes one pin at a time, so two starts of the same folder cannot detach each other's pin.

An app that was running when its box got this change keeps its real-path bind until it next starts or updates: the startup pass does not recreate a running app only to pin it.

The pin lives under `/run`, so a reboot clears it. The brain writes `folder-pins.json` beside the pins file. `moose-folder-pins.service` reads it before `docker.service` starts, walks each source again, and mounts each pin again. Without it, Docker would create the missing pin path as an empty root-owned directory. That is not an exposure, because the pin path is not the real folder, but the app would serve an empty folder. A source the restorer cannot pin writes `folder-pins.failed`; the brain's startup pass reads it, stops the container Docker started, and marks the app failed, so the empty folder is not left serving.

On a host-agent older than the pin op, the brain removes the pins file and falls back to the old `prepare-folder` / `prepareSharedSource` re-check, so folder apps keep working. That re-check narrows the race but does not close it. The `folder-pin-unsupported` warning says the box needs an OS update (`HEALTH.md` # Version).

### `service_user` — a dedicated non-root identity for folderless apps

The default folderless identity is the brain's euid, which is **root** in production. An image that writes its data as a **non-root** user — common in nginx+php-fpm and LinuxServer-style images — then cannot write that root-owned `data/` dir, and cannot chown it itself because `CAP_CHOWN` is stripped. `service_user: true` (`APP_MANIFEST.md` # B) is the author's declaration *"run me as a dedicated unprivileged account, and make my data writable by it."* When set, the brain:

- **allocates a UID/GID from a reserved app-service band** — below the 3000 user floor and above the fixed 2000/2001 well-known identities; host-agent owns the exact range and the allocation, a sibling of `/v1/identity/well-known`,
- **persists it on the instance row and reuses it across container recreations** — the identity is *stable for the life of the instance*, never re-rolled on update or restart (a transient UID would orphan the data it owns),
- **pins the container `user:` to it and chowns every declared private bind dir to it**, exactly as the folder cases already do.

**The app declares intent, never a UID.** There is deliberately **no manifest field naming a numeric UID/GID.** A manifest-named UID would be interpreted in the *host* namespace for every host-tier container, and on any box without the remap (# User-namespace tiers), so it could alias a real host principal: a system service account, or a moose user in the 3000+ range. That would hand a compromised app that principal's filesystem identity, and `THREAT_MODEL.md` names a compromised app as a top adversary. moose owns the number; the manifest owns the *intent*. A numeric `user:`/UID in a submitted manifest is an admission rejection for both doors. `image_user` does not change this: the manifest still names no number, the brain reads the image's own user only on a remapped box, and there the uid lands at `base+uid`, inside the remap range, never on a real host principal.

**`service_user` is meaningful only for folderless apps.** A folder app's identity is already a managed non-root UID (the owner, or the moose-app identity), so the field is redundant there; admission rejects `service_user: true` combined with a `folders` grant.

### User-namespace tiers

The Docker daemon on a moose box runs with a **daemon-wide `userns-remap`** (`BUILD.md` # User-namespace remap, `DECISIONS.md` 2026-09-29). One subordinate range, owned by the `moose-remap` system account, maps every remapped container: uid 0 inside is host uid `base`, and uid N inside is host uid `base+N`. The shipped images set `base` to 1000000, with 65536 ids, far above every moose band. A remapped container is not real root, even when it runs as root inside. This section is the design that #516 proved. The brain side is built (#529, `internal/lifecycle/userns.go`, and the image tier in #537, `internal/lifecycle/imageuser.go`). Both images turn the remap on (#530). On a box built before that, and in the native dev loop, the brain sees no remap and the override is what it was before the tiers.

The brain puts every container it launches in one of four tiers:

| Tier | Who | Runtime | Who picks |
|---|---|---|---|
| **default** | Every folderless app, `service_user` apps, Door-2 pastes with no folder grant, managed services (Postgres, MariaDB, MySQL, Valkey) and their one-shot provisioning containers, Caddy, `moose-ui` | Remapped. Each keeps the sandbox it has today: an app gets `cap_drop: [ALL]`, `no-new-privileges` and a pinned `user:` (the table above); Caddy and `moose-ui` keep theirs (`CONTROL_PLANE.md` # Locked: control-plane container hardening) | Nobody. It is the daemon default |
| **caps** | A folderless app whose manifest sets `root_setup: true` (`APP_MANIFEST.md` # B) | Remapped, with `CHOWN`, `SETUID`, `SETGID`, `DAC_OVERRIDE` and `FOWNER` added back, and **no** `user:` pin, so the image's own root entrypoint runs. `no-new-privileges` and Docker's default seccomp profile stay | The brain, from the declared intent |
| **image** | A folderless app whose manifest sets `image_user: true` (`APP_MANIFEST.md` # B) | Remapped, with today's sandbox (`cap_drop: [ALL]`, `no-new-privileges`) and **no** capability back, but **no** `user:` pin, so the image's own `USER` runs | The brain, from the declared intent |
| **host** | Apps with a `folders` grant, `gpu: true` or `devices`, plus the socket proxy and the brain | `userns_mode: host`. Today's sandbox applies unchanged | The brain, from the app's `folders`, `gpu` and `devices` grants. The tier itself is never a manifest or compose field |

The rules that hold the tiers together:

- **The brain picks the host tier, never a manifest.** It picks it from the `folders` grants, `gpu` and `devices`. Each of those needs a real host identity: a folder app acts as the real owner on user content (# The folder-app limit), and a device node, the GPU render node included, is owned by a real host user or group, so a remapped container, whose `group_add` of the render GID lands at `base+GID`, cannot open it. A `userns_mode: host` in an author's compose stays an admission rejection for both doors (`APP_LIFECYCLE.md` # Locked: admission policy). The brain writes it into the override. The proxy and the brain get it from host-agent (`CONTROL_PLANE.md` # Locked: control-plane container hardening).
- **Capabilities never come with the host user namespace.** Inside a remapped namespace the five capabilities are powers over the remap range only. In the host namespace they would be real root's powers. So the override generator never writes `cap_add` together with `userns_mode: host`, and the install check refuses `root_setup: true` together with `folders`, `gpu: true` or `devices`, so no manifest can ask for both (`APP_MANIFEST.md` # B).
- **The image's own user never comes with the host user namespace either.** Remapped, the uid an image names is `base+uid`, inside the range. In the host namespace it would be a real host uid, and it could be a real account's. So the override generator never writes `userns_mode: host` without a `user:` pin, and admission refuses `image_user: true` together with `folders`, `gpu: true` or `devices`.
- **What the capabilities give.** A caps-tier container can change file owners and switch users among the ids of the range, as its entrypoint expects. It cannot touch a file owned by a real host id: a real-root `0700` bind stays closed to it, even with the five capabilities back (proved in `../progress/userns-remap-pretest.md`, proof 8).
- **Data ownership follows the tier.** The brain reads `base` from host-agent (`GET /v1/identity/well-known`, the `remap_base` field, read from the `moose-remap` lines of `/etc/subuid` and `/etc/subgid`, `BRAIN_HOST_PROTOCOL.md` # User info endpoints). It checks that Docker agrees: `docker info` lists `name=userns` in its security options. It never takes `base` from an env var. Then, before `compose up`:
  - default tier: each private bind dir is owned by `base+uid`:`base+gid` of the pinned `user:`. That is `base` for the folderless default (root inside), and `base+2100` and up for `service_user` apps.
  - caps tier: each private bind dir is owned by `base`:`base`, the container's own root. The image's entrypoint then gives it to its own user (poznote lands at `base+82`).
  - image tier: each private bind dir is owned by `base+uid`:`base+gid` of the image user of the service that binds it. The brain reads that user from the pulled image's `Config.User`, after the pull and before `compose up`. An empty user is root, so `base`:`base`. A number is used as it is. A name, or a number with no group, is looked up in the image's own `/etc/passwd` and `/etc/group`, the files Docker reads when it starts the container, so the brain gets the ids the process will run as. The brain reads them without running the image: it creates a container from it, copies the two files out and removes it, with the container's anonymous volumes. This is safe because whatever the files say, the result is only an offset inside the range: an id at or above 65536 is refused, so a name can give nothing a numeric `USER` could not. A name that is not in the image's own list, an id outside the range, or one bind dir that two services with different users both bind refuses the install with a plain message.
  - managed-service data dirs: owned by `base`:`base`. The service image's entrypoint takes it from there (Postgres lands at `base+999`).
  - host tier: real host ids, exactly as the table above says.
- **No remap, no caps tier.** When Docker reports no remap (the native dev loop, or a box built without it), every container runs today's sandbox in the host namespace, as the rest of this section describes. The brain then **refuses** to install a `root_setup` app, with a plain message, because there the five capabilities would be real host capabilities. It refuses an `image_user` app the same way, because there the image's uid would be a real host uid. The store on such a box also leaves both kinds of app out of its lists, and a direct link to one says it cannot be installed there (`APP_STORE.md` # Apps this box cannot run). When Docker and host-agent disagree (Docker reports a remap and host-agent reports no range, or the other way round), the brain refuses every app install until they agree, since it cannot know which owner to give a bind dir.
- **The tier is fixed for the life of an instance.** It is picked at install and stored on the instance row, like the `service_user` identity, because the owner of the instance's data follows it. An update whose manifest would move the instance to another tier (a new `folders` grant, a dropped `root_setup` or `image_user`) is refused with a plain message; the path is uninstall and reinstall. In the image tier the owner also follows the image's user, so an update whose new image runs as another user must be refused too. The app update path runs both checks (#631, `APP_LIFECYCLE.md` # Locked: update + rollback): the tier check (`tierKept`, the check behind `checkTierKept`) when it classifies the new version, before anything changes, and, for the image tier, `resolveImageUsers` on the new images after the pull and before the old version stops, refusing any bind dir that both versions use whose owner would change. It also refuses a version that turns `service_user` on or off, since that swaps the identity that owns the data.
- **With no remap, every instance is stored as the host tier.** On such a daemon every container is in the host user namespace, and its data has real host owners, which is what the host tier means. Every instance from before the tier column was installed that way, so the migration gives them the host tier too. It follows that if the remap is later turned on under a box that already has apps, those apps keep the host tier: a folderless update that would move one into the remap is refused, because its data is owned by real host ids. Turning the remap on does not rewrite an existing override either, so such an app would start remapped with host-owned data and fail. That is why a box's remap is fixed when its image is built and an OS update must not turn it on or off (#523, `BUILD.md` # User-namespace remap).

**Why daemon-wide remap and not a per-container runtime.** Stock Docker has no per-container ID map: `userns-remap` is a daemon setting, and `--userns=host` is the only per-container value (`docs/dev/spikes/per-app-userns-remap.md`). sysbox CE, which the June spike recommended, also uses one shared mapping for every container, and it adds two more root daemons. See `DECISIONS.md` 2026-09-29.

#### The folder-app limit

**The remap only helps folderless apps.** A folder app must act as the real user on user content: it writes `/home/<user>/Documents` as that user, and the shared tree as a member of `moose-shared`. One daemon-wide range cannot map a container to one real user. Inside a remapped container a real user's files show as `65534`, and what the container writes lands in the remap range. So a folder app stays in the host tier, on today's sandbox, and gains nothing from the remap.

It follows that **a folder app whose image needs root at start must be packaged to start without it.** calibre-web is the known case: its s6-overlay init needs root to fix the owner of `/run`, and it fails the same way with and without the remap. Its catalog package has to start the app directly, as the runtime user (`../progress/userns-remap-pretest.md` # Follow-up: calibre-web). Mapping one container to one real user needs per-container ID maps, which is a different and bigger design (# Not in v1).

### What this does *not* cover

`service_user` works for images that **adopt the runtime `user:`** moose assigns. It does **not** rescue an image that **hardcodes a different internal UID** for its data writes and ignores the runtime user, e.g. a php-fpm pool pinned to `user = www-data` in baked config, or an entrypoint that runs as root and `setuid`-drops to a fixed service user (which additionally needs the stripped `CAP_SETUID`/`CAP_SETGID`). Without the remap, moose cannot align ownership for those images without naming the image's host UID (refused, above). With it, a folderless image of this class runs in one of the remapped tiers (# User-namespace tiers):

- An image whose **entrypoint must `chown` or drop privileges as root** at start sets `root_setup: true` and runs in the caps tier. poznote and mealie passed this way through the real brain in Step 0, and poznote again on the booted image (`../progress/userns-remap-pretest.md`, `../progress/userns-remap-ci-proofs.md`).
- An image that **runs as its own baked `USER`** and writes files baked with that owner (plunk, formbricks) sets `image_user: true` and runs in the image tier: remapped, with no capability back and no `user:` pin, so the baked owner and the running user are the same remapped uid. With plain Docker both passed this way (`../progress/userns-remap-pretest.md` # Probes). In the default tier they fail, because the pinned `user:` is another uid that cannot write the baked files under `cap_drop: [ALL]` (`../progress/brain-userns-tiers.md`). `root_setup` would also drop the pin, but it gives five capabilities these images never use, so the maintainer chose a separate intent (`DECISIONS.md` 2026-09-29, image_user). The image tier is proved on a remapped boot in `../progress/image-user-tier.md`. The tier is per app, not per service. So an app that also bundles a service whose entrypoint does root work (formbricks' own Postgres) needs `root_setup` for the whole app, or a managed service in place of the bundled one.

A **folder** app of this class is not covered (# The folder-app limit), so such an image stays a **curation-reject**. A folderless one can be packaged with `root_setup` or `image_user` now, and it runs on a box built with the remap on (#530); a box built before refuses it. The catalog-import ledger tracks the specific apps (`docs/dev/catalog-import-gaps.md` # nonroot-data-ownership, # privilege-drop-denied), and `docs/dev/capabilities.yml` lists the shipped remap as `userns-remap`.

This also absorbs the **conflicting per-service-UID** shape (#193): one app whose services appear to want *different* non-root identities: a sidecar needing merely *a* non-root UID is already served by `service_user`, so the only service that truly needs a *specific* identity is again a hardcoded-internal-UID image. A per-service distinct-UID mechanism wouldn't rescue it (and moose treats an app's services as one trust unit), so it folds into the same remap tiers rather than being a separate v1 mechanism.

### Foundation for future cross-app data grants

Keeping every runtime identity a **stable, moose-managed** principal (rather than a free-form or transient host UID) is also what keeps a future *"app A may read app B's data"* grant expressible: such a grant would be a bind mount of B's `data/` into A plus a group/ACL grant *referencing A's runtime UID* — the same shape as a `moose-shared` folder grant today. A free-form or re-rolled identity would make that grant point at an unmanaged principal. Whether cross-app data reads are ever sanctioned at all is a separate, open product question — today inter-app data sharing goes only through shared use-case folders and managed services (# Inter-app traffic, `THREAT_MODEL.md`).

---

## Capabilities & privilege

### Default

`cap_drop: ALL`. Linux capabilities are added back only for what the manifest declares. Today that is one case: `root_setup: true` gives a folderless app five capabilities back, inside a remapped user namespace only (# User-namespace tiers).

### High-level toggles

The common case is expressed through high-level fields in the manifest, not raw cap names:

| Manifest field | Maps to |
|---|---|
| `internet: true` | NAT route on per-app bridge |
| `lan: true` | macvlan attachment + multicast |
| `devices: [...]` | device cgroup entries |
| `gpu: true` | platform-appropriate GPU runtime, in the host user namespace |
| `root_setup: true` (folderless only) | the caps tier: remapped, `CHOWN`/`SETUID`/`SETGID`/`DAC_OVERRIDE`/`FOWNER` added back, no `user:` pin |
| `image_user: true` (folderless only) | the image tier: remapped, no capability added back, no `user:` pin, so the image's own `USER` runs |
| `folders: [...]` (personal source) | bind mount of `/home/<user>/<Folder>/` at `/moose/<folder>` + injected `MOOSE_FOLDER_<NAME>` |
| `folders: [...]` (shared source) | bind mount of `/srv/moose/shared/<Folder>/` at `/moose/<folder>` + `moose-shared` group membership (`group_add`) + injected `MOOSE_FOLDER_<NAME>` |

App authors think "I need to control the network," not "I need `NET_ADMIN`." The brain does the translation.

### Escape hatch — not a v1 store field

There is **no `permissions.capabilities` list in the v1 store schema.** A store app gets `cap_drop: [ALL]` and adds nothing back, except the fixed set the brain gives a `root_setup` app inside a remapped namespace (# User-namespace tiers); a manifest names that intent, never a capability. Admission rejects any `cap_add` in the compose (`APP_LIFECYCLE.md` # admission policy, `APP_MANIFEST.md` # E). A reviewed-at-submission capability list for the rare legitimate case (`NET_ADMIN`, `SYS_TIME`) is a **deferred** schema addition, tracked in `NEXT.md`, not assumed by the catalog today.

The app that genuinely needs a capability, `privileged`, the Docker socket, or low-level hardware access does **not** get there through Door 2 — admission refuses those primitives for both doors. It runs as a curated OS integration (**Tier 2**, `SERVICE_PROVISIONING.md`), or the admin runs it directly over SSH (`AUTH.md` # SSH is rescue). The box owner keeps the power; it just isn't a one-paste UI action.

### Forbidden for both doors

These are container-escape primitives and are admission-rejected for store **and** custom apps alike:

- `privileged: true`
- Mounting `/var/run/docker.sock`
- any `cap_add` (`SYS_ADMIN` especially)
- `userns_mode: host`, and the other host namespaces

The caps tier is not a way around this list. The brain writes its five capabilities into the override itself, only into a remapped namespace, and only for the declared `root_setup` intent. An author's compose still cannot carry `cap_add` or `userns_mode`.

Neither door can request them through the UI. **Admission is deliberately door-symmetric** (`APP_LIFECYCLE.md` # admission policy) — Door-2 carries *permissive defaults*, not *relaxed enforcement* (`DECISIONS.md` 2026-06-02). The escape path for a genuinely-unsandboxable container is Tier-2 curation or the admin's SSH access, not a custom paste. A future door-asymmetric relaxation (and the related reviewed `permissions.capabilities` allowlist) is parked in `NEXT.md`, not assumed today.

### Not in v1

- **Per-container ID maps.** Mapping one container to one real user (Podman `--userns`, or idmapped bind mounts on a newer engine) is what a folder app would need to gain from a user namespace. The daemon-wide remap cannot do it (# The folder-app limit). It is a different and bigger design.
- **Custom seccomp / AppArmor profiles.** Docker defaults are sufficient for the threat model.

---

## Resource limits

The manifest declares **recommended** specs only — never a ceiling:

```yaml
resources:
  recommended:
    memory: 512M
    cpu: 1.0
```

Used for the **fit** of the app on this box (#599). The brain computes it from the system figures host-agent reports and from the recommendations of the running apps, and returns the same answer on the app's store page and in the install plan, so the page and the install never disagree. The store grid shows none of it: the fit is said on the app's own page only.

A running app's recommendation comes from the box's catalog when the catalog has the same version of the app as the box runs (#687). The catalog can fix a figure without a new app version, and the manifest saved at install only changes on an update, so this is how a fixed figure reaches a box: on its next catalog sync, with no update or reinstall. The saved manifest is used otherwise: the app is not in the catalog, the box runs another version, or the catalog record has no memory figure or one that does not parse. The "Running now" list shows the same figures the check uses.

- **Too big.** The app recommends more memory than the box's MemTotal rounded up to a whole GiB, or more CPU cores than the box has. The app page shows a yellow alert above its price panel, titled "This app can't run on this box as it is." and saying what the app requires and what the box only has ("It requires 64.0 GB of memory, and this box only has 7.6 GB."). Its Install button stays but is disabled, and the **install is refused** before any state or Docker work exists (`lifecycle.TooBigError`, checked in the install transaction next to the GPU gate). The rounding is there because a VM sold as "4 GB" reports about 3.8 GiB of MemTotal, as the kernel keeps some: an app that recommends `4G` warns on it and is not refused.
- **Tight.** The box has enough in total, but not next to the apps already running. The headroom is MemTotal minus the larger of (the recommended memory of the running apps, added up) and (the memory actually in use, MemTotal minus MemAvailable). A stopped app counts for nothing. Using the larger of the two keeps one app's understated manifest from hiding a full box. The same yellow alert, titled "This app may not fit next to the apps that are running.", names the running apps and how much each recommends, and suggests stopping or uninstalling one. The install dialog repeats the warning and needs an explicit "Install anyway".
- **Fits.** Otherwise, and always for an app that recommends nothing. The app page shows the recommended memory plainly, as a Memory row in its Information panel. It shows no CPU row: CPU is shared and never capped (below), so a core count per app reads as a core the app keeps for itself, and users add the rows up and think the box is full (#686).

CPU is time-shared and never capped (below), so it is never tight: more cores than the box has is the only CPU state. A host-agent too old to report the core count skips the CPU check. When the brain cannot read the box's memory at all, it shows no fit and refuses nothing.

On a hosted box, tight and too big carry an **Upgrade your box** link to the box's page on the mooseos.com portal (`/dashboard/boxes/<box-id>`), where its owner changes the size. Only the owner sees it, since only the owner can change the box. The appliance shows no link: the fix there is hardware.

**The manifest cannot impose a limit — there is no `limit` field, by design.** The author can't see the user's hardware: a baked-in `mem_limit` would OOM-kill an app during a legitimate usage peak (photo indexing, transcode, ML) on a box with gigabytes free. Limiting is the *user's* call ("the user owns the box"), not the author's. `recommended` is advice; it never throttles.

### Default runtime: burst freely

Apps run with **no cgroup cap by default** and may burst above their recommendation. Peaks should complete fast, not be throttled. CPU in particular is **never capped** — it's time-shared, so a CPU-hungry app simply runs slower and harms nothing; throttling it only makes it feel needlessly sluggish.

> **Hosted profile exception.** On the hosted (cloud) profile, CPU *is* capped per instance. See `ENVIRONMENT.md` # Per-instance resource limits for the hosted profile's cgroup CPU capping.

### Control-plane protection (structural, not a cap)

"Default unlimited" leaves one hole: a runaway app exhausting RAM could trip the kernel OOM-killer and take down the *brain*, removing the very UI the user needs to fix it. Closed structurally, independent of any app limit:

- **The brain and host-agent get a protected OOM score** (effectively last-to-be-killed under memory pressure). A genuine runaway app is killed before the control plane.

This is deliberately **OOM-priority, not a hard cap**: a cap bites even when RAM is free (degrading peaks); OOM scoring only acts when memory is *actually* exhausted, so peaks that fit are untouched and only a true runaway is reaped — and the offending app dies before the brain. It serves the no-degraded-peaks goal and the don't-starve-the-brain goal at once.

### Optional user-set cap (memory only)

For the rare app that *persistently* misbehaves, the user can set a per-app **memory** cap from the UI:

- **Default off.** Set only when a user chooses to clamp a specific hog.
- **Memory only** — no CPU cap (see above).
- Surfaced reactively: the per-app usage view (`LOCAL_ANALYTICS.md`) and the app-hog signal (`NOTIFICATIONS.md`) help the user identify *which* app to clamp.
- Setting it shows a plain-language warning: *"Limiting this app may cause it to slow down or restart during heavy use."* The user-caused OOM-during-peak risk is theirs, explicitly acknowledged.

When the user sets a cap, the brain applies the corresponding cgroup `mem_limit` on the container; clearing it returns the app to unlimited burst.

---

## Secrets & credentials

Injected as **environment variables** at container start. Managed-service credentials, API keys for moose-provided integrations, etc.

```
DATABASE_URL=postgres://app_xyz:...@managed-postgres:5432/app_xyz
REDIS_URL=redis://...
```

Universally supported by Docker images. The brain may surface these in the UI for advanced users (toggleable view, off by default).

Mounted-file secrets (Docker secrets style) deferred — only ~half of images support it, and the threat model on a single-user home server doesn't justify the compatibility cost.

---

## Managed services placement

When a per-user app declares `services: [postgres]`, the brain runs a Postgres container **co-located on that (user, app)'s per-app network**. Only that specific instance — Andrei's Photos, not Maria's — can reach it.

- Lifecycle tied to the (user, app) tuple. Uninstall Andrei's Photos → Andrei's Postgres goes away; data backed up first per `SERVICE_PROVISIONING.md`. Maria's Photos is untouched.
- Postgres data lives under the per-(user, app) instance dir (`/var/lib/moose/state/instances/<id>/managed/postgres/...`), owned by the user's UID with restrictive perms. Cross-user filesystem access is blocked the same way every other app-state dir is — POSIX ownership + the brain controlling the bind-mount surface. **Open:** when fscrypt lands for `/home/<user>/`, does it extend to `/var/lib/moose/state/instances/` for per-user app state? Tracked in `NEXT.md`.
- Network-layer isolation: cross-user, cross-app database access is impossible by construction.
- Cost: in the worst case, N users × M apps requesting Postgres = N×M Postgres instances. Realistic case (1–2 users, one heavy account running most apps) keeps this well within home-server budgets.

**Likely to change.** Once we have catalog data on duplication patterns, we may move to a shared service plane (one Postgres process, per-(user, app)-scoped databases and credentials). Schema and manifest stay the same; placement becomes an internal detail.

---

## Failure mode

When an app violates its declared permissions at runtime — tries to reach the LAN with `lan: false`, opens a raw socket without `NET_RAW`, writes to a `read`-mode folder — the action **silently fails at the kernel/Docker layer** and is **logged to the app's log stream** with a clear reason:

```
[moose-isolation] blocked outbound connection to 192.168.1.50:80 — app declares lan: false
```

No popup, no kill. The app sees a normal "connection refused" or "permission denied" and handles it (or doesn't). The brain sees the violation in the log stream and surfaces it in the app's troubleshooting view.

This matches the user's mental model: "the app says it doesn't need X, the OS makes sure it really doesn't get X." Loud failures would punish honest apps that probe for optional capabilities.

---

## Open questions

Tracked centrally in [`NEXT.md`](NEXT.md). Resolutions land back here (or in `DECISIONS.md` if they flip a position).
