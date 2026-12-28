# moose App Store

> How moose publishes and serves the catalog of installable apps to every box. Companion to `APP_MANIFEST.md` (the contract being published), `APP_LIFECYCLE.md` (what the box does after fetching), `UPDATES.md` (the update flow that consumes catalog version bumps), and `RELEASE_MANIFEST.md` (the sibling doc this one borrows its publishing shape from).

The scope here is the **app catalog**: how apps reach a moose box, what the box trusts, and what infrastructure we run to publish it. Container images themselves are not hosted by us — they live in their authors' registries (Docker Hub, GHCR, …). What we publish is the metadata that tells the box which image bytes to trust for each app version.

> **Superseded — read this first (`DECISIONS.md` 2026-07-02).** The publish + trust model below (a static, minisign-**signed** `catalog.json` served from a CDN at `store.onmoose.io`, with per-app `manifest.yml`/`compose.yml` fetched on demand and hash-chained to a signed root) is **not what shipped.** As built (#62, restructured in #434): the catalog is served by the **moose catalog service's dynamic HTTP API**, on two seams. The box fetches **browse data** for its own surface in one request (`GET /catalog?env=<environment>`) — display records, the landing page, the category vocabulary, and an opaque `version` token — checks the schema version, **holds it in memory**, and projects the store locally. It fetches an app's **install payload** only when it installs that app, by following the `manifest_url` / `compose_url` on that app's record (`application/yaml`, the verbatim file). The box keeps **no copy of the browse data on disk**, so it always renders what the endpoint serves now; a box that has not synced shows an empty store. There is **no Ed25519/minisign signature and no integrity digest**: the box only ever fetches from the moose catalog service over **TLS**, which authenticates the origin, and HTTP framing catches a truncated body. The digest that used to sit on the snapshot was doing cache work, not security work, and it made every new published field a flag day (# What the box models). No catalog is baked into the box image. The sections below are kept for the schema field semantics (`icon_glyph`, `footprint`, `images`, curation/`listed:`), which carry over; treat their signing/CDN mechanics as historical. The box's own model of the wire shape is `internal/catalog/wire.go`; the box consumer is `../progress/catalog-remote-thin-client.md`.

## What the store is

A static, signed JSON catalog served from a CDN, backed by a git repo. Same shape as `RELEASE_MANIFEST.md`:

```
https://store.onmoose.io/catalog.json
https://store.onmoose.io/catalog.json.minisig
https://store.onmoose.io/apps/<id>/manifest.yml
https://store.onmoose.io/apps/<id>/docker-compose.yml
https://store.onmoose.io/apps/<id>/icon.png
https://store.onmoose.io/apps/<id>/screenshots/...
```

`catalog.json` is the **index** — one entry per app with the current published version, content hashes, and resolved image digests. Per-app `manifest.yml` and `docker-compose.yml` are fetched on demand at install time. The catalog itself is small even at scale (~300 bytes per entry — see Scaling below).

The brain polls the catalog on the same hourly cadence as the release manifest. When an app's version in the catalog advances past what's installed, the per-app update flow fires (`UPDATES.md` # 4). When the user opens "Browse store," the brain hands the UI the snapshot it holds in memory.

## Catalog schema (v1)

```json
{
  "manifest_version": 1,
  "generated_at": "2026-05-17T08:00:00Z",
  "apps": {
    "photoprism": {
      "version": "2.4.1",
      "name": "PhotoPrism",
      "categories": ["media", "photos"],
      "short_description": "Self-hosted photo library with AI tagging",
      "icon_url": "/apps/photoprism/icon.png",
      "icon_glyph": "image",
      "manifest_url": "/apps/photoprism/manifest.yml",
      "manifest_hash": "sha256:def456...",
      "compose_url": "/apps/photoprism/docker-compose.yml",
      "compose_hash": "sha256:fed321...",
      "images": {
        "photoprism/photoprism:2.4.1": { "digest": "sha256:abc123...", "download_bytes": 612000000, "disk_bytes": 1480000000 },
        "mariadb:11.0.2": { "digest": "sha256:789xyz...", "download_bytes": 118000000, "disk_bytes": 402000000 }
      },
      "footprint": {
        "image_download_bytes": 730000000,
        "image_disk_bytes": 1882000000,
        "estimated_state": "10GB"
      },
      "files_first_class": true
    },
    "immich": { ... }
  }
}
```

Fields per app:

- **`version`** — semver of the currently-promoted version. Bumping this is the publish action.
- **`name`, `categories`, `short_description`, `icon_url`** — for the browse UI. The browse view is rendered from these alone, without fetching individual manifests.
- **`icon_glyph`** — optional Lucide icon name (kebab-case, e.g. `notebook-pen`) the browse UI renders as the card/header icon when `icon_url` is absent, instead of a single generic glyph. Author-chosen fallback for apps that ship no logo; ignored when `icon_url` is present. The brain passes it through verbatim and only shape-validates it (kebab-case) — it can't confirm the name exists in the icon set, which lives in the UI, so an unknown-but-well-formed name degrades to the generic glyph client-side. Browse UI groups by category regardless of file shape; icon choice is likewise a UI concern.
- **`manifest_url` / `manifest_hash`** — content-addressed pointer to the full manifest. On install, brain fetches and verifies the hash matches.
- **`compose_url` / `compose_hash`** — same, for the compose file.
- **`images`** — map of `image:tag` (as referenced in the compose) → `{ digest, download_bytes, disk_bytes }`. CI resolves all three at catalog-build time from the registry: `digest` (the pinned bytes, see Trust below; the brain pulls by digest, not by tag), `download_bytes` (sum of the image's compressed layer sizes — the bandwidth/time cost), and `disk_bytes` (sum of its uncompressed layer sizes, deduping layers shared *within this app's own image set* — the on-disk cost). Sizes are **display-only and advisory** (# Trust model); only `digest` gates the pull. An entry may also carry **`sources`**, an ordered list of backup places to pull the same bytes from (# Backup image sources).
- **`footprint`** — per-app summary so the **browse grid renders the size without fetching the full manifest**: `{ image_download_bytes, image_disk_bytes, estimated_state }`. CI computes the two image totals by summing the `images` entries and hoists `estimated_state` verbatim from the manifest's `storage.estimated_size` (`APP_MANIFEST.md` # Storage; absent if the manifest omits it). The image totals are an **upper bound** — they assume nothing is cached locally; the install setup page shows a sharper, box-specific number that subtracts already-present images (`BRAIN_UI_PROTOCOL.md` # GET /api/v1/catalog/:id/install-plan). `estimated_state` is the **measured app-state baseline at install** (`DECISIONS.md` 2026-06-09), not a usage projection — the same value on the card and in the dialog.
- **`files_first_class`** — true when the manifest declares `folders` and does not set `storage.app_managed_user_content`. Surfaces as a badge in the UI; not a gate.

Top-level fields:

- **`manifest_version`** — schema version. Brain ignores unknown fields so new optional fields land additively.
- **`generated_at`** — informational; not used for any gating.

Anything not in the schema is implicit (per-app file paths follow the URL convention) or out of scope (rollout pacing, telemetry — not in scope for the store).

## Trust model — what's signed, what's pinned

> **Superseded (`DECISIONS.md` 2026-07-02, #434).** There is no signature in the shipped design, and no integrity digest either: trust is **TLS to the catalog service** (see the banner at the top). The minisign/pubkey-rotation mechanics in this section did not ship. The *digest pinning* of image bytes (below) carries over: the resolved `@sha256:…` digests live in each app's `images` block inside the verbatim manifest the box re-parses, and the brain still pulls by digest.

The catalog is **signed with minisign (Ed25519)** by the moose store key. Brain verifies on every fetch and refuses to act on an unsigned or invalidly-signed catalog.

- **Pubkey is baked into the brain image** at build time. Same forward-compat pattern as `RELEASE_MANIFEST.md`: verifier accepts a **list** of pubkeys, so rotation is dual-sign-then-drop without a flag day.
- **Store signing key is separate from the release-manifest signing key.** Different blast radius — a compromised store key lets an attacker publish a malicious app manifest; a compromised release key lets them ship a malicious brain. Separating them limits damage.

**Image bytes are pinned by digest in the catalog, not in the manifest.** Authors declare `image: photoprism/photoprism:2.4.1` (version, ergonomic). CI resolves the digest at catalog-build time and writes it into the `images` map. The brain pulls by `@sha256:...` derived from the catalog. The signed catalog is the binding from "the moose store promises version 2.4.1" to "these specific bytes."

Consequences:

- Tag mutation on an upstream registry (intentional or compromised) does not affect installed boxes — they pulled the digest the catalog promised.
- A new release of the app is a CI run that resolves the new digest and a PR that bumps `version` + `images` in the catalog.
- Authors never manage SHAs; manifest stays readable and portable (the same manifest still runs outside moose with normal `docker compose pull`).

**Image sizes are display-only, not part of the trust binding.** The same CI run that resolves a digest also records the image's `download_bytes` / `disk_bytes` (# Catalog schema). These exist purely to tell the user the on-disk footprint before they install; they gate nothing — a size that drifts from reality is a cosmetic bug, not an integrity failure. Only the digest binds bytes.

**What we don't sign:** individual manifests / compose files don't carry their own signature. Their integrity is bound to the catalog via the `manifest_hash` / `compose_hash` fields. One signed root, hash-chained leaves — same shape as the well-known package-manager pattern.

**What we don't host:** container images live wherever the author publishes them, and upstream stays the first place a box pulls from. The "your app keeps working if the original developer disappears" pitch is delivered by the **running box's local image cache**. Since #588 the catalog may also name **backup sources** for an image (# Backup image sources): copies a box uses only when upstream fails. They are a fallback, never the source of truth (`DECISIONS.md` 2026-10-07).

### Backup image sources

A box pulls without logging in, so a registry counts its requests against a source IP that other traffic may share. A rate limit that lasts, or an upstream that deleted an image, used to fail the install. The catalog can now list other places that serve the same bytes, per image, next to `digest`:

```yaml
images:
  ghcr.io/example/app:v1.2.3:
    digest: sha256:…          # the linux/amd64 digest, valid upstream and in every source
    sources:
      - ref: registry.example.com/mirror/ghcr.io/example/app
```

What the box does with it (`APP_LIFECYCLE.md` # Locked: image digest pinning has the full order):

- **Every pull is `<ref>@<digest>`, with the one digest.** A source cannot change the bytes a box runs. The published digest is the `linux/amd64` image's own digest, not the multi-arch index digest, so upstream and a source that keeps only `amd64` serve the same digest.
- **Upstream first.** A source is tried only when upstream fails with a registry or network error, or still answers a rate limit after the first backoff wait. A local error, a cancelled install and offline mode never move to a source. When every source fails, the install reports upstream's error.
- **`ref` is a plain repository**, with no tag and no digest. A source whose `ref` is not one is skipped.
- **`auth` is reserved.** A later catalog may add an optional `auth` field to a source, for a source that needs a login. This box knows no login, so it skips any source that sets `auth`.
- **No `sources`, no change.** The box behaves exactly as before.

**A stored pin may hold the older index digest.** A box that installed an app before the catalog switched to `amd64` digests stored the index digest. Nothing on the box compares a stored pin with the published one today: install pulls what the manifest promises, and an uninstall removes what the instance stored. The app update check (#631, `UPDATES.md` # 4 As built) compares by catalog version only and never by digest, so that switch never reads as a new version.

## Verification lives in the brain

`host-agent` verifies the release manifest because the release manifest controls *the brain itself* — verifying there avoids "brain verifying its own upgrade." The app catalog is a higher-frequency, lower-stakes feed about *apps the brain manages*. Verification belongs in the brain:

- The brain already speaks to Docker, owns the install transaction (`APP_LIFECYCLE.md`), and is the place per-app state lives.
- Keeps host-agent narrow — its job is host-level concerns, not app-catalog parsing.
- The store pubkey baked into the brain image cycles on the brain's release cadence, which is exactly where we want it.

`host-agent` stays the verifier for the release manifest. Two verifiers, two keys, two scopes — the small extra surface buys clear layering.

## Submission and promotion

The catalog source of truth is a git repo (`github.com/moose/store` or similar). Each app is a directory:

```
github.com/moose/store
├── apps/
│   ├── photoprism/
│   │   ├── manifest.yml
│   │   ├── docker-compose.yml
│   │   ├── icon.png
│   │   ├── screenshots/
│   │   └── CHANGELOG.md
│   ├── immich/
│   └── ...
├── catalog.json            ← generated by CI from the tree
└── catalog.json.minisig    ← signed by maintainer offline
```

A publish — new app or new version of an existing app — is a pull request that updates the app's directory. CI on the PR validates:

- Manifest parses against the schema (`APP_MANIFEST.md`).
- Compose passes the admission rules (`APP_LIFECYCLE.md` # admission policy) — no host port bindings, no `cap_add`, no host networking, etc.
- All images referenced in the compose are pullable from their registries.
- Image digests resolve and are recorded in `catalog.json`.
- Hashes recomputed; signature on `catalog.json.minisig` verifies.

The maintainer signs `catalog.json` offline (hardware token), commits `.minisig` alongside, opens the PR. On merge, the CDN syncs within seconds and boxes pick up the change on their next hourly poll.

For the v1 single-maintainer phase, self-merge is fine. Branch protection (require an additional reviewer) is a one-setting change with no doc impact.

## v1 catalog is hand-curated by moose

The first apps are written by us — manifests wrapping popular open-source projects (Immich, Paperless-ngx, Jellyfin, Navidrome, etc.). Authors aren't yet submitting their own manifests; the store repo is the catalog.

This shapes the v1 trust model intentionally:

- **Every manifest is signed-by-moose** because every manifest is *authored-by-moose*.
- **Curation policy is enforced by review**, not by automation — we set the bar (`files_first_class` preferred; `app_managed_user_content` rare and labeled; stdout logging; declared-vs-actual permission match).
- **Third-party authorship** lands later — when the catalog ecosystem matures, app authors will submit PRs against `moose/store` (still signed by us) before the model evolves further into per-store keys.

The data model below already accommodates additional catalogs from day one, so the transition is additive when it happens.

## Listed apps — pulling an entry without deleting it

Curation sometimes needs to **withdraw an app that can't currently ship** — an image that crash-loops under the sandbox until a platform gap closes, or one rejected for good — without throwing away the adaptation work (the rewritten compose, resolved digests, the manifest itself). The manifest's `listed:` field (`APP_MANIFEST.md` # A; default `true`) is that control: `listed: false` keeps the entry in the catalog directory but pulls it from the store.

The brain enforces it asymmetrically, by intent:

- **Store-facing paths filter it out.** The browse list (`GET /api/v1/catalog`) omits unlisted apps, the detail page (`GET /api/v1/catalog/:id`) returns 404, and both install paths (`/install-plan` and the `POST /api/v1/apps` install action) return 404 — so a stale store link or a scripted call can't install a deliberately-withdrawn app. To the store, the app simply doesn't exist.
- **By-id resolution stays honest.** Loading the manifest by id (for an already-installed instance's dashboard card, for reconciliation, for serving its icon, for `moose manifest lint`) ignores the flag. An app unlisted *after* someone installed it keeps working and stays manageable — withdrawal affects discovery and new installs, never a running instance.

This is a **curation control, not access control**: it's box-wide, not per-user or per-role, and there is no "show unlisted apps" path in v1. `listed: false` is the mechanism that enforces a `Blocked` or `Rejected` curation verdict — it pulls the app from the store while its adaptation work stays intact in the catalog.

## Apps this box cannot run

Some apps need a feature of the box itself, not only of the catalog. Today the one case is the daemon-wide Docker userns-remap: an app whose manifest sets `root_setup` or `image_user` (`APP_MANIFEST.md` # B) runs only on a remapped daemon (`APP_ISOLATION.md` # User-namespace tiers). A box built before #530, and the native dev loop, run no remap, and the brain refuses such an install there. The environment filter cannot help: it is per surface, and two boxes on the same surface can differ, because a box's remap is fixed when its image is built. So the box itself leaves these apps out, like this:

- **The store lists leave them out.** On a box with no remap the browse list (`GET /api/v1/catalog`), search, the landing page (its sections, and the spotlight, groups and featured row) and the category pages omit an app that needs the remap. A category left with no app loses its chip, and a group, slide list or section left empty is dropped, the same way the environment filter empties them. A pack holding such an app drops whole, and its page returns 404 (# Landing page). The box reads the two fields from the browse record, as optional booleans `root_setup` and `image_user` copied from the manifest (`internal/catalog/wire.go`). The box models them from #544; they take effect once the catalog service publishes them on each record. A catalog that does not send them reads as false, so the app shows in the lists, and the direct-link rule below still holds.
- **A direct link still loads.** The detail page (`GET /api/v1/catalog/:id`) is not filtered, so a link someone kept still works. Its install plan reads the manifest itself and carries `unavailable: "needs-remap"` (`BRAIN_UI_PROTOCOL.md` # install-plan). The page then shows one plain sentence in place of Install, and so do the install pages. The sentence names no mechanism: it says the app needs a safety feature that only boxes set up with a newer version of moose have.
- **The install path refuses on its own**, as before (`ErrRootSetupNeedsRemap`, `ErrImageUserNeedsRemap`). The store view is a convenience; the install check is the gate.
- **The box never hides an app on a guess.** It reads the remap the same way the install does: host-agent's `remap_base` and Docker's `name=userns` must agree. Only a known "no remap" hides anything. When host-agent or Docker cannot be read, or they disagree, every app shows, because hiding apps on a box that might be remapped would take them away for no reason, and the install path refuses every install in that state anyway, with its own plain message. The answer is cached (ten minutes when known, thirty seconds when not), so a store request does not call host-agent and `docker info` each time (`lifecycle.Manager.RemapState`).

This is not the `listed:` control above. That one is curation and is the same on every box; this one is a fact about one box.

**An app that runs only on hosted** (`hosted_only`, `APP_MANIFEST.md` # B, #660) is the other case, and it needs no box-side filter: whether a box is hosted is its surface, which the environment filter already is. So the catalog lists such an app for `hosted` only, and the box hides nothing itself. A direct link on the appliance still loads; its install plan carries `unavailable: "hosted-only"`, the page shows a sentence in place of Install, and the install path refuses on its own.

**An app too big for this box is shown, not hidden** (#599). Whether an app fits the box's memory and CPU is a fact about the box too, but the owner can change it (stop an app, or on hosted, upgrade the box), so the store lists show the app as usual, with no badge (the landing page has none, # How the box store draws it). The app's own page says it: the recommended memory next to the size in its Information panel (no CPU row, `APP_ISOLATION.md` # Resource limits), a warning alert above the price panel when the app does not fit, and for a too-big app a disabled Install button. The same page also warns, in the same kind of alert, when the box's free disk space may not hold the app ("This might not fit.", the 90% rule of the install pages); that one is a warning only and Install stays enabled. A pack page also shows a too-big app's Install disabled, with no sentence. The install is refused for a too-big app and needs "Install anyway" for a tight one (`APP_ISOLATION.md` # Resource limits). The box reads the recommendation from the browse record's optional `resources` block, `{recommended: {memory, cpu}}`, copied from the manifest (`APP_MANIFEST.md` # B2). `memory` is the authored string, parsed on the box with the same rules as the manifest. A catalog that does not send it reads as no recommendation, so the app page shows no Memory row, and the install plan, which reads the manifest, still has the real figures.

## Multiple catalogs — data model only in v1

`SPEC.md` and `APP_MANIFEST.md` both commit to third-party stores as a long-term shape. v1 does **not** ship UI for adding them, but the brain's data model treats "the catalog" as one entry in a list:

```
catalogs:
  - id: moose
    name: moose
    url: https://store.onmoose.io/catalog.json
    pubkeys: [<minisign-pubkey>]
    builtin: true
```

A third-party catalog later is the same row with `builtin: false` and its own URL + pubkeys, added through a settings flow that doesn't exist yet. The brain's verify-fetch-install pipeline already operates per-catalog. Apps include their `catalog_id` in SQLite so "this app came from store X" is recorded from day one — avoiding a retrofit when the second catalog ships.

The UI in v1 shows one tab: the moose store. No settings affordance to add another.

## Scaling: when single-file catalog becomes too much

Numbers: each catalog entry is ~300 bytes JSON. 100 apps = ~30 KB. 1000 apps = ~300 KB. 10,000 apps = ~3 MB. Single-file is fine well past the realistic v1 horizon. Hourly fetch of a few hundred KB is unremarkable.

Migration when it eventually bites is additive because consumers already fetch through an index:

- Today: `catalog.json` contains all entries inline.
- Later: `catalog.json` becomes a shard index pointing to per-category files (`/shards/media.json`, `/shards/productivity.json`), each independently signed. Brain learns to follow shard pointers.

Older brains that don't know about shards keep working as long as we keep serving the flat form during the transition window. Defer until the catalog crosses ~1 MB or hourly fetch latency becomes user-visible.

Browse UI groups by category regardless of file shape — the grouping is a UI concern, not a transport concern.

## Failure modes

- **Box can't reach the catalog service:** the store is empty until a sync lands. The brain holds the snapshot in memory only, so a box that has just restarted has nothing to browse, and a box that was already running keeps the snapshot it has until the process ends. The background sync retries; nothing else on the box is blocked. Icons and screenshots already fetched stay servable from the asset cache for up to 24 hours, so a store that does have a snapshot doesn't lose its artwork on a blip.

  Empty rather than stale is the deliberate choice. Browsing an old catalog was never the same as being able to act on it — installing an app pulls images over the same network that just failed — and a box pinned to an old copy can offer a manifest the store no longer publishes. The catalog is a separate distribution with its own release cadence, and the box is a thin client of it (`DECISIONS.md` 2026-08-17).
- **Browse payload fails its schema check:** the brain rejects it — a payload stamped with a format the box cannot project never becomes the read source. Whatever payload the process already holds stays in effect, and a box with none stays empty. This is the only refusal left on the browse path; unknown fields are dropped, not refused (# What the box models). A truncated body fails to parse, which is the same outcome.
- **Install payload can't be fetched:** the install fails with a plain error and writes no state. A `404` on the document route reads as "no such app" (the store no longer serves this app's payload); anything else reads as a reachability failure. Browsing is unaffected — it never touches those routes.
- **An installed app leaves the box's surface (or leaves the catalog):** the app keeps working. Its manifest and compose were written next to the installation at install time, so every routine path — the route builder, the mail picker, the resource limits — reads the box's own copy and never the catalog. What degrades is only the catalog-supplied display metadata: `GET /catalog?env=` no longer carries a record for that app, so its card falls back to the instance row's own name and version with no icon. This is the accepted trade of moving environment filtering to the server (#434); the alternative, persisting a copy of the display record too, buys a card icon and a second thing to keep fresh.
- **Image pull fails at install time:** standard install failure, surfaced per `APP_LIFECYCLE.md` # install transaction.
- **Image digest changes upstream between catalog publish and box pull:** the box pulls by digest, so the upstream's new bytes don't affect it. The box installs the bytes the catalog promised. If the digest was *deleted* from the upstream registry (rare: most registries keep digests addressable), the box tries the image's backup sources (# Backup image sources); with none, or when they fail too, the install fails with the upstream registry's error.

## What we run

As shipped (#62), end-to-end:

1. **Store git repo** (`onmoose/store`): the authoring source of truth, one directory per app with its `manifest.yml` + `compose.yml` + assets. It owns the published shape as well as the artifacts.
2. **CI on the repo** — schema lint, admission check, image-pullability check, digest resolution, and catalog regeneration (browse records + the per-app documents + assets).
3. **The catalog service's API**, served **over TLS** on its own host: `GET /catalog?env=<environment>` for browse data, and `GET /catalog/apps/{id}/manifest` and `/compose` for an app's two install documents (`application/yaml`, the verbatim file, `Cache-Control: public, max-age=3600`). Artwork is **not** on this host. A record's `icon_url`, `cover_url` and `screenshot_urls` are absolute URLs on an object-storage origin, which the box follows as given, per the opaque-URL rule just below. This is a real backend service, not a static CDN: the box is a thin HTTP client of it, and it is a separate deployable from anything else moose runs.

Trust is **TLS to the catalog service** — there is no signing keypair, no pubkey baked into the brain image, and no integrity digest. The publish flow is git-driven (merging a store PR rebuilds what the API serves); the box-side flow is fetch-project, plus one document fetch per install.

**Every URL on a browse record is opaque.** `icon_url`, `cover_url`, `screenshot_urls`, `manifest_url` and `compose_url` are followed as given (resolved against the catalog base URL when relative); the box never assembles a path of its own. That is what lets documents or artwork move to object storage on another origin without a box-side change, and artwork has done exactly that: icons and screenshots are served from an object-storage bucket, not from the catalog host.

## Landing page

The store's front page is authored whole in the store's curation source, not derived from any app's own metadata. Editing the front page is editing that curation; importing a new app or reordering a manifest's `categories:` never reshuffles it, because the page's shape is not computed from categories at all. The box's landing view and the moose website's store pages render the same authored page.

### What the snapshot carries

The browse payload (`GET /catalog?env=`) carries the page as **sections**, in the order they render, with every app and pack named by id. Each section has a `type`:

| Type | Fields | What it is |
|---|---|---|
| `search` | `suggestions` | The search field and its suggested searches. |
| `discover` | `title`, `slides` | A carousel. Each slide names an `app` and a `size` (`hero` or `side`), with an optional `headline`, `blurb` and `illustration_url` that replace the app's own name, tagline and icon on the slide. |
| `intents` | `title`, `packs` | Pack cards for a described need ("I want to..."). |
| `packs` | `title`, `packs` | Pack cards for starter packs. |
| `categories` | `title`, `groups` | Category groups: each a `category` id and its apps. |
| `updated` | `title`, `limit` | The apps that got a new version lately. It names no apps: the box picks them. |
| `popular` | `title`, `apps` | A list the store's editors pick, as ids, in the order to show. moose does not count installs. |

Two fields on an app's browse record feed these sections and the cards. Both may be missing. `updated_at` (`YYYY-MM-DD`) is when the app's current version became available. `cover_url` is a cover picture for the app's card, at an opaque URL whose file name carries a hash of the picture, so a changed picture has a new URL.

Next to the sections, the payload carries a top-level `packs` list. A **pack** is a named set of apps that meet one need: an `id`, a `title`, a `description`, an optional `illustration_url`, its `apps` as ids, and optional `keywords`, which search matches next to the title. A section's `packs` are ids into this list.

The older shape is still on the snapshot: one `spotlight` app id and a list of category `groups`. The publisher derives them from the sections (the first hero slide's app, and the first categories section's groups) and sends them for boxes that read only them. When the store may stop publishing them is open (`NEXT.md` # Tier 4, "When the store stops publishing the older landing shape").

### What the box does with it

**The environment filter is the catalog service's**, applied to the `?env=` the box sends (#434): a box receives only apps its surface may show, and only packs whose every app it receives. The box applies no second pass for the environment. It does resolve the page against the apps it received, because it renders from the payload it holds in memory (`internal/catalog/remote.go`):

- **An id that is not there drops out of its slot.** A slide whose app is missing goes. An app missing from a group or from a popular section goes. A pack id that names no pack goes.
- **The box fills an updated section itself.** It takes its own records that have a readable `updated_at`, leaves out the apps it cannot run, orders them newest first with ties by name, and then cuts to `limit`. Leaving apps out comes before the cut, so the section stays full. With no `limit` (the publisher always sends one) the box shows 8. A date that is not `YYYY-MM-DD` counts as no date.
- **A pack is a promise of all its apps.** A pack with any app missing drops whole, never just that app.
- **Empty things drop whole.** A slide list, an app list, a group or a section left empty is dropped rather than drawn empty. A search section has nothing to resolve and always stays: it is the search field.
- **A section type the box does not know is dropped,** so the store can publish a new type before the box can draw it.
- **An app this box cannot run** (# Apps this box cannot run) drops from slides, groups, and updated and popular sections, and a pack holding one drops whole: from the pack list, from the pack page, from search, and from every section that names it.

`GET /api/v1/catalog/home` returns the resolved sections, with every app as a full `Entry` and every pack as a full pack record, so the UI draws the page from one request. Group headings use the authored category label (# Category labels). The box derives nothing else: it does not compute rank and does not re-sort sections, slides, packs, groups or the popular list.

**Covers go through the box.** An `Entry` with a published cover carries `cover_url`, the box's own route `GET /api/v1/catalog/{id}/cover?v=<hash>`, proxied and cached like the icon. It answers 404 for an app with no cover. A changed cover reaches a person at the next catalog sync: the new published URL is a new file in the box's cache (the cache is named by URL, so the 24-hour expiry does not hold the old picture back), and it gives a new `v`, so a browser does not show a picture it kept.

**Art goes through the box.** A slide's and a pack's `illustration_url` is opaque, like every published URL (# What we run). The brain proxies and caches it like an app icon, behind its own `GET /api/v1/catalog/illustration?key=<key>`, where the key is a short hash of the published URL. So the dashboard stays same-origin, and the art keeps working through a short network drop. The route serves only art the payload names: any other key is a 404.

### How the box store draws it

The look follows `DESIGN.md` # Store page. There is no page title.

**The search field** sits in the middle of the top bar while the Store is open. Cmd+K or Ctrl+K focuses it. The search section's suggestions show as small chips under the field while it has focus and is empty. A chip fills the field and searches at once, and so does Enter.

The store draws the sections in the order the catalog sends them:

- **updated:** the section's title over cover cards, in the same grid as a category shelf.
- **popular:** the section's title over app rows (a large icon, the name, the tagline and the first category as a tag), up to four to a line.
- **discover:** a banner with one slide per authored slide, in order. A slide's `size` does not change how it looks. The art is the `illustration_url`. A slide without one gets a ground drawn from the app's icon. The words are the headline (or the app's name), the blurb (or the tagline) and an **Install** button with the app's name, which opens the app page (`/store/<id>`), where the install starts. The headline and the art link there too. Neighbour slides peek in at the sides when the window has room. The banner moves on every 7 seconds. It stops on hover, on focus inside, when the tab is hidden and during a search, and it does not move by itself when reduced motion is set. Arrows, progress bars, the arrow keys and a swipe move it too.
- **intents and packs:** a row of large pack cards that scrolls sideways, with previous and next buttons beside the heading when the cards do not fit (not on a touch-only screen). A card shows the pack's art (or a ground drawn from its apps' icons), its title and a line of app names. The whole card opens the pack page.
- **categories:** one shelf per group, headed by the group's label, with cover cards and **Show all**, which opens that category. A shelf shows at least four apps when the category has them: the group's picked apps first, then the category's other apps in listing order.

**Category chips** sit under the banner, or first when there is none: "All", then the categories with apps on this box, in authored order. They stay on one line that scrolls sideways, in the middle when they all fit. A side with more chips fades out and has an arrow button that scrolls the line. A touch screen has the fade and no arrow. The selected chip is scrolled into view. A chip shows that category's apps in place of everything below the chips, so the banner and the chips stay put. "All", or the selected chip again, goes back. Each known category has an icon and a colour in one small map in the UI (`web-ui/src/lib/storeLayout.ts`), and any other category gets a neutral icon. The catalog will send icons and colours later, and the map is the fallback.

**Covers.** A card shows the app's cover. An app without one, or whose cover fails to load, gets a cover drawn from its icon, on a colour picked from the app's id.

**Get and Open on a card.** A cover card and an app row show one small button on hover and on keyboard focus. It says **Open** for an app the user can open, and opens it in a new tab, the same copy as Open on the app page. For any other app it says **Get**, and runs the same install flow as Install on the app page: an app that asks nothing starts to install at once, and any other app opens its install steps. When the box cannot install the app, Get opens the app page, which says why. During an install the button stays in view and says "Installing…". The rest of the card opens the app page. A touch screen has no hover, so a tap goes to the app page.

There are no badges or dates on the page, and the updated and popular sections have no **Show all**.

**A pack never installs in one step.** A pack card opens the pack page at `/store/packs/<id>`. That page lists the pack's apps, and each app has its own Install button, which runs that app's normal install flow, the same as Install on the app page. The user installs a pack one app at a time and answers each app's own install steps. `GET /api/v1/catalog/pack?id=<id>` serves the page and returns 404 for a pack this box cannot show.

**Search shows apps first, then packs.** A pack matches when the query starts a word of its title or of one of its keywords, or when the query holds a whole keyword ("back up my photos" holds the keyword "photos"). Case and punctuation do not count, and a query shorter than two characters matches no pack. The apps of a matching pack come first among the apps, then the apps whose name, tagline or categories hold the query, each once. The "Apps" and "Packs" headings show only when both have results.

A search hides the banner and every section, and shows its results under the chips. Apps show as rows: a large icon, the name, the tagline and the first category as a tag. Packs show as pack cards.

**When the catalog sends no sections** (an older catalog service), the box draws the older landing with the same parts: the spotlight app as a one-slide banner, the chips, and one shelf per category group. With neither, it shows the chips and the flat curated Featured list, then a plain "pick a category or search" line. The landing is never blank, but an empty page is not the same as "nothing curated."

The Store has no link to the custom app form. The admin-only "Custom app" link is in Settings, at the bottom of Installed apps (`DASHBOARD.md` # Door-2 custom container install flow).

## Category labels

An app's `categories:` holds ids (`developer-tools`, `ai`). Ids are not display text, so something has to turn one into a heading — and for a while every surface did that itself. They disagreed: the same category rendered as "Developer-tools" in one store and "developer tools" in the other, and `ai` rendered as "ai" in both. A stopgap made the two agree with each other (hyphens to spaces) without making either correct.

The fix is that the label is **authored once and carried**, never derived. The synced snapshot has a top-level `categories` block — the whole vocabulary, each entry an `id` and the display `label`, in authored order:

```json
"categories": [
  { "id": "productivity", "label": "Productivity" },
  { "id": "developer-tools", "label": "Developer tools" },
  { "id": "ai", "label": "AI" }
]
```

`AI` is the case that shows why deriving cannot work: no rule over the id produces it.

The box renders that label everywhere it names a category: the chips, the landing shelf headings, the category view heading, and the app detail page's info panel. Two consequences worth stating:

- **The chips follow authored order, not alphabetical.** The vocabulary is a curation artifact, like `home.yml`, so its order is a decision rather than an accident. The box shows only the categories its own surface actually has apps for, in that order.
- **The box never applies text transforms to a label.** No `capitalize`, no title-casing. "Developer tools" is what was authored, and "Developer Tools" is not.

Two fallbacks remain, and neither is the normal path. A category id the vocabulary does not carry still gets a chip (dropping it would hide a browsable app behind no entry point), labelled with a readable form of the id (`developer-tools` → "Developer tools"), appended after the authored entries in sorted order so the result is deterministic. A box that has never synced, or one reading a disk catalog, has no vocabulary at all and labels everything that way. The other store surfaces hold the same fallback, so even the degraded modes agree.

The vocabulary is carried on the browse payload alongside the app records and the home block; nothing about it is derived on the box.

## AI provider data

The browse payload carries a top-level `ai_providers` list: the AI providers the install setup page draws as tiles, in display order, each with its models. The shape and the reasons for it are in `INSTALL_SETUP.md` # 4. The box-facing half is here.

- **The box reads it leniently, and never refuses the snapshot over it.** The store will add model types and flags before every box knows them, so an unknown type or flag is dropped rather than refused, a model left with no known type is dropped, and a `defaults` entry naming a missing model or an unknown type is dropped. A provider with no `id` or `name` is dropped, and a repeated `id` keeps the first. A value the box cannot read at all is an empty list. What was dropped is logged once per load (`internal/catalog/aiproviders.go`). This is stricter than the plain "unknown keys are dropped" rule below, on purpose: that rule covers keys, and this covers values in a closed list.
- **Order is display order.** There is no featured rank; the setup page shows the first five and the rest behind "More". The planned install steps show every provider, with no More button, and fix the order as popularity order: moose never marks a provider as recommended or moves one up for its own reasons (`INSTALL_STEPS.md`).
- **Logos are opaque URLs, proxied by the box.** `logo_url` and `logo_dark_url` are followed as given, like `icon_url`, and served to the UI from the box's own `/api/v1/ai-providers/{id}/logo` and `/logo-dark` routes with the same 24-hour cache (`BRAIN_UI_PROTOCOL.md` # AI provider data).
- **No data is a normal state.** A box that has not synced, or reads a catalog without the field, has an empty list, and the setup page shows the app's AI fields as plain fields.

## What the box models, and what it drops

The box does not model the whole published catalog. `internal/catalog/wire.go` declares the fields the box surfaces, and it declares a **subset** on purpose.

**An unknown key is dropped, wherever it sits.** `encoding/json` ignores any key it has no field for, top-level or inside an app, so a field added upstream reaches the box and vanishes there — no error, no log line, nothing the box could act on even in principle. **A new field is not delivered when the catalog service starts serving it. It is delivered when the box models it.** Adding one is a two-side change: the wire struct here, plus the projection into whatever the box surfaces.

The price is silent loss. What it buys is that the publish side can move first, without waiting for every deployed box.

### It used to be worse: the per-app flag day

Until #434 the two cases behaved in opposite ways, and the per-app one was a trap. `verify()` recomputed the snapshot's `index_sha256` by **re-marshalling the apps it had just parsed**. A box that did not model a per-app field dropped that key on parse, so it was absent from the re-marshal, so the digest could not reproduce — and the box rejected the **entire snapshot**, not the field and not that app. A running box went stale; a restarted one had an **empty store**. The signal was one log line about a digest mismatch, which read like corruption rather than a shape change.

This was not theoretical. It was measured on `external_costs`: a box at `e825e9f` fed a real published snapshot in which one app declared a cost returned `catalog index digest mismatch`, while the same snapshot verified on a box that modelled the field. Adding a per-app field was therefore a coordinated release — model it, ship it to the fleet, and only then publish data that used it.

The digest is gone. It was never doing security work — TLS authenticates the origin, HTTP framing catches truncation — it was doing cache work, and the `version` token does that job without making field order load-bearing. Adding a display field to the published catalog is now a publish-side change again.

**`wireSchemaVersion` (and the catalog service's `SchemaVersion`) stays**, for the change a box genuinely cannot read: a format it could only half-project. That check is exact equality, so bump it *with* the change, never ahead of it — raising the version while nothing needs it would reject every payload on every deployed box immediately.

### The shape guard

What keeps the modelled shape reviewable is a **synthetic** pinned payload at `internal/catalog/testdata/snapshot.json`, plus `TestNoUnmodeledFields` (`internal/catalog/wire_test.go`). The fixture is hand-authored: fake apps in the published wire shape, not a copy of any catalog the service serves. The test parses it into a generic map, failing on any top-level or per-app key the box's own types do not declare, including the nested per-app shapes (footprint, author, links) and the keys of each `ai_providers` entry and its models.

Be clear about what that does and does not buy. It is no longer a correctness gate: an unmodelled key costs a feature now, not a working store. Both sides of the comparison live in this repo, so what the test holds in step is the box's types and the shape written down next to them, and it makes that shape reviewable as one file. It **cannot** tell you the published shape moved: the box does not hold a published payload to compare against. Noticing a newly published field the box does not model is a **publish-side** check, on the side that has the published payload. When the box starts modelling a field, add it to the fixture; when it deliberately does not model a top-level field, list it in `ignoredTopLevelKeys` with the reason. An explicit "we looked and said no", never silence.

Modelling a field is per-consumer work: this same subset-and-drop rule holds for any other surface that consumes the published shape, so a field one surface starts showing does not appear on another until that surface models it too.

## Locked decisions

_(Updated for the shipped design — `DECISIONS.md` 2026-07-02, #62. The earlier signed-static-CDN calls are superseded; the digest-pinning and don't-host-images calls carry over.)_

- **The catalog is served by the catalog service's HTTP API,** not a static CDN file. The box fetches **browse data** for its own surface in one request (`GET /catalog?env=`) and an app's **install payload** only when it installs that app (`GET /catalog/apps/{id}/manifest` and `/compose`). It is a **thin client that keeps no catalog on disk**. Not synced ⇒ empty store; only artwork (icons, covers, screenshots) is cached, with a 24-hour expiry (`DECISIONS.md` 2026-08-17).
- **Browse and install are separate fetches** (#434). Carrying every app's manifest, compose and resolved images inside the browse response made 77% of a 614KB payload install data for apps the box would never install, and it put the box's install path and its store grid behind one shape. Splitting them also killed the index digest, which is what made every published field a flag day.
- **Environment filtering is server-side.** The box sends `?env=<appliance|hosted>` and shows what it receives; it runs no second pass for the environment. The one thing the box hides itself is a fact the catalog service cannot know: an app that needs a box feature this box lacks (# Apps this box cannot run). An installed app that leaves the box's surface keeps working (its manifest lives next to the installation) but loses its catalog-supplied card metadata (# Failure modes).
- **Every published URL is opaque.** The box follows `icon_url`, `cover_url`, `screenshot_urls`, `manifest_url` and `compose_url` as given and assembles no paths of its own, so artwork or documents can move to another origin without a box-side change.
- **App manifests and compose files are authored in the store, not in `os`.** The `os` repo holds the schema, the admission policy, and the tooling; the artifacts live in `onmoose/store` and reach a box only through the published snapshot. Catalog fixtures in `os` are synthetic.
- **No signing, and no integrity digest.** Trust is **TLS to the catalog service**, which authenticates the origin; HTTP framing catches a truncated body. A signature would re-authenticate bytes TLS already covers, for a key-distribution cost and no threat it closes. The digest was cache machinery wearing an integrity label, and it cost a flag day per published field (#434); the opaque `version` token does the cache job. The schema version stays as the one refusal.
- **Authors declare image versions; CI resolves digests into the published catalog.** The brain pulls by digest — the resolved `@sha256:…` lives in each app's `images:` block inside the verbatim manifest the box fetches and re-parses. Tag mutation on upstream registries can't ship malicious code to a box.
- **The manifest + compose are fetched per app, at install time,** and then **persisted next to the installation**. That is what keeps routine box operation off the catalog service and keeps an installed app's manifest alive after the app is unpublished. There are no per-app hash-chained files: the documents are plain `application/yaml` behind TLS.
- **Verification happens in the brain** (not host-agent). The brain owns app lifecycle and re-parses each manifest with its own `manifest.Parse`, staying the sole enforcer of the manifest contract.
- **Upstream hosts container images; backup sources are a fallback.** Authors publish to their own registries, and a box pulls from there first. The box's local image cache delivers the "app keeps working if the developer disappears" property. Since #588 the catalog may name backup sources a box uses only when upstream fails (# Backup image sources, `DECISIONS.md` 2026-10-07).
- **v1 catalog is hand-curated by moose.** Every manifest is moose-authored. Third-party authorship (PRs against the store) lands later.
- **No baked catalog in the box image.** Every box — appliance and hosted — is a thin client of the catalog service (`DECISIONS.md` 2026-07-02).
- **Promotion is a PR against the store repo.** CI validates schema, admission rules, image reachability, and digests; merge is the publish action: the publisher rebuilds the published tree and the catalog service serves it. The published tree is never committed, because its source sits beside it in the same repo.
- **Category display text is authored, never derived.** The snapshot carries a `categories` vocabulary (id + `label`, in authored order); the box renders the label on chips, group headings, the category page, and the app detail panel (# Category labels). Deriving display text from the id is what made two store surfaces disagree about the same category.
- **The landing page is authored whole in the store's curation source, carried on the snapshot as typed sections with apps and packs named by id, and filtered by environment at serve time.** It is never derived from an app's own `categories:` or computed by either consumer (# Landing page). Both the box and the website's store pages render the same authored sections. A pack never installs in one step: its page lists its apps, each with its own Install.

## Open questions

Tracked centrally in [`NEXT.md`](NEXT.md). Resolutions land back here (or in `DECISIONS.md` if they flip a position).
