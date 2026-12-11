# Release notes name no private repos

- **Status:** done
- **Date:** 2026-12-11
- **Specs touched:** none (`docs/dev/contributing.md` only)

The notes for `v0.19.0` and `control-plane-v0.20.0` named an issue in `onmoose/store`, which is a private repo. The Release page is public, and the notes are the release PR's body, so a private issue number ended up on a public page. The notes were edited by hand to remove it.

## What was done

- **`docs/dev/contributing.md` # Release model.** The paragraph that says the release PR's body becomes the Release notes now also says that body never names or links to a private repo, its issues or its PRs, such as `onmoose/store` or the control plane.

## How it maps to the specs

- No spec change. `AGENTS.md` already keeps the private control plane out of this repo's code and issues. This applies the same rule to the public Release page.

## Known gaps & deviations

- Nothing checks it. `release.yml` copies the PR body as it is.

## What's next

Nothing.
