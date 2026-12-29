# Publish a folder: the design

- **Status:** done
- **Date:** 2026-12-29
- **Specs touched:** `docs/specs/APP_HOSTING.md`, `docs/specs/DECISIONS.md`, `docs/specs/NEXT.md`

Docs only, for #688, after [control-plane-image-pins.md](control-plane-image-pins.md). Settles the points the build had to define before the first slice.

## What was done

- **The design** is in `APP_HOSTING.md` # Publish a folder: the first slice: the host-agent calls, the disk, the build, the deploys, the app it makes, the health check, Publish again, the dashboard and the tests.
- **The flow.** Picking a folder makes the app and publishes it at once. Everything after that is on the app page.
- **A trial of the image stream** on a laptop (Docker 28, no remap), with a small nginx site. BuildKit writes the image to stdout with the names last. Docker loads a tar with only the blobs and our own manifest, under the ID we expect, and compose runs it by that ID.
- **Two facts from the code.** The socket proxy closes a stream that is quiet for 10 minutes, so the builder writes a line every minute. A snapshot restore gives files their old owners back, so a built app can change its image user and still roll back.

## Known gaps & deviations

- Nothing is built.
- The image stream was not tried on the hosted image, with the remap and the socket proxy in between.

## What's next

1. Build the first slice.
2. The app domain: its cert, its acme-dns record and the sign-in on it. The launch needs it.
