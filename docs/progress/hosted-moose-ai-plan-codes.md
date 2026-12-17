# Hosted: the two moose AI plan codes

- **Status:** done, apart from the live end-to-end check (below)
- **Date:** 2026-12-17
- **Specs touched:** `SERVICE_PROVISIONING.md` (# The box-level moose account), `api/openapi.{json,yaml}`

Moose's AI on a hosted box is now a plan the owner adds to the box, so the service has two more answers a box must read: `antler_required` (the box has no plan) and `usage_window_reached` (a window of use is full, with the time it opens again). The box shows each in plain words where it shows an app's AI state. It builds on `hosted-moose-ai.md`; the service side lands in the same unit of work.

## What was done

- **The codes** (`internal/inference/errors.go`). `CodeAntlerRequired` and `CodeUsageWindowReached`, each with a placeholder sentence. A refused key request is a 402 and is not retryable, so it reaches the install or save job's message like `billing_inactive` does.
- **Reading a gateway answer** (`internal/inference/refusal.go`). `ParseRefusal` reads the code from either API's error shape, and for `usage_window_reached` the `window` (`5h` or `week`) and `opens_at` (RFC 3339, kept in UTC). When `opens_at` is missing or not a time it uses now plus `Retry-After` (whole seconds, at least 1); with neither the time is unknown. Fields on any other code are ignored.
- **The check of the apps' keys** (`Service.CheckKeys`). It keeps the code and the time with the app's key; neither is a reason to ask for a new key. `KeyBook.SetError` takes the time.
- **The store.** `instance_inference_keys.error_opens_at` (an additive column, added on an older box at start; 0 means none). A good answer, or a new key, clears it with the error.
- **The app's AI state.** The config answer's AI binding gains `code` and `opens_at` beside `message`. The app's settings page adds, for `usage_window_reached`, when it opens again in the viewer's time zone, and for `antler_required` a link to the box's page in the owner's account, the one the size link already uses, so only the owner sees it.

- **The check sees both codes.** The gateway's model list, which `CheckKeys` calls with each app's key, now answers the plan checks a request meets (payment, the plan, the month, the windows) and none of the request limits, so the stored state is the gateway's. A good answer clears the code and the time; `GetConfig` also drops a window refusal whose `opens_at` has passed.

## Tests

`ParseRefusal` for both API shapes, a zone, the `Retry-After` fallback, a bad time, no time, another code with the fields, no code and a body that is not JSON; a refused key request keeps its code, has plain words and is not retryable; the check keeps a window refusal and its time and a no-plan refusal without one, and asks for no new key for either; the store round-trips the time and clears it; a good answer after a window refusal clears both; a refusal whose time has passed is not shown; the config answer carries `code` and `opens_at`. A message for every code.

## Known gaps & deviations

- **The check can be up to 10 minutes late.** The page shows the state the last check found; a window refusal also stops showing once its `opens_at` has passed.
- **The install message has no link.** The job's message is a sentence; the link to the account is on the app's settings page only.
- **Wording is a placeholder** (every `[placeholder]` in `internal/inference/errors.go` and the app's settings page). The web UI has no test runner, so the page text is checked by the typecheck and build only.
- **The live check is not done**, like the rest of the moose AI work.
