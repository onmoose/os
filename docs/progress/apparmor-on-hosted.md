# Containers on a hosted box run under AppArmor

- **Status:** done
- **Date:** 2026-12-28
- **Specs touched:** `docs/specs/BUILD.md`, `docs/specs/APP_HOSTING.md`, `docs/specs/NEXT.md`

For #688, after [build-sandbox-spike.md](build-sandbox-spike.md), which found that the hosted image has no `apparmor` package. `THREAT_MODEL.md` counts on Docker's default AppArmor profile for every container, and no hosted box had it.

## What was done

- **The gap is proved.** The new boot check on the image as it was: the socket proxy, the brain, Caddy and `moose-ui` were not under Docker's profile, on both firmwares (`CI / Cloud image` run 52396388308). `docker info` listed AppArmor anyway, so the boots before this looked fine.
- **The package is in the image** (`dev/cloud/mkosi.conf`, the package list and the lock). `docker-ce` only recommends it, and the image installs no recommended packages.
- **`apparmor.service` is masked** (`dev/cloud/mkosi.postinst.chroot`). It would load the package's profiles for `runc`, `unix_chkpwd` and desktop programs. Docker loads its own profile without it.
- **A boot check** (`dev/cloud/cloud-assertions.sh`): step 5e reads the profile of each control-plane container from the running process, on every boot. The `access` boot does the same for an app.
- **CI.** The full boot list passed on both firmwares with the package in the image (`CI / Cloud image` run 52396435188, `publish=false`). Every checked container was under `docker-default (enforce)`.

## Known gaps & deviations

- A box gets this with its next OS update, not with a control-plane update.
- Store apps were not each tried under the profile. It is Docker's own default, which these images meet on most other Docker hosts.
- The appliance test image (`dev/test-qemu/mkosi.conf`) does not list the package yet.

## What's next

1. The build sandbox checks on the hosted OS image. The builder needs an AppArmor profile of its own, because Docker's default one refuses `mount`.
2. Start the control-plane images by digest or image ID.
