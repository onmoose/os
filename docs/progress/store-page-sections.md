# Store page: Recently updated, Popular and app covers

- **Status:** done
- **Date:** 2026-12-23
- **Specs touched:** `APP_STORE.md`, `BRAIN_UI_PROTOCOL.md`, `DESIGN.md`

## What was done

After [dashboard-new-design.md](dashboard-new-design.md), which left two Store sections and the covers waiting for catalog data. The box now reads that data and draws it.

- The box models `updated_at` and `cover_url` on an app, `limit` and `apps` on a section, and the section types `updated` and `popular`.
- For an updated section the box picks the apps: those with a date, without the ones it cannot run, newest first, ties by name, then cut to the limit. A popular section keeps the authored order.
- `GET /api/v1/catalog/{id}/cover` proxies and caches a cover like an icon.
- The Store draws Recently updated as cover cards and Popular as app rows, and a card shows the app's cover when there is one.
- The pinned fixture is the publisher's new one.

## How it maps to the specs

`APP_STORE.md` # Landing page: the page is authored in the store and the box derives nothing, except the one section that names no apps. `APP_STORE.md` # Apps this box cannot run: the filter runs before the updated section is cut.

Checked against the store's local catalog with a brain run by hand: the section order and both app lists were as expected. The pictures of the page came from a mock server.

## Known gaps & deviations

- No app has a cover yet, so the cover route was checked in tests only, and the page with covers against the mock.
- Not run on a real box.

## What's next

- Add covers to apps in the store.
