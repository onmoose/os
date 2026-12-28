# Hosted: install picks Antler in advance only while the box has a plan

- **Status:** done
- **Date:** 2026-12-28
- **Specs touched:** `INSTALL_STEPS.md` (# Build rules, rule 3)

The install flow already opened its AI step on Antler, first in the list, when the box had the Antler account. That account stays after the plan ends (`box-billing-and-antler.md`), so a box with no plan any more still got Antler picked for a new app, and the app's requests were refused.

## What was done

- **The plan decides.** The AI step picks Antler in advance, and lists it first, while `GET /api/v1/ai-services/moose` gives a plan name. Without a plan it is listed last and never picked in advance: the newest of the user's own accounts is, or none (`web-ui/src/installSteps.ts`, `web-ui/src/views/InstallSetupView.vue`).
- **A choice already made is kept**, and the user can still pick Antler or another account by hand.

## What's next

- Nothing planned.

## Known gaps

- Not run against a live control plane.
