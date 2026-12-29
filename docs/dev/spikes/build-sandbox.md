# Spike: the build sandbox for user apps

> **2026-12-28 and 2026-12-29, for #688.** Tests the design in `docs/specs/APP_HOSTING.md` # The build sandbox: first in a local VM, then on the hosted OS image in CI with real apps (# On the hosted image). Where the two differ, the hosted image is right.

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
- **A smaller id range.** The image's `/etc/subuid` starts at 100000, and a container under the remap only has ids 0 to 65535, so the stock image fails. Mounting a smaller range over `/etc/subuid` and `/etc/subgid` fixes it. The local test used `user:2000:63000`, which has no id for `nobody` (65534). Use `user:1:999` and `user:1001:64535`, which give a build ids 0 to 65534.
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

## On the hosted image

`dev/cloud/build-sandbox/` boots the hosted boot-proof image in CI, with the size of a real box and with internet, and builds apps from their git URLs (`.github/workflows/ci-build-sandbox.yml`). The smallest box has 2 CPUs and 4 GB of RAM. The control plane runs next to the builder.

**The sandbox holds.** The builder does not start under Docker's default AppArmor profile, and does under `moose-builder.apparmor`. A hostile build step was refused every risky system call it tried, writes to `/proc/sys/kernel/core_pattern` and `/proc/sysrq-trigger`, private addresses, the metadata address and port 25 (in the local VM, without the firewall rules, the private addresses and port 25 were open). It can send signals to the builder's own processes, so it can stop its own build. A tar with its names taken out left the Caddy tag alone.

**Real apps**, built on the smallest box:

| App | Build | Rebuild, nothing changed | Runs in |
|---|---|---|---|
| Gatus (Go) | 71 s, 789 MB of memory | 1 s | the strict sandbox |
| changedetection.io (Python, `apt`) | 91 s, 419 MB | 4 s | the strict sandbox |
| Excalidraw (static site, nginx) | 109 to 190 s with the soft limit | 2 s | the caps tier: nginx changes file owners at start |
| Umami (Next.js, Postgres) | 209 to 259 s with the soft limit | 3 to 6 s | the strict sandbox |

A rebuild after a real code change takes longer than the rebuild column.

**Memory** is what decides whether a heavy app builds:

| Setup, on the smallest box | Umami | Excalidraw |
|---|---|---|
| 2 GB hard limit | failed after 17 min | failed after 15 min |
| 2 GB hard limit and 4 GB of swap | passed 1 of 5 | passed 1 of 1 |
| 2 GB soft limit, 3 GB hard limit, 4 GB of swap | passed 3 of 3 | passed 3 of 3 |

In three of the failures with swap we have the kernel's log: the build was killed at 2 GB with at least two thirds of the swap free. The working setup changes two things at once, the soft limit and the extra 1 GB below the hard one, and we did not test them apart. On the 8 GB box, with a 4 GB limit and no swap, Umami built in 201 s and used 3.6 GB.

**The rest of the box** stayed fast. The dashboard was asked every second during each build. It always answered, and the slowest answer was 182 ms.

**Disk:** one Umami build left about 5 GB in BuildKit's folder.

## Not tested

- Real build speed and the real network on a hosted box.
- A private repo.
- More than one app sharing the cache folder, and cleaning it up.
- A build while the box's own apps use most of its memory.
