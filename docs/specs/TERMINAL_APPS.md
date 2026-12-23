# moose terminal apps

> **Built on hosted.** Working spec for running terminal-based apps (AI coding agents such as Claude Code, Codex CLI, Grok CLI and OpenCode) as moose apps that open in a browser tab. Captures a design discussion held on 2026-10-06, with its open questions answered on 2026-11-10 (`DECISIONS.md` 2026-11-10). Built so far: the folders the user chooses (#657, #658, #659), the folder source pins (#604) and the three manifest flags of # Security and access (#660), the `moose-terminal` base image (`ghcr.io/onmoose/moose-terminal`, onmoose/app-images#47) and the Claude Code image (`ghcr.io/onmoose/claude-code`, onmoose/app-images#48). Four terminal apps are in the catalog for hosted boxes, from `v0.18.0` (control plane `v0.19.0`): Claude Code, OpenCode, Grok Build and Pi (`onmoose/store` #296, #297, #298, #409). The appliance is still out of scope (# Open questions, 6). The folder part is specced in the docs that own it (#655). Companion to `APP_MANIFEST.md` (folders, needs), `STORAGE.md` (use-case folders), `DASHBOARD.md` (install flow, Integrations), `SERVICE_PROVISIONING.md` (per-user accounts), `ENVIRONMENT.md` (hosted forward-auth, per-app access mode) and `APP_ISOLATION.md` (the sandbox these apps run in).

## Goal

A user can install a terminal app (for example Claude Code) from the catalog, open it in a new browser tab, pick a project folder, and work with the agent in a real terminal. The agent works on the user's own files, can use git with the user's own accounts, and keeps running when the tab closes.

**Scope for now: the hosted profile only.** The appliance is out of scope. On the appliance there is no forward-auth in front of apps, so an app at `<slug>.local` is reachable by anyone on the LAN. A terminal app there would be an open shell. That must be solved before terminal apps ship on the appliance.

## What this is not

This is **not** a host shell. `SETTINGS.md` says moose ships no web terminal, and `NEXT.md` # Web terminal in the dashboard keeps a root-capable host shell as a separate, unsolved design. A terminal app runs inside its own app container, with the normal sandbox (`cap_drop: [ALL]`, userns remap, runs as a UID, no host access). It sees only the folders the user gave it. So it does not conflict with "SSH is rescue-only".

## Options considered

| Option | What it is | Verdict |
|---|---|---|
| A | Each app is a catalog app whose image runs ttyd + tmux + the CLI. | **Chosen, as a shared base image** (below). |
| B | A manifest field (`terminal: { command: ... }`) and moose injects the wrapper. | Not now. The base image is B's design delivered as an image. Move to B only if we need something an image cannot do. |
| C | Use each tool's own web UI. | **Chosen where an official one exists** (OpenCode: `opencode web`). Community web UIs for Codex or Claude (codexapp, codex-pocket, CloudCLI) are not used: third-party, change often, ours to maintain. |
| D | A web terminal in the dashboard (host shell). | Rejected for this. Root on the host, conflicts with "SSH is rescue-only", needs the unsolved root-PTY design. |

**The UI and the image are separate rules.** The UI: an app with a good official web UI uses it. The image: a terminal app always runs on an image of ours, built on the `moose-terminal` base, even when it has its own UI. Upstream's own image for a CLI is the CLI alone, so it has no git and no language runtime. The app needs git and the project's runtimes to work, and a box gives the app nothing outside its own image.

What each tool offers today (October 2026):

- **OpenCode:** `opencode web`, a full web UI (file tree, diffs, sessions), with a password option (`OPENCODE_SERVER_PASSWORD`). MIT.
- **Codex CLI:** `codex app-server` speaks JSON-RPC over WebSocket. Only community web UIs sit on top of it. Apache-2.0. Uses the base image.
- **Claude Code:** no official local web UI. Its "Remote Control" (`claude --remote-control`) lets the user steer a session on the box from another device, through Anthropic's servers. It needs the claude.ai subscription login, so it is a launch option of the project page, off by default (# Opening the app). Proprietary license (see # Images). Uses the base image.
- **Grok:** the common `grok-cli` is a community tool (MIT); xAI's own is "Grok Build" (Apache-2.0), which is the one in the catalog. No web UI. Uses the base image.
- **Pi:** an open-source coding agent (MIT). No web UI. Uses the base image.

## Folders, chosen by the user

Specced in #655 for every app, not only terminal apps. The owners are `APP_MANIFEST.md` # `folders` (the manifest), `APP_ISOLATION.md` # User content (the limit), `STORAGE.md` (`Projects`, folders made through moose) and `DASHBOARD.md` (# Folder chooser, # Changing folders after install). In short:

- **The manifest names the folder, the user chooses where it points.** `folders:` keeps its `- folder:` entries. The name is what the app sees (`/moose/projects`, `MOOSE_FOLDER_PROJECTS`), and the folder of the same name is the suggestion. `default:` suggests a subfolder, and `optional: true` lets the user skip it. `scope` is gone.
- **"Required" means "point this at some folder"**, not "this exact folder". An empty new folder is fine.
- **Extra folders.** `extra_folders: write` lets the user add any number of further folders, at `/moose/extra/<Name>`. Terminal apps declare it, so the user can give an agent their folder of Markdown notes.
- **The limit.** A personal folder is in the user's own home, never the home itself, under a use-case folder or a folder made through moose, with no dot level and no symlink. moose never makes a folder named `bin` or starting with a dot. The limit protects the user from an app (an agent with `~/.ssh` has the user's keys, and on hosted the owner's shell is root), not from themselves.
- **`Projects`** is the seventh folder name, the suggestion for terminal apps, made the first time an app asks for it.
- **Changing folders after install** is on the app's settings page. It recreates the container, which ends running terminal sessions, and the page warns about that.

A terminal app's manifest:

```yaml
permissions:
  folders:
    - folder: projects
      mode: write
  extra_folders: write
```

## Git integration (after v1)

**Not in v1** (`DECISIONS.md` 2026-11-10). The agent works on the box, so it is useful with local git alone: commits, branches and history all work. A user who wants to push runs `gh auth login` in the terminal. `gh` shows its own device code, and keeps the login in the app's home folder, which survives restarts. `git` and `gh` are in the base image for this. What the integration would add is one place to manage accounts and a faster setup. The sketch below is kept for when it is built. If it is, the `onmoose` org owns the moose GitHub App, and its public client id ships in the brain.

A new section **Settings → Integrations → Git**, next to AI services and Email, following the same pattern: a grid of providers, each asking only what it needs.

- **GitHub:**
  - **Connect with GitHub** (recommended): device flow (the user types a short code at github.com/login/device) through a **moose GitHub App**, so the user chooses which repos moose can reach. Device flow needs no callback URL and no client secret on the box.
  - **Use a token:** paste a fine-grained personal access token, with short steps for making one.
- **GitLab:** a token first (GitLab.com or self-hosted, server URL prefilled and editable). OAuth later.
- **Codeberg, Gitea, Forgejo:** server URL plus a token.
- **Other:** server URL plus username and token, for any HTTPS git host.
- Each account carries the commit name and email (editable).

**Ownership.** An account belongs to the user who added it, exactly like email accounts (`SERVICE_PROVISIONING.md` # BYO outgoing mail). Not shared with other users. Each account lists the apps that use it. Revoke in one place and every app loses it.

**How an app gets it.**

- The manifest declares a git need (working name `git: true`), like it declares AI or mail needs. The install flow shows a git step listing the user's saved accounts.
- An app can bind several accounts, one per host (GitHub and GitLab both).
- The brain gives the container a read-only credentials file, a git config that points git's credential helper at it, `GH_TOKEN` for the `gh` CLI, and `user.name` / `user.email`. So `git push` and `gh pr create` work with no login in the terminal.
- **Token refresh.** GitHub App user tokens expire after 8 hours and come with a refresh token. The brain refreshes them and rewrites the credentials file while the app runs. Git's credential helper reads the file on each use, so no restart is needed.
- **At rest** tokens are plaintext in SQLite, like email passwords today. Accepted for v1; covered by `NEXT.md` # App-secret injection hardening.

**Risk, stated plainly.** An agent holding the token can push anything the token allows. Choosing repos per GitHub App account is the real limit.

## Why git (and other tools) live in the image, not the OS

- A container's filesystem is its image. It cannot see host programs unless they are bind-mounted.
- Bind-mounting the host's git does not work in practice: git needs the host's shared libraries (glibc, libcurl, OpenSSL, PCRE), so you would mount half of the host's `/usr/lib` into the app. That ends the isolation, couples apps to the host's versions, and A/B OS updates would change tools under running apps. `DECISIONS.md` turned down the same idea for the Docker CLI in the brain (option c, "the brain image would couple to the host's Docker version").
- It is not wasteful. Docker stores a shared layer once. Every CLI app builds `FROM moose-terminal`, so git, ripgrep and Node are stored and downloaded once per box (git plus its libraries is roughly 20 to 40 MB), however many terminal apps are installed. Apps that do not need git never carry it.

## The `moose-terminal` base image

One image that every CLI app builds on. It is built and published in `onmoose/app-images`, with the CLI images on top of it (`DECISIONS.md` 2026-11-10). That repo already probes every image under moose's sandbox, signs it, and lets Renovate bump it weekly, which a CLI that releases every week needs. Two of its rules change first: a folder may hold our own source (the project page and the start script), and an upstream may be an npm package or a binary release, not only a git commit. A CLI app is then a small Dockerfile: `FROM moose-terminal`, install the CLI, set the command.

**Contents:**

- ttyd (serves xterm.js and connects it to a command over WebSocket), tmux (sessions survive a closed tab).
- git, `gh`, ripgrep, curl, Node, Python.
- `mise`, so the agent or user can install other languages (Go, Rust, ...) into the persisted home without root. There is no `apt`: no root and `cap_drop: [ALL]`.
- The project page and start script (below).

### Opening the app (decided)

Opening the app opens **a new tab at `<slug>.<box>/`**. That page is a **simple HTML page served by the base image**, not the dashboard. It runs next to tmux, so it can see running sessions. It shows the app's logo in place of its name when the image has one (`logo.svg` or `logo.png` in `/opt/moose-terminal/`).

**What each app declares.** Everything the page knows about one app comes from a file in its image, `/opt/moose-terminal/app.yml`: how to check the login, how to log in, where its saved conversations are, and which launch options it has. The base reads it at start. Almost everything app-specific lives there; the one exception is Claude Code's transcript format (its folder naming and its command wrappers), which the base still reads itself. The keys are listed in the `app.yml` section of the `onmoose/app-images` README ([`app.yml`](https://github.com/onmoose/app-images#appyml)), which is the reference. This spec does not copy them. An image with no `app.yml` still works: the page then has no login card and no launch options.

**The page has three parts, top to bottom:**

- **The login card**, when the app declares an auth status command.
  - It shows whether the CLI is logged in and how: "Logged in with claude.ai", "Using an API key", or "Not logged in".
  - **Get login URL** runs the app's login command in a pseudo-terminal (a fake terminal, because most CLIs print their login URL only when a terminal is attached) and shows the URL, and a one-time code when the CLI prints one. The user finishes in their own browser.
  - Some logins end with the browser showing a code. The page then shows a field to **paste the code** back, and types it at the CLI's prompt. The page shows "Signing in..." while the CLI checks it.
  - When the user is logged in with the account method (not an API key), the button becomes **Disconnect**, if the app declares a logout command. A user with an API key can still start the account login.
  - A login that is not finished after 10 minutes is dropped, and the button comes back.
- **Projects**, one panel for each project. A project is a folder the user adds with **Add project** (a folder picker over `projects/`, with New folder), or one of the extra folders. A panel has:
  - An **Open terminal** link, which starts a new session in that folder.
  - The project's sessions, newest first: the running ones (marked "Running", and "Remote" for a remote one), then the saved conversations of the CLI that no running session holds. Opening a saved conversation resumes it in the CLI. This is read from the CLI's own files, so a conversation started in the terminal shows up too.
  - **New session**. With launch options, it opens a small form with one toggle for each option and a Start button. With none, it is one button.
- **Add project**, at the bottom.

**Launch options.** An option is a toggle that adds a flag to the CLI's command, for example `--remote-control` for Claude Code. **Every toggle is off by default.** Remote control is not on unless the user turns it on: moose is closed by default, and some of these services keep the transcript on the vendor's servers while a session is connected. An option is offered only when the login meets its `requires_auth`. Claude Code's remote control needs the `claude.ai` subscription login, so with an API key (for example one the brain injected) the toggle is hidden. A start that asks for an option that is not available fails with an error, and never starts a session without it. The page only sends option ids. The flags come from `app.yml`, so a request cannot add a flag. An option can also name a `prepare` command that runs before the start (for example to answer the CLI's first-run questions, or to get a pairing code), and mark itself `remote`. A remote session is started in the background, with no new tab, and the page shows the pairing code the `prepare` command printed.

**The `/status` endpoint.** The page polls `GET /status` every 3 seconds, only when the app declares auth or launch options. It returns the login state (`loggedIn` and `method`) and, while a login is running, its state, URL and code. The page updates the login card and shows or hides the launch toggles from it, so a toggle appears as soon as the login meets its `requires_auth`.

**URL contract:**

| Path | What it does |
|---|---|
| `/` | The project page. |
| `/status` | The login state and the running login, as JSON (above). |
| `/logo` | The app's logo, when the image has one. |
| `/p/<folder>/<path>` | The terminal, in that folder. With no query, it starts a new session. `?t=<session>` joins a running session. `?s=<conversation id>` resumes a saved conversation, or joins it when it is already running. |
| `/browse`, and form posts to `/folders`, `/projects`, `/start`, `/login`, `/login-code`, `/logout` | What the page's own buttons use. Every POST must come from the app's own page (a same-origin check), so a form on another website cannot post to them. A link to `/p/<folder>/<path>` is different: opening it does start a session, the same as the user opening that terminal. ttyd's WebSocket also checks the origin, so only the app's own page can attach. The app sits behind the box login, and only its owner can open it (# Security and access). |

The start script checks every path itself: it must be inside a mounted folder (`/moose/projects` or `/moose/extra/<Name>`), with no `..` and no symlink that leads out. The URL is never trusted.

**Sessions:**

- **A project can have several sessions.** Each is its own tmux session, so it survives a closed tab, and each is its own conversation of the CLI. Two tabs on the same session show the same terminal.
- Closing a tab leaves the agent running. Reopening the session's link reattaches. A session link can be bookmarked while the session runs.
- When the CLI exits (an exit key, `/exit`, a crash), its session ends. There is no shell left behind it.
- **There is no stop button.** The user ends a session by quitting the CLI, and a session also ends when the container restarts.
- **No cap on sessions in v1.** Each agent uses roughly 200 to 400 MB, but sessions run only when the user starts one, and the box already warns on RAM pressure (#597). A later change can refuse a new session when `MemAvailable` in `/proc/meminfo` is low; it needs no brain work.

**The terminal page:** a "Projects" link back, and a key bar for Esc, Ctrl, Tab and arrows on phones.

**Session ended.** When the CLI exits, the terminal page is replaced by a **Session ended** page. It has two buttons. **Close window** closes the tab, and when the browser refuses (a tab that was not opened by a link), a note says the user can close it by hand and links back to the projects. **Open the terminal** starts a plain shell in the same folder, which the panel lists as "Terminal". This is the only way to get a shell, so a shell never appears by surprise. A tab that only lost its network, or was detached, does not show this page: it reconnects.

**Not built:** cloning a repository from the page. The user runs `git clone` (or `gh repo clone`) in the terminal, with the login they made there. **Later:** "Open with <app>" on folders in the dashboard's Files page (`FILES.md`), as a plain link to `<slug>.<box>/p/<folder>/<path>`.

## The agent CLIs

- **Logging in to the AI (decided: both).** If the user binds an account from the existing **AI services** integration at install, the brain injects the key (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, ...) and no login is needed. Without one, the user logs in with the **login card** on the project page (# Opening the app), or with the CLI's own login in the terminal. Both cover subscriptions (Claude Pro/Max, ChatGPT plans). The AI step is optional.
- **The CLI's home folder** (`~/.claude`, `~/.codex`: logins, settings, history) lives in the instance state dir. It survives restarts and is deleted on uninstall. Project files never live there.
- **Updates (decided: catalog releases).** Self-update is turned off. New CLI versions ship as catalog releases, so versions are pinned and update notes show in the dashboard. `onmoose/app-images`'s weekly Renovate bumps rebuild the images, and the catalog picks up the new digest.
- **Previewing a dev server** the agent starts (`npm run dev` on port 3000): needed, parked for v2. It needs per-port routes (for example `3000-claude.<box>`) through Caddy and forward-auth.

## Security and access

A terminal app's manifest sets three flags, built in #660 (`APP_MANIFEST.md` # B, # E2, `DECISIONS.md` 2026-11-12):

```yaml
personal_only: true
hosted_only: true
access:
  owner_only: true
```

- **Personal-only** (`personal_only`). Terminal apps cannot be installed as household instances: git ownership (a repo and the agent must have the same owner, or git refuses with "dubious ownership") and per-person credentials both need it. A personal instance runs as the owner's UID. The install offers "Just for me" only, and the brain refuses a household install.
- **Hosted only** (`hosted_only`). The brain refuses a terminal app on the appliance (# Open questions, 6). The catalog lists it for `hosted` only, so the appliance store does not show it.
- **v1: access locked to "Only me"** (`access.owner_only`). On hosted, a public terminal app is an open shell on the internet with the user's API key and git token. The brain refuses to make it public, and its route is gated whatever the instance row says. The app page shows no Access toggle.
- **v2: sharing a session.** The user wants to share a session on purpose. Planned shape: a share link with a unique, unguessable URL that does not contain the project name, scoped to one session, and revocable. Not designed yet.
- **CI proof.** The hosted `access` boot proves a WebSocket works through forward-auth (a `101` and an echo frame for the owner, the login for anyone else) and that only the forward-auth cookie is stripped from the upgrade request. It uses whoami's WebSocket echo in place of ttyd, and a `termwho` fixture with the three flags (`docs/dev/hosted-boot-proof.md`).

## Images: public or private

**Recommendation: public**, on the same reasoning as the brain and UI images (`BUILD.md` # 6): there is nothing secret in them, every secret is per-box and injected at runtime, and a private registry would put a pull credential on every box.

- **`moose-terminal` base image:** public. Only open-source tools (ttyd MIT, tmux ISC, git GPL-2.0 from Debian packages with their sources available).
- **Codex, OpenCode, Grok Build and Pi images:** public. Their licenses (Apache-2.0, MIT, Apache-2.0, MIT) allow redistribution.
- **Claude Code: installed on the box, not baked in** (decided 2026-11-10). Its license is "© Anthropic PBC. All rights reserved." Anthropic's legal page allows "preinstalling or running Claude Code in your products or services (e.g. in hosted sandboxes or other agent infrastructure)" under its Commercial Terms, which moose accepts for the hosted service, on these conditions: the binary is not modified, no built-in login method is removed or disabled, each user signs in with their own API key or Claude plan, and we never pay for or resell their usage. Both logins above qualify. The Claude Code app image holds only the base image and a pinned version number. On every start, the start script compares the version saved in the persisted home with the image's pinned version, and when they differ (or nothing is installed yet) it installs that exact version with Anthropic's native installer (`install.sh` with the version; npm is deprecated) into the persisted home, with `DISABLE_UPDATES=1`. So a catalog update, which ships a new image with a new pin, also updates the CLI, and a rollback puts the old one back, which Anthropic documents for distributors who ship their own versions. So no image we publish contains Anthropic's binary, the catalog still pins the version, and the user's box downloads it from Anthropic. We may say the app "runs Claude Code"; using Anthropic's logo as the catalog icon needs their written permission, so the icon is plain until then.

## Open questions

Answered on 2026-11-10 (`DECISIONS.md` 2026-11-10):

1. **Where the image is built:** `onmoose/app-images` (# The `moose-terminal` base image).
2. **Claude Code redistribution:** installed on the box at start, at the version the image pins, under Anthropic's Commercial Terms (# Images).
3. **Session cap:** none in v1 (# Sessions).
4. **Manifest field names:** the folder keys are in `APP_MANIFEST.md` # `folders` (#655). The locked access mode, personal-only and hosted-only keys are named in their own PR (# Planned work, item 4).
5. **The moose GitHub App:** owned by the `onmoose` org, if the Git integration is built after v1.

Still open:

6. **Appliance:** a login (forward-auth or another) in front of apps, before terminal apps can ship there. Until then the brain refuses them on the appliance.

## Planned work (proposed order)

1. **Spec: folders the user chooses** (#655, this change). Code, as separate issues in this order:
   1. #657: the manifest and admission changes (`optional`, `extra_folders`, `projects`, `scope` ignored), the new folder elections on install, and the wider `prepare-folder` check.
   2. #658: the folder chooser: host-agent's folder list op, `GET /api/v1/me/folders`, the component, and the install's folder step.
   3. #659: changing folders after install: `PUT /api/v1/apps/{id}/folders` and the app page's Folders section. Done: `docs/progress/folder-change.md`.
2. **Fix #604** (a folder source swapped for a symlink between two starts). Done: folder source pins, `docs/progress/folder-source-pins.md`.
3. **`moose-terminal` base image** in `onmoose/app-images` (onmoose/app-images#46): the two rule changes there first, then ttyd, tmux, tools, the project page, the start script, the key bar. Done: onmoose/app-images#47.
4. **Locked access mode, personal-only, hosted-only** for terminal apps (#660) (manifest keys, brain refusals, the store hiding them where they cannot run, the `access` boot proving the WebSocket through forward-auth). Done: `docs/progress/terminal-app-flags.md`.
5. **First apps:** Claude Code and OpenCode, both on the base image. OpenCode runs its own web UI (`opencode web`) on an image of ours on the base image (`ghcr.io/onmoose/opencode`). Both images are built (onmoose/app-images#48, onmoose/app-images#49). Done: both are in the catalog for hosted (`onmoose/store` #296, #297), with Grok Build (#298) and Pi (#409) next to them.
6. **Later:** the Git integration, "Open with" in Files, dev-server previews, session sharing, a free-memory check before a new session, the appliance.

## Sources

- ttyd: https://github.com/tsl0922/ttyd
- Web terminal comparison: https://www.pistack.xyz/posts/self-hosted-terminal-sharing-tmate-ttyd-wetty-2026/
- OpenCode web: https://opencode.ai/docs/web/
- Codex app server: https://developers.openai.com/codex/app-server.md
- Claude Code Remote Control: https://simonwillison.net/2026/Feb/25/claude-code-remote-control/
- Claude Code license status: https://fast.io/resources/claude-code-open-source-status-guide/
- grok-cli: https://www.superagent.sh/open-source/grok-cli
- Zellij web client (an alternative to ttyd + tmux): https://zellij.dev/documentation/web-client
