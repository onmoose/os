# Brain ↔ UI protocol

> The wire-level contract between the dashboard (browser TS client) and the brain. Sibling to `BRAIN_HOST_PROTOCOL.md` (which specs the brain ↔ host-agent boundary). Same four-pattern shape so engineers learn one model end-to-end.
>
> Companion to `CONTROL_PLANE.md` (architecture context), `AUTH.md` (session cookie), `WEB_UI.md` (client-side stack consuming this protocol).

## Scope

Everything the dashboard, a future CLI, a future third-party app store, or any external integrator does against the brain. This is moose's **public API surface** from day one — there is no separate internal route table.

## Transport

HTTPS via Caddy → brain. Browser-native fetch / EventSource / WebSocket. No bespoke client library required.

## Wire format

HTTP/1.1 + JSON. Versioned URL prefix `/api/v1/...`. The UI bundle declares its expected API version (`X-Moose-API-Version`); brain returns **426 Upgrade Required** on mismatch.

## API patterns

Four patterns, same rule as host-agent. Sync for short ops, jobs for anything that can exceed ~5 seconds, SSE for one-way streams, WebSocket reserved for future bidirectional needs.

### Pattern A — Sync request/response

For anything under ~5s and not needing progress.

```
GET  /api/v1/apps                          → list installed instances (each with needs_setup)
GET  /api/v1/apps/:id                      → instance detail (with needs_setup)
GET  /api/v1/apps/:id/config               → user-supplied config values (APP_MANIFEST.md # D4; secret fields masked), the app's AI bindings, and what is missing
PUT  /api/v1/apps/:id/config               → update config values and AI bindings; rewrites override + restarts the app
PUT  /api/v1/apps/:id/auto-restart         → turn the automatic restart of an unresponsive app on or off ({"enabled": bool}; owner or admin; echoes the app, whose auto_restart field reports it; a change of the setting also ends the brain giving up on the app, #620; HEALTH.md # Automatic restart, #598)
PUT  /api/v1/apps/:id/auto-update          → turn the box's own updates of an app on or off ({"enabled": bool}; owner or admin; echoes the app, whose auto_update field reports it; on for every app by default; the nightly window that reads it is #632; UPDATES.md # Per-app auto-update toggle, #631)
POST /api/v1/users                         → create user
DELETE /api/v1/users/:id                   → delete a user (admin, elevation required); may start a job for the apps their accounts reached (see Pattern B)
GET  /api/v1/settings/network              → current network config
GET  /api/v1/health                        → active health issues (see HEALTH.md; v1 path, in the OpenAPI spec as of issue #12)
POST /api/v1/health/:id/:act               → invoke a remediation action attached to an issue
GET  /api/v1/catalog                       → browse grid: id, name, version, short_description, categories, icon_url, icon_glyph, footprint
GET  /api/v1/catalog/:id                    → detail page: the browse fields plus long_description, screenshot_urls, author, license, links, changelog_url
GET  /api/v1/catalog/:id/icon               → app icon image bytes (raw; not JSON)
GET  /api/v1/catalog/:id/cover              → app cover image bytes (raw; not JSON)
GET  /api/v1/catalog/:id/screenshots/:n     → n-th screenshot image bytes, manifest order, 0-based (raw; not JSON)
GET  /api/v1/catalog/:id/install-plan      → permission/scope plan for installing a catalog app (see below)
GET  /api/v1/catalog/home                  → store landing: the categories present, the authored sections, and the older spotlight, groups and featured row
GET  /api/v1/catalog/category?name=        → one category's apps
GET  /api/v1/catalog/search?q=             → search: the matching apps, then the matching packs
GET  /api/v1/catalog/pack?id=              → one pack and its apps; 404 when the pack is not on this box
GET  /api/v1/catalog/illustration?key=     → a landing slide's or a pack's art (raw; not JSON)
GET  /api/v1/ai-providers                  → AI provider data for the install setup page, in display order (see below)
GET  /api/v1/ai-providers/:id/logo         → provider logo image bytes (raw; not JSON)
GET  /api/v1/ai-providers/:id/logo-dark    → provider logo for dark backgrounds (raw; not JSON)
GET  /api/v1/ai-accounts                   → the caller's own AI provider accounts, each with the apps that use it (see below)
POST /api/v1/ai-accounts                   → add an AI provider account owned by the caller
PUT  /api/v1/ai-accounts/:id               → edit one of the caller's AI accounts (an empty api_key keeps the stored key); may start a job for the apps that use it
DELETE /api/v1/ai-accounts/:id             → delete one of the caller's AI accounts (elevation required); may start a job for the apps that used it
POST /api/v1/files/list                    → directory listing (see Files below)
POST /api/v1/files/mkdir | move | copy | delete  → file operations (see Files below)
```

Plain HTTP. Errors: HTTP status + `{ "code": "...", "message": "...", "details": {...} }`. Codes are stable strings; messages are human-readable, not contractual.

#### Catalog browse, detail, and assets

`GET /api/v1/catalog` returns the browse grid — one `Entry` per app with just what a card needs (`APP_STORE.md` # Catalog schema): id, name, version, `short_description`, `categories`, `icon_url`, the optional `icon_glyph` fallback, the optional `updated_at` (`YYYY-MM-DD`, when this version became available) and `cover_url`, and the coarse `footprint`. `GET /api/v1/catalog/:id` returns the detail view: the same `Entry` fields embedded, plus `long_description` (markdown), `screenshot_urls`, `author`, `license`, `links`, and `changelog_url`. Both require an authenticated session (401 if absent); unknown id → 404; a malformed catalog entry → 500 (same integrity posture as install-plan). On a box with no userns-remap the list routes (`/catalog`, `/catalog/home`, `/catalog/category`, `/catalog/search`) leave out an app that needs one, and `/catalog/pack` returns 404 for a pack that holds one. The detail route does not filter (`APP_STORE.md` # Apps this box cannot run). The detail route's `Detail` carries `fit`: whether the app fits this box's memory and CPU, in the same shape as the install plan's `fit` below (#599). It is omitted when the box cannot read its own memory. `Entry` has no `fit` field: the list routes do not read the box, since the store grid shows none; a too-big app is listed as usual.

The landing's sections and the packs are described in `APP_STORE.md` # Landing page. In `/catalog/home`, a section of type `updated` or `popular` carries `apps`, a list of full `Entry` records in the order to show. The box has already picked, ordered and cut the `updated` list, so no limit is sent to the UI. `/catalog/pack` and `/catalog/category` take a query value rather than a path segment, because a `/catalog/<word>/{id}` path would clash with `/catalog/{id}/install-plan` in Go's `net/http` mux. For the same reason the art route is `/catalog/illustration?key=`. It serves raw image bytes like the icon route, proxied and cached the same way, and only for art the snapshot names; any other key is a 404.

`icon_url` and the `screenshot_urls` entries point at `GET /api/v1/catalog/:id/icon` and `/screenshots/:n` — they serve **raw image bytes**, not JSON, so the store loads them directly in `<img>` tags (and they stay out of the OpenAPI surface). `icon_url` is present only when the manifest declares an icon, so the store renders a glyph fallback without ever requesting a 404 — the manifest's optional `icon_glyph` (a Lucide name, returned as a plain JSON string on the `Entry`) picks that fallback glyph; absent ⇒ a generic glyph. **As built (#420) the brain proxies these; it does not read them off disk.** No catalog is baked into the box, and the box keeps none (`APP_STORE.md`). On the first request for an asset the brain fetches it from the URL the catalog published (today an object-storage origin) and caches the bytes under `MOOSE_CATALOG_CACHE_DIR`. That cache is per app and expires after 24 hours. It is not a catalog directory. So what the endpoint serves is the last good copy of a remote file, and a box that has never synced serves nothing. `cover_url` works the same way, through `GET /api/v1/catalog/:id/cover`: proxied, cached, and present only when the catalog publishes a cover (a disk catalog never does). It ends in `?v=<hash of the published URL>`, which the route does not read. It changes when the picture does, so a browser cache does not show the old one. These all return 404: an unknown app, an app with no icon or no cover, an index that is out of range, and a non-numeric `:n`.

#### AI provider data

`GET /api/v1/ai-providers` returns `{ "providers": [...] }`: the AI provider data from the synced catalog (`INSTALL_SETUP.md` # 4), in the order the store authored it, which is the display order. Any signed-in user may read it (401 if absent), like the catalog browse routes. Each provider carries `id`, `name`, `models` (each with `id`, `name`, `types` and optional `flags`), and optionally `logo_url`, `logo_dark_url`, `key_url`, `help`, `key_prefix`, `native_protocol`, `openai_base_url`, `checked`, and `defaults` (model type to model id). The box has already dropped what it does not understand (an unknown model type or flag, a default naming a missing model), so every value here is one the UI knows.

No catalog synced yet, or a catalog without the data, is **200 with an empty list**, never an error. The setup page reads an empty list as "no provider data" and shows the app's AI fields as plain fields.

`logo_url` and `logo_dark_url` point at `GET /api/v1/ai-providers/:id/logo` and `/logo-dark`, never at the asset origin. Each is present only when the provider has that logo. The two routes serve **raw image bytes**, proxied and cached exactly like an app icon (# Catalog browse, detail, and assets): fetched from the published URL on first request, cached under `MOOSE_CATALOG_CACHE_DIR` for 24 hours. An unknown provider, or a logo the provider does not have, is 404.

#### AI provider accounts

An AI account is a saved key for one AI provider (`SERVICE_PROVISIONING.md` # AI provider accounts). Every route is open to any signed-in user (401 if absent) and scoped to the caller: another user's account id answers 404 `no such AI account`, the same as a missing one, and an edit or delete aimed at it audits a failure.

- `GET /api/v1/ai-accounts` returns `{ "accounts": [...] }`, the caller's own accounts ordered by label. An empty list is `[]`, never `null`.
- `POST /api/v1/ai-accounts` takes `{ provider_id, label, api_key?, base_url?, models? }` and returns the new account. No elevation. `models` maps a model type to model ids (`{"chat": ["llama3"]}`) and is accepted only for `openai_compatible`; for any other provider it is a 422 with `errors[0].location` `body.models`, and a bad type or id is a 422 at `body.models.<type>`.
- `PUT /api/v1/ai-accounts/:id` takes the same body and returns the account, plus `job_id` when the edit reaches apps (below). No elevation. An empty or missing `api_key` keeps the stored key, and a missing `models` keeps the stored model names. An OpenAI-compatible account must have at least one model name, of any type, on create and after every edit: without one the answer is a 422 at `body.models`. An account stored without one (from before this rule) must get one on its next edit. A change of model names alone restarts nothing and changes no installed app.
- `DELETE /api/v1/ai-accounts/:id` needs elevation (403 `elevation_required` without it). It is 204 with no body when no app used the account, and 200 `{ "job_id": "…" }` when apps did (below).

An install binds an app's AI slots to these accounts with `config.ai_bindings` on `POST /api/v1/apps` (below), and the app's settings screen changes them with `PUT /api/v1/apps/{id}/config`.

**An account change reaches the apps that use it** (`INSTALL_SETUP.md` piece 4, `DECISIONS.md` 2026-09-26):

- An edit that changes the key or the base URL saves at once. Then a job (kind `ai-account-restamp`) gives every app bound to the account its values again, under each app's lock and from the account as it is then. It needs no provider data: `api_key` gets the key, `base_url` the account's base URL (a native slot's stays blank without one; a compatible slot's takes the provider's `openai_base_url` when the data has it, else keeps its value), and model fields the stored model ids. A slot whose binding no longer names the account when the write commits is skipped, so a delete in between is never undone. It rewrites each app's values, and restarts the running apps. The response carries the job's `job_id`. A label change, or an account no app uses, starts no job and has no `job_id`. One app failing does not stop the others; the job then fails with a message that names the apps it could not update.
- `provider_id` cannot change while an app uses the account: `409 apps use this account, so its provider cannot change. Add a new account for the other provider instead`, audited as a failed `ai.account.update`.
- `base_url` cannot be removed while an app's OpenAI-compatible slot uses the account and the provider data gives no `openai_base_url` to use instead. With no provider data it is `409 the list of AI services is not loaded yet, so this account's base URL cannot be removed now. Try again in a few minutes. You can still change the key on its own`. With data but no address for the provider it is `409 an app uses this account's base URL as its OpenAI-compatible address, and the provider has no standard one to use instead. Keep the base URL, or pick another account in that app's settings first`. Both save nothing and are audited as a failed `ai.account.update`. Without this, the app would stay on the removed address, or its whole re-stamp would fail and a key changed in the same edit would not reach it.
- A delete removes the account, its bindings, and the values it gave each app, in one store transaction that reads the bindings itself, so only slots still bound to the account lose their values. Each binding clears the fields it recorded when it was written (at install, on a config save, on a re-stamp). A binding from before that record falls back to the app's manifest copy; if the copy cannot be read or no longer has the slot, the delete is refused with a 500 that names the app (`the AI service settings of <app> could not be found, so its key could not be removed. The account was not deleted. Try again, or uninstall <app> first`), audited as a failed `ai.account.delete`. Then a job (kind `ai-account-delete`) rewrites those apps and restarts the running ones. An app left with a `required` field empty or a `requires` group unmet then has `needs_setup: true`.

An account reads as `{ id, provider_id, label, base_url, key_set, models, created_at, updated_at, used_by }`. `models` is `{}` for every listed-provider account. `used_by` lists the apps that use the account as `[{ instance_id, name }]`, each app once, ordered by name, and `[]` when none does. **The key is never in a response**: `key_set` says only whether one is stored. `base_url` is `""` when the account uses the provider's own address. Times are Unix seconds.

`provider_id` is an id from `GET /api/v1/ai-providers` or `openai_compatible`. For a listed provider `api_key` is required; for `openai_compatible` `base_url` is required. A bad body is a 422 with a plain message, for example `unknown AI service`, `api_key is required for this provider`, `base_url is required for an OpenAI-compatible server`, or `base_url must be a full http or https address, like https://example.com/v1`. With no provider data on the box, a listed `provider_id` is `422 the list of AI services is not loaded yet. Try again in a few minutes, or add an OpenAI-compatible server`; an edit checks `provider_id` only when it changes. A label the caller already uses is `409 you already have an account with that name`.

#### GET /api/v1/catalog/:id/install-plan

Returns everything the install-consent screen needs before the user confirms. Requires an authenticated session (401 if absent). An unknown catalog id → 404; a catalog entry that exists but fails to parse or is missing its compose file → 500 (an integrity problem a curated catalog should never ship, surfaced loudly rather than masked as a missing app).

```jsonc
{
  "manifest_id": "jellyfin",
  "name": "Jellyfin",
  "version": "10.9.6",
  "scope_options": ["household", "personal"],  // role-derived: admin gets both, member gets ["personal"] only
  "scope_default": "household",                 // admin → "household", member → "personal"
  "footprint": {
    "download_bytes": 612000000,                // images still to pull — excludes layers already on this box
    "image_disk_bytes": 1480000000,             // decompressed image cost incremental to this box
    "estimated_state_bytes": 10737418240,       // manifest storage.estimated_size, parsed to bytes (omitted if unset)
    "free_bytes": 412000000000                  // free space on the target data disk, for a not-enough-space warning
  },
  "permissions": {
    "internet": false,
    "lan": true,
    "gpu": false,
    "devices": ["/dev/dri/renderD128"],
    "folders": [
      {
        "folder": "movies",
        "mode": "write",              // "read" | "write"
        "scope": "pick-subfolder",    // "whole" | "pick-subfolder"; meaningless after #655, kept for older dashboards
        "subfolder_default": "Family",  // the manifest's `default`, under the folder; omitted when none
        "optional": false,            // #655: true when the user may skip the folder
        "sources": {
          "household": { "options": ["shared"],             "default": "shared" },
          "personal":  { "options": ["personal", "shared"], "default": "personal" }
        }
      }
    ],
    "extra_folders": "read"           // #655: "read" | "write" when the user may add more folders; omitted when none
  },
  "config": [                          // user-supplied config fields (APP_MANIFEST.md # D4); omitted when the manifest declares none
    {
      "app_env": "OPENAI_API_KEY",     // the app's own env var — also the form's monospace hint
      "title": "OpenAI API key",
      "description": "From your account at platform.openai.com; lets this app call OpenAI on your behalf.",
      "secret": true,                  // masked input; never echoed back
      "required": true,                // gates the Install button
      "type": "text"                   // "text" | "enum" | "bool"
    },
    {
      "app_env": "OPENAI_MODEL",
      "title": "Model",
      "description": "Which model the app uses for new chats.",
      "type": "enum",
      "options": ["gpt-4o", "gpt-4o-mini"],
      "default": "gpt-4o-mini"
    },
    {
      "app_env": "CUSTOM_MODELS",
      "title": "Custom provider models",
      "description": "...",
      "type": "text",
      "role": "ai.openai_compatible.models.chat",  // only when the box can fill the field
      "separator": ";"                            // only on a fillable models.<type> field
    }
  ],
  "requires": [                        // "at least one of" groups the box checks; omitted when none
    { "one_of": ["ai"] }
  ],
  "existing": [                        // copies the caller can already see; [] when none
    { "instance_id": "i_4f2a", "name": "Jellyfin", "scope": "household", "mine": true }
  ],
  "fit": {                             // whether the app fits this box's memory and CPU; omitted when the box cannot measure itself
    "state": "tight",                  // fits | tight | too-big
    "recommended_memory_bytes": 2147483648,
    "recommended_cpu": 1,
    "box_memory_bytes": 4080009216,
    "box_cores": 2,
    "free_memory_bytes": 1395654656,
    "running": [                       // only when tight: running apps that recommend memory, largest first
      { "instance_id": "i_9c1d", "name": "Immich", "recommended_memory_bytes": 4294967296 }
    ],
    "other_running": 1                 // running apps the caller may not see by name; omitted when 0
  },
  "unavailable": "needs-remap"         // needs-remap | too-big | hosted-only; only when this box cannot install the app at all; omitted otherwise
}
```

**Key properties of the response:**

- **Footprint is box-specific and incremental.** Unlike the coarse `footprint` summary in the catalog entry (`APP_STORE.md` # Catalog schema, used for the store grid), `download_bytes` and `image_disk_bytes` here are computed *for this box*: the brain inspects which of the app's images and layers are already present locally and subtracts them, so an app that reuses a base image you already have reads as cheaper. `estimated_state_bytes` is the manifest's `storage.estimated_size` parsed to bytes — the app's own working data measured at install, never user content and never a usage projection (`APP_MANIFEST.md` # Storage, `DECISIONS.md` 2026-06-09) — omitted when the manifest sets no estimate. `free_bytes` is the free space on the target data disk so the dialog can warn before an install that won't fit — same disk-pressure surface as `HEALTH.md` # `disk-full`. The UI owns all wording and unit rounding; the brain returns raw bytes. Like the rest of this endpoint, footprint is **advisory** — it makes no host mutation and the pull-time reality is authoritative.
- **Role-derived scope options.** `scope_options` and `scope_default` are computed from the caller's role. `POST /api/v1/apps` enforces the same rule (members are rejected on household scope). An app whose manifest sets `personal_only` offers `["personal"]` to everyone, a household install of it is a `409`, and an install with no `scope` is personal (#660). The scope is not selected on the install setup page. The dashboard's Install button always installs a personal copy, and no button offers household scope (`DASHBOARD.md` # Install authorization). The setup page still reads `?scope=household` from its URL. `scope_options`/`scope_default` remain in the response for future use but the dashboard does not render a picker from them.
- **Per-scope source menus (Option A).** Each folder carries `sources.household` and `sources.personal`, each a `{options, default}` menu. The UI does zero policy derivation: pick a scope, look up `folder.sources[<scope>]`, render. A single-option menu (`household → ["shared"]`) renders as fixed/disabled. Both menus are always populated regardless of the caller's role — the household menu is unreachable for members (household scope isn't offered) but keeping the shape uniform means the UI doesn't branch on role when rendering a folder row.
- **Folders the user chooses (#655, as built in #657).** Each folder carries `optional`, and `permissions` carries `extra_folders`. `scope` stays in the response so a dashboard from before #655 keeps working, but it no longer limits anything: the user can point any folder at any allowed path (`APP_MANIFEST.md` # `folders`). The suggestion is the folder plus `subfolder_default`. The folder chooser reads `GET /api/v1/me/folders` (# Folder chooser below).
- **Structured fields only, no copy.** The brain returns `mode`/`scope`/`subfolder_default` and source fields. The UI owns all wording ("can add, change & delete files in…", "Which folder should this app manage?"). This matches how the rest of the brain returns data, not sentences.
- **Config schema, not values.** `config` carries each declared field's *schema* so the dialog can render and validate the setup-fields form (`DASHBOARD.md` # Install authorization). It never carries a value — `secret` fields have none yet, and a `default`/`options` are part of the schema. The user's answers come back in the `POST /api/v1/apps` `config` body alongside the folder/scope elections, where the brain validates them (required present, enum within `options`, `app_env` recognized) and stamps each into the app's compose-override `environment:` under its `app_env` — directly, with no `MOOSE_*` indirection (`APP_MANIFEST.md` # D4, `SERVICE_PROVISIONING.md` # Env-var injection). After install, values are read/updated through `GET`/`PUT /api/v1/apps/{id}/config`.
- **Roles and requires.** A config field carries `role` (`APP_MANIFEST.md` # D4 # Roles and requires) only when the box can fill it: a known kind, attribute and model type, a valid separator, `type: text`, a key field that is `secret`, and not a repeat of an earlier field's role. Any other field has no `role` and is a plain field. `separator` is the effective separator (the declared one, or `,`) and is sent only on a fillable `models.<type>` field. `requires` lists the groups the box checks, each `{ "one_of": [...] }` with members that are a kind (`ai`), a slot (`ai.anthropic`) or a plain field's `app_env`. A member that matches no field is left out, and so is a group left empty, so every group the UI sees can be met. This endpoint does not say which provider can fill a slot: the setup page works that out from the roles and `GET /api/v1/ai-providers` (`INSTALL_SETUP.md` # 1).
- **Existing copies.** `existing` lists the installed copies of this app the caller can see, by the same rule as the `409 duplicate-install` of `POST /api/v1/apps`: a household copy, the caller's own personal copy, and for an admin every personal copy. `mine` is true when the caller owns the copy. The install flow warns on its first step, before any question. When the warning was shown, it sends the install with `confirm: true`; otherwise it sends none, and the 409 asks on the last step (`INSTALL_STEPS.md` # Build rules). A copy made after the plan was read still gets the 409.
- **Mail picker is the caller's own accounts.** For an app with a manifest `mail:` block, `mail` carries `optional` and `providers`: the caller's own email accounts as `{id, label, provider_type, created_at}` (`created_at` in Unix seconds, so the flow can pick the newest in advance), never another user's and never a credential. They are the only accounts `POST /api/v1/apps` accepts in `config.mail_provider_id`; another user's id gets the same `422 no such mail provider` as a missing one (`SERVICE_PROVISIONING.md` # BYO outgoing mail). `GET /api/v1/mail-providers/options` serves the same list for the rebind picker on an installed app's settings screen, and `PUT /api/v1/apps/{id}/mail-binding` applies the same rule.
- **Unavailable.** `unavailable` is set only when this box cannot install the app at all, as a reason code; the UI owns the sentence. There are three codes. `hosted-only`: the manifest sets `hosted_only` and the box is not hosted (#660); it wins over the other two. `needs-remap`: the manifest sets `root_setup` or `image_user`, and the box knows it runs no userns-remap (`APP_STORE.md` # Apps this box cannot run). `too-big`: `fit.state` is `too-big` (next bullet). When both apply, `needs-remap` wins. The detail page and the install pages then show the sentence and no Install. When the remap state or the box's memory cannot be read the field is omitted, and `POST /api/v1/apps` refuses on its own, as it does for both cases too.
- **Fit (#599).** `fit` says whether the app fits this box's memory and CPU, from the manifest's `resources.recommended` (`APP_MANIFEST.md` # B2). The brain reads MemTotal, the memory in use and the core count from host-agent (`BRAIN_HOST_PROTOCOL.md` # `GET /v1/system/resources`), and the recommended memory of every running instance: from the catalog record when it has the version the instance runs, otherwise from the manifest saved next to the instance (#687). `too-big`: the app recommends more memory than MemTotal rounded up to a whole GiB, or more CPU cores than the box has. `tight`: the app recommends more memory than `free_memory_bytes`, which is MemTotal minus the larger of (the running instances' recommendations added up) and (the memory in use); `running` then names them, but only the ones the caller may see by the rule of `GET /api/v1/apps` (a household app, the caller's own, every app for an admin). Another user's personal app still counts in the headroom and is counted in `other_running`, never named. `fits`: otherwise, and always for an app that recommends nothing. CPU is never tight, and the CPU check is skipped when host-agent sends no core count. The rules and the reasons for them are in `APP_ISOLATION.md` # Resource limits. The catalog detail route carries the same `fit`, computed the same way. The UI asks for an explicit "Install anyway" for `tight`; the brain does not enforce that, only the `too-big` refusal.
- **Advisory, not authoritative.** The install-plan drives the consent screen. The authoritative validation + override stamping happen in slice 4 when `POST /api/v1/apps` receives the user's elections in its `config`. This endpoint makes no *mutating* host calls and changes nothing on the box — the footprint's read-only host (free space) and Docker (already-present images) queries are its only host contact, and a failure of either degrades to zeros rather than failing the plan.

**`single_user_mode` on session-bearing responses.** `GET /api/v1/me`, `POST /api/v1/login`, and `POST /api/v1/setup` all return a `UserDTO` that includes `"single_user_mode": true|false` — computed as `user_count == 1`. The flag is present on every session-establishing response (not just `/me`) so the UI has the correct value from the moment the session is created, without a follow-up fetch. Other endpoints that return `UserDTO` (user-management list/patch) omit it (`omitempty`). The dashboard uses this flag to: (a) hide the owner's username on personal apps in Settings, Installed apps, and (b) call a shared folder "Shared X (accessible from your other devices)" instead of "The household's shared X" on the install steps, with the same change of wording in the app's folder settings.

#### Folder chooser (#655, built in #658)

The install's folder step, an extra folder and the app page's folder control all choose a folder with one component (`DASHBOARD.md` # Folder chooser). It reads one level at a time:

```
GET /api/v1/me/folders?source=personal&path=Documents
→ 200 OK  { "folders": [ { "name": "Notebooks" }, { "name": "Taxes 2026" } ], "truncated": false }
GET /api/v1/me/folders?source=personal
→ 200 OK  { "folders": [ { "name": "Documents" }, { "name": "Photos" }, { "name": "Projects", "missing": true }, { "name": "Recipes", "made_by_moose": true } ], "truncated": false }
```

- **Only the caller's own folders.** `source=personal` is the caller's home, through host-agent's `GET /v1/users/{username}/folders` (`BRAIN_HOST_PROTOCOL.md` # User info endpoints). `source=shared` is the household shared tree, which the brain lists itself. There is no username parameter: an admin choosing for a household app picks in the shared tree, never in another person's home.
- **The top level is filtered.** With no `path`, a personal listing has only the seven use-case folders and the folders the brain made for the caller (`made_by_moose: true`), whatever else is in the home. A use-case folder that does not exist yet is listed with `missing: true` (it is made when an app is pointed at it; `Projects` is the usual case). A shared listing's top level has only the shared use-case folders. Below the top level, every real directory is listed except names that start with a dot and symlinks (`APP_ISOLATION.md` # User content).
- **Errors.** A `path` outside the limit (a dot level, `..`, a first level that is not allowed) is `422` with `location: path`. A folder that is not there is `404`. A symlink or a file in the way is `409`.
- **Not audited.** It is a read. Any signed-in user may call it for their own home.
- **As built (#658).** `source` defaults to `personal`. The filtered top level is never `truncated`, even when the home itself was. A row in `made_folders` whose folder is gone is left out. With no shared tree on disk (the inner loop), the shared top level lists every shared use-case folder as `missing`. The brain lists the shared tree with `internal/folderlist`, which checks each level with `Lstat` inside an `os.Root`, so it never reads outside the tree and never walks through a symlink.

A **new folder** is not a separate call. The chooser sends its path in the election (below) with `new: true`, and the brain makes it when it prepares the folder sources. A new top-level folder's name may not start with a dot, may not be `bin`, and may not be taken (a `422` with `location: config.folders.<folder>`). As built (#658), "taken" includes a folder the user made by hand: when an election asks for a new folder, the brain lists the top of the owner's home first and refuses a name that is already there. host-agent then reports whether it made the folder (`made_top`, `BRAIN_HOST_PROTOCOL.md`), and a folder that appeared in between fails the install with no row written. Once host-agent has made it, the brain stores the row that lets it be chosen again (`STORAGE.md` # Folders made through moose (#655)).

#### Files (`/api/v1/files/*`)

Back the in-dashboard file manager (`FILES.md`). Scoped per session to two roots — `home` (the caller's `/home/<user>/`) and `shared` (`/srv/moose/shared/`); there is no cross-user browse, for any role (`FILES.md` # Authorization). The brain validates session + root + path-containment (rejects `..`/absolute escapes) and forwards to host-agent's `/v1/files/*`, which does the real work **as the user's UID** (`BRAIN_HOST_PROTOCOL.md` # Files endpoints). `path` is `<relative>` within the named `root`.

- **Metadata ops are Pattern A:** `POST /api/v1/files/list` (returns `{entries:[{name, dir, size_bytes, mtime, hidden}]}`), `mkdir`, `move`, `copy`, `delete`. Standard `{code, message}` errors — `permission-denied`, `not-found`, `exists`, plus `blocked-by-health-issue` (`409`, when `data-drive-missing` blocks writes) and `507 Insufficient Storage` (ties to `disk-full`, `HEALTH.md`).
- **Content ops are streaming endpoints, not jobs:** `GET /api/v1/files/content?root=&path=` streams a download; `PUT /api/v1/files/content?root=&path=` streams an upload body. The brain pipes bytes to/from host-agent without buffering whole files. This is the **deliberate ">5s = job" exception** — transport-native progress, no server-side job state — mirroring the SSE log-tail exemption. File ops are **not** audited and do **not** trigger the elevation re-prompt (`FILES.md` # Audit & elevation).

### Pattern B — Jobs

For anything that can exceed ~5s or needs progress / cancel: app install, app update, mkfs, Tailscale enrollment, OS update, large config migrations.

```
POST /api/v1/apps
  { "manifest_id": "photoprism", "scope": "household", "confirm": false, "config": {...} }
→ 202 Accepted
  { "job_id": "j_a4f7b2", "kind": "app-install", "status": "running" }

GET  /api/v1/jobs/j_a4f7b2
→ 200 OK
  { "job_id": "j_a4f7b2", "kind": "app-install", "status": "running",
    "progress": 0.42, "step": "pulling_images", "started_at": "..." }

POST /api/v1/jobs/j_a4f7b2/cancel
→ 200 OK
  { "job_id": "j_a4f7b2", "status": "cancelling" }
```

**App update (#631, `UPDATES.md` # 4 As built).** `POST /api/v1/apps/{id}/update` (no body) → `202` with an `app-update` job, the same plumbing as `start-app`. Owner, or an admin for a household app (a member on a household app is `403`). It works whether the app's `auto_update` is on or off. It answers `409` with a plain sentence when the box has nothing it can apply: no update known, one that needs the owner's approval, a manifest this moose cannot read, a blocked one (the reason the check stored), a stopped app, or a Door-2 app. The job's steps are `checking_update`, `resolving_digests`, `keeping_previous`, `stopping`, `taking_snapshot`, `writing_instance_dir`, `moving_databases` (#635, only when a managed database moves to a newer major), `provisioning_services`, `generating_override`, `compose_up`, `waiting_healthy`, `flipping_route`. A failed job's `error.message` is a plain sentence that also says whether the old version was put back. Every request is audited as `app.update`, refusals included (`LOGGING.md`). The app's DTO (`GET /api/v1/apps`, `GET /api/v1/apps/{id}`) carries `auto_update` and an `update` object: `available_version`, `status` (`available`, `needs_approval`, `needs_newer_moose`, `blocked`; `service_major` is no longer written since #635, and a row an older brain wrote with it is classified again by the next check), `reason`, `can_apply`, and the last failed update as `failed_version`, `failed_kind`, `failed_message`, `failed_at`. Since #632 it also carries `failed_count`, how many updates to `failed_version` failed in a row, and `paused`, true when the nightly window stopped trying the available version after 3 of them (`UPDATES.md` # 4 Update window). A person's update still works on a paused app and sets the count back to 0 before it runs. `state` may also be `updating` and `update_failed` (`APP_LIFECYCLE.md` # per-instance state machine), and `start-app` accepts `update_failed`.

**An update that asks for more access (#633, `UPDATES.md` # Who gets prompted # As built (#633)).** The app's `update` object also carries `wants`, `declined` and `can_approve`. `wants` is a list, empty when the new version asks for no more, filled for every status: each item has a `kind` (`internet`, `lan`, `gpu`, `device`, `folder`, `public_path`), with `device` for a device; `folder`, `mode` (`read` or `write`, what the new version gets), `change` (`new`, `write` for read to write, `whole` for one folder inside it to the whole folder) and `source` (`personal`: the owner's own folder, `shared`: the household's shared folder) for a folder; and `path` for a public path. The dashboard words them like the install screen; the brain sends no sentence for them. `declined` is true when the owner said "Keep current version" to this version. `can_approve` depends on the caller: true when the update waits for a yes, the app is running, and the caller is the owner of a personal app or an admin for a household app; an admin looking at another person's personal app gets false. For `needs_approval` the `reason` is "This version asks for more access. It waits until its owner allows it" (or "until an admin allows it" for a household app).

- `POST /api/v1/apps/{id}/update/approve` with `{"version": "<the version the person saw>"}` → `202` with an `app-update` job, the same job and steps as `POST /apps/{id}/update`, run at once whether `auto_update` is on or off. A member on another person's personal app is `404`. An admin on another person's personal app, or a member on a household app, is `403`. `409` with a plain sentence when the app is not running, when the update does not wait for a yes, when `version` is not the one the box offers now, when the app store changed what that version asks for (the new `wants` is stored, so a new read shows it), or while another change of the app runs. Every request is audited as `app.update_approve`, the `403`s and `409`s included; the job is then audited as `app.update` (`LOGGING.md`).
- `POST /api/v1/apps/{id}/update/decline` with `{"version"}` → `204`. "Keep current version": `declined` becomes true for that version. The same `404` and `403` as approve, and `409` when the update does not wait for a yes or the version is not the one offered. Not audited: it grants nothing.
- `POST /api/v1/me/update-prompt/dismiss` (no body) → `204`. The person closed the prompt without choosing. It is stored on the session, and `GET /api/v1/me` then carries `update_prompt_dismissed: true` (left out when false). A new sign-in is a new session, so the prompt comes back then.

**What the updates did, and the rollback by hand (#634, `UPDATES.md` # 4 As built (#634), # 6).** The app's `update` object also carries `failed_overnight` and `failed_acked` (the nightly window made the update that failed; a person closed the tile's banner about it), and, while the last good update can be rolled back, `updated_from`, `updated_at`, `updated_overnight`, `rollback_until` (7 days after `updated_at`) and `can_rollback` (the app is `running`, `stopped` or `failed`, and the caller is the owner, or an admin for a household app). After the 7 days the five fields are gone.

- `POST /api/v1/apps/{id}/rollback` (no body) → `202` with an `app-rollback` job. It puts the app back on `updated_from`, with its data from `updated_at`; data saved since is lost. It turns the app's `auto_update` off. A member on another person's personal app is `404`, a member on a household app `403`, and `409` with a plain sentence when there is nothing to go back to (never updated, the 7 days are over) or the app is busy. Audited as `app.update_rollback` (`LOGGING.md`). The job's steps: `checking_rollback`, `restoring_snapshot`, `compose_up`.
- `POST /api/v1/apps/{id}/update/acknowledge` (no body) → `204`. Closes the tile's banner about the last failed update: `failed_acked` becomes true until the next failure. The app-control gate. Not audited.
- `POST /api/v1/me/updates-seen` (no body) → `204`. The person saw the toast about the apps updated overnight. `GET /api/v1/me` then carries `updates_seen_at`, in unix seconds (left out when never).

Status values: `running`, `completed`, `failed`, `cancelled`, `cancelling`, `stalled` — same vocabulary as host-agent jobs. On `completed`, the response carries `result`. On `failed`, an `error` with `code` + `message`.

**Owner-scoping on install (`DASHBOARD.md` # the apps model).** `scope` is `"household"` or `"personal"`. Members may only install `personal` instances (a `household` request is `403`); admins choose, defaulting to `household` when omitted. The owner is always the calling user — there is no "install on behalf of" parameter. Installed instances carry `owner_user_id`, `owner_username`, and `scope` in the `GET /api/v1/apps` / `:id` DTO; `GET /api/v1/apps` is scoped to the caller (own personal + all household; admins see all), and `GET /api/v1/apps/:id` returns `404` (not `403`) for a personal instance the caller doesn't own, so existence isn't disclosed.

**The install `config` body carries the user's elections: folder sources, subfolders, mail binding, and user-supplied config values.** Setup-field answers (`APP_MANIFEST.md` # D4) arrive keyed by `app_env`, e.g. `"config": { ..., "fields": { "OPENAI_API_KEY": "sk-…", "OPENAI_MODEL": "gpt-4o-mini" } }`. The brain validates against the manifest (every `required` field present and non-empty, `enum` values within `options`, no unknown `app_env`, and every `requires` group met) → `422` on failure; on success it stamps each value into the target service's `environment:` in the compose override, under the `app_env` verbatim, before the first `compose up`. Secret-field values are persisted like `MOOSE_SECRET_*` and never returned by any read endpoint.

**Folder elections after #655 (as built in #657).** Each item of `config.folders` is `{ "folder": "notes", "source": "personal", "path": "Notes/Obsidian", "new": false, "skip": false }`. `path` is the folder the user chose, relative to the top of the home (personal) or of the shared tree (shared), and may be any path inside the folder limit (`APP_ISOLATION.md` # User content); it replaces `subfolder`, which stays accepted for a dashboard from before #655 and means `<Folder>/<subfolder>`. A request with both is a `422`. `new: true` asks the brain to make a top-level folder that does not exist (# Folder chooser). It only matters for the first level, because that is the level that gets a row: a missing deeper level under an allowed folder is made when the folder is prepared, with or without `new`, as a missing suggested folder is today. `skip: true` leaves out an `optional` folder; on a required folder it is a `422`. Extra folders are a list of their own, `config.extra_folders: [ { "source": "personal", "path": "Recipes" } ]`, only for an app whose manifest declares `extra_folders`; the brain picks the `/moose/extra/<Name>` names (`APP_MANIFEST.md` # `folders`). An extra folder's 422 has `location: config.extra_folders[<i>]`. A household instance accepts only `source: shared`, as before.

What the brain checks, as built (`internal/api` `resolveElections`): every level of `path` is a plain name, with no empty level, no level that starts with a dot, and no colon or dollar sign (a colon would break the compose bind `<host>:<container>:<mode>`, and compose would read `$X` as a variable). For a personal source the first level is a use-case folder (the six and `Projects`), a folder made through moose for the owner (`STORAGE.md` # Folders made through moose), or a new one with `new: true`; a new one may not be named `bin` or `Shared`, and cannot start with a dot. For a shared source the first level is a shared use-case folder, and `new` does not apply. `new: true` on a name that is already a use-case folder or already has a row is accepted, so a retry after a failed install does not fail here. `new: true` on any other name that is already at the top of the owner's home is a `422` (#658): it is a folder the user made by hand. The same extra folder twice (same source and path) is a `422`. Each 422 message names the folder, for example "For the Projects folder, …". Since #658 the dashboard sends `path`, `new` and `skip` from the folder chooser, and `config.extra_folders` for an app that declares `extra_folders`.

**Every `config` 422 names the part of the request it blames.** The problem body's `errors[0].location` is one of `config.fields.<APP_ENV>`, `config.ai_bindings.<slot>`, `config.requires[<i>]` (an index into the install plan's `requires`, which are the same groups in the same order), `config.mail_provider_id`, or `config.folders.<folder>`. `errors[0].message` and `detail` carry the same plain text as before. A client routes on `location` and only shows the message: the install flow uses it to open the step that owns the part (`INSTALL_STEPS.md` # 1, Errors), so a change of wording never breaks the routing. `PUT /api/v1/apps/{id}/config` uses the same locations for the same checks.

**`config.ai_bindings` fills AI slots from the caller's AI accounts** (`INSTALL_SETUP.md` # 1 and # 5). It is a list of `{ "slot": "ai.anthropic", "account_id": "…", "models": { "model.chat": ["claude-sonnet-5"], "models.embedding": ["a", "b"] } }`, one per slot. `slot` is `kind.protocol` from the manifest's roles, and `models` maps a model setting the slot declares to model ids: exactly one for `model.<type>`, one or more for `models.<type>`. A setting left out gets the provider's default for its type, or, for an `openai_compatible` account, the account's own model names for that type (all of them for a `models.<type>` list, the first for a `model.<type>`). A model id that is not in the provider data is accepted. The brain resolves each binding into the slot's `app_env` values: `api_key` gets the account's key (nothing for a keyless OpenAI-compatible account); a compatible `base_url` gets the account's base URL, else the provider's `openai_base_url`; a native `base_url` gets the account's base URL or nothing; each model setting gets its ids, a list joined with the field's separator. The resolved values are stored and injected like typed values, with the field's secret flag, and the bindings are stored too (`instance_ai_bindings`). Every refusal is a `422` that audits `app.install` with `success=false`:

- `config.ai_bindings: this app has no AI slot "<slot>"`, and `config.ai_bindings: slot <slot> is given more than once`.
- `config.ai_bindings: pick an AI account for slot <slot>`, and `config.ai_bindings: no such AI account` for a missing id or another user's (a household app uses the installing admin's accounts).
- `config.ai_bindings: the account "<label>" does not work with this app's <slot> slot`: a native slot needs a provider with that `native_protocol`, and the compatible slot an `openai_compatible` account or a provider with an `openai_base_url`.
- For an account whose provider has left the provider data: `config.ai_bindings: the provider of the account "<label>" is not in the provider list now, so it cannot fill the <slot> slot` on a native slot, and `… is not in the provider list now. Give the account its own base URL, or pick another account` on the compatible slot when the account has no base URL of its own.
- `config.ai_bindings: the <slot> slot of this app does not take <setting>` for a `models` key the slot does not declare.
- `config.ai_bindings: pick a model for <title>` when a setting has no ids and the provider has no default for its type (an `openai_compatible` account never has one); `pick exactly one model for <title>`; `pick at least one model for <title>`; `a model name for <title> is empty`; `a model name for <title> must not contain line breaks or control characters`; `model "<id>" is picked twice for <title>`; `model "<id>" for <title> contains "<sep>", which this app uses to separate models`.
- `config.fields: <APP_ENV> is filled from an AI account, so do not also send a value for it`: a bound slot's fields may not also get a non-empty typed value. Typed values for role fields without a binding stay allowed, so an install works with no provider data.

**`requires` is checked on the resolved values.** The values a binding filled count. A group is met when at least one of its fields has a non-empty value after the answers are resolved; model fields never count (`APP_MANIFEST.md` # D4 # Roles and requires). The first unmet group is a `422`. A group that is exactly the kind `ai` answers `config.fields: pick at least one AI service`; any other group lists the titles of its fields, `config.fields: fill in at least one of: Search key, Search server`. Like every other rejected install election, it audits `app.install` with `success=false`.

**`GET`/`PUT /api/v1/apps/{id}/folders` change the folders after install (#655, built in #659).** `GET` returns each declared folder with its current choice (`source`, `path`, or `skipped: true`), the extra folders with their `/moose/extra/<Name>` names, and the manifest's `mode`, `optional` and `extra_folders`, so the app page can draw the control without the install plan. `PUT` takes the full set, in the same shape as the install's `config.folders` and `config.extra_folders`, with the same checks and the same `422` locations. It is a full replace, not a partial update: there are no secrets here, so the client always has the whole state to send. The brain prepares any new source as install does, rewrites the override, and recreates the app's containers, so `PUT` is a job (`app-folders`, steps `preparing_folders`, `generating_override`, `compose_up`, `waiting_healthy`), like `PUT /api/v1/apps/{id}/config`. A `PUT` that changes nothing is `204` with no job. `GET` has the app-control gate (admin for any app, owner for a personal app). `PUT` has the stricter gate of an update's yes (`UPDATES.md` # Who gets prompted # As built (#633)): the owner for a personal app, an admin for a household app. An admin on another person's personal app gets `403`, audited, because pointing a folder somewhere new gives the app that person's files, which only they may allow; the folder chooser also lists only the caller's own home. A folder grant is an app permission, so every `PUT` audits success and failure, as `app.folders_change` with the old and new paths (`LOGGING.md`). An app whose manifest declares neither `folders` nor `extra_folders` answers `409`: its user-namespace tier is fixed for the life of the instance (`APP_ISOLATION.md` # User-namespace tiers), and adding a first folder would change it.

As built (#659, `internal/api/appfolders.go`): `GET` answers `{ scope, can_change, folders, extra_folders_mode, extra_folders }`. Each item of `folders` has the install plan's folder fields (`folder`, `mode`, `optional`, `subfolder_default`, `sources`) plus `source`, `path` and `skipped`. Each item of `extra_folders` is `{ name, source, path }`, and `extra_folders_mode` is the manifest's `extra_folders`. `can_change` is the `PUT` gate, so the page shows the list read-only to an admin on another person's personal app. An app with no folders, and a Door-2 app, answers `200` with empty lists, and the page hides the section; `PUT` on either is the `409`. `PUT` is also `409` while the app is installing, updating or being removed. A place the app binds now (its exact source and path) passes the check as it is, so a folder chosen under an older rule can be kept; other folders under its top folder still have to pass. A rollback by hand keeps the change (`UPDATES.md` # The rollback by hand). An extra folder the app has keeps its `/moose/extra/<Name>`; a new one takes a free name. The job's steps are `preparing_folders`, `generating_override`, and for a running app `compose_up` and `waiting_healthy`. A stopped or failed app gets the new folders at its next start. The audit metadata is `changes: [{ folder, old, new }]`, where a place reads `personal:Notes/Obsidian` or `shared:Documents`, `""` means not used, and an extra folder is `extra/<Name>`. A `PUT` that changes nothing writes no record. The job applies the choice only to the version it was checked against: if the app was updated or rolled back in between, the job fails and changes nothing. A save writes the override and `.env`, and the previous generation's copies when there are any, all or none.

**`GET`/`PUT /api/v1/apps/{id}/config` edit the values after install.** `GET` returns the field schema plus current non-secret values; a secret field reports `"set": true|false` but never its value. **`PUT` is a partial update, not a full replace**. This matters because the client can never read a secret back, so it cannot resubmit it. An `app_env` **omitted** from the request keeps its stored value; a field present with a non-empty value sets it; a field present with an explicit empty string (an optional field only) clears it. **`required` is validated against the resulting state, not the request**: a required field is satisfied by a value already stored, so editing one field never forces the user to re-enter a secret they can't see, and a required secret can only be *replaced* (by sending a new value), never accidentally blanked (an empty string on a required field is a `422`). The same per-field validation as install otherwise applies (enum within `options`, no unknown or reserved `app_env`). **`requires` is checked as "no worse":** an edit that leaves a group unmet which was met before it is a `422`, `config.fields: keep at least one AI service` for the `ai` kind group or `config.fields: keep at least one of these filled in: <titles>` for any other. A group that was already unmet (an app installed before `requires`, or before this check) does not block an unrelated edit. `GET` returns each field's `role` and `separator` and the top-level `requires` groups, with the same meaning as on the install plan. `PUT` rewrites the override and restarts the app so the new environment takes effect. It is a job, since `compose up` recreates containers. Both follow the app-control gate (admin for any app, owner for a personal app: the same gate as stop/start and the secret reveal); a config change is an elevation-class mutation and audits success and failure (`CONTROL_PLANE.md`).

**`GET`/`PUT /api/v1/apps/{id}/config` also carry the app's AI bindings** (`INSTALL_SETUP.md` piece 4). `GET` adds:

- `ai_bindings`: `[{ slot, account_id, mine, account_label?, provider_id, models? }]`, ordered by slot. `mine` is true when the account is the caller's. Another user's account comes without `account_label`, and the UI calls it "Someone else's account". A slot that has values but no binding (typed by hand) is not listed.
- `needs_setup` and `missing`: `missing` is one plain sentence per thing the app lacks, `Fill in <title>.` for a `required` field with no value, `Pick at least one AI service.` for an unmet group made only of `ai` kinds and slots, and `Fill in at least one of: <titles>.` for any other unmet group. `needs_setup` is true when `missing` is not empty. The same flag is `needs_setup` on every instance of `GET /api/v1/apps` and on `GET /api/v1/apps/{id}`.

`PUT` takes `{ "fields": {…}, "ai_bindings": [ … ] }`. `ai_bindings` is in the install shape. A listed slot is replaced: its binding with the new one, and its fields with the values the new binding gives (a field the binding gives no value is cleared). A slot sent with an empty `account_id` is cleared: its binding and its values go. A slot not listed is left alone. Fields and bindings are resolved and checked together, then `required` and the "no worse" `requires` rule see the result, so a swap from one provider to another is one save and one restart. The request is checked at once, and every 422 above comes back synchronously. The job then resolves it again under the app's lock, from the values, bindings and account rows as they are then, and stores the values and the bindings in one transaction before the override is rewritten. If the account was deleted in between, the job fails with `config.ai_bindings: no such AI account`, or, when the delete lands between that read and the write, with `an AI service account this app uses was deleted while saving, so nothing was changed. Check the settings and save again`. Nothing is written in either case. The 422s are the install ones above, with two more:

- `config.fields: <APP_ENV> is filled from an AI account, so do not also send a value for it` for a non-empty typed value of a field whose slot is listed in `ai_bindings`, or whose slot is bound now and not listed. An empty typed value for such a field is ignored.
- `config.ai_bindings: slot <slot> is given more than once` counts a clear and a binding for the same slot.

The provider data is read only when the request has `ai_bindings`.

#### Email accounts after an edit or a delete

`GET /api/v1/mail-providers` gives each account `used_by`, the apps bound to it, as for AI accounts. `PUT /api/v1/mail-providers/:id` returns the account plus `job_id` when the edit changes what the bound apps' `MOOSE_MAIL_*` lines hold (host, port, username, password, from address, encryption): a job (kind `mail-provider-restamp`) re-stamps those apps' `.env` and restarts the running ones. A label or preset change starts no job. `DELETE /api/v1/mail-providers/:id` is 204 when no app used the account, and 200 `{ "job_id": "…" }` when apps did: the bindings go with the account, and a job (kind `mail-provider-delete`) drops the lines from those apps and restarts the running ones (`SERVICE_PROVISIONING.md` # BYO outgoing mail).

#### Deleting a user

`DELETE /api/v1/users/:id` takes the user's email and AI accounts with it, and treats the apps those accounts reached as an account delete does. The values the user's AI accounts gave each app are cleared in the same store transaction as the user row, and the app bindings to the user's accounts are read inside it. Then a job (kind `user-delete`, step `updating_apps`) drops the `MOOSE_MAIL_*` lines of the apps bound to the user's email accounts, rewrites the compose override of the apps their AI accounts filled, and restarts each running app once. If an app's override cannot be rewritten, its mail lines still go and it is still restarted, and the job fails with a message that names it. The Users screen follows the job and shows how it went. The answer is `200 { "job_id": "…" }` when the delete reached an app, and `204` with no body when it reached none. The apps may belong to anyone, for example a household app that used the user's key. The delete is refused with a 500 that names the app, and nothing is deleted, when a binding from before bindings recorded their fields cannot be matched to its fields: the same rule as `DELETE /api/v1/ai-accounts/:id`. When the host step fails and the user row is put back, their accounts, bindings and cleared values are put back too. A slot or app that someone rebound while the host step ran keeps its newer binding and values.

**Warn, don't block, on duplicate install (`DASHBOARD.md` # warn, don't block).** A `POST /api/v1/apps` with `confirm` unset/false, when an instance of that manifest already exists that the caller can see (a household instance or their own personal one), returns `409 Conflict` with `code: "duplicate-install"` and an `errors` array summarizing the existing copies. The UI surfaces "open it" vs. "install your own copy"; the latter retries the same request with `confirm: true`, which skips the check.

**The two install endpoints are intentionally asymmetric.** `POST /api/v1/apps` (catalog, Door-1) takes `scope` **and** `confirm`. `POST /api/v1/apps/custom` (pasted compose, Door-2) takes `scope` but **not** `confirm` — a custom install synthesizes a fresh manifest id with a random suffix on every paste, so two custom installs can never collide and the duplicate warning never applies.

Some brain jobs internally delegate to host-agent jobs (an app install does brain-side work; a `mkfs` is essentially a passthrough). The brain owns its own job ID space; the host-agent job ID is an internal implementation detail.

**The rule:** if a route can exceed ~5 seconds, it's a job. Bias toward "make it a job" when uncertain.

### Pattern C — SSE (server → client streams)

Three distinct stream types:

**1. Per-resource log / progress tails.**

```
GET /api/v1/jobs/j_a4f7b2/log         — install/update/mkfs output
GET /api/v1/apps/:id/log              — container log tail (forwarded from Docker)
GET /api/v1/services/smbd/log         — Tier-2 service log (forwarded from host-agent journalctl)
```

For app and service logs, the brain is a transparent forwarder over the host-agent SSE stream (`BRAIN_HOST_PROTOCOL.md` Pattern C). Events flow end-to-end with no translation; the brain re-emits IDs from its own monotonic counter so dashboard `Last-Event-ID` replays work even across brain restarts.

**2. Global event stream — dashboard liveness.**

```
GET /api/v1/events
→ Content-Type: text/event-stream

  id: 1
  event: app.state_changed
  data: {"instance_id":"...","state":"running","prev":"installing"}

  id: 2
  event: update.available
  data: {"instance_id":"...","from":"2.4.1","to":"2.4.2"}

  id: 3
  event: drift.surfaced
  data: {"surface":"smbd","desired":"enabled","actual":"disabled"}

  id: 4
  event: health.issue_raised
  data: {"id":"data-drive-missing","severity":"error","summary":"Your data drive isn't connected."}

  id: 5
  event: health.issue_cleared
  data: {"id":"data-drive-missing"}
```

As built (#631), the update events are one kind, `app.update_changed` with `{"instance_id": "..."}`: the update check found or cleared a version, or an update failure was recorded. Like the other app events it is a refetch trigger; the version and the class are on the app's DTO. The update's state moves (`updating`, back to `running`, `update_failed`) are `app.state_changed`. The `update.available` example above is the older sketch.

One long-lived stream per dashboard tab. Carries typed events for: app lifecycle transitions, updates available / applied / failed, drift surfaces, peer / mesh events (when mesh ships), Tier-2 service state changes, **health issues raised / cleared / updated** (see `HEALTH.md`), user notifications.

**Blocked-operation responses.** When a request is refused because a health issue's `blocks_writes` / `blocks_apps` / `blocks_users` flag is set, the brain returns `409 Conflict` with `{code: "blocked-by-health-issue", issue_id: "...", message: "..."}`. The UI uses `issue_id` to link the user from the failed action back to the banner explaining why.

**Event `kind` values are enumerated in the API schema.** No untyped `{type, data}` blobs. Adding a new event kind is an API-version-bumping change.

**Reconnect resilience.** Same as host-agent: monotonic event `id`, rolling buffer (~256 KB per stream), client sends `Last-Event-ID: <n>` on reconnect, brain replays from `n+1`. If the gap exceeds the buffer, brain emits one `{"lost": true}` event and resumes from current.

**Stream cap.** Brain enforces ≤16 concurrent SSE streams per session — backstop for buggy dashboards or many open tabs. Excess connections receive `429 Too Many Requests`.

**3. Live system-resources stream — on-demand, not persisted.**

```
GET /api/v1/system/live
→ Content-Type: text/event-stream

  event: sample
  data: {"cpu_pct":12.4,"load":[0.42,0.51,0.48],
         "mem":{"used_bytes":7513882624,"total_bytes":16728338432,"available_bytes":9214455808},
         "net":[{"iface":"enp3s0","rx_bps":812000,"tx_bps":143000}],
         "disk":[{"dev":"sda","read_bps":410000,"write_bps":92000}],
         "uptime_s":84021}
```

Available to **every** signed-in user — host-level state isn't per-user data (`LOCAL_ANALYTICS.md` # Privacy model). The brain polls host-agent's `GET /v1/system/resources` (`BRAIN_HOST_PROTOCOL.md`) once per second, diffs the raw counters into the rates above, and fans out to all subscribers from one upstream poller. **Wire units are SI:** `*_bps` are bytes/second, `*_bytes` are bytes, `cpu_pct` and `load` are floats; the UI does the human formatting (KB/s, GiB). The stream opens on the first subscriber and the brain stops polling when the last disconnects (zero idle cost).

**Storage fullness is a one-time poll, not this stream.** The same panel's Storage bars (how full each disk is) read `GET /api/v1/system/storage` — a plain huma JSON endpoint (in the OpenAPI spec, so its TS types are generated) returning `{ "disks": [ { "label", "free_bytes", "total_bytes" } ] }`, the brain's pass-through of host-agent's `SystemStatus.Disks` (`BRAIN_HOST_PROTOCOL.md` # GET /v1/system/status). Disk fullness doesn't move at the 1 Hz gauge cadence, so the panel fetches it once on open rather than subscribing — same one-shot read the install-plan dialog already does for free bytes. Every signed-in user, no role gate.

**What the box is running is a separate one-time poll.** `GET /api/v1/system/version` answers "which versions is this box on", across all three components rather than just the brain: `{ "version", "commit", "host_agent_version"?, "ui_image"? }`. `version` + `commit` are the brain's own build identity, compiled in (`BUILD.md` # Versioning); `host_agent_version` comes from the host round trip (`BRAIN_HOST_PROTOCOL.md` # GET /v1/system/status); `ui_image` is the image reference pinned in the staged control-plane compose — the same declaration the brain reconciles to, and the one the control-plane updater rewrites (`UPDATES.md` # 8.3). Every signed-in user, no role gate: build identity is not per-user data.

**Starting a control-plane update is an admin-only pair of routes.** `POST /api/v1/system/update` with `{ "brain_image"?, "ui_image"? }` starts the update (`UPDATES.md` # 3) and answers `202` with the job: `{job_id, kind, status, started_at}`. `GET /api/v1/system/update/{job_id}` polls it, and once it ends carries `error` `{code, message}` plus `result` `{brain_changed, ui_changed, reverted, failure_mode, revert_error}` — "it broke at the health check and the box was put back" is the answer the admin needs. Refusals: `403` for a member, `422` for no refs or a malformed one, `409` when an update is already running, `502` when host-agent cannot be reached. Starting an update is elevation-class, so the start and every refusal are audited; `success` on that record means "the update started", not "the update worked".

**Update now is a third admin route, with no body (#488).** `POST /api/v1/system/update-target/apply` answers `202` with the same job shape. host-agent applies the target its own update loop already fetched and checked, the one the window would apply, so the browser never sends an image reference. Since #509 that includes an OS release already installed in the other slot (`os.state: installed`), whose switch restarts the box after the control plane; the job returned is the first one started, and the OS outcome is read from `os.last`: `POST /api/v1/system/update` takes refs from the caller, which is the wrong trust boundary for a button. Refusals: `403` for a member, `409` when another job holds the lock (an update, or an OS install or switch, or a boot still on trial) or when there is nothing to apply (no `available` control plane and no installed OS release), `502` when host-agent cannot be reached. Audited like the start above, on success and on every one of those refusals. The outcome is read from `GET /api/v1/system/update-target`, whose `last` names the job by its id and outlives the brain the update replaced (`BRAIN_HOST_PROTOCOL.md` # Update-target read). The same read carries `zone`, the box's time zone the window is read in, and, since #632, `hold_until` while the brain holds the OS switch for its nightly app updates (`UPDATES.md` # 7 Reboots). While that hold is live, an Update now whose only work is the OS switch is accepted with an empty `job_id`: the switch waits for the hold, and the dashboard follows the read. Settings → System is the dashboard surface for all of this.

**The job id is host-agent's, not the brain's** (`BRAIN_HOST_PROTOCOL.md` # Pattern B, as built). The brain does not wrap this in one of its own Pattern B jobs, because the brain is one of the two containers being replaced — a brain-side record would die halfway through the operation it was tracking. Polling goes through to host-agent, which stays up, so the status read still works after the brain has been recreated.

**The target is two explicit image refs in the request.** There is no release-manifest poll and no cloud call behind this endpoint yet; the box↔cloud credential that would need is still undesigned (`NEXT.md`, Tier 1). The dashboard does not use it: its Update now is the route above.

**The two optional fields are omitted when unknown, and absent means "could not read it", never "not installed".** The endpoint deliberately degrades instead of failing whole — unlike `/system/storage`, where a host failure is a 502. The brain's own version is always available and is the one an updater needs first, so a dead host-agent or a dev box with no staged compose must not cost the caller the fields that are still true. A caller that needs to distinguish "unknown" from "old" checks for the field's presence, which is why these are `omitempty` rather than empty strings.

**No reconnect replay.** This channel is exempt from the `Last-Event-ID` buffer below — replaying stale samples is wrong for a live gauge. A reconnecting client resumes at the next live `sample`; the first event after any connect reports `cpu_pct`/`*_bps` rate fields as `null` (no prior sample to diff against), with real rates from the second sample on. It still counts against the ≤16-stream cap.

#### Deploys of a built app (#727)

An app moose builds from its owner's folder (`APP_HOSTING.md` # Publish a folder). Every route answers 404 when app hosting is off, and for an app that is not the caller's own. `GET /me` has `app_hosting: true` when the caller can use it.

- `GET /api/v1/apps/address?name=My%20Trip` answers `{"slug": "my-trip", "free": true, "domain": ".box.example.app"}`: the name cleaned, whether it can be a new app's address, and what comes after it. When it cannot, it has `reason`, in words for the user, and `suggestion`, a free one near it.
- `POST /api/v1/apps/from-folder` with `{"folder": "Projects/site", "slug": "my-trip"}` makes the app and starts its first publish. It answers with the app. `slug` is optional: without it the address is made from the folder's name. One that cannot be had is a 409 with the same words as `reason` above (location `slug`), and no app is made.
- `GET /api/v1/apps/{id}/deploys` has the folder, the port the owner gave, and the last deploys, the newest first. A deploy in the state `needs_input` stopped before the build, and its `missing` lists the settings it needs: `{"name", "title", "description", "secret"}`.
- `POST /api/v1/apps/{id}/deploys` publishes again, with an optional `port`.
- `POST /api/v1/apps/{id}/deploys/{number}/cancel` stops one that is copied, waits or builds, and answers 409 later than that.
- `GET /api/v1/apps/{id}/deploys/{number}/log` is a stream. Each frame is `data: {"text": "..."}` with one or more whole lines, and its `id` is a place in the log, so a reconnect goes on from there. An `event: end` comes when the deploy is over.
- `GET /api/v1/apps/{id}/settings` answers `{"settings": [{"name": "REGION", "secret": false, "value": "eu"}]}`: what the owner typed. A secret one has no `value`. `missing` is what the newest publish asked for and still has no value, so a page can ask before or after the first publish.
- `PUT /api/v1/apps/{id}/settings` with `{"set": [{"name", "value", "secret"}], "remove": ["NAME"]}` changes some of them and answers the new list. A name is in capital letters, and not one that moose or the system sets (422). A secret stays secret until it is removed. The app gets the change with its next publish. It is audited as `app.config.update`, with the names only. `GET /api/v1/apps/{id}/config` of a built app has no fields, and its `PUT` answers 409.
- `GET /api/v1/apps/{id}/at-risk` answers `{"folders": ["/app/uploads"]}`: folders inside the app's container that hold what looks like data and that the next publish would lose (`APP_HOSTING.md` # Data that would be lost). The list is empty when there is nothing, when the app was never published, and when moose could not look. Asking can take up to 10 seconds, so the app page must not wait for it.

The event `app.deploy_changed` (`instance_id`, `number`, `state`) says a deploy moved on. In the app list, `built` marks such an app, and `unpublished` one that never had a working version.

### Pattern D — WebSocket (future, reserved)

Reserved for the web terminal (`NEXT.md` Tier 3). HTTP upgrade on the same server. No v1 pre-design. The terminal has its own security implications (root PTY = root on host) that need separate design — `AUTH.md` already locks the gating gesture (re-type dashboard password for a root shell).

## API discipline

**Authentication.** Opaque `moose_session` cookie (per `AUTH.md`). No bearer tokens, no JWTs. The cookie carries the SSE handshake and the future WebSocket upgrade — no separate auth path. CSRF is handled by `SameSite=Strict` on the cookie plus an `Origin` check on state-changing requests.

**Versioning.** The API is **versioned and additive**, not lockstep. Brain serves under `/api/v1/...`. Minor versions are additive — fields are added, never removed or repurposed. The UI bundle declares the API minor it requires (in `version.json`); brain accepts any UI built against `v1.X` where `X ≤ current_minor`. Breaking changes go to `/api/v2`, which the brain serves alongside `/api/v1` during the deprecation window.

This is deliberately *not* lockstep with the brain version. The UI and brain ship as separate images on a shared release channel (`WEB_UI.md` # "deploy + update flow") and iterate at independent cadences. Most UI ships don't move the brain; most brain ships don't move the UI.

**The `426 Upgrade Required` path is the in-tab safety net.** When the user has a dashboard tab open and the UI container updates underneath them, the next API call from the stale tab may declare a `version` the brain no longer supports (or the inverse — the UI just updated to require an API minor the brain doesn't yet serve, during a coordinated ship between minor pull and brain restart). On `426`, the UI shows "moose updated — refresh to continue."

**As built (#488): the `426` path is not built.** The brain never returns `426`, and the dashboard handles only `401`. What stands in for it is narrower: the tab that pressed Update now on Settings → System waits for the job to end, and reloads itself once when the update replaced the UI (`result.ui_changed`), so it runs the new bundle. Other open tabs keep the old bundle until someone reloads them. API minors only add fields, so an old bundle keeps working against a newer brain; the case it cannot cover is a new UI that needs a field an old brain lacks, which a coordinated ship does not produce because the brain and the UI share one version (`BUILD.md` # Versioning).

**Public-API posture.** The API the dashboard uses **is** the API a future CLI, third-party app store, or external tool will hit. Concretely:

- Stable URLs, stable error codes, stable event `kind` values.
- No hidden auth shortcuts the dashboard uses but external callers can't (e.g. no "internal" routes outside `/api/v1/`).
- The one carve-out is **operational probes**, which are not API at all (below).
- Rate-limit and abuse posture is locked below (# Rate limiting & abuse) — public-callable from day one means external callers (CLI, third-party stores) need a predictable throttling contract, not just the dashboard.

**Operational probes live outside the API.** `GET /healthz` is the brain's liveness probe: unauthenticated, no versioning promise, absent from the OpenAPI document and the generated TS client. It answers 200 as soon as the HTTP server is answering and checks **nothing** — not SQLite, not Docker, not Caddy, not host-agent. Its caller is the control-plane updater, which waits on it after recreating the brain and reverts both control-plane images if the wait times out (`UPDATES.md` # 3 step 3d), so a dependency check here would roll back a healthy new brain because some unrelated subsystem was sick — and roll it back to an old brain facing the same sick subsystem. Dependency health is a different question with its own surface: `GET /api/v1/health` (`HEALTH.md`), admin-gated and structured.

This does not weaken the public-API posture above. That rule bans routes the *dashboard* uses that an external caller cannot; the dashboard never calls this one. Reach is narrow by construction: Caddy proxies only `/api/*` and `/_moose/*` to the brain, so `/healthz` is not routable from the LAN — the callers who can reach it are on the box's Docker network or on the box itself.

**Codegen.** Split. **Server-side OpenAPI 3 emission lands from day one** — the brain is written using [`huma`](https://huma.rocks), a Go web library that produces an OpenAPI schema as a byproduct of handler registration. Typed request/response Go structs *are* the schema; there is no hand-maintained `openapi.yaml`. The schema is emitted reproducibly **without a running brain** by `make openapi` (`cmd/openapi-gen` → `api.OpenAPIDocument()`), committed at `api/openapi.{json,yaml}`, and held fresh by a CI gate (`make openapi-check`, mirroring `fmt-check`); it is also the substrate for the breaking-change CI below. **Client-side codegen landed in issue #52** — the UI's wire types are now generated from the committed spec via [`openapi-typescript`](https://openapi-ts.dev) (`web-ui`'s `npm run gen:api` → `src/generated/openapi.ts`), and `web-ui/src/api.ts` aliases them under the names the dashboard imports, so call sites are unchanged. The hand-written `fetch` wrapper **stays** — it owns the `ApiError` mapping + 401 handling; a typed `openapi-fetch` *client* (which would rewrite every call site's `{data,error}` handling) remains deferred. The raw SSE streams (`/api/v1/events`, `/api/v1/system/live`) bypass huma, so their event payloads aren't in the spec and their TS types stay hand-maintained (typed SSE is a separate follow-up).

### CI enforcement

The additive-minor discipline above is a *contract* — with in-flight UI tabs during a moose update, and with external callers (third-party stores, CLI, future tooling) per the public-API posture. The cost of breaking it is paid by callers, not the change author. Discipline-by-convention decays; CI is the mechanism that internalizes the cost so a breaking change can't merge silently.

**Mechanism: generated OpenAPI + `oasdiff breaking`.**

On every PR, CI:

1. Builds the brain and writes `openapi.json` (a `make openapi` target or a tiny Go binary that calls `api.OpenAPI()`).
2. Runs `oasdiff breaking origin/main:openapi.json HEAD:openapi.json`. Non-zero exit = breaking change detected = build fails.

[`oasdiff`](https://github.com/tufin/oasdiff) (Tufin, Apache-2.0) has a closed, rule-based notion of "breaking": response field removed; response field type changed or narrowed; enum value removed; endpoint removed; request field newly required; optional response field becoming nullable; error-code enum value removed; etc. The check is **structural, not heuristic** — it sees the declared schema, not a sampled set of responses. A field declared in a Go struct is in the schema whether any test exercises it or not; an enum value listed in a Go type is in the schema whether any test fires it or not.

**Two nudges to make this work cleanly:**

- **Event `kind` and error `code` are first-class Go enum types**, each registered in a single file (`events/kinds.go`, `errors/codes.go`). Each appears in OpenAPI as a named enum schema; oasdiff catches removals from either set the same way it catches field removals.
- **PR template includes a "does this change `/api/v1`?" checkbox.** If checked, the reviewer is on the hook for confirming the change is deliberate — mechanical CI catches the schema, the checkbox catches *intent* (e.g., a copy-paste accident that happens to produce a clean diff).

**Why generated, not hand-written OpenAPI.** A hand-written `openapi.yaml` becomes a second source of truth that drifts from the Go code — and the drift isn't caught until a PR breaks something real for a caller. Generated-from-types makes drift structurally impossible: the schema is the byproduct of the code that serves it.

**Why this over snapshot-testing responses.** Snapshot tests verify what they call. Coverage gaps — endpoint never tested, enum value never observed, error response shape, omitted optional fields — silently let breaking changes through. The schema diff is the contract diff; the snapshot diff is "did anything I happened to look at change?"

**No escape hatches.**

- No "let this one through" CI flag. Bypass is "move to `/api/v2`," not "skip the check."
- No grace period for newly-added enum values to be removed later. Once landed, additive forever.
- No "internal" routes outside `/api/v1` that escape the discipline. Public-API posture is from day one.

**Debuggability is a first-class design constraint** (inherited from `BRAIN_HOST_PROTOCOL.md`). Anything the dashboard does is reproducible with `curl` and a session cookie:

```
curl -b "moose_session=..." http://moose.local/api/v1/apps
curl -b "moose_session=..." -N http://moose.local/api/v1/events
```

Future changes that would make the protocol harder to debug from `curl` need explicit justification.

## Rate limiting & abuse

moose is closed-by-default, LAN + mesh only (`THREAT_MODEL.md` # B1) — there is no public-internet exposure in v1, so this is **not** internet-scale DoS defense (DoS is a named non-goal, `THREAT_MODEL.md` # Out of scope). The realistic threat is a **runaway or buggy client** — a dashboard tab in a reconnect loop, a CLI script polling tight, a third-party store with a bad retry config — or a compromised LAN device doing the same deliberately, grinding a modest single-node box (often an old laptop) into CPU/goroutine/memory pressure. The posture is **throttle, don't ban; in-memory state; resets on brain restart; log the source IP but never blacklist** — the same philosophy `AUTH.md` # Rate limiting set for the login path.

Three orthogonal planes, plus the login throttle that already exists:

1. **Per-session request rate** — a token bucket keyed on the `moose_session` token, governing all authenticated short requests (Pattern A, plus job create/poll/cancel). Default **120 req/min sustained, burst 60** — sized so a normal dashboard (TanStack Query + a few SSE streams + job polling) never trips it, but a runaway loop does. SSE streams and the streaming `/files/content` endpoints are **exempt** from this bucket — they are long-lived, not short requests.
2. **Per-IP request rate** — a token bucket keyed on client IP, governing the **unauthenticated** allowlist only (`/login`, `/setup`, version probe). Default **30 req/min/IP**. This sits *above* the login throttle: `/login` keeps its stricter per-username exponential backoff + per-IP bucket (`AUTH.md` # Rate limiting); this plane is the backstop so the *other* unauthenticated routes can't be hammered to burn DB/CPU work. Logs the IP, does not ban (LAN reality). **`GET /healthz` is exempt** (# API discipline — operational probes): the updater polls it once a second for up to 60s after recreating the brain, which is twice this budget, and a `429` would read as "the new brain is unhealthy" and revert a working update. The handler writes a fixed body and touches nothing, so serving it costs about what refusing it would.
3. **SSE-stream concurrency** — the ≤16 concurrent-streams-per-session cap (# Stream cap, above). This is a **separate budget from request rate**: opening a stream consumes one of the 16 slots but does *not* draw from plane 1's bucket, so a tight EventSource reconnect loop is bounded by the slot cap + reconnect interval, not by req/min.

**429 contract.** A throttled request gets HTTP `429` with the standard envelope `{ "code": "rate-limited", "message": "...", "details": { "scope": "session" | "ip", "retry_after_s": N } }` **and a `Retry-After` header** (seconds) so well-behaved external callers back off correctly. The `rate-limited` code is distinct from the login lockout's `login.lockout` (`AUTH.md`) — request throttling and account lockout are different events. The dashboard surfaces a non-alarming "moose is busy — retrying…" and auto-retries after `Retry-After` (TanStack Query backoff); this is a backstop, not a normal-operation banner.

**Mechanism.** A middleware in the brain's chain, ordered **after** auth resolves the session but **before** handlers — so it keys on the session token when authenticated, or falls back to client IP on the unauthenticated allowlist. In-memory, mutex-guarded buckets with periodic GC of idle entries; no persistence (resets on restart, like the login throttle). Plane 3 reuses the # Stream cap counter.

**What "client IP" means.** A per-IP bucket is only a throttle if the key is something the caller cannot choose. The brain reads `X-Forwarded-For` **only** when the request's immediate peer is a configured trusted proxy, and then takes the **last untrusted hop** in the chain rather than the first; from any other peer the header is ignored entirely and the peer address is the key. The trusted set defaults to loopback plus Docker's bridge pool (`127.0.0.0/8`, `::1/128`, `172.16.0.0/12`) — the brain container publishes no port, so every peer it can have is on the box's own Docker network — and is narrowed or widened with `MOOSE_TRUSTED_PROXIES`. It must stay narrower than "the private ranges": a trusted hop is skipped while walking the chain, so trusting the ranges LAN **clients** live in (`192.168.0.0/16`, `10.0.0.0/8`) would erase each client's own hop and key the whole household on Caddy's address — one device could then spend everyone's budget, the exact failure these planes exist to prevent. Caddy, as the box's edge, trusts **no** client: it declares an empty trusted-proxy set and so replaces an inbound `X-Forwarded-For` with the address it actually saw. The same rule and the same derived address govern the login throttle (`AUTH.md` # Rate limiting) and what the audit log records as a request's origin.

**Explicit non-goals (v1).** No IP banning (throttle only). No persistent or distributed limiter state (single node). No per-route custom budgets beyond the three planes — uniform until a specific route bites (no premature abstraction). No global whole-box request ceiling (per-session + per-IP suffices for 1–4 users). No per-session concurrent-jobs cap (job *creation* counts against plane 1; install/update are serialized by the lifecycle transaction owner). A per-session **file-transfer** concurrency cap for streaming `/files/content` is deliberately deferred to `NEXT.md` (those endpoints are ungoverned by all three planes; pin a counter when it bites).

## Locked decisions

- **Transport:** HTTPS via Caddy. No direct brain port exposure.
- **Wire format:** HTTP/1.1 + JSON, versioned URL prefix `/api/v1/...`.
- **API patterns:** sync request/response (A) for <5s; jobs (B) for longer or progress-reporting ops; SSE (C) for one-way streams; WebSocket (D) reserved for future bidirectional needs.
- **Authentication:** opaque `moose_session` cookie. No bearer tokens. SSE/WS auth via the same cookie.
- **CSRF:** `SameSite=Strict` cookie + `Origin` check on state-changing requests.
- **Versioning:** API-versioned, additive-minor. `/api/v1` minors only add fields; breaking changes go to `/api/v2`. UI and brain ship independently on a shared release channel (`WEB_UI.md`). UI declares `X-Moose-API-Version`; brain returns 426 if it can't serve that minor.
- **Additive-minor discipline.** Fields in `/api/v1` are never removed or repurposed. New fields are always optional. Event `kind` values are added, never removed (deprecation = stop emitting). **CI enforces via generated OpenAPI + `oasdiff breaking`** (see # CI enforcement). Bypass is `/api/v2`, not a skip flag.
- **Errors:** HTTP status + `{code, message, details?}` body. Codes are stable strings.
- **Event `kind` values are enumerated in the schema.** Adding a new kind is an API-version-bumping change.
- **SSE reconnect:** monotonic `id`, ~256 KB per-stream rolling buffer, `Last-Event-ID` replay, single `{"lost": true}` event on overflow.
- **Stream cap:** ≤16 concurrent SSE streams per session.
- **Rate limiting:** throttle-not-ban, in-memory, three orthogonal planes — per-session request rate (120/min, burst 60), per-IP request rate on the unauthenticated allowlist (30/min, with `GET /healthz` exempt), and the per-session SSE-stream concurrency cap (separate budget). `429` carries `code: "rate-limited"` + a `Retry-After` header. LAN-scoped runaway-client defense, not DoS protection (`THREAT_MODEL.md` non-goal). See # Rate limiting & abuse.
- **Codegen split.** Server-side: OpenAPI 3 emitted by the brain via [`huma`](https://huma.rocks) from day one (substrate for CI enforcement); reproducibly re-emitted server-lessly by `make openapi`, committed at `api/openapi.{json,yaml}`, freshness-gated by `make openapi-check`. Client-side: wire **types** generated from the committed spec via `openapi-typescript` (issue #52); the hand-written `fetch` wrapper stays (keeps `ApiError` + 401), so a typed `openapi-fetch` client is still deferred. SSE payload types stay hand-maintained (SSE bypasses huma).
- **Public-API posture from day one.** Dashboard uses the same routes any external caller will hit. No internal carve-outs.
- **Operational probes are not API.** `GET /healthz` sits outside `/api/v1`, outside the OpenAPI document, outside the generated client, and outside plane 2's throttle. Unauthenticated, liveness-only, checks no dependency — it exists so the control-plane updater can tell "the brain is serving" from "revert this update" (`UPDATES.md` # 3).
- **Debuggability is a first-class design constraint.** Future changes that hurt `curl`-debuggability need explicit justification.

## Knock-ons to other docs

- `CONTROL_PLANE.md` — points to this doc as the authoritative spec for the brain↔UI boundary.
- `BRAIN_HOST_PROTOCOL.md` — sibling protocol; SSE/jobs patterns deliberately identical.
- `AUTH.md` — `moose_session` cookie semantics live there.
- `WEB_UI.md` — client-side consumers of this protocol (`@tanstack/vue-query`, `useEvents()`, `useJob()`).
- `NEXT.md` — carries the OpenAPI codegen-timing follow-up and the deferred per-session file-transfer concurrency cap.
