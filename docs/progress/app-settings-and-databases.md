# Settings and databases for a built app

- **Status:** done
- **Date:** 2026-12-29
- **Specs touched:** `docs/specs/APP_HOSTING.md`, `docs/specs/BRAIN_UI_PROTOCOL.md`, `docs/specs/DECISIONS.md`

Follows [keep-app-data.md](keep-app-data.md), and is the second step of [import-project-design.md](import-project-design.md) (#688). A built app could not have a database or a setting. This adds both, with an optional `moose.yml` in the project.

## What was done

- **`moose.yml`** has a type and a strict parser of its own (`internal/manifest/project.go`), and `moose manifest lint` checks it.
- **The generated app follows the file:** its name, port, Dockerfile, build folder, `env` and `secrets`. The port order is `moose.yml`, then the one `EXPOSE`, then the port the user typed.
- **The project's files are read through an `os.Root`,** as plain files of at most 1 MB, and never through a link. A symlinked Dockerfile is now refused.
- **Each `data` path is kept** as a `VOLUME` is. An empty kept folder is given to the app's user, so an app can write to a path its image does not have. Tried with containers on a laptop: Docker keeps that owner when the image lacks the path, and takes the image's owner when it has it, also when the image folder is empty.
- **Databases** of `services` are made with the parts store apps use. A first publish that fails drops them. A later publish keeps a database it no longer names, off the network. A renamed one fails the publish. `DATABASE_URL` and `REDIS_URL` are set unless `env` sets them.
- **Settings** the owner types are stored apart from the values that run (`built_settings`), and reach the app with its next publish. `instance_config` holds the running version's values, so the override is written as for a store app. Each deploy keeps its own set, which going back reads. New routes: `GET` and `PUT /api/v1/apps/{id}/settings`.
- **Build values** (`internal/builder/values.go`, `internal/lifecycle/buildvalues.go`): build arguments and BuildKit secrets go through the Docker CLI's environment into the builder, with stand-ins for what moose made. Seen in real builds with the pinned BuildKit image on a laptop: BuildKit writes `ARG` values into its step names, the history keeps them and not a mounted secret, a step that mounts a secret is served from the cache when the secret changes, so a `Dockerfile` with such a mount is always built with `--no-cache`, and a value with several lines arrives as it is.
- **A missing setting stops the publish before the build,** in the state `needs_input`. The deploy and the settings route both say what is missing, so the app page or a step before the first publish can ask.
- **The address can be picked** before the app exists: `GET /api/v1/apps/address` checks a name, and `from-folder` takes a `slug`, checked again where the row is made. A store app's id and preferred slugs are kept off. The catalog listing does not send preferred slugs today, so on a real box only the ids are kept off until the catalog service adds `preferred_slugs` (a change in `onmoose/store`). The box already reads the field.
- **The app page** (`BuiltApp.vue`, `BuiltSettings.vue`): the missing settings with one **Publish** button, and a Settings section to change, remove or add one. A secret can be replaced and is never shown.
- **The address page** (`CustomAppView.vue`): after a folder is picked, one page shows the address, filled in, with the rest of the URL after it, and **Publish**. The box checks the address each time the field is left, and again at Publish.
- **CI:** the `publish` case of `CI / Build sandbox` has an app with a `moose.yml` for this. It passed on the booted hosted image: the database and the data path are kept over a second publish, the secret is in no log and not in the image, and uninstall removes the database.

## How it maps to the specs

`APP_HOSTING.md` # The contract, # Import a project: the second slice (Databases, Settings, The dashboard, Data that would be lost), and # The dashboard in the first slice.

## Known gaps & deviations

- A publish that needs a setting leaves a new app in the state `failed`.
- The catalog listing does not send `preferred_slugs`, so on a real box only a store app's id is kept off.
- A secret reaches a project's own `Dockerfile` only with an `ARG` line or a secret mount of its name.
- A build step that prints a secret shorter than 6 characters, or one it changed, puts it in the log.
- Nobody has tried this with a Valkey app on a real build.

## What's next

1. The `Dockerfile` moose writes, and the rules that find databases and settings.
2. The repo URL.
