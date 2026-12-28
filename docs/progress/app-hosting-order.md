# App hosting: the order of the work

- **Status:** done
- **Date:** 2026-12-28
- **Specs touched:** `docs/specs/APP_HOSTING.md`, `docs/specs/DECISIONS.md`, `docs/specs/NEXT.md`

Docs only, for #688. Follows [app-hosting-decisions.md](app-hosting-decisions.md), and settles the order of the slices it left open.

## What was done

- **The order.** The build sandbox spike, then publish from a folder, a public repo URL, `moose.yml`, redeploy and deploy on push, and private repos. There is one path, the `Dockerfile`, for static sites too (`APP_HOSTING.md` # The order of the work).
- **The domain.** Every built app is on the app domain from its first deploy, Only me too. The domain is bought with the product's new name, and the feature does not ship before that.
- **The builder stays on the box.** A VM for each build was turned down, and gVisor is optional.
- **Image names.** The spec now says that a hosted box starts some control-plane images by a local tag, and that this must change before the first build ships.
- **Private repos.** The token call uses the signed requests a box already makes for moose's AI.
- **The dashboard.** Publishing takes a copy, and **Publish a folder** is in Settings → Installed apps.

## Known gaps & deviations

- Nothing is built, and the sandbox is not tested yet.

## What's next

1. The spike on the build sandbox, in a local VM first, then on the hosted OS image in CI.
2. Start the control-plane images by digest or image ID.
3. Settle the points in `NEXT.md` # App hosting from a repo, then file the issue for publish from a folder.
