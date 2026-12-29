# Settings and databases for a built app

- **Status:** in progress
- **Date:** 2026-12-29
- **Specs touched:** `docs/specs/APP_HOSTING.md`

Follows [keep-app-data.md](keep-app-data.md), and is the second step of [import-project-design.md](import-project-design.md) (#688). A built app could not have a database or a setting. This adds both, with an optional `moose.yml` in the project.

## What was done

- **`moose.yml`** has a type and a strict parser of its own (`internal/manifest/project.go`), and `moose manifest lint` checks it.
