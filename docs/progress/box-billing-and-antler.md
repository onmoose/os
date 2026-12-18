# Hosted: the Billing page, and Antler offered as a link until the box has a plan

- **Status:** done, apart from the live end-to-end check (below)
- **Date:** 2026-12-18
- **Specs touched:** `SERVICE_PROVISIONING.md` (# The box-level moose account), `SETTINGS.md`, `ENVIRONMENT.md` (# moose AI), `DECISIONS.md`, `architecture.md`, `docs/dev/running-locally.md`, `api/openapi.{json,yaml}`

A hosted box now shows its owner what it pays for, and offers its AI plan, Antler, without selling anything on the box. It builds on `hosted-moose-ai.md` and `hosted-moose-ai-plan-codes.md`.

## What was done

- **The subscription read** (`internal/inference/subscription.go`, `Client.Subscription`). `GET /api/box/subscription`, signed like the key calls. The wire types ignore unknown fields, and an extra of a kind the box does not know is kept with its name and price. The service keeps the last good answer and the time it was read (in `box_meta`, so it survives a restart), reads at start after registration, on its 10-minute check and on demand, and makes no call within 4 seconds of the last try, however many pages ask. A failed read leaves the answer and marks the state unreachable.
- **The account exists only with a plan.** The option that made the account at registration is now `OnPlan`, called after a read that shows a billed box with a plan. Nothing removes the account when the plan goes. A box that is not billed is offered no Antler. The account's label is read as "Antler", or the plan's name ("Antler 20") when known, whatever the row says.
- **Antler as a link.** `GET /api/v1/ai-services/moose` gains `needs_plan`, `plan_name` and `get_antler_url` (given to the owner only), and takes `?refresh=true`. The install flow's service grid and the app settings screen list Antler first (`withAntler`) while the account exists or a plan is needed; picking it with no plan opens `AntlerPanel.vue`, which polls every 5 seconds and on focus and hands over to the normal selected state when the account appears. Antler is no longer in the add-an-account grid of Settings, and has no "Add an account" button.
- **The Billing page.** `GET /api/v1/billing[?refresh=true]`, owner only (403 for anyone else, 404 on a box with no service), returns the last answer with `read_at`, `stale` (older than 15 minutes, or the last read failed) and `unreachable`. Links that are not `http` or `https` are dropped, percentages are clamped, a reopening time that is not RFC 3339 is dropped. Settings, Billing (`BillingSection.vue`): the box, extras, Antler with three bars; it asks on open and on tab focus. The menu entry shows for the owner of a billed box.
- **The rename.** Every sentence a user reads in `internal/inference/errors.go`, the lifecycle's two Antler errors, the API's error texts, the Settings card, the activity labels and the app settings page now say Antler. The `[placeholder]` markers are gone from user-facing text; the wording is plain working text. The app settings page's no-plan link now goes to Billing (owner only). `dev/moose-ai-provider.json` is named "Antler", with the model `moose-medium`.

## Tests

`ParseSubscription` (the full answer, unknown fields, unknown extra kinds, null extras, not billed, not JSON); a signed read, the kept answer across a restart, a failed read keeping the last answer, the 15-minute rule, the rate limit (also after a failed try), no read before registration; the account is made only with a billed plan, not after the plan goes, and tried again after a failed make. API: owner only on both routes (and no read made for a refused caller), the answer's shape, links and clamping, never read and not billed, stale and unreachable, refresh only when asked, `needs_plan` and the owner-only link, nothing offered when not billed or not read, a refresh that sees the plan arrive, the account kept when the plan goes. The web UI has no test runner: typecheck and build only.

## Known gaps & deviations

- **Not run live.** The panel, the polling and the Billing page need a control plane that answers the read; only a real run shows them.
- **`internal/lifecycle` tests that need disk space fail on a nearly full drive** (the update and snapshot tests); they do not touch this change.
- **The audit actions keep their codes** (`ai.inference.*`); the activity page gains labels for them.
- **The first read after start can fail**, and then Billing and Antler are not offered until the next one (a minute later, then every 10 minutes, or when a page asks).
