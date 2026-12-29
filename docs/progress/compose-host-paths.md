# Compose admission: keep an app to its own folder, networks and isolation

- **Status:** done
- **Date:** 2026-12-29
- **Specs touched:** `APP_LIFECYCLE.md`, `APP_ISOLATION.md`, `APP_MANIFEST.md`, `DECISIONS.md`

A fix to the compose admission policy (`APP_LIFECYCLE.md` # admission policy). Some compose keys could reach outside the app's own folder and networks, or lower its isolation, and admission let them through.

## What was done

- Admission is now an allowlist of compose keys, at the top level, on a service, on a long volume entry, under `deploy` and on networks. Any other key is refused with a message that names it (`DECISIONS.md` 2026-12-29). The list is in `APP_LIFECYCLE.md` # admission policy.
- A bind source must stay inside the instance dir after it is cleaned. The instance dir itself and the files moose keeps there are refused, and so is a bind source inside another one. The rule is `manifest.CleanStoragePath`, the one storage paths already use.
- A variable in a bind source or a volume type is refused, also a moose one. Compose fills it in after the check.
- Networks: only the app's own, with the default bridge driver. Names that moose uses are refused. With no internet permission, the compose may join only networks marked `internal: true`.
- A second YAML document and tags such as `!reset` are refused, because Compose reads them differently from the rules.
- `security_opt: [no-new-privileges:true]` in a compose now installs: the override leaves its own entry out for that service.
- A compose with `env_file: .env` now passes: the syntax check has an empty `.env` to read. The key rules now run before that check.
- The reserved names of the instance dir gained the folder-pin files and `update.prev.json`, also with `.old` or `.tmp` added.
- Two lifecycle test fixtures bound a folder inside another bound folder. They now use folders side by side.
- All 95 compose files in the store passed before and after.

## What's next

- Admission still runs only at install and update. An installed app keeps the compose it has.

## Known gaps

- The check reads the compose text. It does not look at what is on disk when a container starts.
- Some harmless compose keys are not on the list, for example `dns` and `extra_hosts`. A key is added when an app needs it.
- A compose with `mem_limit` or `cpus` may fail to start when the box also sets a limit for that app, because Compose refuses two different values.
