# Hosted: moose's AI as a box-level account

- **Status:** done, apart from the live end-to-end check (below)
- **Date:** 2026-12-17
- **Specs touched:** `SERVICE_PROVISIONING.md`, `ENVIRONMENT.md`, `SETTINGS.md`, `DECISIONS.md`, `architecture.md`

A hosted box can now offer moose's own AI service, so a user installs an app with no AI key of their own. The box registers a signing key once, asks for one key per app that uses moose, revokes it when the app goes, and lets an admin cancel the whole thing in Settings. The appliance gets none of it. This is the box side only: the service the box talks to is a separate piece of work, and its provider entry in the catalog's `ai_providers` is published later.

## What was done

- **The wire, and its test vector** (`internal/inference/wire.go`, `client.go`). The signed string is seven lines joined by `\n`: `moose-box-v1`, the method, the path with its query, the SHA-256 of the body in hex, the timestamp, the nonce and the box id. The headers are `X-Moose-Box`, `X-Moose-Timestamp`, `X-Moose-Nonce` (16 random bytes, base64url, no padding) and `X-Moose-Signature` (base64). A mismatch fails silently as `bad_signature`, so `TestSignedStringVector` pins two strings. They were worked out by running a copy of the service's own signing function on the same inputs, and the fake service in the tests checks signatures with its own copy of the rule, not with this package's.
- **The service** (`internal/inference/service.go`). It makes the Ed25519 key at the first start and keeps it in `box_meta` (`inference_signing_key`). It registers once, retrying with backoff (10 seconds, doubling, up to 30 minutes). A `409` is logged plainly and not retried. Before it gives up on a `409` it sends one signed revoke for a key id that cannot exist: if the service accepts the signature, the key it holds is this box's own (an earlier answer was lost), and the box records the registration. The password and the keys are never logged.
- **The cloud origin** (`internal/inference/origin.go`). The origin of the box's update target: the seed's `update_target_url`, then `MOOSE_UPDATE_TARGET_URL`, then the default. The brain reads the seed again at every start for this, as host-agent does. An unusable target is an error, never a fallback to the default.
- **The box-level account** (`internal/store/aiaccounts.go`, `inferencekeys.go`). Provider id `moose`, `ai_accounts.owner_user_id` is `NULL`. `owner_user_id` was `NOT NULL`, so `migrateAIAccountOwners` rebuilds the table once on an older box, in the way `migrateMailProviderOwners` does: foreign keys off, copy, drop, rename, check, and the cascade from users is kept. A new table `instance_inference_keys` holds each app's key id, key, base URL and last error.
- **Install and uninstall** (`internal/lifecycle/managedai.go`). The API resolves a binding to the account with placeholder values (`resolveBoxSlot`), so `required` and `requires` see the slot filled. The install transaction asks for the key once the instance has an id and writes the key, base URL and chat model over the placeholders. A failed install revokes the key. Uninstall revokes it after the row is gone. A config edit that binds a slot to the account does the same under the app's lock, and an edit that takes the app off moose revokes the key.
- **Revokes that fail** are kept in `box_meta` and retried every minute, so a short outage never leaves a live key behind.
- **Cancel and turn on** (`internal/api/inferenceaccess.go`). `GET` and `PUT /api/v1/ai-services/moose`. Cancel is for admins, behind the re-prompt. It sets the cancelled flag, revokes every key at the service, clears the key, base URL and model from the apps in one store transaction, and restarts them in a job, so they show "needs setup". If the service refuses the revoke, nothing else changes and the flag is put back. Turning access on only makes moose bindable again. Both audit success and failure.
- **The re-request rule, and where the box learns of it.** The box cannot see what its apps send, so it cannot see a `key_revoked` answer. It checks instead: every 10 minutes (the first check a minute after start) it asks the gateway for its model list with each app's key. That call checks that the key exists and is not revoked, and nothing else. A `key_revoked` answer makes the brain ask for a new key, write it into the app and restart it, unless access was cancelled. Any other code is kept with the app's key and shown on the app's settings page in plain words; a good answer clears it.
- **Errors in plain words** (`internal/inference/errors.go`). A message for each code the service gives. All of them start with `[placeholder]`: the wording is the owner's. An error from a key request reaches the user as the install job's message, or the save job's.
- **The brain's wiring** (`cmd/brain/inference.go`). Hosted with a box id and acme-dns credentials only. It starts registration in the background, so a service that is slow or down never holds up the brain.
- **The UI.** The setup page puts the box-level account first among the usable accounts, so moose is the one picked unless the user picks another. Settings, AI services, gets a "moose AI" card (on or cancelled, the apps that use it, Cancel access for admins, Turn on). An app's settings page shows the service's last error for its key. The account is not drawn in the user's own list.

## Trying it before the catalog lists moose

The setup page draws an account from the provider data, so a local run needs a provider entry. `make seed-catalog APP=<id> AIPROVIDERS=<file>` seeds one from a file such as:

```json
[{"id": "moose", "name": "moose", "openai_base_url": "https://gateway.example.invalid/v1",
  "defaults": {"chat": "moose-medium"},
  "models": [{"id": "moose-medium", "name": "moose medium", "types": ["chat"], "flags": ["tools"]}]}]
```

The box then needs the hosted profile with a seed (a box id, acme-dns credentials and an `update_target_url`) that points at a test service. The Settings card and the API work without the entry.

## Review fixes (2026-12-17, same day)

An independent review found these, and they are fixed:

- **The box registers again when the service loses its key.** A signed call that gets `401 not_registered` clears the local registration (also in `box_meta`) and signals `Run`, which registers again with the usual backoff and makes the account again. Until then key requests fail with "not ready" without a call.
- **A failed 409 check is retried.** After a `409` the box sends one signed revoke to see whose key the service holds. Only a refused signature (`401` `bad_signature` or `not_registered`) is final. A network error, a server fault or a limit is retried under the normal backoff.
- **A cancel cannot be beaten by a key request.** `IssueKey` refuses while access is cancelled and checks again after the key exists: a key made during a cancel is revoked and never handed out. The cancel sets its flag before it clears any app, so an install or a save that wrote a moose binding and then reads the flag either is seen by the clear or sees the cancel. The install is rolled back, and a save is undone under the app's lock. A re-issue whose app was unbound meanwhile revokes its new key.
- **An uninstall stops if it cannot read the app's key row**, before it changes anything, so it never deletes the row and leaves the key live.
- **A key row that cannot be written revokes the new key** and returns the error. The app's own check then finds the revoked key and asks for another, so the row and the app do not stay apart.

Tests added: re-registration after a cleared key (also while `Run` is going), a failed recovery check retried, a refused signature final, no key while cancelled, a cancel during a key request (service, install and save).

## How it maps to the specs

`SERVICE_PROVISIONING.md` # AI provider accounts said each user brings their own account and "sharing an account is not built yet". The box-level account is the one exception, and is described in the new subsection. `ENVIRONMENT.md` gets a short section. The calls it makes are a seam with the box's cloud origin, like the update target.

## Tests

- `internal/inference`: the signed-string vector; the default origin equals the origin of host-agent's default update target; origin resolution; the key is made once and kept, and a broken stored key stops the start; registration success, restart without a second registration, retry with the backoff steps, stop on a cancelled context, `409` for another key (logged, one call, no wait), `409` for the box's own key (recorded), wrong credentials, no credentials; no password, key or app key in the log; a signed key request is verified by the fake service and answered; revoke one and all; a revoke that fails is retried until it works; the service's error codes reach the caller and a billing refusal is not retryable; a clock off by 10 minutes is said plainly; a message for every code; an unreachable service is retryable and its error names no URL; the key check acts only on `key_revoked`, keeps the other codes, clears a good answer, does nothing while cancelled, acts again when turned on, and changes nothing for an unreachable gateway; a failed re-request is shown; the cancelled flag survives a restart.
- `internal/store`: the box account has no owner and is made once; no user can edit or delete it and a user delete does not take it; key rows; cancel clears the values, bindings and key rows of moose apps and leaves other accounts' apps alone; the owner migration keeps rows, bindings and the cascade, and a second open changes nothing.
- `internal/lifecycle`: install asks for the key for the new instance and writes it (override env and stored values, secret flag, no placeholder left); uninstall revokes; a failed install revokes; no service means a plain failure and no rows; a refused key request fails the install and leaves nothing; a new key goes into the app and restarts it; a failed re-issue keeps the old key and returns the service's error; an app not on moose is left alone; cancel clears the fields and restarts; binding again by hand works; editing away from moose revokes; editing a plain value keeps the key.
- `internal/api`: the account is first in every user's list while access is on and absent when cancelled, unregistered or with no service; an edit or delete of it is a 404; a binding resolves to placeholders for the OpenAI-compatible slot only and refuses a typed value for a bound field; the settings state; cancel needs an admin and the re-prompt; a full cancel and turn-on; a cancel the service refuses changes nothing and is audited; no service means a 404; the app's settings show the account as the user's own and the service's error in plain words, and never the key.
- `cmd/brain`: the state adapter, the seed's update target, and that the appliance, a box with no id and a box with no credentials start nothing and make no key.

## Known gaps & deviations

- **The live end-to-end check is not done.** It needs a paid test setup: a test box registered at a test service, an app installed on moose that gets answers, is refused at its limit and after a failed payment, and a cancel. The tests above run against fakes. Nothing here was run against the real service.
- **A revoked key is replaced up to 10 minutes late.** The box checks on a timer because it cannot see its apps' traffic. A revoked key shows as `key_revoked` on the app's page only if a replacement fails.
- **The check sees only the codes the model list gives** (`key_revoked`, `invalid_api_key`). The service checks billing and the allowance on real requests, not on the model list, so `billing_inactive`, `insufficient_quota` and the request limit show in an app's own error box and not on its settings page. They do reach the user in plain words when a key request is refused (at install, at a save, at a re-request).
- **Only the OpenAI-compatible slot and the chat model are filled.** An app with only a native-protocol slot cannot use moose, and an app's embedding model field stays empty. The service offers one chat tier.
- **The account is bindable only when the catalog also lists a `moose` provider.** The setup page and the app picker draw an account from the provider data, so until that entry is published, moose is not on the page. The Settings card and the API do not depend on it.
- **A key request waits for the app's lock.** A save or a re-issue asks for the key while it holds the app's lock, so a slow service holds up that one app.
- **`ai_accounts` is rebuilt once on an older box.** That is a relaxed constraint, not a dropped or renamed column, and follows the `mail_providers` precedent, but it is not an additive `ALTER`.
- **Wording is a placeholder.** Every message in `internal/inference/errors.go` and the card in Settings.
- **`make check-web` as written cannot pass before the commit.** It fails when `web-ui/src/generated/openapi.ts` differs from the index, and this change updates that file. The same steps were run by hand: `npm run gen:api` and `npm run build` (vue-tsc and vite).

- **A key whose answer is lost at install leaks.** If the service made the key but the answer never reached the box, the key is live and nothing records its id. The service revokes by key id or for the whole box, never by app instance, so the box cannot clean it up. It counts against the box's key limit until a cancel. This window is small and is not closed.
- **Two review points have no test:** an uninstall that cannot read the key row, and a key row that cannot be written. Both need a failing store.

## What's next

- Run the live check against a test service: register, install on moose, answers, the limit, a payment failure set by hand, and a cancel.
- Publish the `moose` provider entry once the service serves production.
- Settle the wording of the messages.
