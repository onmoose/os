# moose writes the Dockerfile

- **Status:** done
- **Date:** 2026-12-30
- **Specs touched:** `docs/specs/APP_HOSTING.md`, `docs/specs/DECISIONS.md`

Follows [app-settings-and-databases.md](app-settings-and-databases.md), and is the first half of the third step of [import-project-design.md](import-project-design.md) (#688). A project with no `Dockerfile` could not be published. Now moose works out what it is and writes one.

## What was done

- **`internal/recipe`** reads the copy of a project and picks a rule: Django, Flask, FastAPI, a server made by nitro or TanStack Start, Next.js or a `start` script, Vite or Create React App, or plain web pages. A project in one subfolder is found too.
- **The Dockerfile** goes into the copy as `.moose-build/Dockerfile`, with an ignore file, and never into the user's folder. A `Dockerfile` in the project still wins.
- **No text of the project is in it.** Versions come from a list, and module and setting names are checked. A folder or link of the project under moose's name is removed first.
- **A secret setting is a mount** in the steps that need it, so it is not in the image's history.
- **Messages** do not speak of a Dockerfile when the project has none. When the app is silent on the port moose picked, the app page asks for the port.

## How it maps to the specs

`APP_HOSTING.md` # No Dockerfile, without the question about the start command.

**Real projects, on a laptop, with no rights and a normal user.** Draft files built 26 of 28 public repos. Of the two others, one got a rule and one needs settings. Then files written by this code built 12 projects. 11 of them answered: two Lovable apps with nitro and an older one without, a Vite site, two Next.js apps (one with Prisma and Postgres), an Express app with Prisma, two Flask apps, a Django app with Postgres, and a plain page. The twelfth, another Django app, builds since the change to Python 3.12, and cannot run because its code names a database elsewhere that is gone.

**On the booted hosted image,** the new `projects` case of `CI / Build sandbox` publishes seven of these projects at a fixed commit through the API, with moose's own builder. All seven went live, answered, and did not run as root. The slowest, Next.js with Prisma, took 227 seconds on a box with 2 CPUs and 4 GB.

## Known gaps & deviations

- FastAPI, yarn, Nuxt, Create React App and `pyproject.toml` were not built with the files this code writes.
- A Python project whose pages need a build with Node is refused.
- A Django project always starts from the settings module that `manage.py` names, also when a setting names another one.
- A project that needs settings during its build fails until the rules for settings are there.
- A project whose start moose cannot tell fails with a message, and the owner cannot say it yet.
- A publish with a secret setting runs every step again, so it is slower.

## What's next

1. The rules that find databases and settings.
2. The question about the start command.
