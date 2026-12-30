# Publish an app from a folder

- **Status:** done
- **Date:** 2026-12-29
- **Specs touched:** `docs/specs/APP_HOSTING.md`, `docs/specs/BRAIN_HOST_PROTOCOL.md`, `docs/specs/BRAIN_UI_PROTOCOL.md`, `docs/specs/DASHBOARD.md`, `docs/specs/LOGGING.md`, `docs/specs/NEXT.md`

Builds the first app hosting slice (#727, part of #688), as designed in [publish-folder-design.md](publish-folder-design.md). An admin on a hosted box picks a folder with a `Dockerfile`, and moose makes the app, builds it and publishes it. It is off on every box, because `profile.AppDomain` is empty.

## What was done

- **The host side** (`internal/hostagent/buildbox`): three calls that copy the folder, set up the build disk, the swap and the memory slice, and clean up after. A build is refused when the builder's AppArmor profile or its firewall rules are not loaded. `moose-build-sandbox.service` loads both at boot, and `io_uring` is off on the hosted image.
- **The build** (`internal/builder`): rootless BuildKit in a fresh container per build. The image comes out on stdout, and the brain writes a new tar with no names in it for `docker load`.
- **The deploys** (`internal/lifecycle/deploy.go`, tables `built_apps` and `app_deploys`): a queue with one worker, the first publish, Publish again, cancel, and recovery after a restart. Publish again uses `applyGeneration`, the second half of the update path, now shared with store apps.
- **When a version is good:** an app with no `HEALTHCHECK` must answer on its port, asked through Caddy's probe socket.
- **The API and the dashboard:** the routes under `/api/v1/apps/from-folder` and `/api/v1/apps/{id}/deploys`, the choice behind **Custom app**, and the app page with its build log.
- **CI:** a `publish` case in `CI / Build sandbox` does all of it through the API on the booted hosted image.

## How it maps to the specs

`APP_HOSTING.md` # Publish a folder: the first slice, and the decisions of 2026-12-17, 12-28 and 12-29 in `DECISIONS.md`.

**What the `publish` case proves on the hosted image:** a first publish, a second one that adds a `USER` and keeps the data, a version that only listens on localhost and a broken build (the old version stays, with its data), a brain restart in the middle of a build, going back by hand over a change of user, a hostile build step that gets nowhere, and Gatus and Excalidraw built from their own repos and answering.

## Known gaps & deviations

- The test uses the box's own domain as the app domain. A separate one, with its cert and its sign-in, is not built.
- Nothing ran on a real hosted box yet, so real speed and the real network are unknown.
- The limits on bandwidth and builds per hour are not built, and neither is the record of where a build connected. `NEXT.md` # App hosting from a repo has the full list for the launch.
- The dev loop has no memory limit, firewall or remap, so an image that starts as root can fail there and work on a box.

## What's next

1. The app domain: its cert, its acme-dns record and the sign-in on it. The launch needs it.
2. Install from a public repo URL.
3. `moose.yml`.
