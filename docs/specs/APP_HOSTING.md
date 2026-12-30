# moose app hosting: your own apps, from a repo or a folder

> **Partly built.** The first slice, # Publish a folder, is built (#727) and off on every box until the app domain is set. The rest is a draft. Working spec for letting a user host their own app on a hosted box: from a GitHub repo URL, or from a folder an agent wrote on the box. Hosted profile only. Captures a design discussion held on 2026-12-10 (`DECISIONS.md` 2026-12-10). The two blocking decisions, the app domain and how private repos are reached, were made on 2026-12-17, with the build sandbox's security design (`DECISIONS.md` 2026-12-17). The order of the work, and that nothing ships before the product's rename, were settled on 2026-12-28 (`DECISIONS.md` 2026-12-28). What is still open is in `NEXT.md` # App hosting from a repo. Companion to `APP_MANIFEST.md` (the schema `moose.yml` is a subset of), `APP_LIFECYCLE.md` (the install, update and rollback path a built app joins), `APP_ISOLATION.md` (the sandbox it runs in), `ENVIRONMENT.md` (hosted access modes and certs), `TERMINAL_APPS.md` (the agents that write apps on the box) and `DASHBOARD.md` (Door 2, which this sits next to).

## Goal

A developer pastes a GitHub repo URL into the dashboard. moose builds the app and hosts it at `<slug>.<box>`, and one click makes it public. When they push a new commit, the box builds it again and swaps it in. The app's data survives every deploy.

The same works from a folder on the box. A user asks Claude Code, in a terminal app, for a small presentation or a travel itinerary site with a small database. The agent writes the code in `Projects/<app>/`, and the user presses **Publish**.

Most developers already keep their code on GitHub and only want moose as the place it runs. Agents make small personal apps much more common. The box already has the parts: Caddy routing, certs, the sandbox, managed databases, logs, updates and rollback. What is missing is the step from source code to a running app, and docs an agent can find.

## What this is not

- **Not compose.** The user writes one `Dockerfile`. Door 2 stays the way to run a ready-made compose with registry images.
- **Not a new sandbox.** A built app runs under exactly the sandbox every app has (`APP_ISOLATION.md`). The build is new, and it gets a sandbox of its own (# The build sandbox).
- **Not a CI service.** No test runs, no build matrix, no artefacts. moose builds the image it will run, and nothing else.
- **Not the appliance.** Hosted only. The appliance has no login in front of apps and no public exposure in v1.

## The door

This is a third door next to the two in `APP_MANIFEST.md` # one model, two doors: **build from source**. Like Door 2, the brain makes the manifest itself, here from the `Dockerfile` and `moose.yml`, and the result is an ordinary instance. All three doors meet at the same install core in `internal/lifecycle`.

Like Door 2, it is **admin-only**. On hosted the owner is an admin, so the owner always has it.

There are two sources, and only the fetch step differs between them:

- **A repo URL.** A public repo needs no login. A private repo needs the moose GitHub App (# Private repos). The user picks a branch, and the repo's default branch is the suggestion.
- **A folder on the box.** A folder the user owns, inside the folder limit (`APP_ISOLATION.md` # User content). This is how an agent in a terminal app publishes. The agent does not install anything itself: it writes the files, and the user presses **Publish** in the dashboard. This needs no API token and gives an agent no new path to the brain.

## The contract: a Dockerfile and a moose.yml

The repo (or folder) holds a `Dockerfile` at its root, or where `moose.yml` says. When there is none, moose writes one for the common kinds of project (# Import a project # No Dockerfile). A Dockerfile that is there always wins.

**What moose reads from the Dockerfile**, so that a simple app needs no `moose.yml`:

- the port from `EXPOSE`, read from the built image, so an `EXPOSE` in the base image counts too (asked for when there is none, or more than one);
- the health check from `HEALTHCHECK`, if there is one;
- the name and slug from the repo name or the folder name.

**`moose.yml` is optional.** It uses the words of the manifest schema (`APP_MANIFEST.md`), parsed by `internal/manifest`, and `moose manifest lint` checks it. The brain turns the Dockerfile and `moose.yml` into a full manifest and a compose file, the same way Door 2 makes its synthetic manifest. A sample with every field:

```yaml
moose: 1                   # the version of this format
name: Trip planner
port: 3000                 # overrides EXPOSE
dockerfile: apps/web/Dockerfile   # default: Dockerfile
context: .                 # the folder the build sees; default: the root
data: /app/data            # where the app keeps its files, one path or a list; default /moose/data
services:
  db: postgres             # postgres, mysql, mariadb or redis, as in APP_MANIFEST.md # D
secrets: [auth]            # moose makes the value once, as in APP_MANIFEST.md # D2
env:                       # what the app gets, under the names it expects
  POSTGRES_URL: ${MOOSE_SERVICE_DB_DSN}
  AUTH_SECRET: ${MOOSE_SECRET_AUTH}
  BASE_URL: ${MOOSE_APP_URL}
  LOG_LEVEL: info
config:                    # values only the user knows, as in APP_MANIFEST.md # D4
  - app_env: MAPS_API_KEY
    title: Maps API key
    secret: true
```

`dockerfile` and `context` are two fields, because a repo with several parts often keeps its Dockerfile in one folder and builds from the root. `access.public_paths` comes with Public, and `mount_source` with hot reload. Both are refused until then.

**The file is read strictly,** because the project is not trusted. A key moose does not know, a YAML alias, a second document or a file over 1 MB is a failed publish with a plain message. moose reads `moose.yml` and the Dockerfile only as regular files inside the copy of the project, never through a link.

- A **database** names only its engine: at most one of `postgres`, `mysql` and `mariadb`, and one `redis`. moose makes postgres 18, mysql 8.4, mariadb 11.4 and redis on Valkey, and an app keeps the version its database was made with.
- An **`env`** value can name `${MOOSE_APP_URL}`, `${MOOSE_DATA_DIR}`, `${MOOSE_INSTANCE_ID}`, and the variables of the app's own `secrets` and `services`. Any other `${...}` fails the publish. A `$` on its own is plain text. A name that starts with `MOOSE_`, or a system name such as `PATH` or `HOSTNAME`, cannot be set.
- A **`config`** entry needs a value unless it has a `default` or says `required: false`. Its name is in capital letters. There is one kind for now, plain text.

Rules:

- **Data survives.** The instance's `data/` folder is bound at `/moose/data` (or at `data:`), and every deploy keeps it. An SQLite file there just works.
- **Secrets never live in the repo.** Values come from `config:` and the app page, and the brain injects them at run time only, as for any app.
- **`moose.yml` cannot ask for more than Door 2 can.** No capabilities, no `privileged`, no host paths, no published ports. The admission rules (`APP_LIFECYCLE.md` # admission policy) run on the compose the brain makes.
- **A folder source may mount itself.** For hot reload, a folder source can set `mount_source: /app`, and the brain binds the source folder there read-only. A repo source cannot: its code is in the image.

## The pipeline

1. **Fetch.** Clone the repo at the branch head, shallow, into a build folder, and record the commit SHA. For a folder source, copy the folder. Either way the build gets a fixed snapshot, so the build does not change while it runs, and later edits in the folder do not go live until the user presses **Publish** again.
2. **Build.** Run the build in the build sandbox, and stream the log to the dashboard.
3. **Pin.** Load the image the builder exported, and pin it by its image ID. The brain ignores every name inside the builder's image tar and sets the tag itself, `moose-build/<instance_id>:<commit>`, by image ID (# The build sandbox # The image tar is untrusted). A local build has no registry digest, so the pin and rollback code (`APP_LIFECYCLE.md` # image digest pinning) must learn to pin by image ID for this door.
4. **Install or update.** The first deploy is an install. Every later deploy is an update through the path that exists (`APP_LIFECYCLE.md` # update + rollback): snapshot, swap, health wait, and roll back on failure. The one-generation rollback button works as it does for other apps.

**moose picks the app's sandbox tier by itself, from the built image** (`DECISIONS.md` 2026-12-29). An image that names a normal user to run as (`USER`) runs in the strict sandbox. An image that names none, or names root, gets the caps tier (`APP_ISOLATION.md` # User-namespace tiers), because images such as nginx change file owners when they start. The user is never asked. moose does not try the strict sandbox first, because a failed first start can leave half-written data. The author docs tell agents to set a `USER`.

`build:` in a compose file stays refused. The brain runs the build itself, in a place it controls, and the app never sees the builder.

## Publish a folder: the first slice

> **Agreed on 2026-12-29** (`DECISIONS.md` 2026-12-29), and built (#727). It is off on every box until the app domain is set.

An admin on a hosted box picks a folder with a `Dockerfile`. moose makes the app at once, opens its page, and builds and publishes it with no other step. Only the admin can open the app. They change the files and press **Publish again** on the same page, and the new version takes over with the app's data kept. Publish again is in this slice, because an app nobody can change is not useful.

**Not in this slice:** `moose.yml`, `mount_source`, managed databases, repos, Public, and the app domain itself (# The app domain setting).

### Who does what

The brain runs the build, through the socket proxy, as it runs everything else in Docker. host-agent does only what needs the host: reading a home folder, and the build's disk, swap and memory limits.

| Part | Where it lives |
|---|---|
| The AppArmor profile, the firewall rules and `kernel.io_uring_disabled=2` | Files in the hosted OS image. One unit, `moose-build-sandbox.service`, loads the profile and the rules at boot, before Docker. (`apparmor.service` is masked on the image, so it cannot do this.) |
| The memory slice, the swap file, the disk for the build | host-agent makes them for each build, because their sizes depend on the box |
| The seccomp profile and the digest of the BuildKit image | In the brain. The Docker CLI reads the seccomp file on its own side, so it never has to be on the host |
| The queue, the log, cleaning the tar, the deploys | The brain |

host-agent refuses to start a build when the AppArmor profile or the firewall table is not loaded. A build never runs with a layer missing.

### The host-agent calls

Three narrow calls, hosted build only:

- **Copy a folder** (`POST /v1/builds/copy`: build id, username, path in the home). host-agent walks the folder with the walk the folder pins use, which never follows a symlink out of it, and copies it to `/var/lib/moose/build/src/<build id>/`, owned by the builder's user. Symlinks are copied as symlinks. Sockets, pipes and devices are left out. It counts while it copies, and stops and removes the copy when the folder is over 1 GB or 200,000 files. Hidden files are copied too, `.dockerignore` works as usual, and nothing in the folder is changed.
- **Start** (`POST /v1/builds/start`: build id, user id). Checks the sandbox and the free space, mounts the build disk, turns the swap on and sets the slice's limits.
- **Finish** (`POST /v1/builds/finish`: build id). Says if the kernel killed the build for memory, unmounts the disk, turns the swap off and deletes the swap file.

The brain calls finish after every build, and at its own start for a build a restart cut off. Start cleans up first too. A host-agent that restarts lets a running build go on. The brain deletes the copy when the build ends.

### Disk

- **The build disk** is one file, `/var/lib/moose/build/state.img`, with a 10 GB filesystem inside. It is sparse, so it takes only what it uses, and it is mounted only while a build runs. It is the cache too. BuildKit cleans it down to 5 GB. When a build fails because the build disk is full, the brain empties it and builds once more.
- **The swap file** takes 4 GB, and only during a build.
- **A build needs free space for all of it:** the 4 GB of swap, the part of the 10 GB not used yet, and 2 GB for the new image. That is 16 GB for the first build on a box, and less later. With less, the build does not start and the message says how much to free. This is checked first because a full disk stops every app on the box. While the build runs, the brain also looks at the free space every second, and stops the build when less than 1 GB is left.
- **An image over 4 GB is refused** while it is being read.

### The build

One container per build, with the settings in `docs/dev/spikes/build-sandbox.md`, plus these:

- **The image comes out on stdout, never as a file.** The brain reads the tar as a stream and writes a new one straight into `docker load`. Tested on the hosted image, with the remap and the socket proxy in between: BuildKit puts the names last in the tar, and Docker loads a tar with only the blobs and our own manifest, under the same image ID. The brain checks that the ID it computed is the ID Docker loaded.
- **`--log-driver none`.** Docker would otherwise write the whole image into the journal.
- **A heartbeat.** The socket proxy closes a stream that is quiet for 10 minutes. The builder writes an empty line to its log every minute, so a long quiet step does not lose the build.
- **The firewall also drops all IPv6** from the builder. The tested rules only named IPv4 ranges.
- **Time limit and cancel.** The brain removes the builder after 20 minutes, or when the user presses **Cancel**.

### Deploys

One row per publish, in a new table `app_deploys`: the app id, a number that counts up per app, the source (user, folder), who pressed Publish, the state, the failure kind and message, the image ID, the digests of the base images, and the times. The app's row in `instances` is made when the folder is picked, before the first build, so the app page, the image tag and the log have a home from the start.

- **States:** `copying`, `waiting`, `building`, `starting`, then `live`, `failed`, `cancelled`, `needs_input` (# Import a project # The dashboard) or `replaced` (a newer publish of the same app took its place in the queue).
- **The copy is made when Publish is pressed,** also for a publish that has to wait. The user gets the files as they were at that moment.
- **The queue is the table.** One worker in the brain takes the oldest waiting row. When a restart cuts a build off, the brain removes the old builder and builds that row once more from its copy. A second cut fails it with a plain message.
- **Logs** are files, `/var/lib/moose/state/builds/<app id>/<number>.log`, at most 2 MB each (the start and the end are kept). The last 5 deploys of an app keep their row and their log. The live log uses the stream format the app logs have.
- **Endpoints,** all admin-only and only for the admin's own apps: `POST /api/v1/apps/from-folder` (makes the app and starts its first publish), `POST /api/v1/apps/{id}/deploys` (publish again), `GET /api/v1/apps/{id}/deploys`, `GET /api/v1/apps/{id}/deploys/{number}/log` (stream), `POST /api/v1/apps/{id}/deploys/{number}/cancel`.
- **Audit:** `app.publish` with the folder and the deploy number, on success and on failure, and `app.publish_cancel`.

### The app it makes

- **A generated manifest and compose,** as Door 2 has: one service, `app`, the port, `./data` bound at `/moose/data`, the image's `VOLUME` folders (# Data that would be lost), internet on, personal to the admin who published it. They pass the same admission rules.
- **A new column, `instances.source`,** says `built`, and a new table, `built_apps`, has the folder and the port. The update check, the nightly updates and the catalog lookups skip a built app by it. The version of the app is its deploy number.
- **Names.** The name is the folder's name, and nobody is asked for it. The app id is a little of that name and a random part, and `manifest_id` is `built-<app id>`, so two folders with one name never mix, and no built app is taken for a store app. The slug follows the rule every app has (`DASHBOARD.md` # instance naming).
- **The port** is the only TCP port in the built image. With none or several, the deploy fails and the app page asks for the port. The brain keeps the answer for later deploys, until an image says its port itself. A `port` in `moose.yml` wins over both, so the order is `moose.yml`, then a single `EXPOSE`, then the answer. When the app does not answer on the port the user gave, the page asks again, with that port filled in. The next try is fast, because the build is cached.
- **The tier** is picked from the built image (# The pipeline): the image tier for a normal `USER`, the caps tier for root or none.
- **The pin.** The compose override names the image by its ID (`image: sha256:…`), which no tag can move. The stored pin is the same ID, so there is no registry name to pull from.
- **A missing image** is not pulled and not rebuilt. The app does not start, and the app page says: "The files of this app's version are missing on this box. Publish it again." The data is not touched.

### When is a new version good?

An image with a `HEALTHCHECK` is waited for as today. Without one, "the container runs" is not enough, because an app that listens on the wrong port also runs. So the app must also answer on its port. The brain asks through Caddy's probe socket (`HEALTH.md`), which reaches the app without the login, while visitors still see the splash page. Any answer from the app counts, also a 404. The wait is 120 seconds.

- **A first publish that fails keeps the app,** in the state `failed`, with nothing running. Its page shows the message, the build log and the last lines the app wrote, and **Publish again** is the way to try again. Until its first good version an app is not on the home screen, has no route and no Start button, and the startup and health checks skip it. **Uninstall** removes it.
- **A later publish that does not start** puts the old version and its data back, as for any app.

### Publish again

The build runs while the old version keeps serving. Then the update path that exists takes over from the point where a store app has pulled its images: keep the old version, stop, copy the data, swap, wait, and go back on failure. `Update` is split there, so both doors share the second half. The app is offline from the stop to the first good answer.

Three things differ from a store app:

- **It works on a stopped or failed app too.** A developer often publishes to fix a broken app. When the new version is good the app runs; when it is not, the app goes back to how it was.
- **The image's user may change.** A store app refuses this. Here a developer adds a `USER` line one day, and "uninstall and lose your data" is no answer. The brain gives the data folder to the new user after it copied the data. A rollback restores the old owners with the copy.
- **Only the newest data copy is kept.** Store apps keep each copy for 7 days, and an app published 20 times a day would fill the disk.

### The dashboard

- **One door.** The **Custom app** link at the bottom of Settings → Installed apps stays the only link. On a hosted box with app hosting on, it first asks what to add: a folder, or a compose file as today. A repo becomes a third choice later.
- **Picking a folder leads to one page with the app's address and a Publish button** (`DECISIONS.md` 2026-12-29). The address is a field, filled in from the folder's name, with `.<box>.<app domain>` after it, and the user can change it. When they leave the field, the page checks that it is free. **Publish** makes the app, opens its page and starts the build. (`GET /api/v1/apps/address`, and `slug` on `from-folder`.)
- **The address** is lowercase letters, numbers and single dashes, at most 40 characters, never `--` (the owner suffix uses it). It cannot be a reserved name, one another app has, or the id or a preferred slug of a store app, so a user's app never takes the address the store app would get. With no catalog loaded, only that last check is skipped. The catalog listing does not carry preferred slugs today, so only the ids are kept off. The address is checked again where the app's row is made, because it can be taken in between. Changing the address of an app that is there is not decided.
- **The app page has everything else,** at `/settings/apps/<id>` like any app. While a deploy runs it shows the step and **Cancel**. After that it shows the version, the folder, **Publish again**, the rollback button that exists, and Uninstall. The build log is technical, so it is a closed row at the bottom, next to the app's logs, and opens by itself only after a failure. After a failure it also shows the plain message. There is no Public switch yet.
- **No automatic publish in this slice.** Changed files go live when the user presses **Publish again**. A switch for it can come later (# Later).

The messages have a kind each: no `Dockerfile`, the folder is too big, not enough disk space, a build step failed, out of memory, out of time, moose does not know the port, the app does not answer on its port, the app stopped right after it started, and the build was cut off.

### The app domain setting

The app domain is one value for all boxes, `profile.AppDomain`, and it is empty until the domain is bought. **While it is empty, app hosting is off:** the endpoints answer 404 and the link is not shown. So a release cannot ship it by accident. host-agent can pass a value for tests (`MOOSE_APP_DOMAIN`), as it does for the catalog address.

Tests set it to the box's own domain, where the cert and the login already work. A different domain needs the second cert, its acme-dns record on the control plane, and the sign-in step (# Public URLs and the app domain). That is a slice of its own, and app hosting cannot launch without it.

### How it is tested

- Go tests for the queue, the tar rewrite (hostile tars included), the pins, the restart cases and Publish again.
- `CI / Build sandbox` has a `publish` case that takes the real path (`dev/cloud/build-sandbox/publish.sh`): publish Gatus and Excalidraw from a folder through the API, open them, publish a change and check the data, publish a broken version and check that the old one is back, restart the brain in the middle of a build, and go back to the earlier version by hand.
- The hostile step and the hostile tar stay in that run.

## Import a project: the second slice

> **Agreed on 2026-12-29** (`DECISIONS.md` 2026-12-29). Partly built: data that would be lost, `moose.yml` with its databases and settings, and the `Dockerfile` moose writes. The rules that find databases and settings, the question about the start command and the repo URL are not built. It is for people whose code came from a tool such as Lovable or ChatGPT, or from an agent on the box. They do not know what a Dockerfile is, and most of their projects have none.

The user pastes the URL of a public repo, or picks a folder. moose reads the project, works out how to run it, and publishes it. It asks only for what it cannot find.

### What moose fills in, and who else can

`moose.yml` is the one place that says what an app needs. Three hands can write it, and the rest of the pipeline does not know which one did:

1. **The project itself,** when the repo or folder has the file.
2. **moose's rules** (below), which make the same thing in memory from the project's files, again at each publish. They are plain code: free, instant, and the same answer each time.
3. **The OS-wide agent,** when it exists. It handles the projects the rules do not.

A field in the project's own `moose.yml` wins over a rule. What the user typed (a setting, the port, the start command) wins over both, and is kept with the app, never written into the project.

**The rules stay few.** A rule must work for many projects, never for one repo. A new one is added when many imports fail in the same way.

### Fetching a repo

- **A container of its own does the clone,** on the build network, with the same firewall, no extra rights and no mounts. It clones the default branch, shallow and without submodules, and writes the files (without `.git`) as a tar to its output. The brain unpacks that into the build's source folder, with the limits a folder copy has (1 GB, 200,000 files), and records the commit.
- **Why not BuildKit's own git support:** the brain must read the files before the build, and a private repo's token must later reach the clone and never the builder.
- **HTTPS only,** and an address with a name or password in it is refused.
- **Publish again** fetches the newest commit of the same branch.
- The brain reads project files only through an `os.Root`, and only files up to 1 MB, because a repo is not trusted. The rules only read. They run nothing from the project.

### No Dockerfile

moose picks the first row that fits, and writes the Dockerfile next to the copy, never into the user's folder:

| The project has | moose runs it as |
|---|---|
| `requirements.txt` or `pyproject.toml` with Django, Flask or FastAPI | Python, with that framework's production server |
| `package.json` with TanStack Start, Nuxt or nitro, and no `start` script | Build, then the server the build made: `.output/server`, or `dist/server` through `srvx`. Lovable makes these since 2026 |
| `package.json` with Next.js, or with a `start` script | Node: install, `build` when there is one, then `start` |
| `package.json` with Vite or Create React App, and no server | Build, then nginx, which sends unknown paths to `index.html` |
| `index.html` | nginx. Dot files, `moose.yml` and Dockerfiles stay out of the image |

- **Built** (`internal/recipe`), except the question about the start command. moose writes it as `.moose-build/Dockerfile` in the copy, with an ignore file next to it: the project's own `.dockerignore`, and then `node_modules`, `.git` and what earlier builds left. No text of the project goes into it, only names and numbers that are checked first.
- The package manager comes from `packageManager`, then from the lock file (pnpm, yarn, npm, bun, in that order, because many projects have several). The Node and Python versions come from the project when it names one or a range, else Node 24 and Python 3.12. Python 3.13 is newer, but many projects pin packages with no ready-made build for it. A Python package that must be compiled gets the compiler only when the plain install fails.
- A `start` script that only runs a tool for writing the app (`vite`, `react-scripts start`) does not count.
- Every value of the build is there from the install on, because Prisma can need the database's address already then. A secret is a mount, never a build argument. `NODE_ENV` stays out of the build, or the install would leave out what the build needs.
- **The port** is the one moose picks (3000 for Node, 8000 for Python), or a `-p` in the `start` script. The owner's answer wins over `moose.yml`, and that wins over the rules. When the app is silent on that port, the app page asks for the right one.
- **Django** gets a small settings file around its own. Most projects accept only `localhost`, so every visitor would get an error. The file allows the app's address, serves the static files, and puts an SQLite file and uploads in the data folder. The ones the project brings are copied there first, once. The migrations run before each start.
- The app gets `PORT` and `HOST=0.0.0.0`, and the Dockerfile has a `USER` that is not root, so the app runs in the strict sandbox.
- With Prisma migrations in the project, they run before each start.
- **A project in one subfolder** is used from there.
- **A Node or Python project that fits no row** makes the app page ask: "How do you start this app?", with the hint "The command you use on your computer, such as npm start or python app.py." The answer is kept. Not built yet: today the publish fails with a message.
- **Anything else** fails with a plain message. That includes a project with a separate frontend and backend, because each one joins the two in its own way, and a Python project whose pages need a build with Node.

### Databases

moose looks for a database in this order: a compose file, `.env.example`, the Prisma schema, then the libraries the project uses. **A compose file is only read, never run.** It gives the databases, the names the app uses for them, and the folders it keeps.

- When it is clear that the app needs Postgres, MySQL, MariaDB or Redis, moose makes one without asking. The app page shows it.
- The app gets the address as `DATABASE_URL`, or `REDIS_URL` for Redis (Valkey), and also under any other name the project uses for it.
- A library alone is not always clear: a project can hold one it never uses. It counts only when the code also reads `DATABASE_URL` or `REDIS_URL`. Nobody is asked if the app needs a database (`DECISIONS.md` 2026-12-30).
- **Supabase and Firebase stay where they are.** They are outside services, and the app keeps using them with the user's own keys.
- A database is made at the first publish that needs it, and is never removed by a later publish. A version that leaves it out of `moose.yml` is taken off it, with the data kept, and it is connected again when the same name comes back. Another name for the same engine, or another engine under the same name, fails the publish, because the app would start with an empty database.
- **Going back by hand past the version that added a database removes that database,** with its data. It is what going back does with all newer data. A publish that fails also drops only the database it added itself.

### Settings

- **What moose asks for:** each name in `.env.example` with no real value (empty, or a placeholder such as `your-key-here`), and each `config:` entry.
- **What a rule found can stay empty,** because an `.env.example` often lists many optional names. moose asks once, with the text "This app may need these settings. Leave empty the ones you don't have.", and a name that is new later is asked once too. A required `config:` entry of `moose.yml` must have a value.
- **An app that uses Supabase and has no `.env.example`** is asked for the names with `SUPABASE` in them that its code reads. Such a project does not build without them.
- **What it does not ask for:** a name with a real value, which is passed on as it is; the database's address; a few well-known names for the app's own address, which get `MOOSE_APP_URL`; and a few well-known names for a login secret (`AUTH_SECRET`, `NEXTAUTH_SECRET`, `SESSION_SECRET`, `JWT_SECRET`), which moose generates once. These are exact names, so a Stripe or Google secret is still asked for.
- **They reach the build too, all of them,** with the values of `env`, the defaults of `config` and `MOOSE_APP_URL`. Many projects build the values into their pages, or refuse to build without them. A secret one is a BuildKit secret, with the setting's name as its id, so it is not saved in the image. Other values are build arguments. A project's own `Dockerfile` gets a secret one as a build argument too when it has an `ARG` line with that name, because it asked for it that way. Its value is then in the image's history, and the image never leaves the box. So a secret reaches a project's own `Dockerfile` only with such a line or with `RUN --mount=type=secret,id=NAME,env=NAME`.
- **A value is not in the arguments of any process outside the builder.** The brain gives it to the Docker CLI in the CLI's environment, under a name with a prefix, so a setting called `PATH` cannot change the builder. The script in the builder container passes it on to `buildctl`.
- **The build log shows `***` for a secret of 6 characters or more,** also in the last lines the app wrote. BuildKit puts the values of build arguments into the names of its steps, and a step can print a secret it was given.
- **A `Dockerfile` that mounts a secret is always built with no cache** (`--no-cache`). BuildKit does not look at the secret's value, and the apps of one user share the cache, so a step could come back with an old secret or with one of another app.
- **What moose made itself stays out.** The address of a database and a generated secret are stand-ins of the same shape in the build (the host is `db.invalid` or `redis.invalid`), and only the running app gets the real ones.
- They reach the running app as a store app's settings do (`APP_MANIFEST.md` # D4), and a secret can be replaced and not read. What the user typed is kept apart from what runs, so it takes effect with the next publish. One publish has one set of values, the ones there are when its build starts, and going back by hand brings the earlier version's values with it.

### Data that would be lost

Only the app's data folder and the folders below are kept from one version to the next. An app that writes anywhere else looks fine and loses that data at the next publish. The first slice as built on 2026-12-29 kept only the data folder, so it lost this data. That is why this part is fixed first.

**Built:**

- **Each `VOLUME` of the built image is kept.** Each path has its own folder, `<instance dir>/kept/<name>`, where `<name>` is made from the path and a hash of it. It is not inside `data/`: the app can write there, so it could put a link where the folder was, and Docker follows that link each time the container starts. That link could point anywhere on the box.
- **The folder is mounted as a named volume bound to it,** written in the brain's override. A plain bind would hide the image's files and leave the folder with the wrong owner. With the volume, Docker copies the image's files and owners into the folder while it is empty.
- **moose remembers the paths** (`built_apps.volumes`). A later image with no `VOLUME` line still gets the folder. A path is added only when its version is good. Going back by hand forgets the paths that the undone version added, together with their files.
- **The copy of the data has them,** so a version that fails and going back both restore them. A version with another `USER` gets these folders with the data folder. Uninstall removes the folders and the volumes.
- **Each path in `data:` of `moose.yml` is kept the same way.** A path the image does not have is given to the app's user while it is empty, so the app can write there. For a path the image has, Docker sets the image's own owner and files.
- **Not every path counts.** `/`, `/moose/data`, and `/proc`, `/sys`, `/dev`, `/run`, `/tmp`, `/var/run` and `/var/tmp` are left out. A publish fails with a plain message when a path holds `:`, `$` or a control character, or when the app has more than 10.
- **A later version cannot name a new folder inside one that is kept.** It would be mounted over the files that are there and hide them, so the publish fails with a plain message.
- **A `VOLUME` that holds the app's code keeps the first version's code,** as in plain Docker. moose cannot tell code from data there: some apps have their data in their `WORKDIR`.
- **moose looks at what the running app changed outside them** (`docker diff`), and returns the folders that look like data: `GET /api/v1/apps/{id}/at-risk`, at most 5. The app page warns about them above the publish row. It leaves out system places (except inside the image's `WORKDIR`), caches, logs and other temporary files. It is a guess. It misses data in those places, and it can name a folder that an app only fills for itself.

**Not built yet:**

- A compose file's folders count the same, when moose reads one. This waits for the rules that read a project.
- SQLite with no path of its own, which is put in the data folder when the project reads its path from `DATABASE_URL`.

### The dashboard

- **Custom app** gets a third choice: a repo URL. One field, then moose makes the app and opens its page, as for a folder.
- **When something is missing,** the deploy stops before the build in the state `needs_input`, with the names it needs. That is each `config` entry that is required and has no value from the user or from `env`. It is looked at when **Publish** is pressed, so the answer comes at once, and again when the build starts. The app page lists the missing settings with empty fields and one **Publish** button. A folder app gets the same.
- **A Settings row on the app page** shows the settings the user filled in, and lets them change, remove or add one. It does not show what moose sets itself, or a setting that has a value in the project. Adding one by that name overrides it. A change takes effect with the next publish, and the row says so.

### What it looked like on real projects

On 2026-12-29 the draft rules ran on 38 public repos. This shows that a project was recognised, not that it builds and runs.

- Made with an app builder (Lovable, Bolt, v0): 21 of 21 recognised. 2 had a Dockerfile, 8 used Supabase or Firebase, none used Postgres.
- Made with ChatGPT or a coding agent: 7 of 17. 7 of the other 10 have a separate frontend and backend, and one of those has a Dockerfile of its own. 2 are not web apps. 6 of the 17 used Postgres.

### The order

1. Data that would be lost.
2. Settings and databases, with `moose.yml`.
3. The Dockerfile moose writes, and the rules that find databases and settings.
4. The repo URL.

### How it is tested

- Go tests for each rule, on small made-up projects, and for hostile ones: huge files, links out of the project, broken JSON and YAML.
- **Built:** `CI / Build sandbox` publishes a small app with a `moose.yml`: a picked address, a missing setting asked for before the build, a publish once it is set, the database and the `data` path kept over a second publish, the secret in neither the image's history nor a log, and the database gone after uninstall.
- Still to add: it publishes real projects at a fixed commit through the API: a Lovable site, a v0 Next.js app, a Flask app, and one that needs Postgres. It checks that they answer, that the data is kept over a second publish, and that a secret setting is not in the image.

## The build sandbox

A `Dockerfile`'s `RUN` lines are code the box did not write. Running the built app is already safe: it runs under the normal app sandbox. Building it is the new risk. The builder must make a small container for each `RUN` step, with its own namespaces and mounts, so it needs more power than an app and cannot run under the app sandbox as it is.

**Rootless BuildKit, in a fresh container for each build** (`DECISIONS.md` 2026-12-17). The other ways to build were turned down:

- **Docker's own builder** needs the Docker API, which is root on the host. The socket proxy refuses the `BUILD` family for this reason.
- **BuildKit running as root** in a container needs `privileged`, which is root on the host too.
- **Buildah on the host**, as its own user, moves the build out of a container. Its rootless network then leaves through the host's OUTPUT path, which the metadata block does not cover, and it needs a new package in the OS image and a new host-agent op.
- **Kaniko** needs no extra namespaces, but it is archived upstream, and only a community fork is kept up.

Rootless BuildKit makes the step containers without being root. A `RUN` step runs as a mapped user inside BuildKit's user namespace, and the builder container sits under the daemon's remap. A step that breaks out of both is an unprivileged user on the host. The builder starts fresh for each build and is removed after it, so a bad build does not stay around for the next one.

**The container:**

- **No Docker socket, no host mounts** except the build folder and the build cache.
- **No moose secrets in the build.** No token of moose's own, no secret moose generates and no address of a managed database reaches a build step. The settings the user entered do (# Import a project # Settings).
- **Limits.** Build time, memory, CPU, build-context size and cache disk all have limits, and one build runs at a time. Starting values: 20 minutes, 10 GB of disk for the build cache, and for memory a **soft limit** of half the box's RAM (2 GB on the smallest box), a hard limit 1 GB above it, and 4 GB of swap. Above the soft limit the kernel slows the build down and moves its memory to swap. A hard limit of 2 GB alone does not work, with or without swap: a normal Next.js app was killed most of the time, with most of the swap still free (`docs/dev/spikes/build-sandbox.md` # On the hosted image). The swap is a file that is on only while a build runs. The builder runs at a lower CPU priority than the apps, so a build does not slow down the apps people are using. The memory limits are on a systemd slice that holds the builder, because Docker has no flag for a soft limit that slows a container down. CPU is a container flag, the time limit is the brain's, the disk limit is a volume with a fixed size that holds BuildKit's state (its garbage collection only cleans up, and cannot stop a running step from filling the disk), and the context size is checked before the build starts.
- **A cache belongs to one user at a time.** `RUN --mount=type=cache` folders are shared between the builds that use one cache, so one build could write into a cache another build reads. The apps of one user share the cache. When another admin builds, the cache is emptied first.
- **What we record.** The commit SHA, the image ID and the digest of every base image the build pulled, kept with the deploy. `FROM` pulls whatever the user names, and the record is how a bad base image is traced.

### The kernel

BuildKit must call `unshare` and `mount`, so Docker's default seccomp and AppArmor profiles cannot stay as they are. That gives the build a bigger part of the kernel to attack, and a user-namespace kernel bug is the main way out. On hosted every box is its own VM, so such an escape gets root on that user's own box, not on other boxes or the host. The likely attacker is a bad dependency in the user's own repo, reaching the box's other apps and data. Three layers for the builder, and a fourth for later:

1. **A tight seccomp profile, never `unconfined`.** It starts from Docker's default profile and adds only the seven calls BuildKit needs (`unshare`, `mount`, `umount2`, `clone`, `setns`, `pivot_root`, `sethostname`). Everything else stays blocked, including `bpf`, `keyctl`, `userfaultfd` and `perf_event_open`. The builder drops every capability except `SETUID` and `SETGID`, and cannot use `no-new-privileges`. The builder has an AppArmor profile of its own, because Docker's default one refuses `mount`. The profile, the seccomp file and the firewall rules, as tested on the hosted image, are in `dev/cloud/mkosi.extra/etc/moose/build-sandbox/` and `internal/builder/seccomp.json`, and the results in `docs/dev/spikes/build-sandbox.md`.
2. **Risky kernel features off on the host.** `io_uring` is turned off (`kernel.io_uring_disabled=2` where the kernel has it). Neither apps nor builds need it, and it is a common exploit path. This is a sysctl in the OS image.
3. **Fast kernel updates.** Kernel security fixes ship on the A/B OS update (`UPDATES.md` # 1) without waiting for a feature release.
4. **gVisor (`runsc`) as the builder's runtime: not in the first version.** Rootless BuildKit did not start under it in the spike. Its user-space kernel takes the build's system calls, so they almost never reach the host kernel. It needs no virtual machine of its own. It is a new package and a Docker runtime in the OS image, and builds are slower under it (package installs are heavy on file I/O). It is used for the builder only: store apps run under Docker's default profile and are curated, and gVisor would slow them down and break some of them (GPU, heavy disk I/O). It can be looked at again later.

**A VM for each build was turned down** (`DECISIONS.md` 2026-12-28). It is a stronger wall, but it needs a build service on the control-plane side, and it is too much work for what it adds here: a box is already one VM per user.

### The network

The builder has its own network. Build steps can reach the internet to install packages. They cannot reach the brain, the socket proxy, Caddy's admin API or any app network. A running app with `internet: true` can already do anything a build can do, for longer, so these rules are about limits, not a new kind of risk:

1. **An egress firewall on the builder network.** It allows DNS and TCP 80 and 443, and TCP 22 and 9418 for git dependencies. It drops traffic to private ranges (RFC 1918), link-local addresses, the metadata endpoint and port 25. Package managers use HTTPS, so almost every real build works, and scanning and spam mostly stop. The metadata endpoint block (`ENVIRONMENT.md` # Provisioning & first-boot) is a FORWARD-hook rule, so it covers the builder anyway.
2. **Bandwidth and connection caps** on the builder, with the time limit and a cap on builds per hour (# Disk and limits). On hosted the traffic leaves from a shared IPv4 (`ENVIRONMENT.md` # Shared ingress), so abuse from one box hurts its neighbours too.
3. **A record of where each build connected**, from conntrack, kept with the deploy. An abuse report can then be answered, and a takedown has something to act on.

An allowlist of package hosts was considered and turned down: builds that fetch from anywhere else would break, and the list would need upkeep.

### The image tar is untrusted

The builder exports the image as a tar, and the brain loads it with `docker load` through the socket proxy (the `IMAGES` family). A builder that was taken over can put any name in that tar, for example the Caddy image's name, and `docker load` would move that tag. Tagging the image by its ID afterwards does not undo that. So two things must hold before the first build ships:

- **No name in the tar reaches Docker.** The brain never loads the builder's tar as it is. It writes a new one that holds only the layers, the image config and a manifest of its own with no names (# Publish a folder # The build), and then tags the image by its ID itself.
- **Nothing on the box starts an image by a tag a build could move.** The brain, the UI, Caddy and the socket proxy start by image ID or digest (`CONTROL_PLANE.md` # Locked: control-plane images start by ID or digest). Managed databases still start by tag (`postgres:16`), so for them the first rule is the only wall (`NEXT.md` # App hosting from a repo).

## Deploys

- **Redeploy** builds again from the same source and swaps the new image in, keeping data. This replaces Door 2's "uninstall and paste again" for this door.
- **Deploy on push**, for a repo source the moose GitHub App can see: a new commit on the tracked branch starts a deploy. GitHub sends the webhook to the control plane, which passes it on to the box (# Private repos). The user can turn it off on the app page.
- **The app page** shows the commit SHA and message that are running, the last build's log, and the rollback button.
- **Audit.** Each deploy is audited like an install or update, with who started it (a user, or deploy on push) and the commit, on success and on failure.
- **One build at a time.** A publish or a redeploy that arrives while a build runs waits for it. When several wait for the same app, only the newest is built (`DECISIONS.md` 2026-12-29).
- **One old version is kept,** as for other apps, because each version takes disk space.
- **A failed build changes nothing.** The running version keeps running, and the app page shows the build log.

## Private repos

A public repo needs nothing: moose clones it over HTTPS. A private repo, and deploy on push, need the moose GitHub App. The `onmoose` org owns it (`TERMINAL_APPS.md` # Git integration), and it asks for `contents: read` and `metadata: read` only. The user chooses which repos it can see.

**Every external integration goes through moose** (`DECISIONS.md` 2026-12-17). A box never talks to a provider with an app of its own. moose registers one app with each provider (GitHub first, others such as Lovable later), and the control plane brokers it. A user who wants nothing from moose can still use plain `git` with their own login, in a terminal app.

**This is a two-repo change.** A GitHub App has one private key and one webhook URL, and neither can live on a box. So the control plane:

- holds the App's key, and gives a box a short-lived installation token for the repos that user picked, when the box asks for one;
- receives the App's webhooks, and passes each one on to the box that tracks that repo.

A device-flow token kept on the box was turned down: refreshing a GitHub App user token needs the App's client secret, so the control plane would be in the path anyway. Asking for a token is a call that must prove which box is asking: a token must never go to a box that only claims a `box_id`. The signed requests a box already makes for moose's AI (`SERVICE_PROVISIONING.md` # The box-level moose account (hosted)) are that proof, and the token call uses the same signing.

A token covers one repo, is read-only and is short-lived. The brain keeps it, uses it for the fetch step only, and it never reaches a build step or an app.

## Public URLs and the app domain

The install form asks **Only me** or **Public** and shows the URL. This is the access mode that exists (`ENVIRONMENT.md` # Per-app owner-only access). The hosted default stays Only me.

**User apps get their own domain on the Public Suffix List** (`DECISIONS.md` 2026-12-17), as `<slug>.<box>.<app domain>`. The domain is not chosen or bought yet: the product is being renamed, and the domains are bought with the new name. Code must take the app domain as a setting and never assume it is the box's own domain. Store apps stay on the box's domain. `onmoose.io` is not on the PSL (`ENVIRONMENT.md` # Networking & discovery), so today every app is same-site with the dashboard and the portal (`AUTH.md` # Roles, the elevation challenge). Door 2 already runs arbitrary code, but rarely. With this door, public arbitrary code becomes the main use. On a shared domain that brings two risks:

- **Same-site attacks on the dashboard:** cookie tossing between subdomains, and requests that `SameSite=Lax` does not stop.
- **Domain reputation:** one phishing page on one box could get `onmoose.io` flagged by Safe Browsing, and that breaks every box and the portal.

A separate domain on the PSL removes both, and it gets its own Let's Encrypt rate limits. Each box is then its own site, and a Safe Browsing flag hits one box, not all of them. The box gets its certs the way it does today, through acme-dns: a second wildcard cert per box, for the app domain. What it costs:

- registering the domain and getting it on the PSL, which is a review that takes weeks;
- the second wildcard cert per box, and its acme-dns record on the control plane;
- forward-auth (Only me) on the new domain. Its cookie is set for the box's `onmoose.io` domain today, so the sign-in needs one more step that sets a cookie on the app domain too.

**Every built app is on the app domain from its first deploy, Only me too** (`DECISIONS.md` 2026-12-28), so its URL does not change when the user makes it public. So the feature does not ship before the domain, its certs and the sign-in on it work, and it does not ship before the rename. Building and testing do not wait. **Public** also waits for the PSL listing and for a way to take an app down (# Abuse). Only me does not wait for the listing: the new domain alone already separates apps from the dashboard, and the listing adds the wall between two boxes.

## Abuse

Public user apps on a domain moose owns need terms of use, a way to report abuse, and a way for moose to take one app down from the control plane. This is part of shipping public hosting, not a later extra. Today a box reads only three things from outside (the seed, the update target and the catalog), so a takedown is either a new channel from the control plane to the box, or it happens off the box (at the host proxy, or by removing the DNS record).

**The egress limits apply to apps too.** The private-range, port-25 and cap rules of # The build sandbox # The network go on app networks as well, as part of shipping public hosting. A running app is the bigger exposure: it has internet for as long as it runs.

## Disk and limits

- **Cache and old builds.** The brain prunes the build cache and built images that no instance or rollback uses, on a schedule. A busy repo with deploy on push fills a small disk otherwise.
- **Per-box limits.** A limit on built apps and on builds per hour keeps one box from using up shared budgets (Let's Encrypt, registry pulls) and the builder.

## The dashboard

- **Install.** At the bottom of Settings → Installed apps, next to Door 2: **Install from a repo**. One screen: the URL, then the values moose read (name, slug, port, branch), then Only me or Public, then **Install**. A private repo the App cannot see shows **Connect GitHub**.
- **Publish from a folder.** It is behind the **Custom app** link in the same place: the user picks a folder with a `Dockerfile`, and moose makes the app, opens its page and builds it at once (# Publish a folder # The dashboard). It is not in Files, because no control on screen links to that page (`DASHBOARD.md`).
- **Build failures in plain words.** The common cases get a plain message: no `Dockerfile`, the port does not answer, the build ran out of memory or time.

## Docs for agents

Agents find what is written down. One author page covers the contract, `moose.yml`, `/moose/data`, the injected env vars and the limits. It is published in three places:

- a public page, with an `llms.txt` next to it;
- an `AGENTS.md` inside the terminal-app images (`moose-terminal` base, in `onmoose/app-images`), so an agent on the box reads it without searching;
- linked from the install screen and from each build-failure message.

This settles part of `NEXT.md` # Documentation surface for app authors.

## The order of the work

Settled on 2026-12-28 (`DECISIONS.md`):

1. **The spike on the build sandbox** (`NEXT.md` # App hosting from a repo).
2. **Publish from a folder** with a `Dockerfile`, Only me (# Publish a folder: the first slice). A static site is the same path: a `Dockerfile` of a few lines that an agent writes. There is no separate path for static files.
3. **Import a project** (# Import a project: the second slice): keep all of the app's data, settings and databases with `moose.yml`, a Dockerfile when there is none, and a public repo URL.
4. **Public paths** in `moose.yml`, with Public.
5. **Redeploy from a repo, and deploy on push.** Publishing a folder again is in step 2. Deploy on push needs the moose GitHub App, so it lands with step 6 if the App is not ready.
6. **Private repos.**

**The app domain** (its cert, its acme-dns record and the sign-in on it) is a slice of its own that was missing from this list. It can be built as soon as step 2 works, and the launch needs it.

The author docs land with the steps they describe. Before launch we attack the builder ourselves on a test box, from a normal account, and try to break out.

## Later

- Automatic publish for a folder: a switch on the app page, off by default. host-agent sees that files changed, waits until nothing has changed for a few minutes, and the brain starts a normal deploy. Nothing in the first slice has to change for it.
- Branch previews (`pr-12.<app>...`), Only me by default.
- Custom domains for a hosted app.
- More than one container per app.
- An agent that deploys without a person pressing Publish (needs `NEXT.md` # API tokens vs. cookie-only auth).

## Open questions

Tracked in `NEXT.md` # App hosting from a repo.
