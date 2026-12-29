# A "$" in a typed value reaches the app

- **Status:** done
- **Date:** 2026-12-29
- **Specs touched:** `docs/specs/APP_MANIFEST.md`

Found while planning the settings of apps a user builds (#688).

## What was done

- **App settings.** A value with a `$` was cut: compose reads `$word` in the override as a variable, so `pa$word` reached the app as `pa`. The brain now writes `$$`, which compose reads as a plain `$` (`configEnvByService`, used at install and on every edit).
- **Email accounts.** The same happened to a password, user name, host, sender or DSN in the app's `.env`. A value with a special character is now quoted there (`envFileValue`).
- **A test** gives difficult values to Docker Compose itself and compares what the app would get.

## How it maps to the specs

`APP_MANIFEST.md` # D4: the brain stamps the user's answer straight into the app's environment.

## Known gaps & deviations

- An app that is installed already gets the right value when its settings or its email account are saved again, or when it is updated.

## What's next

Nothing.
