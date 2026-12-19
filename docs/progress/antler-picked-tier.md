# Hosted: an app on Antler keeps the model it was set up with

- **Status:** done
- **Date:** 2026-12-19
- **Specs touched:** `SERVICE_PROVISIONING.md` (# The box-level moose account), `DECISIONS.md`

An app bound to the box's Antler account now keeps the model its user picked, while the provider entry still lists it. It builds on `hosted-moose-ai.md`.

## What was done

- **The rule** (`internal/lifecycle/managedai.go`, `managedValues`). For each model attribute of the slot, the model is the binding's recorded pick when the `moose` entry of the catalog's AI providers lists it with the attribute's type, else the key answer's model for that type. The entry is read through the manager's `aiProviders` (the catalog's `AIProviders`) once per bind, as the box reads it then; an unreadable or missing entry leaves the recorded model as it is.
- **Every place a key is written** uses it: install, a config save (the slots the edit names and the moose slots it leaves alone), and `ReissueManagedKey`. The reissue now records the models it wrote on the binding (`store.SlotWrite.Models`), so the recorded models always match the fields.
- **The pick reaches the binding** (`internal/api/aibindings.go`, `resolveBoxSlot`): the model a request names for the slot is recorded on the binding instead of being dropped. The values stay placeholders until the key exists.
- No change to the wire or the key answer.

## Tests

`internal/lifecycle/managedai_tier_test.go`: pick kept at install, no pick gets the default, a pick no longer listed gets the default, an unreadable entry gets the default, a reissue keeps the pick while listed and drops it when not (recorded models match), a config save keeps the pick. `internal/api`: the request's pick is recorded.

## The rule

The picker always sends the entry's `defaults` model, so the entry's default is what a new app gets. An app keeps the model it was set up with while the entry lists it. The key answer's `models` is the fallback (nothing recorded, or the entry lists none of it). An unavailable entry (read error, unsynced catalog, no `moose` entry) changes nothing. Moving apps off a model is done by removing it from the entry.

## Gaps

- Not run against a live control plane.
