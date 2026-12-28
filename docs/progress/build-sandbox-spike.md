# App hosting: the build sandbox spike, local part

- **Status:** done
- **Date:** 2026-12-28
- **Specs touched:** `docs/specs/APP_HOSTING.md`, `docs/specs/NEXT.md`

For #688, after [app-hosting-order.md](app-hosting-order.md). Closes the local half of step 1 there.

## What was done

- **The spike** (`docs/dev/spikes/build-sandbox.md`), in a local VM with the box's kernel, Docker version and remap. Rootless BuildKit builds a small image and a two-stage Node app with seven extra system calls, two capabilities and no `privileged`.
- **The limits work:** memory, a forced stop, a fixed-size volume for disk, and the egress rules.
- **The image-name attack is real:** loading a hostile tar moved a control-plane tag. Taking the names out of the tar stops it.
- **gVisor is out of the first version.** Rootless BuildKit did not start under it.
- **The spec** has the exact settings, and a volume as the disk limit in place of garbage collection.

## Known gaps & deviations

- Not run on the hosted OS image, and no build close to the 2 GB limit was tried.
- The hosted image has no `apparmor` package, so containers there very likely run with no AppArmor profile. Not checked on a real box.

## What's next

1. Run the same checks on the hosted OS image in CI, and check AppArmor there.
2. Start the control-plane images by digest or image ID.
3. Settle the points in `NEXT.md` # App hosting from a repo, then file the issue for publish from a folder.
