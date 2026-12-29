# The control plane starts by image ID

- **Status:** done
- **Date:** 2026-12-29
- **Specs touched:** `docs/specs/CONTROL_PLANE.md`, `docs/specs/APP_HOSTING.md`, `docs/specs/NEXT.md`

For #688, after [build-sandbox-hosted.md](build-sandbox-hosted.md). On the branch `feat/688-app-hosting`.

A hosted box started Caddy, and a new box also the brain, the UI and the socket proxy, from a local tag. `docker load` moves a tag to whatever image a tar names, so an image a build made could take the place of one of them.

## What was done

- **host-agent pins the images** (`internal/hostagent/brainlaunch/pins.go`). At every start, before it launches anything, it replaces each local tag with the image's ID. It looks the ID up once and keeps it in `image-pins.json` beside the ledger, so a tag that moves later changes nothing. `moose-ui` is pinned in the staged compose. The rules are in `CONTROL_PLANE.md` # Locked: control-plane images start by ID or digest.
- **The updater uses the same Caddy.** It runs the control-plane compose from the host-agent process, so host-agent puts the pinned Caddy image in its own environment too.
- **`ImagePresent` inspects the image.** `docker images -q` prints nothing for an image ID.
- **A boot check** (`cloud-assertions.sh` step 5f): all four containers were started from an ID or a digest.
- **The attack is a test** (`dev/cloud/build-sandbox/guest.sh`, the `probe` case). It loads a built image that takes the Caddy tag, removes Caddy and the brain, and restarts host-agent. Before this change Caddy came back as the built image (`CI / Build sandbox` run 52413391070). After it, Caddy and the brain came back as themselves (run 52415675239).
- **CI.** The full boot list passed on both firmwares (`CI / Cloud image` run 52413390874, `publish=false`), with the control-plane update, the OS update and both reverts in it. `make check` passes.

## Known gaps & deviations

- **Managed databases start by tag** (`postgres:16`). The names are taken out of a built image before it loads, and that is the only wall for them today. In `NEXT.md` # App hosting from a repo.
- **A box that exists already** gets the pins with its next OS update. Its brain container keeps the Caddy tag in its environment until a control-plane update makes a new one. So the release that ships app hosting must require a host-agent with the pins (`minimum_host_agent`). This move was not tested on an older box.
- The Updates page shows the UI image as an ID on a box that never had a control-plane update.

## What's next

1. Settle the points in `NEXT.md` # App hosting from a repo, then file the issue for publish from a folder.
2. Pin the managed database images.
