# Hosted: moose AI review fixes

- **Status:** done
- **Date:** 2026-12-18
- **Specs touched:** `SERVICE_PROVISIONING.md` (# The box-level moose account (hosted))

Two reviews of the moose AI work (`hosted-moose-ai.md`, `hosted-moose-ai-plan-codes.md`) found six places where the box could show a member another user's app, clear other apps' AI during a race with a cancel, leave an app on a revoked key with nothing to retry it, leave a key live that nothing records, replace a key twice for one revoke, or keep showing a refusal that had expired. Each is fixed with a test.

## What was done

- **The apps that use moose follow the app list's visibility** (`internal/api/inferenceaccess.go`). `GET /api/v1/ai-services/moose` returned every bound app's id and name to any signed-in user. It now applies `canSee`, as the app list does: a member is not told the name of another user's personal app, and a binding whose app is gone is listed to admins only. The list is sorted by name, as its doc comment always said (it was sorted by id).
- **A save that loses to a cancel undoes only its own app** (`internal/lifecycle/restamp.go`, `managedai.go`, `internal/store/aiaccounts.go`). It called the box-wide clear, which removed every other app's binding and key row and threw away their ids. A cancel still waiting on its revoke then found nothing to clear and restarted nothing, so the other apps kept their old files; and a failed revoke left them unbound although the cancel said nothing changed. The save now clears only its own app (`Store.ClearInstanceAIAccountBindings`) and leaves the rest, and their restart, to the cancel.
- **A new key that does not reach the app is revoked** (`ReissueManagedKey`, `UpdateConfig`). The key row was written before the app's file. If the file could not be rewritten, the row named a working key while the app held the revoked one, so the check passed and cleared the error and nothing tried the write again. The new key is now revoked when the file write fails: the next check finds the row's key revoked and asks again, which retries the write. A save that binds an app to moose does the same.
- **A new key whose values cannot be stored is revoked** (`ReissueManagedKey`). That error path dropped the key with no row naming it, so nothing could revoke it later. It is now revoked, as the path for an app unbound meanwhile already did.
- **One revoke makes one new key** (`ReissueManagedKey`, `inference.KeyBook.Reissue`, `Service.KeyRevoked`). The check probes each key for up to 30 seconds. A save that replaced the key meanwhile revokes the old one, so the probe answered `key_revoked` and the brain made a third key and restarted the app again. The key the check probed now travels with the re-request, and under the app's lock an app that holds another key by then is left alone.
- **An expired window refusal leaves an open page** (`web-ui/src/views/settings/InstalledAppDetailSection.vue`). The page showed the last config answer until reloaded. It now hides a `usage_window_reached` refusal once its `opens_at` passes and asks the box again at that time, with a timer re-armed on each answer and cleared when the page closes.

## Tests

The API lists both apps to an admin and only their own to a member. A save that loses to a cancel leaves another app's binding and key row in place, and the cancel's own clear still returns that app. A re-issue whose file write fails revokes the new key and a second try writes the next one; a re-issue whose store write fails (a trigger that refuses the insert) revokes the new key and keeps the old row; a save whose file write fails revokes its new key; a re-issue for a key already replaced makes no key and no restart. Each test fails without its fix.

## Known gaps & deviations

- **The web UI has no test runner**, so the page's timer is checked by the typecheck and build only.
- **A crash during an uninstall can leave a key live.** The key row goes with the app's row before the revoke is sent, and the retry list holds a revoke only once one has failed. A brain that stops between the two leaves a key that nothing records.
- **A failed save can leave a running app on a revoked key until the next check.** A save that binds a slot to moose asks for its key before it writes, and the service revokes the old key then. If the write fails, the new key is revoked too and the running app holds a dead key until the check (every 10 minutes) gives it another.
- **A failed restart is not covered.** If the app's file is written but recreating its containers fails, a running container keeps the old key until it next starts. The file holds the new key, so the next start picks it up; revoking the new key there would only make the next start fail too.
