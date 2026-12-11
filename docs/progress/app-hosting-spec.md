# App hosting: the spec

- **Status:** done
- **Date:** 2026-12-10
- **Specs touched:** `docs/specs/APP_HOSTING.md` (new), `docs/specs/APP_MANIFEST.md`, `docs/specs/DECISIONS.md`, `docs/specs/NEXT.md`, `docs/README.md`

Docs only. Writes down the design for hosting a user's own app on a hosted box, from a GitHub repo URL or from a folder an agent wrote on the box.

## What was done

- **`APP_HOSTING.md`.** A new spec for a third door, build from source. The contract is a `Dockerfile` plus an optional `moose.yml`. One pipeline serves both sources: fetch at a commit, a sandboxed build, an image pinned by image ID, then the install and update path that exists. It covers the build sandbox, deploys and deploy on push, private repos through a moose GitHub App, the access mode and a separate app domain, abuse, disk limits, the dashboard screens and the docs for agents.
- **`DECISIONS.md` 2026-12-10.** Why a Dockerfile, why not runtime images of our own, and why a person presses Publish instead of an agent holding a token.
- **`NEXT.md` # App hosting from a repo.** The two decisions that block the build: a separate domain on the Public Suffix List for user apps, and webhooks or polling in v1.
- **`APP_MANIFEST.md`.** The doors list names Door 3 as planned.
- **`docs/README.md`.** The spec map lists `APP_HOSTING.md`.

## Known gaps & deviations

- Nothing is built. The limits in # The build sandbox are starting values, not measured ones.
- The GitHub App and the app domain need work on the control plane side, which this repo does not hold.

## What's next

1. Decide the two items in `NEXT.md` # App hosting from a repo.
2. The first slice: the build sandbox and the build job from a folder on the box, with the build log in the UI.
