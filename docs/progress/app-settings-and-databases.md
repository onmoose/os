# Settings and databases for a built app

- **Status:** in progress
- **Date:** 2026-12-29
- **Specs touched:** `docs/specs/APP_HOSTING.md`

Follows [keep-app-data.md](keep-app-data.md), and is the second step of [import-project-design.md](import-project-design.md) (#688). A built app could not have a database or a setting. This adds both, with an optional `moose.yml` in the project.

## What was done

- **`moose.yml`** has a type and a strict parser of its own (`internal/manifest/project.go`), and `moose manifest lint` checks it.
- **The generated app follows the file:** its name, port, Dockerfile, build folder, `env` and `secrets`. The port order is `moose.yml`, then the one `EXPOSE`, then the port the user typed.
- **The project's files are read through an `os.Root`,** as plain files of at most 1 MB, and never through a link. A symlinked Dockerfile is now refused.
- **Each `data` path is kept** as a `VOLUME` is. An empty kept folder is given to the app's user, so an app can write to a path its image does not have. Tried with containers on a laptop: Docker keeps that owner when the image lacks the path, and takes the image's owner when it has it, also when the image folder is empty.
- **Databases** of `services` are made with the parts store apps use. A first publish that fails drops them. A later publish keeps a database it no longer names, off the network. A renamed one fails the publish. `DATABASE_URL` and `REDIS_URL` are set unless `env` sets them.
- **Settings** the owner types are stored apart from the values that run (`built_settings`), and reach the app with its next publish. `instance_config` holds the running version's values, so the override is written as for a store app. Each deploy keeps its own set, which going back reads. New routes: `GET` and `PUT /api/v1/apps/{id}/settings`.
- **Build values** (`internal/builder/values.go`, `internal/lifecycle/buildvalues.go`): build arguments and BuildKit secrets go through the Docker CLI's environment into the builder, with stand-ins for what moose made. Seen in real builds with the pinned BuildKit image on a laptop: BuildKit writes `ARG` values into its step names, the history keeps them and not a mounted secret, a changed secret is served from the cache without `--no-cache`, and a value with several lines arrives as it is.
- **A missing setting stops the publish before the build,** in the state `needs_input`. The deploy and the settings route both say what is missing, so the app page or a step before the first publish can ask.
- **The address can be picked** before the app exists: `GET /api/v1/apps/address` checks a name, and `from-folder` takes a `slug`, checked again where the row is made. A store app's id and preferred slugs are kept off. The catalog listing does not send preferred slugs today, so on a real box only the ids are kept off until the catalog service adds `preferred_slugs` (a change in `onmoose/store`). The box already reads the field.
