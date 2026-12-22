# Dev: a hosted dev box that registers with a local control plane

- **Status:** done, apart from a real run against a control plane (below)
- **Date:** 2026-12-18
- **Specs touched:** none; `docs/dev/running-locally.md` (# A local control plane)

`make dev HOSTED=1` ran a hosted box whose seed had no enrollment, so the box never registered and moose AI could not be developed locally. It now reads an optional connection file written by a local control plane and registers the way a box does (#706). It builds on `dev-hosted-box.md` and `hosted-moose-ai.md`.

## What was done

- **The connection file** (`.dev/hosted-cloud.json`, or `HOSTED_CLOUD=`): `box_id`, `update_target_url` and the enrollment, with the seed's field names. `dev/cloud/devhosted seed` writes the seed from it and rewrites the seed whenever its content differs, so a restarted control plane is picked up. A `box_id` that is not `BOX` is an error with the fix in the message. No file: the seed is written as before, only when missing.
- **Registration in any restart order.** The brain stores its registration as `inference_registered` in `box_meta` and its enrollment from the first seed, and it forgets a registration only on a signed call the control plane answers `not_registered`. `devhosted sync-state` runs before the brain starts: it copies changed enrollment credentials into the stored copy and clears `inference_registered`, so the brain registers at its start, and a control plane that already holds the box's key accepts that (`Service.Register` treats a 409 that the box's signature passes as registered). A control plane that lost its key is registered fresh. The brain's code is unchanged for this.
- **Update target.** Nothing to change. In the dev stack the brain does not fetch the update target; it asks the fake host-agent, which reports a fixed state and does not read the seed. The seed's `update_target_url` is used by the brain only as the origin of the AI keys (`inference.ResolveOrigin`).
- **No certificate in dev.** With enrollment in the seed the brain would have configured the wildcard TLS policy, bound `:443` and ordered a certificate from a real acme-dns and ACME service, which the stock dev Caddy cannot even do. `cmd/brain/main.go` now skips that policy when `MOOSE_DEV_PLAIN_HTTP` is set, which only the dev loop sets.
- **A `moose` provider in the picker.** `catalog.RemoteOptions.ExtraAIProviders` puts a JSON list of providers in front of every snapshot's (the same id is replaced), read by the brain from `MOOSE_DEV_AI_PROVIDERS` (`cmd/brain/devaiproviders.go`). The Makefile sets it to `dev/moose-ai-provider.json` when the connection file exists. The entry needs an id `moose` (the box-level account's provider id), an `openai_base_url` so the OpenAI-compatible slot takes it, and a chat model; the key's real base URL and model come from the control plane when a key is issued.
- **Startup output.** `devhosted check` runs after the brain is up and prints the control plane's address, whether the box registered (or why not, from a signed probe), a free AI check (a key for a fixed check instance, the gateway's `GET /models` with it, then the key revoked) and `make dev-login`'s URL, each line marked `[hosted]`. It reads the brain's state read-only and signs with the brain's own key through `internal/inference`; it adds no endpoint and registers nothing itself.

## Tests

The connection file (a wrong box, a bad URL, incomplete enrollment); the seed's content, mode and no rewrite when unchanged; `sync-state` on a missing state, a changed enrollment and a registered box, and a second run; the AI check against a fake control plane (works and revokes, no plan, a refused model list still revokes); the not-registered reasons; the catalog merge (order, replaced id, a bad extra keeps the base) and that the checked-in provider entry is read whole; the brain's reading of `MOOSE_DEV_AI_PROVIDERS`.

## Known gaps & deviations

- **Not run against a control plane.** The startup output, the registration order cases and the provider in the picker are covered by tests and by reading the code, not by a live run.
- **Why a registration failed is not shown.** The brain's attempt is not visible from outside; the output points at the `[brain]` lines.
- **A wiped dev state needs a reset on the control plane.** The box makes a new key, and a control plane that holds the old one refuses it.
- **The checked-in provider entry has a placeholder base URL.** It is never used for a call.
