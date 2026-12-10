# Terminal apps: the docs say they shipped

- **Status:** done
- **Date:** 2026-12-10
- **Specs touched:** `docs/specs/TERMINAL_APPS.md`, `docs/specs/NEXT.md`, `docs/README.md`

Follows [terminal-app-flags.md](terminal-app-flags.md) and [dev-app-hosted-only.md](dev-app-hosted-only.md). Docs only. The three flags shipped in `v0.18.0` (control plane `v0.19.0`), and four terminal apps are now in the catalog for hosted boxes. The os docs still called the design a draft with no catalog apps.

## What was done

- **`TERMINAL_APPS.md`.** The banner says the design is built on hosted, and names the four apps in the catalog: Claude Code, OpenCode, Grok Build and Pi (`onmoose/store` #296, #297, #298, #409). # Planned work item 5 is done. # Options considered names Grok Build as the Grok app in the catalog and adds Pi. # Images lists the Grok Build and Pi images as public.
- **`NEXT.md` # Terminal apps.** The entry now keeps only what is open: a login in front of apps on the appliance, and the after-v1 items. The heading stays, so the link from `DECISIONS.md` 2026-11-10 still works.
- **`docs/README.md`.** The spec map no longer says "draft, not built".

## Known gaps & deviations

- Nothing changed in `onmoose/store`. Its docs and the four apps already match the spec: each app sets the three flags and lists `environments: [hosted]`.

## What's next

1. The appliance login in front of apps (`TERMINAL_APPS.md` # Open questions, 6), before terminal apps can ship there.
