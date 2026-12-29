# Import a project: the design

- **Status:** done
- **Date:** 2026-12-29
- **Specs touched:** `docs/specs/APP_HOSTING.md`, `docs/specs/DECISIONS.md`, `docs/specs/NEXT.md`

Docs only, for #688, after [publish-from-folder.md](publish-from-folder.md). Designs the second app hosting slice: a user brings a project from a repo URL or a folder, and moose works out how to run it.

## What was done

- **The design** is in `APP_HOSTING.md` # Import a project: the second slice: fetching a repo, the Dockerfile moose writes, databases, settings, data that would be lost, and the dashboard.
- **A trial of the rules** on 38 public repos, by reading their files. All 21 made with an app builder were recognised, and 7 of the 17 made with ChatGPT or a coding agent.
- **Two store apps read as if a user imported them.** Kan needs a Dockerfile from a subfolder, Postgres under its own name, and a login secret, so `moose.yml` got `env`, `dockerfile` and `context`. DocuSeal writes to a folder moose does not keep, so it would lose its data at the next publish.

## Known gaps & deviations

- Nothing is built, and no project of the trial was built or run.
- An app from the first slice that writes outside `/moose/data` still loses that data when it is published again.

## What's next

1. Keep the data an app writes outside its data folder, or say so before it is lost.
2. Settings and databases for built apps, with `moose.yml`.
3. The Dockerfile moose writes, and the rules.
4. The repo URL.
