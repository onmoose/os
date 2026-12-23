# moose Service Provisioning

> Working spec for how moose provides shared infrastructure to apps and how OS-level integrations are exposed. Companion to `SPEC.md`, `CONTROL_PLANE.md`, `APP_MANIFEST.md`.

## The three tiers

Every "service" on a moose box falls into one of three tiers, distinguished by **how deeply it integrates with the OS**. The tier determines the design.

### Tier 1 — Managed data services

Pure containers with persistent state: **Postgres, MySQL, MariaDB, Valkey** (v1; `redis` is a compatibility alias for Valkey). Later: MongoDB, others as demand justifies.

- Run as containers, fully isolated.
- Brain owns lifecycle, schema, credentials.
- Apps consume via `services:` declarations in the manifest; brain injects credentials as env vars.
- Backups are first-class — brain dumps state at backup time, restores symmetrically.
- Invisible to the user.

### Tier 2 — OS integrations

Things that need **deep system integration** and affect the whole box's behavior: **Tailscale, Samba/SMB, DLNA/UPnP** (v1 candidates), plus future entries like Pi-hole-style ad-blocking, exit-node VPNs, network printer sharing.

These cannot be regular apps because:
- They need privileged capabilities (`NET_ADMIN`, `/dev/net/tun`, raw sockets, host networking).
- They affect *other* apps' network/storage/visibility, not just themselves.
- Misconfiguration has system-wide blast radius.
- They have authentication flows external to moose (e.g., Tailscale's browser auth).
- Their updates belong with the OS, not the app store.

**Home: moose Settings UI**, not the App Store. **Curated by us** — no third-party Tier-2 modules in v1.

**Implementation is locked: native Debian packages, managed under systemd, with admin UIs surfaced inside the moose dashboard.** With the planned A/B OS image (#486, `BUILD.md` # 1b) the packages are baked into the image, each with the run state its own spec gives it, and updated with the OS; nothing is apt-installed at runtime. No Tier-2 service runs in a Docker container; no Tier-2 service exposes its upstream admin UI at its own subdomain. The user-facing surface is "Settings → Tailscale" (a moose-built UI on `moose.local/settings/tailscale`), not "Install Tailscale from store" or "open the Tailscale admin UI at tailscale.local." See `DECISIONS.md` 2026-05-14 and `AUTH.md` for the reasoning chain.

### Tier 3 — Regular apps

Everything else. Run with whatever permissions they declared in their manifest. The 99% case.

## Mental model: how do I install software on moose?

1. **Standard case:** install from app store (Tier 3).
2. **Need Postgres / Valkey:** the manifest just declares it. Brain provides it (Tier 1, invisible).
3. **Need Tailscale / SMB / VPN exit:** toggle in Settings (Tier 2, curated).
4. **Power user with a custom container:** paste a compose file (Tier 3 custom door).
5. **Genuinely advanced:** SSH in, do whatever — but it's not the supported path.

No `apt`, no terminal-by-default. The OS surface area is the UI.

---

## Tier 1 — Managed data services

### Catalog (v1)

- **Postgres** — versions 15, 16, 17 and 18. Most modern self-hosted apps target Postgres. **New manifests should declare 18**: apps have started depending on 18-only built-ins (`uuidv7()` is the first one the catalog hit), and a shim can't stand in for a built-in used as a column `DEFAULT`. **15 is deprecated** — still accepted so existing installs keep working, but not for new manifests. It stays accepted so existing installs keep working. An app update that asks for 18 moves the data from 15 (# At app update, different major version, #635), but a box only moves when its app updates, so dropping 15 would still strand a box running an app that has not.
- **MySQL** — versions 8.0 and 8.4 (upstream LTS series; 8.0 is past Oracle EOL but kept because Ghost pins it specifically). Some apps speak only the MySQL dialect — Ghost, Kimai.
- **MariaDB** — versions 10.11 and 11.4 (upstream LTS series). Some apps require it specifically — Nextcloud, WordPress.
- **Valkey** — declared as version 8. Caching, sessions, queues. Provided by [Valkey](https://valkey.io), the Linux Foundation BSD-3-Clause fork of Redis 7.2.4 — RESP/ACL-compatible. New manifests should declare `type: valkey`. Since #675 the box runs a `valkey: "8"` declaration on Valkey 9 (normalized to `valkey: "9"`), the first version that can lock a user to one numbered database (# Per-app isolation in shared instances). Valkey 9 speaks the same RESP and ACL as 8, so no manifest changes its `version`.
- **Redis** — version 7, a **compatibility alias** for Valkey. moose never runs the upstream Redis image (Redis 7.4+ is RSALv2/SSPLv1, Redis 8+ is AGPLv3 — both on moose's avoid-list); a `type: redis, version: "7"` declaration always provisions the Valkey engine underneath (normalized to `valkey: "9"` since #675, `valkey: "8"` before), so a `redis:7` app and a `valkey:8` app share one instance. Kept so existing manifests and the broad Redis ecosystem keep working (`DECISIONS.md` 2026-06-13).

MySQL and MariaDB share one wire protocol and SQL dialect, so they are two `type` values backed by one provisioning path; the per-engine deltas are the image pin, the client binary names, the root-password env var, and the readiness probe (`DECISIONS.md` 2026-06-09). `valkey` and `redis` go further: they are two `type` values backed by **one engine** (Valkey) — `redis` normalizes to `valkey` before anything provisions, so there is no upstream-Redis code path at all (`DECISIONS.md` 2026-06-13).

We add new types when **3+ store apps actually want them**, not before. Each new type is real ongoing operational complexity (backup integration, version management, schema isolation).

Plausible v2+ additions: see # Post-v1 candidates. (MongoDB was evaluated and **declined** as a managed type — `DECISIONS.md` 2026-06-25; Mongo apps bundle their own engine.)

### Database extensions

There is no `extensions:` key in the manifest and no brain involvement in extensions. What an app can install is decided entirely by what the engine image ships and what its own credential is allowed to do, which splits Postgres extensions into three cases:

- **Trusted contrib extensions work today, unchanged** — `pgcrypto`, `uuid-ossp`, `citext`, `hstore`, `pg_trgm`, `ltree`, `unaccent`, `btree_gin`/`btree_gist`, `tablefunc` and the rest of the trusted set. They ship in the official `postgres` image, and since PG13 a non-superuser **database owner** may `CREATE EXTENSION` them. moose's per-app role owns its database (`CREATE DATABASE <db> OWNER <role>`), so an app just runs the statement in its own migrations. This is the case that covers most apps that "need an extension"; it needs nothing from the platform.
- **Untrusted contrib extensions are not available** — `pg_stat_statements`, `plpython3u`, `file_fdw` and friends are in the image but require superuser, which no app credential has. An app needing one bundles its own engine.
- **Third-party extensions are a different image, not a version** — `pgvector`, `postgis`, `timescaledb` are absent from the official image entirely, so no grant can help; they would need `pgvector/pgvector` or `postgis/postgis` as a distinct managed **type**, subject to the same "3+ store apps actually want it" bar as any other type (#355 holds that decision). Until then, an app needing one bundles its own engine (the `services:`-routing checklist's "not yet provisioned" case).

The same rule holds for the MySQL family and Valkey: whatever the upstream image ships is what an app gets.

### Provisioning protocol — end to end

> **Implementation status (v1, 2026-06-05 — `docs/progress/managed-services-postgres.md`; MySQL family 2026-06-09 — `docs/progress/managed-services-mysql.md`; Valkey/Redis 2026-06-13 — `docs/progress/managed-services-redis.md`).** Built: Postgres, MySQL, MariaDB, and Valkey provisioning end-to-end (lazy spinup, per-app credential, `MOOSE_SERVICE_<NAME>_*` injection, drop-on-uninstall). The brain provisions by running **the service's own client** (`psql` / `mysql` / `mariadb` / `valkey-cli`) in a **throwaway one-shot container** — `docker run --rm --network moose-svc-<k>-<v> --env-file <serviceDir>/.env <serviceImage> <client …>` — not a client connection of its own, so the control plane never joins the service network: only the `--rm` container does (`DECISIONS.md` 2026-06-02, 2026-06-15). This replaced an earlier `docker exec` into the long-running service container, which the docker-socket-proxy denies (`CONTROL_PLANE.md` # Docker socket exposure; `DECISIONS.md` 2026-06-14, 2026-06-15). Each service is a brain-owned compose project with a fixed `container_name` (`moose-svc-postgres-15`, the readiness-inspect handle) and an in-network DNS alias (`postgres-15.moose.internal`, the DSN host *and* the host the one-shot client connects to over TCP); dots in a version fold to dashes in every derived name (`moose-svc-mysql-8-0`, `mysql-8-0.moose.internal`) because compose project names reject dots. MySQL-family DSNs are `mysql://…:3306/…` for both engines (one wire protocol). **Valkey** (the engine behind both `type: valkey` and the `type: redis` alias — `redis:7` and `valkey:8` normalize to `valkey:9`, so both land on `moose-svc-valkey-9`) gives each app an **ACL user locked to its own numbered database** (`redis://…valkey-9.moose.internal:6379/<n>`, the universal RESP scheme; # Per-app isolation in shared instances, `DECISIONS.md` 2026-12-11), provisioned by `ACL SETUSER` and persisted to an external aclfile on the data volume (`ACL SAVE`) so it survives a restart — Valkey ACLs are config, not keyspace. Uninstall empties the database (#675). Apps installed before #675 stay on `moose-svc-valkey-8` in the shared database 0. **Built since (#347):** the pre-update snapshot dumps each Postgres, MySQL and MariaDB grant through the same one-shot client container (`pg_dump --format=custom`, `mysqldump` / `mariadb-dump`), streamed over the container's stdout, and restores it by dropping, re-creating and refilling the database (`UPDATES.md` # Pre-update snapshot). Valkey has no per-app dump: a grant made before #675 shares database 0 with other apps, so there is nothing per app to keep or put back, and no dump of a newer grant's own database is built. **Built since (#635):** the cross-version migration at app update (# At app update, different major version). **Deferred:** the grace-shutdown timer (services stay running after the last consumer uninstalls, so the old major keeps running after its last app moved off), the off-site backup/restore (gated on the backup design), and at-rest encryption of the stored superuser + per-app passwords (plaintext today — folds into `NEXT.md` # App-secret injection hardening). See `NEXT.md` for each.

#### At app install

1. Brain reads the manifest, sees `services.database: { type: postgres, version: "15" }`.
2. Brain checks if a Postgres-15 instance is already running.
   - **Lazy spinup:** if not, start one now. Idle versions don't run.
3. Brain connects to that Postgres-15 instance as superuser and creates:
   - a database named `<app-id>_<random_suffix>` (e.g., `photoprism_a4f7`)
   - a role with a randomly-generated password
   - grants the role full privileges on that database, *only* that database
4. Brain stores the credentials in its SQLite, encrypted at rest.
5. At app start, brain injects env vars into the app's container:
   ```
   MOOSE_SERVICE_DATABASE_HOST=postgres-15.moose.internal
   MOOSE_SERVICE_DATABASE_PORT=5432
   MOOSE_SERVICE_DATABASE_NAME=photoprism_a4f7
   MOOSE_SERVICE_DATABASE_USER=photoprism_a4f7
   MOOSE_SERVICE_DATABASE_PASSWORD=<generated>
   MOOSE_SERVICE_DATABASE_DSN=postgres://photoprism_a4f7:...@postgres-15.moose.internal:5432/photoprism_a4f7
   ```
6. The app's compose maps these to whatever variables the app actually expects (per `APP_MANIFEST.md` — naming convention is **app-defined**).

### Env-var injection — the full family

Managed-service credentials are one of four `MOOSE_*` injection mechanisms the brain stamps into an app's environment, all sharing the same contract: **the brain owns a stable variable name; the app's compose maps it to whatever it expects.** The app never hardcodes a moose-specific value and stays portable.

| Variable | Source | Stability |
|---|---|---|
| `MOOSE_SERVICE_*` | Managed-service credentials (this doc) | Per provisioning; rotates only on re-provision |
| `MOOSE_FOLDER_<NAME>` | In-container path of a bound use-case folder (`APP_MANIFEST.md` # folders) | Fixed (`/moose/<folder>`) |
| `MOOSE_DATA_DIR`, `MOOSE_APP_URL`, `MOOSE_INSTANCE_ID` | Per-instance facts the brain knows (data root, routed URL, id) | Fixed for the instance |
| `MOOSE_SECRET_<NAME>` | A per-app random secret the brain **generates** from a manifest `secrets:` declaration | **Generated once at install, persisted, re-emitted verbatim** — never re-rolled |
| `MOOSE_MAIL_*` | The outgoing-mail provider the instance is bound to (this doc # BYO outgoing mail) | Stamped at install / rebind; absent when unbound |

**User-supplied config (`config:`, `APP_MANIFEST.md` # D4) is the one injected family that breaks this contract on purpose.** Its values aren't moose's to own — they're the app's own native variables the user supplies (`OPENAI_API_KEY`, a provider token) — so there is no `MOOSE_*` name and no app-side mapping: the brain injects the value **directly under the `app_env` name** the manifest declares, into the target service's `environment:` in the compose override (default `main_service`, overridable per field), rather than into the interpolation `.env`. The form shows that same `app_env` as the technical hint, so the variable the user reads in the app's upstream docs is the variable shown, supplied, and set. A `config` field marked `secret: true` is stored and protected exactly like a `MOOSE_SECRET_*` value (never logged, never echoed into compose output) — the same at-rest hardening surface (`NEXT.md` # App-secret injection hardening). See `DECISIONS.md` 2026-06-26.

The secret case is the only one the brain *creates* rather than *reflects*: for each `secrets: [{name, bytes?, show?}]` entry (`APP_MANIFEST.md` # D2) it draws `bytes` (default 32, floor 16) from a CSPRNG, base64url-encodes them, and persists the value alongside the instance. Stability is load-bearing: a token-signing secret (e.g. `BETTER_AUTH_SECRET`) that changed on restart would invalidate every live session, so the value is read back from storage on every `.env` rewrite, not regenerated. Security hardening of this path (env-var delivery surface, at-rest encryption, rotation) is open — `NEXT.md` # App-secret injection hardening.

A secret declared `show: true` is **owner-visible**: the brain serves its value to the instance owner (and admins) at `GET /apps/{id}/secrets`, surfaced on the app detail page (`DASHBOARD.md` # Installed apps). The read follows the app's control authorization — admins for any app, the owner for their own personal app, the same gate as stop/start — so a member can't read another user's secret and a household app stays admin-only; the response lists only the `show` secrets, never the internal ones. This exists so a *self-authenticating* app (one whose login is gated by a token, not by moose's session) can use a **per-instance random** bootstrap secret the owner reads once to set a password, instead of shipping a published constant whose fail-open case is a permanent LAN backdoor (#152, the Jupyter setup-token case). Revealing is a pure read, so it does not audit (only elevation-class mutations do, `CONTROL_PLANE.md`).

#### At app uninstall

1. Run app's `pre_uninstall` hook (e.g., final dump if it wants).
2. Drop the database, drop the role. Clean slate — no leftover schemas.
3. If this was the last app using the Postgres-15 instance, mark it for shutdown after a grace period (e.g., 12 hours). Avoids spin-up churn if the user is reinstalling.

#### At backup

1. Run app's `pre_backup` hook (let it quiesce / dump app-internal state).
2. Brain runs `pg_dump --format=custom` on that app's database.
3. Dump is included in the app's backup archive alongside its data volumes.
4. Run app's `post_backup` hook.

Per-app dumps mean per-app restore — restoring one app doesn't disturb others sharing the same Postgres instance.

#### At restore

1. Brain ensures the right Postgres major version is running.
2. Brain recreates the app's database and role with the credentials from the backup.
3. Brain pipes `pg_restore` from the dump.
4. App starts, reads injected env vars (which now point to the restored DB), resumes.

#### At app update — same major version

Same DB, same credentials. The pre-update snapshot dumps the database first, and a failed update restores it from that dump (`UPDATES.md` # Pre-update snapshot). Valkey is not dumped. A managed service the new version declares and the old one did not is provisioned during the update, as at install, and dropped again when the update rolls back (#631).

#### At app update — different major version (cross-version migration)

When the new app version's manifest declares a different major (e.g., now needs Postgres 16 instead of 15):

Built (#635, `UPDATES.md` # 4 As built (#635)). Only a newer major of the same engine is moved. Another engine (MySQL to MariaDB, or the reverse) and an older major are refused when the update is classified, with a plain sentence. The backup of step 1 is the pre-update snapshot's dump, and step 3 restores it into the new major. The role and the database keep their names and password on the new major.

1. Brain auto-takes a backup of the app's current DB before doing anything.
2. Brain spins up the new major version instance if not already running.
3. Brain `pg_dump` from old → `pg_restore` into new.
4. App starts pointed at the new instance.
5. Old DB and role on the previous version are kept for 7 days, so the rollback by hand (`UPDATES.md` # 4 As built (#634)) can point the app back at them, then dropped by the hourly prune. A failed update drops the new major's DB instead and points the app back at the old one.

**Auto-migrate is the policy** — happens transparently as part of the app update. The pre-migration backup is the safety net; if the migration fails, moose rolls back to the old version + restored DB and surfaces the failure to the user. We accept the responsibility of getting this right; the alternative (force every cross-version app update through a manual user prompt) creates worse UX for the non-technical audience.

### Network architecture

- Each managed service instance runs on a dedicated internal Docker network: `moose-svc-postgres-15`, `moose-svc-valkey-9`, etc.
- Apps that declared a service in their manifest are attached to the matching network at start time.
- Internal DNS: `postgres-15.moose.internal` resolves **only on networks where that service is reachable**.
- Apps **cannot reach managed services they didn't declare**. Network membership is the enforcement mechanism, not a software allowlist.

### Per-app isolation in shared instances

One Postgres-15 instance serves many apps. Each app sees only:
- Its own database.
- Its own role with privileges on that database only.

Enforcement is via standard Postgres role/grant mechanics — not separate instances. Cleaner resource use, simpler operations.

**Valkey** (the engine behind both `type: valkey` and the `type: redis` alias) gives each app an **ACL user locked to its own numbered database** (`ACL SETUSER <app> on >pw ~* &* +@all -@admin -flushall -swapdb -function|load -function|delete -function|flush -function|restore -client|tracking db=<n>`, #675, `DECISIONS.md` 2026-12-11). It has two boundaries at once:

- **The credential.** Each app logs in as its own user, revocable on uninstall. Nobody gets in without a password, and an app with no Valkey declaration never joins the network. `-@admin` keeps the app off the ACL system, `CONFIG`, `SHUTDOWN` and replication.
- **The database.** The `db=<n>` rule (Valkey 9 and later) refuses the user every other database with `NOPERM`. That covers `SELECT`, `MOVE`, `COPY … DB`, `FLUSHALL`, `SWAPDB` and scripts. So no app reads, writes or wipes another app's keys through a database. `FLUSHDB` is allowed, because it empties only the app's own database (some apps run it at start). `-flushall -swapdb` name the two commands that reach other databases, though the `db=` rule refuses them anyway. They are removed by name, not with `-@dangerous`, which would also strip `INFO`/`KEYS`/`SORT` that ordinary clients call.
- **What the database does not cover.** Valkey keeps three things per instance, not per database. **Functions:** an app that could replace another app's function library would run its own code with that app's rights, so `FUNCTION LOAD`, `DELETE`, `FLUSH` and `RESTORE` are removed (`FCALL`, `EVAL` and `EVALSHA` stay). **Client tracking:** `CLIENT TRACKING … BCAST` reports key names from every database, so it is removed. **Pub/sub channels** stay shared by every app: an app can read and publish on another app's channels, for example Socket.IO's adapter channels. That is still open (`NEXT.md` # Managed-service pub/sub isolation).

**The database number.** The service runs with `--databases 1024`. The brain gives each new grant the lowest free number from 1 up, and stores it as the grant's database name, so the app gets it as `MOOSE_SERVICE_<NAME>_NAME` and at the end of the DSN (`redis://user:pw@valkey-9.moose.internal:6379/<n>`). Database 0 is never given out. A client always starts in database 0, so **an app must select its number**: from the DSN, or from `_NAME` in the app's own setting for the database index (Laravel `REDIS_DB` and `REDIS_CACHE_DB`, immich `REDIS_DBINDEX`). An app that does not gets `NOPERM` on its first command, never another app's data. An app that uses more than one database must point all of them at its one number. Before a grant gets a number, the brain empties that database (`FLUSHDB`), so a new install never sees keys an earlier app left there.

**At uninstall** the brain drops the user, saves the aclfile, and empties the database (`FLUSHDB`). Nothing of the app is left, and the number is free for the next install.

**Apps installed before #675** have a user with the full keyspace on the old shared `moose-svc-valkey-8` instance, in database 0 (`DECISIONS.md` 2026-06-13). They keep running there: an update that declares the same service does not move them (an update never moves a Valkey grant). Their uninstall drops the user but cannot delete their keys, because database 0 mixes the keys of every such app. Reinstalling one of them moves it to its own database on Valkey 9. The old instance keeps running with no app on it until grace-shutdown is built (`NEXT.md` # Managed-service lifecycle gaps).

If we later need stronger isolation (security-sensitive app, regulatory requirement), we can add a `services.database.isolated: true` manifest field that forces a dedicated instance for that app. **Not in v1.**

### Versioning

- Multiple major versions can coexist (Postgres 15 and 16 running side-by-side).
- Brain spins up versions only when an app actually requests them.
- Brain shuts down versions when the last app using them is uninstalled, after a grace period.

### Storage tier for managed services

- The shared Postgres / Valkey data lives on **fast tier** if available, falling back to normal.
- Apps don't get a say — this is OS-policy, not per-app config.

---

## BYO outgoing mail (`MOOSE_MAIL_*`)

> Implemented 2026-06-12 (`docs/progress/byo-outgoing-mail.md`, issue #122).

Many apps want to *send* email — password resets, reminders, invites. moose does not run a mail server, relay, or smarthost: **each user brings their own SMTP account** (Fastmail, a Gmail app password, the ISP's smarthost), and the brain injects its credentials into the apps that user chooses. The app dials the provider itself over its declared `internet` permission; no mail traffic flows through moose infrastructure.

**Providers** (the UI says "email accounts") belong to one user: the user who added it (`owner_user_id`, `DECISIONS.md` 2026-09-25). Any signed-in user can add them, in Settings → Integrations → Email or inline on the install setup page, and each user sees and uses only their own. Another user's account is invisible on every read and answers 404 on every write, the same as an id that does not exist, so ids do not leak. Adding and editing your own account need no password re-prompt; delete keeps it, because it cannot be undone and it unbinds every app that uses the account (`USERS_AND_GROUPS.md` # Elevation in the UI). Sharing an account with other users is not built yet. Labels are unique per owner, not per box. When a user is deleted, their accounts go with them, and apps bound to one fall back to unbound, the same as when the account itself is deleted: a job drops the `MOOSE_MAIL_*` lines from those apps and restarts the running ones (`BRAIN_UI_PROTOCOL.md` # DELETE /api/v1/users/{id}). Boxes from before owners moved every existing account to the founding admin (the oldest admin), which on a hosted box is its only user. A provider has a label, SMTP host + port, optional username/password, a from address, and an encryption mode (`none` | `starttls` | `tls`). A synchronous test-send (`POST /mail-providers/{id}/test`) validates a provider end to end — dial, TLS, auth, one delivered message — before any app depends on it. A second, weaker check runs **before** a provider is saved: `POST /mail-providers/verify` takes an unsaved provider body, connects and authenticates, and hangs up without sending anything, so a config that cannot connect never becomes an account. The add form runs it by default ("Test configuration when adding"). The two are deliberately different strengths — only a delivered message proves the provider accepts the from address, which is why the test-send stays, and why it needs a recipient the user chooses rather than an address moose picks. Passwords are write-only at the API: requests carry them, responses never echo them. (At-rest they are plaintext in the brain's SQLite today, same status as managed-service credentials — folds into `NEXT.md` # App-secret injection hardening.)

**Binding** is per-instance: a mail-capable app (manifest `mail:` block, `APP_MANIFEST.md` # D3) is bound to at most one provider. The install setup page offers the picker with the installer's own accounts (None is the default and always valid; a sole account is preselected), and any user can add an account there without leaving the install (`DASHBOARD.md` # Install authorization). The binding is changeable later from the app's settings screen: by admins for any app, by a member for their own personal instances, same authorization as stop/start. **An app can only be bound to the caller's own account**, at install and on a rebind, whoever owns the app. So a household app installed by an admin sends through that admin's account, and another admin who rebinds it picks from their own. `POST /api/v1/apps` and `PUT /api/v1/apps/{id}/mail-binding` answer another user's account id with the same 422 as a missing one. Unbound injects no provider lines: an app that declares `mail.env` still gets its own vars with their unbound tokens, and every app must otherwise run with email features off. That is why v1 admits only `optional: true` manifests.

A bound instance's `.env` carries the discrete fields plus a Symfony-style DSN, since apps differ in what they consume:

```
MOOSE_MAIL_HOST=smtp.fastmail.com
MOOSE_MAIL_PORT=465
MOOSE_MAIL_USER=box@example.com
MOOSE_MAIL_PASSWORD=<stored>
MOOSE_MAIL_FROM=box@example.com
MOOSE_MAIL_ENCRYPTION=tls
MOOSE_MAIL_USE_TLS=false
MOOSE_MAIL_USE_SSL=true
MOOSE_MAIL_DSN=smtps://box%40example.com:...@smtp.fastmail.com:465
```

The DSN scheme is `smtps://` for implicit TLS and `smtp://` otherwise (SMTP-URL consumers negotiate STARTTLS opportunistically; an app needing the exact mode reads `MOOSE_MAIL_ENCRYPTION`). `MOOSE_MAIL_USE_TLS` / `MOOSE_MAIL_USE_SSL` are boolean projections of that mode (STARTTLS vs implicit TLS, at most one true) for apps that take two separate flags — e.g. Django's `EMAIL_USE_TLS` / `EMAIL_USE_SSL`, which Paperless surfaces — since a compose file can't derive a boolean from the encryption string. Credentials are URL-escaped. The app's compose maps the vars to whatever it expects, per the family contract above — with a compose default for the unbound case so absence degrades cleanly (Kimai: `MAILER_URL: "${MOOSE_MAIL_DSN:-null://null}"`).

**Enum-style mail config (`mail.env`, `APP_MANIFEST.md` # D3):** a compose `:+` gate cannot remap the box's mail state onto an app's own enum tokens. Two examples are an `EMAIL_DRIVER` that boot-rejects the empty string and an `SMTP_SECURITY` whose values differ from moose's `none`/`starttls`/`tls`. For these, the manifest declares the mapping: per app-owned var, `from: bound|encryption` plus a token map. The brain resolves the final token in Go and stamps it under the app's own var name. These are emitted in **both** bound and unbound states, and unbound uses the `unbound`/`none` token. That is the one part of the family the unbound case still writes, so the enum is always present and valid and the app does not boot-reject with mail off. See `DECISIONS.md` 2026-11-12.

**Port 587 is the only submission port that works on hosted.** Measured 2026-08-27 from a `cx23` in `hel1` on the production Hetzner account: outbound **25 and 465 are both blocked** (no SYN-ACK), while **587 and 2525 are open**. The same-host comparison is what makes this port-based rather than a routing artifact — `smtp.sendgrid.net` and `smtp.gmail.com` each answered on 587 and timed out on 465. So on hosted a provider registered with `encryption: tls` (implicit TLS, port 465) never delivers, and its test-send fails as a bare connection timeout; every provider in the list below offers 587 with STARTTLS, which is the mode to register. This is a **hosted-profile constraint only** — an appliance box on a home LAN reaches 465 normally, and some providers (Fastmail, iCloud) prefer it, so `tls` stays a valid mode and the UI warns rather than forbids. Hetzner will lift the 25/465 block on request; if that is ever filed, this paragraph is what needs re-measuring.

**Providers are picked from a list, not typed from scratch.** For every provider worth presetting the host, port and encryption are fixed constants, and often the username is too; what is genuinely per-user is the credential, the from address, and for two providers a region. So Settings → Integrations → Email is a two-step add: pick the provider on the same email grid as the install flow, then fill in only what is left on the same add form (`INSTALL_STEPS.md` # 4). Host, port and encryption are prefilled behind a closed **Server settings** section, editable, so a non-standard endpoint is never trapped. `Custom server` is that same section, open, with nothing prefilled. The install flow's form shows the section only for Custom server. The brain persists which preset the user picked as `provider_type`; it does **not** re-derive the other fields from it, so an advanced override survives (`DECISIONS.md` 2026-08-27, D1–D4). The table lives in `internal/mailpreset` and is served at `GET /api/v1/mail-presets` (any signed-in user).

| id | Label | Host | Port | Username |
|---|---|---|---|---|
| `google_workspace` | Gmail or Google Workspace | `smtp.gmail.com` | 587 | the full address |
| `icloud` | iCloud | `smtp.mail.me.com` | 587 | the full iCloud address |
| `ses` | Amazon SES | `email-smtp.<region>.amazonaws.com` | 587 | admin's SES SMTP username |
| `sendgrid` | SendGrid | `smtp.sendgrid.net` | 587 | fixed `apikey` |
| `mailgun` | Mailgun | `smtp.mailgun.org` (US) / `smtp.eu.mailgun.org` (EU) | 587 | prefilled `postmaster@` |
| `postmark` | Postmark | `smtp.postmarkapp.com` | 587 | the Server API token, same as the password |
| `brevo` | Brevo | `smtp-relay.brevo.com` | 587 | the SMTP login, `xxx@smtp-brevo.com` |
| `resend` | Resend | `smtp.resend.com` | 587 | fixed `resend` |
| `smtp2go` | SMTP2GO | `mail.smtp2go.com` | 2525 | admin's SMTP user |
| `custom` | Custom server | (typed) | 587 | typed |

Every preset is **STARTTLS**, and every port is one a hosted box can reach (see the port paragraph above). SMTP2GO is 2525 because that is the port it recommends as open in the most places. Only SES and Mailgun carry a region, and each region option names the host it resolves to rather than substituting a code into a template — Mailgun's EU host is a prefix, so one substitution rule could not serve both.

**Three providers are excluded on purpose.** **Microsoft 365**: SMTP AUTH is off by default on new tenants, and a preset that leads to a failed test-send is worse than no preset. **Proton**: needs Bridge, so there is no SMTP endpoint to point at. **Fastmail**: 465-only in practice, which hosted blocks. Revisit it with the appliance. iCloud used to be on this list as 465-only too, but that was wrong: Apple's own settings page gives `smtp.mail.me.com` on port 587 with STARTTLS.

**Gmail and iCloud come first** (built 2026-09-29, `INSTALL_STEPS.md` # 4). They are the accounts a household already has, so the table lists them before the sending services and marks them `personal`. The install flow shows them first with "For personal use", then "Sending services", then "Custom server". The preset id `google_workspace` stays for the renamed "Gmail or Google Workspace", because saved accounts and the logo use it. Both sign in with the full address, which is usually also the from address. The install flow's short form asks for it once and uses it as the username. Settings asks the username for Gmail or Google Workspace, prefilled from the address, because a Workspace user may send from an alias whose address is not the one they sign in with; the credential is an app password (Google: 16 characters, needs 2-Step Verification, and a Workspace admin can turn app passwords off) or an app-specific password (Apple: needs two-factor authentication). Each carries numbered `steps` and a `setup_url` for making it, and `account_name` is the default account name ("Gmail", "iCloud"). Both are for low volume: Gmail allows about 500 emails a day, which fits password resets and reminders for a household. A real send from a hosted box has not been tested yet for either.

**Propagation:** env is read at container create, so a rebind re-stamps the `.env` and recreates the instance's containers immediately (stopped instances pick it up at next start). Editing an account's credential or connection re-stamps every app bound to it and restarts the running ones, in a background job; the edit form names those apps before the user saves. Deleting an account unbinds its apps, drops their `MOOSE_MAIL_*` lines and restarts the running ones; the delete dialog names them. A label change restarts nothing (`DECISIONS.md` 2026-09-26, which replaces the accepted lag of 2026-06-12). As built, "the credential or connection" is exactly what the `MOOSE_MAIL_*` lines hold: host, port, username, password, from address and encryption (`lifecycle.MailEnvChanged`), so a preset change alone restarts nothing either. `GET /api/v1/mail-providers` lists `used_by` per account, and the edit and delete answers carry the job's id (`BRAIN_UI_PROTOCOL.md` # Email accounts after an edit or a delete). The edit form warns about the restart whenever a password is typed, because it cannot see the stored one; the brain restarts only when the new value differs.

**Explicitly not in v1** (deferral, not rejection — `NEXT.md` # Outgoing mail): no moose-run relay/smarthost, no per-app rate limiting or queue, no inbound mail anything. If email grows more surface (a default box-wide provider, brain-sent notification email riding the same providers), this section promotes to its own `OUTGOING_MAIL.md`.

## AI provider accounts

> Store and API built 2026-09-26 (`docs/progress/ai-accounts.md`). Install-time filling of an app from an account, and the inline add on the setup page, built 2026-09-26 (`docs/progress/ai-slot-filling.md`). The Settings screen for accounts, the pickers on an installed app's settings screen, and account edits and deletes that reach the apps, built 2026-09-26 (`docs/progress/ai-bindings-after-install.md`).

Many apps talk to an AI provider and want a key for it. moose runs no model and no proxy: **each user brings their own provider account**, and the brain fills the app's role-tagged fields from it (`INSTALL_SETUP.md` # 1 and # 5). An AI account works like an email account above:

- **It belongs to the user who added it** (`ai_accounts.owner_user_id`). Any signed-in user can add one. Each user sees and uses only their own. Another user's account is invisible on the list and answers 404 on edit and delete, the same as an id that does not exist. Sharing an account with other users is not built yet.
- **Labels are unique per owner**, not per box. A duplicate is `409 you already have an account with that name`.
- **Add and edit need no password re-prompt; delete keeps it** (`USERS_AND_GROUPS.md` # Elevation in the UI). Create, edit and delete audit success and failure (`LOGGING.md`, `ai.account.*`).
- **When a user is deleted, their accounts go with them**, and the apps they reached are treated as after an account delete. The values the user's accounts gave each app are cleared in the same store transaction as the user row (`store.DeleteUserAndAccountValues`), which also reads the app bindings, so a binding made a moment before is included. A job then rewrites those apps and restarts the running ones, once each, even an app that used both an AI and an email account of the user. The delete is refused on the same rule as an account delete (a binding whose fields cannot be named). If the host step of the delete fails and the user row is put back, their accounts, bindings and the cleared values are put back too, except where someone rebound the slot or the app in the meantime: that newer binding and its values are kept, so a slot never holds values from two accounts.

An account has a **provider id**, a **label**, a **key**, an optional **base URL**, and for `openai_compatible` its **model names**:

- The provider id is an id from the AI provider data the box holds (`INSTALL_SETUP.md` # 4, `GET /api/v1/ai-providers`), or `openai_compatible` for the "My own server" tile (called "Other" before 2026-09-29): a server the user names by its address. When the box has no provider data yet (the catalog has not loaded), a listed id cannot be checked, so it is refused with a plain 422 that says the list is not loaded yet. `openai_compatible` still works then. An edit checks the provider id only when it changes, so an existing account can be renamed while the data is missing.
- For a listed provider the key is required and the base URL is an optional override. For `openai_compatible` the base URL is required and the key is optional.
- **Model names** (`models`, built 2026-09-29) are only for `openai_compatible`, a server of the user's own with no model list: a map from model type to ids, such as `{"chat": ["llama3"]}`, stored on the account (`ai_accounts.models`). They follow the model id rules (no empty id, no line breaks or control characters, no id twice, at most 20 ids of at most 200 characters per type) and a known model type. A listed provider's account refuses them with a 422 whose location is `body.models`, because its models come from the provider data. When an install or a config change binds an `openai_compatible` account and names no model for a type, the brain fills that type from the account's model names, the same way it fills a listed provider's default: all of them for a `models.<type>` list, the first for a `model.<type>`. Editing an account's model names changes no app already installed: each binding keeps the models it was given.
- The base URL is an absolute `http` or `https` URL with a host. Plain `http` is allowed because a server on the home network may have no TLS. It may not carry a user name, password, query or fragment.
- The key may not contain spaces, line breaks or control characters, because it will be written into an app's `.env`, one value per line. Label, key and base URL are trimmed and have length limits (100, 4096 and 2048 characters).

**The key is write-only.** Requests carry it; no response carries it, and neither do audit rows or log lines. A read says only whether a key is set (`key_set`). On edit, an empty key keeps the stored one. At rest the key is plaintext in the brain's SQLite, the same status as a mail password (`NEXT.md` # App-secret injection hardening). The box makes no call to the provider when an account is saved: there is no "check key" step yet.

**Bindings.** At install the user fills each AI slot of the app from one of their accounts (`INSTALL_SETUP.md` # 1 and # 5, `BRAIN_UI_PROTOCOL.md` # POST /api/v1/apps `config.ai_bindings`). The account must be the installer's own: a household app installed by an admin uses that admin's accounts. The brain resolves the binding into the slot's values (key, base URL, model ids), checks them like typed values, and stores them as the app's config values, so the compose override works as for typed values. It also stores the binding itself in `instance_ai_bindings` (instance, slot, account, model ids after defaults). A binding row goes with its app on uninstall and with its account on delete. A failed user delete puts the bindings back with the accounts.

**After install** (decided 2026-09-26, `INSTALL_SETUP.md` decisions table):

- The app's settings screen shows the same account and model pickers as the setup page, and `PUT /api/v1/apps/{id}/config` takes `ai_bindings` next to the fields. A change restarts the app.
- Editing an account's key or base URL re-resolves every binding to it with the stored model ids, rewrites the apps' values and restarts the running ones, in a background job. The edit form names those apps first. A label change restarts nothing. The provider id cannot change while an app uses the account (409). The base URL cannot be removed while an app's OpenAI-compatible slot uses it as its address and the provider data has no `openai_base_url` to use instead (409, and also while the box has no provider data), because the app would keep the removed address.
- Deleting an account lists the apps that use it (`used_by` on `GET /api/v1/ai-accounts`) in the delete dialog. The delete clears the bound slots' values in each app and restarts the running ones. An app left with a `required` field empty or a `requires` group unmet shows "needs setup" on its tile and its page.
- Settings → Integrations → AI services lists, adds, edits and deletes the user's accounts.

**As built.** The per-app work runs in one background job per account change, and one app failing does not stop the others: the job fails with a message that names the apps it could not update, and each failure is logged with `instance_id` and `name`. A delete clears the values in the same store transaction as the account, reading the bindings inside it, so a deleted key never stays in the brain's state even if the brain stops before the job ends, and a slot rebound a moment before keeps its new values. Each binding records the fields it fills, and a delete clears those. A delete is refused only when a binding from before that record cannot be matched to its fields (the manifest copy cannot be read, or no longer has the slot), because the brain could not tell which values to clear. A re-stamp's write checks that the slot is still bound to the account, so a delete that lands during it is never undone, and it needs no provider data. Values that come from an account are resolved under the app's lock from the account as it is then, on an account edit and on a config save alike, so the job that commits last cannot bring back an old key. On an edit, a slot the user rebound in the meantime is left alone. Removing an email account's lines from an app needs only its binding and `.env`, not its manifest. The provider of an account cannot be changed from the Settings screen at all; the 409 guards the API. The config GET returns the bindings, with another user's account shown without its label (`BRAIN_UI_PROTOCOL.md` # GET/PUT /api/v1/apps/{id}/config).

---

### The box-level moose account (hosted)

> Built 2026-12-17 (`docs/progress/hosted-moose-ai.md`). Hosted profile only: the appliance has no cloud origin, so it never gets this account.

A hosted box can offer **Antler**, moose's own AI service, so a user needs no key of their own. (Users read "Antler". The code, the provider id `moose`, the wire codes and the file names keep the old name.) It works through one **box-level account**, provider id `moose`, in the same `ai_accounts` table. It differs from a user's account in four ways:

- **The box owns it, not a user.** Its `owner_user_id` is `NULL`. Every signed-in user sees it first in `GET /api/v1/ai-accounts` (with `box_account: true`) and can bind apps to it. An edit or a delete of it answers 404, like any account that is not the caller's. Deleting a user does not touch it.
- **The brain makes it when the box has a plan** (below), and only then: a read of the box's subscription that shows a billed box with an Antler plan. It is listed and bindable only while the box is registered with the AI service. A box whose plan goes away keeps the account, its apps' bindings and their keys; the existing refusals (`antler_required`, `billing_inactive`) say why they stop working. A box the control plane does not bill is not offered Antler at all.
- **It has no key of its own.** Each app instance gets its own key from the AI service, asked for with a request the box signs. The key, the service's base URL and the chat model go into the app's fields. **An app keeps the model it was set up with.** The AI picker always sends the `defaults` model of the catalog's `moose` entry, so the entry's default is what a new app gets, and the binding records the model written. The box applies this rule at install, at every config save of the app and at every key reissue, and at no other time: nothing re-checks installed apps when the catalog changes, so a removed model stays in an app until its next config save or key reissue. The save applies it even when it re-sends the app's existing Antler binding, which the API does not check again (so an app already on Antler still saves on a box that is not billed); no key is asked for and the account is not checked, only the models. A re-sent binding that names different models for a setting changes them: they are checked like any chosen ids, then go through the same rule. A setting it does not name keeps its models. A recorded model is written back while the entry lists it with the type the field needs. A model the entry is available and does not list is dropped, and an app left with none gets the entry's default for the type at a save, the key answer's `models` at install and at a reissue. A `models.<type>` list keeps every selected model the entry lists, written joined with the field's separator, and a `model.<type>` field holds one. An entry that is unavailable (unreadable, a catalog not yet synced, or no `moose` entry) changes nothing: the recorded models are kept. To move apps off a model, remove it from the entry. Only the OpenAI-compatible slot fits. The binding the API resolves at install holds placeholder values, enough for `required` and `requires` to see the slot filled. The install transaction replaces them once the instance has an id (`internal/lifecycle/managedai.go`). A config edit that binds a slot to the account does the same under the app's lock.
- **The key goes when the app goes.** Uninstall, a failed install, and a config edit that takes the app off moose all revoke the key. A revoke that did not happen is kept in `box_meta` and retried every minute until the service says the key is revoked or does not know it (`key_not_found`), so an outage or a wrong clock never leaves a live key that nothing remembers. Only `bad_request` drops it, because asking again cannot help. No retry is made while the box is not registered, and a pass stops at the first 401 or missing answer, which would be the same for every key. The row of a new key is written in the same database transaction as the values that hold it (a config save or a reissue), so a save or a reissue never leaves an app with a key the brain has no row for.

**The box credential.** The brain makes an Ed25519 signing key at the first start that has none, and keeps it in `box_meta` (`inference_signing_key`) with the box's other secrets. At every start while no registration is recorded it posts the public key, the box id and its seeded acme-dns username and password to `POST /api/box/register` on its cloud origin (the origin of its update target: the seed's `update_target_url`, then `MOOSE_UPDATE_TARGET_URL`, then the default). A failure is retried with backoff (10 seconds, doubling, up to 30 minutes). A `409` means the service already holds a key for this box: the brain first checks with a signed request whether that key is its own (an earlier answer may have been lost), and if not it logs the refusal plainly and stops (only a refused signature is final; a failed check is retried). If the service later answers a signed call with `not_registered`, the box clears its registration and registers again. Neither the password nor a key is logged.

**Signed requests.** After registration every call carries `X-Moose-Box`, `X-Moose-Timestamp` (Unix seconds), `X-Moose-Nonce` (16 random bytes, base64url) and `X-Moose-Signature` (base64 Ed25519). The signed string is seven lines joined by `\n`: `moose-box-v1`, the method, the path with its query, the SHA-256 of the body in lowercase hex, the timestamp, the nonce and the box id. The calls are `POST /api/inference/keys` with `{"instance_id": "<id>"}` (answer `key_id`, `key`, `base_url`, `models`), and `DELETE /api/inference/keys/{key_id}`. Every error body is `{"error", "code"}` and the box acts on `code`. The wording a user reads is in `internal/inference/errors.go`: plain working text, until the owner settles it.

**The subscription read.** The box asks `GET /api/box/subscription`, signed like the key calls, and keeps the last good answer with the time it was read (in `box_meta`, so a restart before the control plane answers still has it). It asks at start (after registration), on its 10-minute check, and on demand while a page that shows it is open, never more than once in 4 seconds however many pages ask. A failed read changes nothing: the last answer stays and the page says when it was read. The answer, whose names are the contract and to which fields are only ever added:

```json
{"billed": true,
 "box": {"name": "...", "cpus": 2, "memory_gb": 4, "disk_gb": 80, "price": {"amount": 990, "currency": "eur", "interval": "month"}},
 "extras": [{"kind": "...", "name": "...", "price": {"amount": 300, "currency": "eur", "interval": "month"}}],
 "antler": {"level": 20, "name": "Antler 20", "price": {"amount": 2000, "currency": "eur", "interval": "month"},
            "usage": {"period": {"used_percent": 37}, "five_hours": {"used_percent": 80, "opens_at": "..."}, "week": {"used_percent": 12, "opens_at": "..."}}},
 "links": {"change_size": "<url>", "change_antler": "<url>"}}
```

`billed: false` means no Billing page and no Antler. `antler: null` means no plan. `usage` and its parts may be absent. An extra of a kind the box does not know is shown by its name and price. Prices are in the currency's smallest unit; the page shows euros from cents. A link is passed on only when it is an `http` or `https` address.

**Antler offered as a link.** On a box that is billed and has no plan, `GET /api/v1/ai-services/moose` says `needs_plan: true`, and the app AI picker (the install flow's grid and the app settings screen) lists Antler first, from the catalog's `moose` provider, named "Antler". Picking it opens a small panel instead of an account editor: the owner gets a button that opens `links.change_antler` in a new tab (`get_antler_url`, given to the owner only), anyone else is told to ask the box's owner. While the panel is open the page asks `GET /api/v1/ai-services/moose?refresh=true` every 5 seconds and when the tab gets focus back; that read makes the account when it finds the plan, and the panel then gives way to the normal selected state. Without a plan and without the link the provider is not listed.

**The Billing page** reads `GET /api/v1/billing` (owner only, checked in the brain; Settings, Billing). See `SETTINGS.md`.

**The card's fields.** `GET /api/v1/ai-services/moose` also gives `plan_description` (the optional `antler.description` of the subscription answer, absent when none came; the Billing answer carries it as `antler.description`) and, to the owner only, `change_plan_url` (the answer's `links.change_antler`). Each user account's `used_by` in `GET /api/v1/ai-accounts` is what the card footers read.

**No box-wide switch.** An app uses Antler only because a user picked it for that app, so there is nothing to cancel or turn on for the box: the Settings card lists the apps that use it, each linking to that app's settings page, and `GET /api/v1/ai-services/moose` lists the apps bound to moose that the caller can see, as the app list does (another user's personal app is not named to a member). `PUT /api/v1/ai-services/moose` is gone, and with it the revoke of every key at once, the clearing of every app, the follow-up job and the audit actions `ai.inference.cancel` and `ai.inference.enable` (old rows keep their activity labels). An earlier version stored a cancelled flag (`inference_cancelled`) in `box_meta`; the brain ignores it and sets it to `false` once at start, so no box stays with Antler off (`DECISIONS.md` 2026-12-18, no box-wide Antler switch).

**When an app's key stops working.** The service answers an app's calls with `key_revoked` for a key it revoked, for example on a box restored from a backup after its keys were revoked. The brain cannot see an app's traffic, so it checks: every 10 minutes it asks the gateway for its model list with each app's key, a call that checks the key and the plan the way a request would (a key that works, a plan that is paid and held, the month and the windows with room), and nothing else (it does not use the allowance and is not held back by the request limits). On `key_revoked` it asks for a new key, writes it into the app and restarts it, unless the app already holds another key than the one probed (a save replaced it meanwhile). It does the same on `invalid_api_key` (the gateway does not know the key), but only for a key issued at least 24 hours ago, so a faulty gateway cannot make a new key and restart the app every 10 minutes. A new key that does not reach the app (its values cannot be stored, or its file cannot be rewritten) is revoked, so the next check finds the key revoked and tries again; a save that binds an app to moose does the same when the file cannot be rewritten. Any other error the gateway gives for a key (`billing_inactive`, `invalid_api_key` for a younger key, and so on) is kept with the app's key and shown, in plain words, on the app's settings page; a good answer clears it. The request limits (per minute and at once) show only in real traffic: they reach an app's own error box, not the brain.

**Two answers about the Antler plan.** AI is a plan the box's owner adds to the box, so two more codes exist. `antler_required` (402) is the answer to a key request from a box with no plan, and the gateway's answer to an app whose box lost it. `usage_window_reached` (429) is the gateway's answer to an app while a window of use (`"5h"` or `"week"`) is full: the error object carries `window` and `opens_at` (RFC 3339, UTC), and the answer a `Retry-After` in whole seconds; the brain reads `opens_at`, or, when it is missing, now plus `Retry-After`, and has no time when neither is usable. Neither is a reason to ask for a new key, and a key the box already holds is kept: it works again when the plan comes back. The box shows each where it shows an app's AI state, picked by the code. A key request that is refused reaches the user as the install or save job's message. The app's settings page shows the last error kept with the key: `antler_required` with a link to Settings, Billing (given to the owner only), and `usage_window_reached` with the time it opens again in the viewer's own time zone. The config answer carries `code` and `opens_at` beside `message` for this. The gateway's model list, which the check above uses, answers these two codes as a request would, so the box learns a full window and its reopening time from its own check. A stored window refusal is cleared by the next good answer, and the page stops showing it once its `opens_at` has passed, without waiting for the next check: a page left open hides it at that time and asks the box again. The wording is plain working text, for the owner to settle.

## Tier 2 — OS integrations (v1)

Three integrations targeted for v1. All three have clear demand, established implementations, and bounded scope.

### Tailscale

- Settings → Network → Tailscale.
- Installed as the upstream `tailscale` Debian package. `tailscaled` runs under systemd on the host.
- Moose's UI at `/settings/tailscale` is a thin wrapper over host-agent operations (`tailscale up`, `tailscale status`, etc.).
- User clicks "Sign in"; brain triggers `tailscale up` via host-agent, which prints a one-time auth URL. The dashboard surfaces the URL as a button that opens Tailscale's standard browser auth flow.
- Once joined, the box is on the user's tailnet.
- Apps that declare `permissions.tailscale: true` (manifest perm) are reachable via Tailscale's MagicDNS from any device on the user's tailnet.
- **Coexists with moose's built-in mesh.** Two separate networks. A user might use the moose mesh for "people I share photos with" and personal Tailscale for "all my own machines."
- Tailscale account is between the user and Tailscale Inc. — moose doesn't broker auth.

### Samba / SMB

- Settings → Sharing → Network shares.
- Installed as the upstream `samba` Debian package. `smbd` and `nmbd` run under systemd on the host.
- Exposes two share shapes over SMB so Windows / macOS / Linux clients can mount them as network drives: per-user home (`\\moose\<user>` → `/home/<user>/`) and household-shared (`\\moose\shared` → `/srv/moose/shared/`). See `STORAGE.md` # Cross-device access (SMB).
- Moose's UI at `/settings/shares` lets each user opt in/out of their own SMB share (off-by-account-by-default per `AUTH.md`). Brain edits `/etc/samba/smb.conf` (specifically `valid users` allowlists) and asks host-agent to `systemctl reload smbd`. Credentials are the user's moose password — no per-share password.
- Critical for the "I plug in moose and want it as a NAS for my laptop" use case.

### DLNA / UPnP media streaming

- Settings → Sharing → Media streaming.
- Exposes media in the household `Shared/Photos/` and `Shared/Movies/` folders over DLNA so smart TVs and game consoles can browse and play them.
- Often folded into specific apps (Plex, Jellyfin) but a lightweight built-in option covers the "I just want to play videos on my TV" non-app case.
- May be deprioritized if Jellyfin coverage in the app store is solid at launch; revisit closer to v1.

### What makes something a Tier-2 candidate

- Privileged capabilities required.
- System-wide effect.
- External authentication flow.
- Curated by us — committed to maintenance.
- **Available as a Debian package (or packageable by us as a `.deb`).** If a Tier-2-shaped integration only ships as a Docker container, we either (a) don't support it in v1, or (b) accept a one-off Docker-with-extra-caps path for that specific case. Most viable Tier-2 candidates have first-class Debian packaging from upstream.

We don't accept third-party Tier-2 contributions in v1. Adding a new Tier-2 integration is an OS feature, not an app submission.

---

## Post-v1 candidates

Ideas explicitly out of scope for v1, kept here so we don't lose them. Nothing in this section is committed — each entry would need a separate design pass before becoming a locked decision.

The bar for promotion is the same we apply to new Tier-1 types: (1) 5+ apps would actually use it, (2) sharing creates real benefit beyond convenience (security patching, ops integration, user-visible UX), (3) does not require app upstreams to redesign themselves around moose, (4) bounded API surface.

### Scheduled / deferred jobs

A unified facility for apps to declare periodic or constraint-based background work. Cron-style schedules ("re-index every 24h") and constraint-based dispatch ("run when the box is idle, on AC power") in one shape — Android's `WorkManager` is the model. Apps declare jobs in the manifest; moose arbitrates execution.

Value:
- Single observability surface — Activity view can show *why your box is loud at 3am* (Immich indexing, Paperless OCR'ing). Synology-tier ops visibility.
- Resource arbitration — don't let five apps kick off heavy jobs simultaneously.
- Power-aware — defer expensive jobs when the laptop-in-the-pantry is on battery.

Caveat: apps with framework-embedded schedulers (Sidekiq-cron, APScheduler, etc.) won't fully migrate; moose's scheduler covers what apps choose to declare, not all background work.

### Additional managed data services (Tier-1 catalog growth)

Extend the catalog as concrete app demand justifies. We **host the substrates apps already use** rather than inventing new APIs — same shape as Postgres/Valkey today.

Plausible additions:
- **MongoDB** — common in modern self-hosted apps, but **declined as a managed type, not deferred** (#253, `docs/progress/mongodb-compat-spike.md`, `DECISIONS.md` 2026-06-25). The license-clean engine (FerretDB v2, the redis→valkey substitution for SSPL Mongo) lacks change streams / oplog / replica sets / transactions (blocks Rocket.Chat et al.) and, decisively, enforces no per-database authorization, so the # Per-app isolation contract can't be met on a shared instance; real MongoDB can't be the managed engine either, because moose *serving* the database is the SSPL trigger. There is deliberately no `mongodb`→FerretDB alias (FerretDB is not a drop-in, unlike Valkey for Redis). **Mongo-needing apps bundle their own engine** (the Umbrel/CasaOS pattern, which ships real MongoDB and raises no SSPL obligation when the app uses it internally); curation accepts them per `NEXT.md` # Store catalog curation policy.
- **Kafka, RabbitMQ** — queue/streaming *substrates*, if app demand emerges.

(MariaDB graduated from this list to the v1 catalog alongside MySQL — `DECISIONS.md` 2026-06-09.)

We host queue substrates, not queue libraries. Sidekiq (Ruby), BullMQ (Node), Celery (Python), RQ — these are libraries that run *inside the app's own container*, pointed at a substrate we provide (already-managed Valkey for most; potentially Kafka or RabbitMQ later). Moose does not build or expose a queue API of its own.

### Cross-box services (federated state)

The biggest and most differentiated post-v1 idea. None of the home-server OS competitors have a story here.

User-facing pitch: "your grocery list syncs with your partner's box; your photos sync with your parents' box" — without either app author writing networking code.

The shape is unresolved — three plausible technical models, each implying a different developer experience:

- **Master-master replication** (CouchDB / PouchDB). Each box holds a full DB copy; bidirectional eventually-consistent sync. Mature but dated DX; apps work with conflict-resolution documents.
- **CRDT-as-library** (Automerge, Yjs). No central "server" — apps work with CRDT documents directly, sync is peer-to-peer. Modern DX, arguably better-aligned with the "files are first-class" instinct elsewhere in the spec, but storage story is less mature.
- **Local-first SQLite with sync** (cr-sqlite, Turso embedded replicas). Apps see a normal SQL DB; sync at the storage layer. Most familiar API, youngest ecosystem.

These are not interchangeable; the choice constrains what apps can be built on top. Not locked.

The bigger unresolved piece is **cross-box identity and consent**, which is the load-bearing part of any federation story and likely needs its own design doc (sketch: `FEDERATION.md`) before this gets serious. Components: how a user is named across boxes (box-ID + username? email-shape?), how box-B verifies that box-A's claim of "I'm Alice" is real (tied to the mesh's identity model, or separate?), the consent surface in the dashboard, granularity (per-app? per-document?), and revocation — which is genuinely hard once data has propagated. Each of these is its own design problem.

Why this is post-v1:
- Scope is large across multiple unsettled axes (sync model, identity, consent, revocation).
- No concrete apps demand it in 2026 — the self-hosted ecosystem is single-box-shaped. Risk of building rails for users who don't exist.
- Ecosystem seeding: this only pays off if apps adopt the pattern, which likely requires moose shipping reference apps to demonstrate it.

Locked now: **the moose mesh is the intended transport for future cross-box services.** Whatever we build later rides on the same Headscale/DERP substrate we ship for personal device access, not a separate network plane.

---

## Locked decisions

- **Three-tier model:** managed data services / OS integrations / regular apps.
- **v1 Tier-1 catalog:** Postgres (15, 16), MySQL (8.0, 8.4), MariaDB (10.11, 11.4), and Valkey (8; `redis: "7"` is a compatibility alias for it — moose never runs upstream Redis). Add types only when 3+ store apps justify it.
- **v1 Tier-2 list:** Tailscale, Samba/SMB, DLNA/UPnP (DLNA possibly deprioritized).
- **Shared instances for Tier 1.** One Postgres-15 instance serves many apps; isolation via Postgres roles/DBs.
- **Lazy spinup.** Tier-1 instances start when first needed, shut down with a grace period after the last app using them is uninstalled. *(v1: lazy spinup built; grace-shutdown deferred — services stay running.)*
- **Provisioning via a one-shot client container, not a brain SQL client.** The brain runs the service's own client (`psql` / `mysql` / `mariadb` / `valkey-cli`) in a throwaway `docker run --rm` container joined to the service network to create per-app databases/roles, so the brain itself never joins that network — same principle as probing through Caddy (`DECISIONS.md` 2026-06-15, superseding the original `docker exec` approach which the socket-proxy denies — 2026-06-14). The client connects over TCP to the service's in-network DNS alias (the DSN host); the service container's fixed `container_name` is the brain's readiness-inspect handle.
- **Cross-version migration: auto-migrate** with an automatic pre-migration backup as the rollback safety net. No prompts.
- **Network isolation:** apps reach Tier-1 services only via dedicated Docker networks; no manifest declaration → no network membership → no reachability.
- **Env-var injection:** stable `MOOSE_SERVICE_*` names; app maps them in its compose to whatever it actually expects (per `APP_MANIFEST.md`). Same contract for the rest of the `MOOSE_*` family (`MOOSE_FOLDER_*`, `MOOSE_APP_URL`, `MOOSE_SECRET_*`). **Exception:** user-supplied `config:` (`APP_MANIFEST.md` # D4) is injected **directly under the app's own `app_env` name** with no `MOOSE_*` indirection and no mapping line — the value is the app's native variable, not a moose-owned value the app must adapt to.
- **Generated secrets (`MOOSE_SECRET_*`):** a manifest `secrets:` declaration makes the brain generate a CSPRNG value once at install, persist it, and re-emit it stably across restarts. The only injected variable moose creates rather than reflects. A secret marked `show: true` is owner-visible at `GET /apps/{id}/secrets` (owner-or-admin, surfaced on the app detail page) so a self-auth app's bootstrap token can be per-instance random instead of a published constant (#152); unmarked secrets stay internal. Security hardening is open (`NEXT.md` # App-secret injection hardening).
- **Outgoing mail is BYO (`MOOSE_MAIL_*`), not a moose relay.** Each user adds their own external SMTP accounts; the brain injects the bound provider's credentials per instance and the app dials the provider itself. No smarthost, no queue, no inbound mail in v1; unbound apps get no provider lines (a `mail.env` map still stamps its own vars with the unbound tokens) and must run with email off (`mail: optional: true` is the only admitted shape).
- **Tier 2 is curated, not open.** No third-party Tier-2 in v1.
- **Tier 2 runs as native Debian packages under systemd**, not as Docker containers. The admin UI lives in the moose dashboard at `/settings/<service>/*` — no upstream admin UI is exposed at its own subdomain. Tier 2 updates ride apt. **Planned with the A/B OS image (#486):** every curated Tier-2 package is baked into the OS image, with the run state its own spec gives it (Samba, for one, runs at boot with an empty allowlist, `AUTH.md`), and its updates ride the OS release instead of apt (`BUILD.md` # 1b). Nothing is installed on the host at runtime.

## Open questions

Tracked centrally in [`NEXT.md`](NEXT.md). Resolutions land back here (or in `DECISIONS.md` if they flip a position).
