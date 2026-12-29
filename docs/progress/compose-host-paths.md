# Compose admission: keep an app to its own folder, networks and isolation

- **Status:** done
- **Date:** 2026-12-29
- **Specs touched:** `APP_LIFECYCLE.md`, `APP_ISOLATION.md`, `APP_MANIFEST.md`

A fix to the compose admission policy (`APP_LIFECYCLE.md` # admission policy). Some compose keys could reach outside the app's own folder and networks, or lower its isolation, and admission let them through.

## What was done

- A bind source must stay inside the instance dir after it is cleaned. The instance dir itself and the files moose keeps there are refused too. The rule is `manifest.CleanStoragePath`, the one storage paths already use.
- `.` and `./` are refused. That folder holds moose's compose files, `.env` and snapshots, and no store app binds it.
- A variable in a bind source or a volume type is refused, also a moose one. Compose fills it in after the check. Before this change a source that started with a variable was already refused as a named volume.
- A variable in `network_mode`, `pid`, `ipc` or `userns_mode` is refused for the same reason.
- Also refused: `include:`, a second YAML document, `env_file:` other than the app's own `.env`, `file:` on `configs` and `secrets`, `volumes_from: container:…`, `devices:`, `use_api_socket: true`, and privileged `post_start` or `pre_stop` hooks.
- A bind source inside another bind source is refused, across services too. The same source twice stays allowed.
- Networks: only the app's own, with the default bridge driver. External or renamed networks, `driver_opts`, `ipam` and fixed addresses are refused.
- Names that start with `moose-` or end in `moose.internal` are refused as service names, container names, host names and aliases.
- With no internet permission, the compose may join only networks marked `internal: true`.
- Also refused: other `security_opt` entries, `cgroup: host`, `cgroup_parent`, `uts: host`, `sysctls`, `gpus`, device reservations, `label_file` and `provider`. No store app uses any of them.
- The reserved names of the instance dir gained `compose.pins.yml`, `folder-pins.json`, `folder-pins.failed` and `update.prev.json`.
- All 95 compose files in the store passed before and after.

## What's next

- Admission still runs only at install and update. An installed app keeps the compose it has.

## Known gaps

- The check reads the compose text. It does not look at what is on disk when a container starts.
- `runtime`, `device_cgroup_rules` and `group_add` are not checked.
