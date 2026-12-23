# TERMINAL_APPS.md matches the terminal app page

- **Status:** done
- **Date:** 2026-12-17
- **Specs touched:** docs/specs/TERMINAL_APPS.md

## What was done
Closes #704. `TERMINAL_APPS.md` now describes the project page that the moose-terminal base in onmoose/app-images serves: the login card (status, Get login URL, the paste-code step), launch options offered only when `requires_auth` is met (remote control off by default), project panels with running and saved sessions, the `/status` endpoint, the Session ended page with Close window and Open the terminal, and the app logo. Each app's part is its `/opt/moose-terminal/app.yml`. The spec links to the `app.yml` section of the onmoose/app-images README for the keys instead of copying them.

Removed what the base does not do: a stop button, one session per project, cloning a repository, and a shell after the CLI exits.

## How it maps to the specs
Only `TERMINAL_APPS.md` changes. The terminal app mechanism stays in the base image, as # Options considered already decided.

## Known gaps & deviations
The base still reads Claude Code's transcript format itself, so not every app-specific detail is in `app.yml`. A stop button is tracked in onmoose/app-images#129.

## What's next
- onmoose/app-images#129: a Stop button for running sessions.
- #701: projects as `.moose` folders, which will change how the page lists projects.
