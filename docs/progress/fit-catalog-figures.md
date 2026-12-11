# Fit check: running apps' figures from the catalog

- **Status:** done
- **Date:** 2026-12-10
- **Specs touched:** `docs/specs/APP_ISOLATION.md`, `docs/specs/BRAIN_UI_PROTOCOL.md`

Closes #687, after [app-page-no-cpu-row.md](app-page-no-cpu-row.md). The fit check counted every running app by the memory figure in the manifest saved at install. That copy only changes on an update. On 2026-12-09 the catalog fixed the memory figure of 61 apps with no new version (store #408, for example Claude Code 2G to 320M). Boxes that already ran those apps kept the old figures, so they warned "This app may not fit" when the app did fit. The app being installed already showed its new figure, so the box compared new figures with old ones.

## What was done

- **`internal/lifecycle/fit.go`.** `FitBox` now gets each running app's recommendation from `runningRecommended`. It reads the box's catalog record for the app. When that record has the same version as the instance runs and has a memory figure, its `resources.recommended` is used. Otherwise the saved manifest is used, as before: the app is not in the catalog (or the catalog has not synced), the box runs another version, the app is a custom app, or the record has no memory figure or one that does not parse. The "Running now" list reads the same figures, because it is built from `FitBox`.
- **`internal/lifecycle/lifecycle.go`.** A `catalogDetail` seam, next to `catalogEntry` and `catalogLoad`, set to the catalog's `Detail`. `Detail` reads the synced snapshot in memory, so the check makes no network call.
- **Tests.** `TestFitBox_CatalogFigureForTheSameVersion`: an instance installed at 2G counts as 320M when the catalog has the same version at 320M, and as 2G when the catalog has another version, has no figure, or has no record.
- **Specs.** `APP_ISOLATION.md` # Resource limits and the `fit` paragraph of `BRAIN_UI_PROTOCOL.md` say where a running app's figure comes from.

## How it maps to the specs

- `APP_ISOLATION.md` # Resource limits: the page and the install see the same fit. Both call `FitBox`, so both get the new figures.
- A figure fix now reaches every box on its next catalog sync, with no update, reinstall or version bump.

## Known gaps & deviations

- A catalog record with the same version but no memory figure falls back to the saved manifest, not to "no recommendation". A catalog that stops sending the block would otherwise make every running app count for nothing. The issue did not name this case.
- A catalog figure that does not parse falls back to the saved manifest. No test covers this. Only the remote catalog can send such a figure, because it skips `manifest.Parse`, and the lifecycle tests use the disk catalog, which rejects that manifest before `Detail` returns.
- Tested with the disk catalog in unit tests. Not run against the live catalog service.

## What's next

Nothing.
