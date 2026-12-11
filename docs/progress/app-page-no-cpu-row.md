# App page: no CPU row

- **Status:** done
- **Date:** 2026-12-10
- **Specs touched:** `docs/specs/APP_ISOLATION.md`, `docs/specs/APP_STORE.md`

Closes #686. The app page showed a CPU row in its Information panel ("1 core", "2 cores"), from the manifest's `resources.recommended.cpu`. Users read it as a core the app keeps for itself. They added the rows up and decided the box was full. CPU on moose is shared and never capped, so the row gave the wrong idea and nothing the user could act on.

## What was done

- **`web-ui/src/views/AppDetailView.vue`.** The CPU row and its `cpuLabel` are gone. The Memory row stays.
- **`web-ui/src/fit.ts`.** `recommendedCPU` is gone; nothing else used it. `cores` stays, for the too-big alert.
- **`APP_ISOLATION.md` # Resource limits and `APP_STORE.md`.** Both now say the page shows a Memory row only, and why there is no CPU row.

## How it maps to the specs

- `APP_ISOLATION.md` # Resource limits: CPU is time-shared and never tight. The only CPU state is too big (more cores than the box has). That check and its alert ("It requires 4 cores, and this box only has 2 cores.") are unchanged.
- No API or catalog change. `fit.recommended_cpu` stays on the wire, because the too-big alert reads it.

## Known gaps & deviations

- The web UI has no unit tests, so the check is `make check-web` (typecheck and build).

## What's next

Nothing.
