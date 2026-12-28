# Spike: the build sandbox for user apps

> **Local part, 2026-12-28, for #688.** Tests the design in `docs/specs/APP_HOSTING.md` # The build sandbox. The check on the hosted OS image in CI is still to do.

## The question

Can rootless BuildKit build a user's `Dockerfile` in a container on a hosted box, under the daemon's remap and a tight seccomp profile, with no `privileged`? And does gVisor work for the builder?

## Verdict

**Rootless BuildKit works. gVisor does not work easily, so the first version ships without it.**

## The setup

A local QEMU VM with 2 CPUs and 2 GB of RAM: Debian 13, kernel 6.12.122 (`linux-image-amd64`), Docker 29.10.2, `userns-remap` on `moose-remap:1000000:65536`, as the box has them. BuildKit v0.35.2 (`moby/buildkit:rootless`), started fresh for each build with `buildctl-daemonless.sh`.

## The settings that work

- **Seven system calls added to Docker's default seccomp profile:** `unshare`, `mount`, `umount2`, `clone`, `setns`, `pivot_root`, `sethostname`. A build fails without any one of them. `clone3`, `chroot` and `keyctl` are not needed.
- **`--cap-drop ALL --cap-add SETUID --cap-add SETGID`.** `newuidmap` needs the two.
- **No `no-new-privileges`.** `newuidmap` gets its rights from the file, so the builder fails with the flag on. An app keeps the flag.
- **A smaller id range.** The image's `/etc/subuid` starts at 100000, and a container under the remap only has ids 0 to 65535, so the stock image fails. Mounting `user:2000:63000` over `/etc/subuid` and `/etc/subgid` fixes it.
- **`--oci-worker-no-process-sandbox`.** Without it a build step asks for a session keyring, which seccomp refuses. The cost is that a build step sees the builder's own processes. It could not read their environment or their files.

## What was measured

| Check | Result |
|---|---|
| Small Alpine build | works, about 5 s |
| Two-stage Node build (`express`, `better-sqlite3`, `vite`, a cache mount) | works in about 30 s with a 900 MB limit |
| The built Node app under `--cap-drop ALL` and `no-new-privileges` | runs and answers |
| `io_uring_setup`, `bpf`, `keyctl`, `userfaultfd`, `perf_event_open`, a new user namespace, from a build step | all refused |
| A build that uses too much memory | only the build is killed |
| Removing the builder in the middle of a build | about half a second, nothing left running |
| A 700 MB volume as BuildKit's state folder, and a step that writes 1.5 GB | the step fails, and the host loses no more than the volume |
| The egress rules, as nftables on the builder's own bridge | private ranges, the metadata address, the host and port 25 blocked; HTTPS, DNS, `apk` and `git` work |
| Loading a tar that names itself `moose-caddy-acmedns:dev` | **the tag moves to the hostile image** |
| Loading the same kind of tar with its names taken out | the tag does not move, and the image loads by its ID |

Taking the names out means `RepoTags` in `manifest.json`, the annotations in `index.json`, and the `repositories` file.

## gVisor

Rootless BuildKit does not start under `runsc` (release 20261228.0): it is refused a new user namespace. The normal BuildKit image starts with `SYS_ADMIN` added, but needs a fixed DNS server, because Docker's own DNS does not answer inside gVisor, and then its build steps still failed on the session keyring. We stopped there. This does not prove it cannot work.

## AppArmor

The hosted image has `libapparmor1` but not the `apparmor` package (`dev/cloud/expected-packages.txt`). In the VM, with the package removed, a container ran `unconfined`, although `docker info` still listed AppArmor. So a box very likely runs its apps with no AppArmor profile today, while `THREAT_MODEL.md` counts on Docker's default one. This is not checked on a real box yet.

## Not tested

- The hosted OS image itself.
- A build that needs close to 2 GB of memory.
- BuildKit's cache kept between builds. A kept cache must live on a volume with a fixed size, because garbage collection cannot stop a running step from filling the disk.
- Whether a build step can kill or change the builder's processes. The design already treats the builder and its tar as hostile.
