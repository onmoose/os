# moose app hosting: your own apps, from a repo or a folder

> **Draft, not built.** Working spec for letting a user host their own app on a hosted box: from a GitHub repo URL, or from a folder an agent wrote on the box. Hosted profile only. Captures a design discussion held on 2026-12-10 (`DECISIONS.md` 2026-12-10). The two blocking decisions, the app domain and how private repos are reached, were made on 2026-12-17, with the build sandbox's security design (`DECISIONS.md` 2026-12-17). The order of the work, and that nothing ships before the product's rename, were settled on 2026-12-28 (`DECISIONS.md` 2026-12-28). What is still open before the build starts is in `NEXT.md` # App hosting from a repo. Companion to `APP_MANIFEST.md` (the schema `moose.yml` is a subset of), `APP_LIFECYCLE.md` (the install, update and rollback path a built app joins), `APP_ISOLATION.md` (the sandbox it runs in), `ENVIRONMENT.md` (hosted access modes and certs), `TERMINAL_APPS.md` (the agents that write apps on the box) and `DASHBOARD.md` (Door 2, which this sits next to).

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

The repo (or folder) holds a `Dockerfile` at its root, or in the folder `moose.yml` names. moose never guesses how to run an app. The user, or their agent, decides how it runs: a static file server, a Node server, a dev server with hot reload. A Dockerfile is cheap for an agent to write, even for a static site.

**What moose reads from the Dockerfile**, so that a simple app needs no `moose.yml`:

- the port from `EXPOSE` (asked for when there is no `EXPOSE`, or more than one);
- the health check from `HEALTHCHECK`, if there is one;
- the name and slug from the repo name or the folder name.

**`moose.yml` is optional.** It is a subset of the manifest schema (`APP_MANIFEST.md`), parsed by `internal/manifest`, and `moose manifest lint` checks it. The brain turns the Dockerfile and `moose.yml` into a full manifest and a compose file, the same way Door 2 makes its synthetic manifest. A sample with every field:

```yaml
name: Trip planner
port: 3000                 # overrides EXPOSE
context: apps/web          # where the Dockerfile is, for a monorepo
data: /app/data            # where the app keeps its files; default /moose/data
services:
  db: postgres             # a managed database, as in APP_MANIFEST.md # D
access:
  public_paths: [/api/*]   # as in APP_MANIFEST.md # E2
config:                    # values the user sets in the dashboard, as in # D4
  - app_env: MAPS_API_KEY
    title: Maps API key
    secret: true
```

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
- **No moose secrets in the build.** No env, no config values, no tokens reach a build step. `RUN --mount=type=ssh` and `--mount=type=secret` get nothing.
- **Limits.** Build time, memory, CPU, build-context size and cache disk all have limits, and one build runs at a time. Starting values: 20 minutes, 10 GB of disk for the build cache, and for memory a **soft limit** of half the box's RAM (2 GB on the smallest box), a hard limit 1 GB above it, and 4 GB of swap. Above the soft limit the kernel slows the build down and moves its memory to swap. A hard limit of 2 GB alone does not work, with or without swap: a normal Next.js app was killed most of the time, with most of the swap still free (`docs/dev/spikes/build-sandbox.md` # On the hosted image). The swap is a file that is on only while a build runs. The builder runs at a lower CPU priority than the apps, so a build does not slow down the apps people are using. The memory limits are on a systemd slice that holds the builder, because Docker has no flag for a soft limit that slows a container down. CPU is a container flag, the time limit is the brain's, the disk limit is a volume with a fixed size that holds BuildKit's state (its garbage collection only cleans up, and cannot stop a running step from filling the disk), and the context size is checked before the build starts.
- **A cache per app** when several admins build on one box. `RUN --mount=type=cache` folders are shared between the builds that use one cache, so one app's build could write into a cache another app's build reads.
- **What we record.** The commit SHA, the image ID and the digest of every base image the build pulled, kept with the deploy. `FROM` pulls whatever the user names, and the record is how a bad base image is traced.

### The kernel

BuildKit must call `unshare` and `mount`, so Docker's default seccomp and AppArmor profiles cannot stay as they are. That gives the build a bigger part of the kernel to attack, and a user-namespace kernel bug is the main way out. On hosted every box is its own VM, so such an escape gets root on that user's own box, not on other boxes or the host. The likely attacker is a bad dependency in the user's own repo, reaching the box's other apps and data. Three layers for the builder, and a fourth for later:

1. **A tight seccomp profile, never `unconfined`.** It starts from Docker's default profile and adds only the seven calls BuildKit needs (`unshare`, `mount`, `umount2`, `clone`, `setns`, `pivot_root`, `sethostname`). Everything else stays blocked, including `bpf`, `keyctl`, `userfaultfd` and `perf_event_open`. The builder drops every capability except `SETUID` and `SETGID`, and cannot use `no-new-privileges`. The builder has an AppArmor profile of its own, because Docker's default one refuses `mount`. The profile, the seccomp file and the firewall rules, as tested on the hosted image, are in `dev/cloud/build-sandbox/`, and the results in `docs/dev/spikes/build-sandbox.md`.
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

- **No name in the tar reaches Docker.** The brain takes the names out of the tar before it loads it, and then tags the image by its ID itself.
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
- **Publish from a folder.** **Publish a folder** is in the same place. The user picks a folder with a `Dockerfile`, and the same screen opens with the folder as the source. It is not in Files, because no control on screen links to that page (`DASHBOARD.md`).
- **Build failures in plain words.** The common cases get a plain message: no `Dockerfile`, the port does not answer, the build ran out of memory or time. Each one has a **Copy a prompt for your agent** button. For example: "Add a Dockerfile and moose.yml to this repo for moose hosting. See <docs URL>."

## Docs for agents

Agents find what is written down. One author page covers the contract, `moose.yml`, `/moose/data`, the injected env vars and the limits. It is published in three places:

- a public page, with an `llms.txt` next to it;
- an `AGENTS.md` inside the terminal-app images (`moose-terminal` base, in `onmoose/app-images`), so an agent on the box reads it without searching;
- linked from the install screen and from each build-failure message.

This settles part of `NEXT.md` # Documentation surface for app authors.

## The order of the work

Settled on 2026-12-28 (`DECISIONS.md`):

1. **The spike on the build sandbox** (`NEXT.md` # App hosting from a repo).
2. **Publish from a folder** with a `Dockerfile`, Only me. A static site is the same path: a `Dockerfile` of a few lines that an agent writes. There is no separate path for static files.
3. **Install from a public repo URL.**
4. **`moose.yml`:** the data folder, a managed database, public paths, a subfolder.
5. **Redeploy, and deploy on push.** Deploy on push needs the moose GitHub App, so it lands with step 6 if the App is not ready.
6. **Private repos.**

The author docs land with the steps they describe. Before launch we attack the builder ourselves on a test box, from a normal account, and try to break out.

## Later

- Branch previews (`pr-12.<app>...`), Only me by default.
- Custom domains for a hosted app.
- More than one container per app.
- An agent that deploys without a person pressing Publish (needs `NEXT.md` # API tokens vs. cookie-only auth).

## Open questions

Tracked in `NEXT.md` # App hosting from a repo: the spike on the build sandbox, the app domain, and what the build must define before the first slice.
