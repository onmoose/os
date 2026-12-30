# App hosting: the build sandbox on the hosted image

- **Status:** done
- **Date:** 2026-12-29
- **Specs touched:** `docs/specs/APP_HOSTING.md`, `docs/specs/NEXT.md`

For #688, after [build-sandbox-spike.md](build-sandbox-spike.md) and [apparmor-on-hosted.md](apparmor-on-hosted.md). Closes step 1 of `APP_HOSTING.md` # The order of the work. This work is on the branch `feat/688-app-hosting` and does not merge into `dev` before the maintainer says so, because the feature does not ship before the rename.

## What was done

- **A test of the sandbox on the real image** (`dev/cloud/build-sandbox/`, `.github/workflows/ci-build-sandbox.yml`). It boots an image that `CI / Cloud image` built, at the size of a real box, and gives it a script over a second disk and a systemd credential. The image itself is not changed.
- **The builder's three files:** the seccomp profile, an AppArmor profile, and the firewall rules.
- **Four real apps** built from their git URLs, and run: Gatus, changedetection.io, Excalidraw and Umami. The results are in `docs/dev/spikes/build-sandbox.md` # On the hosted image.
- **The memory limit changed.** A hard limit of 2 GB kills normal Next.js and static site builds, also with swap. A soft limit of 2 GB, a hard one of 3 GB and 4 GB of swap built both, three times out of three.
- **The id range changed,** so that `nobody` exists in a build.

## Known gaps & deviations

- The image artifact the test boots is kept for 3 days. After that, run `CI / Cloud image` with `publish=false` and set that run's id in the workflow.
- The slice for the memory limits, the AppArmor profile and the firewall rules must be in the OS image or be set up by host-agent. Where they live is not decided.

## What's next

1. Start the control-plane images by digest or image ID.
2. Settle the points in `NEXT.md` # App hosting from a repo, then file the issue for publish from a folder.
