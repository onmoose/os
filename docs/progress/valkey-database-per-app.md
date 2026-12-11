# Each app's Valkey data is its own numbered database

- **Status:** done
- **Date:** 2026-12-11
- **Specs touched:** `SERVICE_PROVISIONING.md` (# Catalog, # Implementation status, # Network architecture, # Per-app isolation in shared instances), `APP_MANIFEST.md` (service types), `UPDATES.md` (# Pre-update snapshot), `NEXT.md` (# Managed-service per-app key isolation removed, # Managed-service pub/sub isolation added, # Managed-service lifecycle gaps), `DECISIONS.md` 2026-12-11, `docs/dev/capabilities.yml`

Closes #675. It changes the model of [managed-services-redis.md](managed-services-redis.md) (#159), which gave every app's Valkey user the full keyspace of one shared database 0. Uninstall dropped the user but left its keys, so an app installed again read the old install's keys: on a dev box, a sign-in for a user that only existed in the old install, and old password hashes left on the box.

## What was decided

Two ways were weighed: one numbered Valkey database per app, or one Valkey instance per app. Valkey 8 cannot keep a user inside one database. Valkey 9 can, with the ACL `db=<n>` rule, and a test against `valkey/valkey:9` showed that it refuses `SELECT`, `MOVE`, `COPY … DB`, `FLUSHALL`, `SWAPDB` and scripts that reach another database. The maintainer chose the shared instance on Valkey 9 with a database per app, knowing that 5 catalog apps must pass the number first (below). `DECISIONS.md` 2026-12-11 has the reasons.

## What was done

### `internal/lifecycle/services.go`

- **`normalizeEngine`** maps `redis` 7 and `valkey` 8 to `valkey` 9 (`valkeyEngineVersion`). Manifests keep declaring 8 or 7, so nothing in the catalog changes its `version`.
- **`allocateValkeyDB`** picks the lowest database number from 1 up that no grant (current or retired) on that version holds and that nobody holds in `moveNames`. It holds the number there, so two installs that run at once never get the same one, and neither do two Valkey services of one app (their grants reach the store only after both are provisioned). The user name is held the same way, so two installs of one app that draw the same random suffix never share a Valkey user. The install releases it when it ends, as an update already did.
- **`holdValkeyDBs`**: uninstall holds its grants' numbers in `moveNames` before it deletes the grant rows, and lets go when it ends. Without it, an install could take a number between the delete and the uninstall's `FLUSHDB`, and that flush would wipe the new app's keys. Database 0 is never given out: a client that does not select its number lands there and gets `NOPERM`.
- **`provisionValkeyACL`** first empties the database (`-n <n> FLUSHDB`, as the superuser), then runs `ACL SETUSER <app> on >pw ~* &* +@all -@admin -flushall -swapdb -function|load -function|delete -function|flush -function|restore -client|tracking db=<n>`, then `ACL SAVE`. Functions and client tracking are per instance, not per database, so they are removed: an app could otherwise replace another app's function and run code with its rights, or learn another app's key names. `-flushdb` is gone from the list: `FLUSHDB` only empties the app's own database now, and nocodb runs it at start. The number is the grant's `DBName`, so `writeEnv` puts it in `_NAME` and at the end of the DSN with no change of its own.
- **`dropServiceGrants`** adds `-n <n> FLUSHDB` after `ACL DELUSER` and `ACL SAVE` when the grant has a number. A grant made before #675 has none, and nothing is flushed: its keys sit in database 0 with other apps' keys.
- **`valkeyServiceCompose`** starts Valkey with `--databases 1024`. An empty database costs next to nothing (1.12 MB used with 16, 1024 or 4096 databases).
- **`serviceNetworkNames`** reads the grants, not the manifest. `writeOverride` calls it, so an app on the old valkey 8 instance keeps joining that network after an update, while its manifest now normalizes to 9.

### `internal/lifecycle/servicemove.go`

- **`serviceMoves`** skips a valkey 8 grant when the manifest normalizes to valkey 9. Without this, every installed Valkey app would be refused every update ("moose cannot move it to another version"). Those apps stay where they are.

### Tests

- **Hermetic** (`lifecycle_services_test.go`): the alias and native installs land on valkey 9 with database 1, `FLUSHDB` comes before `ACL SETUSER`, the user has `db=1`, the env has `NAME=1` and a DSN that ends in `:6379/1`; two apps get 1 and 2 on one instance; uninstall drops the user and empties the database, and a reinstall gets the number back; a legacy grant flushes nothing on uninstall; an update keeps a legacy grant on valkey 8 with its network and `.env`; `allocateValkeyDB` holds a number until it is let go, also against the same instance; an app with two Valkey services gets two databases; an install during an uninstall's `FLUSHDB` does not get the number being emptied; a failed `FLUSHDB` fails the install and rolls it back.
- **Live** (`dockerlive_test.go`, real `valkey/valkey:9`): `TestLiveRedisProvisioning` installs a redis-7 app and a valkey-8 app and checks each reads and writes its own database only: `NOPERM` on database 0 and on the other app's number, also after a service restart (the `db=` rule is in the aclfile). `FLUSHDB` empties only the caller's database, and `FLUSHALL` is refused. Uninstall drops the user and leaves 0 keys, and a reinstall gets the same number with an empty database. Run on this machine, passed.
- `make test-nopam`, `make fmt-check` and `make vet` green. The PAM package does not build here (no `libpam0g-dev`), so CI runs the full `make check`.

## Known gaps & deviations

- **5 catalog apps break on a new install until their manifests pass the number.** relaticle, librechat, immich, coolify and trigger-dev read only host, port, user and password, so they stay in database 0 and get `NOPERM`. Laravel apps (relaticle, coolify) also use a second database for the cache by default. The fix is on the catalog side: onmoose/store#418. It should land before this control-plane change ships.
- **Apps installed before #675 keep the old model.** They stay on `moose-svc-valkey-8` in the shared database 0, and their uninstall still leaves their keys there. Reinstalling one moves it to its own database. The old instance keeps running with no app on it until grace-shutdown is built (`NEXT.md` # Managed-service lifecycle gaps). Removing it is also what will delete those keys.
- **Pub/sub channels stay shared.** Valkey keeps them per instance, so one app can read and publish on another app's channels (`NEXT.md` # Managed-service pub/sub isolation).
- **No dump of a Valkey database is built.** The pre-update snapshot still skips Valkey grants.

## What's next

- onmoose/store#418: pass `MOOSE_SERVICE_<NAME>_NAME` in the 5 apps.
- The nocodb entry `redis-flush-at-start` in the catalog-import ledger can move on: `FLUSHDB` is allowed now. Its status is moved by a human (`docs/dev/catalog-import-gaps.md`).
