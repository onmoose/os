# Hosted: Antler keys and model changes behave as described

- **Status:** done
- **Date:** 2026-12-23
- **Specs touched:** `SERVICE_PROVISIONING.md` (# The box-level moose account)

Four fixes to Antler on a hosted box. It builds on `hosted-moose-ai.md` and `antler-picked-tier.md`.

## What was done

- **A model change is saved.** A save for an app already on Antler skipped its re-sent binding, changed models included, so the old model stayed. Now the models that differ from the recorded ones are checked like any chosen ids (`internal/api/aibindings.go`) and carried as `ConfigChange.ManagedPicks`, so no new key is asked for. The account is still not checked.
- **The key row commits with the values.** A config save and a reissue wrote the key row after the values. A failed write or a stop in between could leave an app with a key the brain did not record. `SetInstanceConfigAndAIBindings` and `ApplyAISlotValues` now take the row and write it in their own transaction.
- **A refused revoke is kept.** A revoke the service refused, for example because the box's clock was wrong, was dropped and the key stayed live. It now stays on the retry list until the service says the key is revoked or unknown. Only `bad_request` drops it. A retry pass makes no call while the box is not registered and stops at the first 401 or missing answer.
- **An unknown key is replaced.** On `invalid_api_key` the box only recorded the error, and the message told the user to pick Antler again, which did nothing. A key at least 24 hours old is now replaced like a revoked one. The message for both codes says that the box tries by itself, and how to get a new key by hand.

## What's next

- Nothing planned.

## Known gaps

- Not run against a live control plane.
- A key made just before the brain stops, before its transaction commits, is still not recorded anywhere.
- Removing Antler is refused for an app that needs an AI service and has no other one, so the message also says to pick another service first.
