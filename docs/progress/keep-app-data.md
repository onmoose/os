# Keep the data of a built app

- **Status:** done
- **Date:** 2026-12-29
- **Specs touched:** `docs/specs/APP_HOSTING.md`, `docs/specs/BRAIN_UI_PROTOCOL.md`

Follows [publish-from-folder.md](publish-from-folder.md), and is the first step of [import-project-design.md](import-project-design.md) (#688). A built app kept only `/moose/data`. What it wrote anywhere else was lost at the next publish.

## What was done

- **Each `VOLUME` of the built image is kept** in `<instance dir>/kept/<name>`, mounted as a named volume bound to that folder. Docker copies the image's files and owners into it while it is empty.
- **The paths are remembered** in `built_apps.volumes`, so an image that drops a `VOLUME` line keeps the folder.
- **The pre-update copy has the folders,** so a failed publish and going back restore them. Uninstall removes the volumes by their label.
- **`GET /api/v1/apps/{id}/at-risk`** names the folders where the app wrote what looks like data outside what is kept, from `docker diff`.
- **The app page** shows a warning with those folders, above the publish row.
- **CI:** the `publish` case of `CI / Build sandbox` has an app of its own for this. It passed on the booted hosted image, where Docker runs with the remap: the image's file and the app's own data are there after a second publish, and uninstall leaves no volume.

## How it maps to the specs

`APP_HOSTING.md` # Data that would be lost, items 1 and 4. Items 2 and 3 wait for `moose.yml` and the rules that read a project.

Two things were tried on a laptop with no user-namespace remap. With the folder under `data/`, a container could swap a parent folder for a link, and after a plain restart it saw a folder from outside its own. So the folders are not under `data/`. A named volume bound to a folder gets the image's files, owner and mode, also from an empty image folder.

## Known gaps & deviations

- A `VOLUME` that holds code keeps the first version's code, as in plain Docker. Removing the line does not help, because moose remembers the path. Going back to the version before the line was added does.
- A remembered path that the new image does not have, with an empty folder, is left owned by moose, so the app may not be able to write there.
- The warning is a guess from file names. It misses data in system places outside `WORKDIR`, in a folder named `cache` or `tmp`, and in `.log` files. It can name a folder an app fills only for itself, as Caddy does.
- The look for data runs when the app page opens, so a page that stays open does not learn of new files.

## What's next

1. Settings and databases, with `moose.yml`.
