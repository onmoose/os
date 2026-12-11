# Boot proof: runner image drift and the access boot on PRs

- **Status:** done
- **Date:** 2026-12-04
- **Specs touched:** none (dev how-to only: `docs/dev/hosted-boot-proof.md`)

Follows [ci-cloud-image-speedup.md](ci-cloud-image-speedup.md), which added the QEMU package artifact, and [terminal-app-flags.md](terminal-app-flags.md), which put the access proof in the full boot list. This entry fixes the two gaps the 0.18.0 release exposed: the artifact was built on one runner image and installed on another, and a PR could break the access gate without the `access` boot running.

## What was done

- **The QEMU artifact names its runner image.** The build job writes `${ImageVersion}` into the artifact. A boot job uses the packages only when its own `ImageVersion` matches. On a mismatch it installs from the Ubuntu mirror, so it never tries a set that does not fit. A failed `dpkg` on a matching image still repairs the package state with `apt-get -f install` before the mirror fallback. Both the build and the boot job check `qemu-system-x86_64 --version`, so a broken install fails at the install step with a clear message.
- **The access boot runs on access PRs.** The workflow's `paths:` filter now includes the access path: `internal/caddy/**`, the API's auth, SSO, forward-auth, folder, exposure, install-plan, confirm and first-run routes, the assertion verifier, the lifecycle placement, folder and folder pin code, the manifest flags, the hosted profile, host-agent's agent handler and its folder, user and remap code. The boot selector adds `access` when those files change, on its own or beside `update` and `app-update`. The access boot is about 20 minutes, in a parallel job.
- **The mirror fallback can be forced.** A `force_qemu_mirror` dispatch input makes the boot jobs skip the artifact and install QEMU from the mirror, so the path that runner drift takes is proven on purpose.
- **Docs.** `docs/dev/hosted-boot-proof.md` says which paths start the lane and what the artifact now checks. The manual `-f boots=...` path is unchanged.

## How it maps to the specs

- `docs/dev/hosted-boot-proof.md` # How to run it, the `build` bullet: the build job's artifact description.
- `docs/dev/hosted-boot-proof.md` # How to run it, the `It can also start on its own` bullet: the access paths and the expected time.
- The boot list and the QEMU install are implementation, not a spec. `BUILD.md` and `UPDATES.md` say nothing about either.

## Known gaps & deviations

- **A PR that touches the access path takes about 30 minutes** instead of about 11. The access boot is the long part. The selector is limited to the access path on purpose; it does not run on every API change.
- **`ImageVersion` is a GitHub-hosted runner variable.** On a self-hosted runner it can be empty, and the job then installs from the mirror. That is the safe side, not a failure.
- **The artifact can still fail `dpkg` on a matching image** when the package state is already broken. The repair path covers it, and the version check catches a partial install.
- **`release.yml` still tags before it builds and boots.** A failed boot leaves the tag and the GitHub Release without assets; a rerun of `release.yml` resumes. That order is documented and recoverable, and changing it would build the image twice, so it stays.

## What's next

- The real-box smokes are in the private control plane repo: `hosts image check` and `make os-update-smoke` on the candidate, before the fleet moves. The os repo cannot run them, and the QEMU matrix is not a substitute.
