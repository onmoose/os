# Settings and databases for a built app

- **Status:** in progress
- **Date:** 2026-12-29
- **Specs touched:** `docs/specs/APP_HOSTING.md`

Follows [keep-app-data.md](keep-app-data.md), and is the second step of [import-project-design.md](import-project-design.md) (#688). A built app could not have a database or a setting. This adds both, with an optional `moose.yml` in the project.

## What was done

- **`moose.yml`** has a type and a strict parser of its own (`internal/manifest/project.go`), and `moose manifest lint` checks it.
- **The generated app follows the file:** its name, port, Dockerfile, build folder, `env` and `secrets`. The port order is `moose.yml`, then the one `EXPOSE`, then the port the user typed.
- **The project's files are read through an `os.Root`,** as plain files of at most 1 MB, and never through a link. A symlinked Dockerfile is now refused.
