#!/bin/bash
# Cloud boot-proof in-VM assertions (C2, #205; seed/gate scenarios C3a, #220).
# Baked into the boot-proof image at /usr/local/bin/cloud-assertions.sh and run on
# each boot by moose-cloud-assertions.service. Writes a single verdict line to the
# serial console for dev/cloud/run-cloud-tests.sh to grep:
#
#     MOOSE_CLOUD_ASSERTIONS: PASS
#     MOOSE_CLOUD_ASSERTIONS: FAIL: <reason>
#
# The cloud analogue of dev/test-qemu/medium-assertions.sh. Every boot first does
# the control-plane-up proof (systemd userspace up with no failed units, PSI live,
# the baked control-plane images loaded, the four containers running, the dashboard
# + /api answering through Caddy), then asserts the hosted portal-to-box SSO gate
# (#275; ENVIRONMENT.md # Admin bootstrap — as built) for the scenario the harness
# selected via the moose.assert credential. This box-only lane has no portal private
# key, so it asserts the gate's negative properties (the verifier is armed and
# refuses what it should); the positive owner-create + wizard path needs a real
# assertion and is the joint cloud on-ramp acceptance (cloud docs/ops/e2e-onramp.md):
#
#     unseeded         no seed → no verification key → GET /_moose/sso ⇒ 503;
#                      POST /setup ⇒ 403 (disabled on hosted)
#     seeded           seed on disk → key ingested → a bad/unsigned token on
#                      GET /_moose/sso ⇒ 401 (verifier armed); /setup ⇒ 403; the
#                      brain logged 'provisioning seed ingested'
#     frozen:<box-id>  reboot with a DIFFERENT seed → the dashboard + /api still
#                      serve under the ORIGINAL <box-id> (Caddy route unchanged ⇒
#                      identity frozen), and the brain does NOT re-ingest the seed
#     access           a valid owner assertion → session → per-app forward-auth
#                      access modes end-to-end through real Caddy (#308)
#     ssh              the per-account SSH opt-in against a REAL sshd (#467): :22
#                      closed at boot, a key-less enable refused, the port opening
#                      with the toggle, a real login that a key passes and a
#                      password alone does not, the optional second factor making
#                      the key alone insufficient, the port closing again, and a
#                      deleted account leaving no name and no key file behind
#     update           a real control-plane update and a real failed-update-then-
#                      revert, pulled by digest from a registry inside the guest
#                      (#382), then the same update again driven by an update-target
#                      source rather than an admin (#401) — including a refusal of an
#                      answer that is not pinned to a digest. The only scenario that
#                      changes the box's images.
#     remap            the user-namespace tiers (#531): one app per tier (default
#                      folderless, default service_user, caps root_setup, default
#                      on the managed Postgres, host folder app), each checked for
#                      its userns mode, capabilities and host data owner, and the
#                      caps-tier app's data kept across a container recreate
#     remap-reboot     the same disk booted again: every check of `remap` again
#                      on what the box brought back, and the caps-tier data kept
#     app-update       app updates (#630): an update by hand on the old data, a
#                      broken update rolled back from the snapshot, an update
#                      that waits for the owner's yes, Go back, and a nightly
#                      update that the OS switch waits for, then the same disk
#                      on slot B. Its own overlay, like the OS update boots.
#
# On PASS the script powers the box off cleanly (the serial-only analogue of the
# medium lane's SSH `systemctl poweroff`) so the brain's SQLite box-id write flushes
# to the persisted overlay before the harness boots the next scenario.
#
# -u + pipefail but NOT -e: every check is `... || fail`. The unseeded/seeded/frozen
# scenarios only read or probe. The access, ssh and update scenarios do change the
# box — each on its own throwaway overlay — because the thing under test is a
# mutation: an owner session plus an app install (access), accounts and the sshd
# config (ssh), and the box's own control-plane images (update). The remap boots
# share one overlay of their own: the first installs the apps the second checks.
set -uo pipefail

SENTINEL=/dev/console
SEED=/var/lib/moose/seed.json
# Host the dashboard + /api + /setup are served under, resolved per scenario below
# (just before step 7, once json_str is defined). An UNPROVISIONED hosted box has no
# box-id yet, so the brain installs the route under the appliance-style "moose.local"
# apex; a SEEDED/FROZEN box installs it under "<box-id>.onmoose.io" — the apex of
# the box's wildcard cert (C3b, #207). The assertion is a Host-header route match over
# localhost — no DNS/mDNS involved. Default is the unprovisioned host.
DASH_HOST=moose.local
# Which scenario to assert — set by the harness over SMBIOS (ImportCredential=
# moose.assert in the unit). Absent/empty ⇒ unseeded (the bare boot-proof default).
MODE="$(tr -d '\r\n' < "${CREDENTIALS_DIRECTORY:-/nonexistent}/moose.assert" 2>/dev/null || true)"
[ -n "$MODE" ] || MODE=unseeded

emit() { echo "MOOSE_CLOUD_ASSERTIONS: $1" > "$SENTINEL" 2>/dev/null || true; }
# Dump control-plane state to the serial console on failure — the brain's
# EnsureControlPlane error lives in its container log, which isn't otherwise on
# the serial the harness captures (mirrors the medium lane's install_diag).
diag() {
    {
        echo "=== MOOSE_CLOUD_DIAG ==="
        echo "-- docker ps -a --"
        docker ps -a --format '{{.Names}}\t{{.Status}}\t{{.Image}}' 2>&1
        echo "-- docker network ls --"
        docker network ls 2>&1
        echo "-- moose-ingress containers --"
        docker network inspect moose-ingress --format '{{range .Containers}}{{.Name}}={{.IPv4Address}} {{end}}' 2>&1
        echo "-- brain networks --"
        docker inspect moose-brain --format '{{json .NetworkSettings.Networks}}' 2>&1
        echo "-- proxy networks --"
        docker inspect moose-docker-proxy --format '{{json .NetworkSettings.Networks}}' 2>&1
        echo "-- forwarding sysctls --"
        echo "ip_forward=$(cat /proc/sys/net/ipv4/ip_forward 2>&1) bridge-nf-call-iptables=$(cat /proc/sys/net/bridge/bridge-nf-call-iptables 2>/dev/null || echo '<module not loaded>')"
        echo "-- docker info (firewall backend / warnings) --"
        docker info 2>&1 | grep -iE "firewall|iptables|nftables|warning|cgroup version" | head
        echo "-- iptables-save (full ruleset) --"
        iptables-save 2>&1
        echo "-- brain netns -> proxy probe (route/neigh/tcp from inside the brain's network ns) --"
        bp="$(docker inspect -f '{{.State.Pid}}' moose-brain 2>/dev/null)"
        if [ -n "$bp" ]; then
            nsenter -t "$bp" -n ip route get 172.18.0.2 2>&1
            nsenter -t "$bp" -n ip neigh 2>&1
            nsenter -t "$bp" -n bash -c '(echo >/dev/tcp/172.18.0.2/2375) 2>&1 && echo "tcp 172.18.0.2:2375 OPEN" || echo "tcp 172.18.0.2:2375 FAIL"' 2>&1
        fi
        echo "-- proxy netns (eth0 up? ip? neigh?) --"
        pp="$(docker inspect -f '{{.State.Pid}}' moose-docker-proxy 2>/dev/null)"
        if [ -n "$pp" ]; then
            nsenter -t "$pp" -n ip -br addr 2>&1
            nsenter -t "$pp" -n ip -br link 2>&1
            nsenter -t "$pp" -n ip neigh 2>&1
            nsenter -t "$pp" -n bash -c '(echo >/dev/tcp/172.18.0.3/8080) 2>&1 && echo "proxy->brain:8080 OPEN" || echo "proxy->brain:8080 FAIL"' 2>&1
        fi
        echo "-- host bridge state (ports / fdb) --"
        ip -br link 2>&1 | grep -E 'br-|docker0|veth' || true
        bridge link show 2>&1 || true
        bridge fdb show 2>&1 | grep -E 'br-' | head -20 || true
        echo "-- networkd view of docker links (should be 'unmanaged') --"
        networkctl list 2>&1 | grep -iE 'docker|veth|br-|IDX' || true
        echo "-- loaded netfilter/bridge modules (/proc/modules) --"
        grep -iE 'br_netfilter|nf_conntrack|nf_nat|^bridge |^veth |iptable|nft|overlay' /proc/modules 2>&1 || echo "(none matched)"
        echo "-- proxy logs (tail 15) --"
        docker logs moose-docker-proxy 2>&1 | tail -15
        echo "-- moose-brain logs (tail 40) --"
        docker logs moose-brain 2>&1 | tail -40
        echo "-- moose-brain resolved profile (grep, not tail) --"
        docker logs moose-brain 2>&1 | grep -iE 'environment profile resolved|provisioning seed|SSO stays closed' || echo "(no profile line in brain log)"
        echo "-- moose-brain mounts (is /etc/moose/profile bind-mounted?) --"
        docker inspect moose-brain --format '{{range .Mounts}}{{.Source}} -> {{.Destination}}{{println}}{{end}}' 2>&1
        echo "-- host-agent journal (tail 15) --"
        journalctl -u host-agent.service -b --no-pager 2>&1 | tail -15
        # The update boot (#382) fails on state that lives in files and in
        # host-agent's log, neither of which the blocks above show. A red update
        # boot has to be diagnosable from this serial dump alone.
        echo "-- control-plane declaration (images.json) --"
        cat /var/lib/moose/control-plane/images.json 2>&1 || true
        echo "-- control-plane compose (image lines) --"
        grep -n 'image:' /var/lib/moose/control-plane/compose.yml 2>&1 || true
        echo "-- brain snapshots --"
        ls -la /var/lib/moose/brain-snapshots 2>&1 || true
        echo "-- host-agent update lines --"
        journalctl -u host-agent.service -b --no-pager 2>&1 | grep -iE 'system-update|control plane|revert|pull|snapshot' | tail -25
        echo "=== END MOOSE_CLOUD_DIAG ==="
    } > "$SENTINEL" 2>&1 || true
}
fail() {
    echo "cloud-assertions FAIL: $*" >&2
    diag
    emit "FAIL: $*"
    # No poweroff on failure: leave the VM up so run-cloud-tests.sh can scrape the
    # serial diag, then kill it and keep the run artifacts.
    exit 1
}
# Every file in the /etc upper layer must be one a Debian-major tidy-up knows
# (BUILD.md # 1b, rule 4): on the keep list (/usr/lib/moose/etc-keep.list, and
# this lane's own list in etc-keep.d/), an account file, a pinned file, or a
# link sshd's run state makes, which host-agent makes again at start. A file
# none of these covers would be lost at a major without anyone choosing that,
# so it fails the boot here first.
etc_upper_check() {
    local up=/state/etc/upper pats p pat hit bad="" f
    pats="$(cat /usr/lib/moose/etc-keep.list /usr/lib/moose/etc-keep.d/*.list 2>/dev/null | sed -e 's/#.*//' -e 's/[[:space:]]*$//' -e '/^$/d')"
    pats="$pats
passwd
group
shadow
gshadow
passwd-
group-
shadow-
gshadow-
subuid-
subgid-
.pwd.lock
docker/daemon.json
login.defs
systemd/system/multi-user.target.wants/ssh.service
systemd/system/sshd.service
rc[0-6S].d/[SK][0-9][0-9]ssh"
    while IFS= read -r p; do
        [ -n "$p" ] || continue
        hit=""
        while IFS= read -r pat; do
            # shellcheck disable=SC2053
            if [[ $p == $pat || $p == $pat/* ]]; then hit=1; break; fi
        done <<<"$pats"
        [ -n "$hit" ] || bad="$bad $p"
    done < <(cd "$up" && find . -mindepth 1 ! -type d -printf '%P\n' 2>/dev/null)
    [ -z "$bad" ] || fail "the /etc upper layer holds files no tidy-up rule covers (add them to /usr/lib/moose/etc-keep.list or give them a rule):$bad"
    # Every account and group the image made is on the box, with the image's
    # id (BUILD.md # 1b, rule 3; systemd-sysusers adds a missing one at boot).
    f=/usr/lib/sysusers.d/moose-image-accounts.conf
    [ -s "$f" ] || fail "no $f in the slot"
    while read -r kind name id _; do
        case "$kind" in
        u) [ "$(getent passwd "$name" | cut -d: -f3)" = "${id%%:*}" ] || bad="$bad user:$name(${id%%:*}/$(getent passwd "$name" | cut -d: -f3))" ;;
        g) [ "$(getent group "$name" | cut -d: -f3)" = "$id" ] || bad="$bad group:$name($id/$(getent group "$name" | cut -d: -f3))" ;;
        esac
    done < "$f"
    [ -z "$bad" ] || fail "accounts the image made are missing on the box or have another id (image/box):$bad"
    echo "cloud-assertions: /etc upper layer: $(cd "$up" && find . -mindepth 1 ! -type d | wc -l) files, all covered by a tidy-up rule; the image's $(grep -c '^[ug] ' "$f") accounts and groups are on the box with their ids"
}
ok() {
    etc_upper_check
    # Last gate, every boot (#561): the slot is read-only, so anything that
    # still writes to it fails. Catch it whether it failed a unit or only
    # logged. Container logs are left out: an app's own read-only filesystem
    # is not the slot.
    failed_units="$(systemctl list-units --state=failed --no-legend --plain 2>/dev/null | awk '{print $1}' | tr '\n' ' ')"
    [ -z "${failed_units// /}" ] || fail "failed units at the end of the boot: $failed_units"
    rofs="$(journalctl -b --no-pager -o json 2>/dev/null | grep -v '"CONTAINER_NAME"' | grep -i 'read-only file system' | head -n 5 | cut -c1-600)"
    [ -z "$rofs" ] || fail "something tried to write to the read-only slot: $rofs"
    emit "PASS"
    # Clean poweroff so the brain's SQLite writes (the persisted box-id) flush to
    # the qcow2 overlay before the harness boots the next scenario over it. --no-block
    # so this oneshot's ExecStart returns; systemd then runs an orderly shutdown.
    systemctl --no-block poweroff 2>/dev/null || true
    exit 0
}

echo "cloud-assertions: starting boot-proof checks (mode=${MODE})"

# The slot GRUB booted (#563). Every boot but the OS update boots runs on slot A;
# those two move the box between slots, one stage per boot, and keep the stage
# on the state partition.
BOOTED="$(sed -n 's/.*rauc\.slot=\([AB]\).*/\1/p' /proc/cmdline)"
OS_STATE_DIR=/var/lib/moose/test/os
os_stage() { cat "$OS_STATE_DIR/stage" 2>/dev/null || echo 1; }
set_os_stage() { mkdir -p "$OS_STATE_DIR" && echo "$1" > "$OS_STATE_DIR/stage" && sync; }
case "$MODE" in
os-update|os-revert|app-update) ;;
*) [ "$BOOTED" = A ] || fail "layout: booted slot '$BOOTED', want A (only the OS update boots and app-update leave slot A)" ;;
esac

# The broken slot of the os-revert boot (#563). host-agent is kept from starting
# on it (a drop-in the first stage planted), which is the case where nothing but
# the image's own safety net can take the box back. So this stage checks only
# that, and waits: every other check of this script would fail on a box with no
# host-agent, which is the point of the scenario. moose-os-trial.timer (90 s in
# this image) must reboot the box; the next stage runs on slot A.
if [ "$MODE" = os-revert ] && [ "$(os_stage)" = 2 ]; then
    [ "$BOOTED" = B ] || fail "os-revert: stage 2 should boot slot B, booted '$BOOTED' (did GRUB skip the new slot?)"
    boot_env="$(journalctl -u moose-test-grubenv.service -b --no-pager -o cat 2>/dev/null | grep 'grubenv at boot' | tail -1)"
    grep -qw B_TRY=1 <<<"$boot_env" || fail "os-revert: GRUB did not save B_TRY=1 for the trial boot of slot B (${boot_env:-no grubenv at boot line})"
    [ -e /var/lib/moose/os-update/trial-B ] || fail "os-revert: no trial marker for slot B on its trial boot"
    for _ in $(seq 1 20); do systemctl is-active -q host-agent.service && break; sleep 1; done
    systemctl is-active -q host-agent.service && fail "os-revert: host-agent runs on the slot it was meant to be kept off"
    systemctl list-timers --all --no-pager 2>/dev/null | grep -q moose-os-trial.timer || fail "os-revert: moose-os-trial.timer is not scheduled on the trial boot"
    echo "cloud-assertions: os-revert: on slot B, host-agent cannot start, trial marker present; grubenv: $(grub-editenv /efi/grub/grubenv list 2>&1 | tr '\n' ' '); waiting for the safety net to reboot the box"
    # The revert direction of a Debian-major tidy-up (BUILD.md # 1b, rule 4):
    # record a major one above this slot's, as a newer major would have, so
    # slot A must tidy the upper layer when the safety net takes the box back.
    rec_major="$(( $( . /usr/lib/os-release && echo "${VERSION_ID%%.*}" ) + 1 ))"
    echo "$rec_major" > /state/etc/.moose-debian-major && sync
    echo "cloud-assertions: os-revert: recorded Debian $rec_major on the state partition before the revert"
    set_os_stage 3
    sleep 300
    fail "os-revert: the safety net never rebooted the box off the broken slot. $boot_env. grubenv now: $(grub-editenv /efi/grub/grubenv list 2>&1 | tr '\n' ' ') timer: $(systemctl list-timers --all --no-pager 2>&1 | grep moose-os-trial) service: $(journalctl -u moose-os-trial.service -b --no-pager 2>&1 | tail -5 | tr '\n' ' ')"
fi

# --- 1. no control-plane unit has failed.
# NOTE: we deliberately do NOT gate on `systemctl is-system-running == running`:
# this script runs as a boot-transaction unit (WantedBy=multi-user.target), so
# the system stays 'starting' until the script itself finishes — gating on
# 'running' here would self-deadlock. The concrete per-unit / container / HTTP
# checks below are the real control-plane-up proof. This step is the early
# fast-fail: the unit is ordered After the control-plane units, so any that died
# during boot is already 'failed' by now.
failed="$(systemctl list-units --state=failed --no-legend --plain 2>/dev/null | awk '{print $1}')"
for u in docker.service systemd-networkd.service host-agent.service moose-load-images.service; do
    grep -qx "$u" <<<"$failed" && fail "control-plane unit failed: $u (failed: $(tr '\n' ' ' <<<"$failed"))"
done

# --- 1a. host-agent's hardening, and the mount namespace it must keep (#667,
# CONTROL_PLANE.md # Locked: host-agent hardening directives). Every boot, so
# PAM verify, useradd, the update paths and RAUC all run under these lines.
# host-agent has to mount in the host's namespace: a folder pin made in a
# private one never reaches Docker, and the app starts on an empty folder.
ha_pid=""
for _ in $(seq 1 30); do
    ha_pid="$(systemctl show host-agent.service -p MainPID --value 2>/dev/null)"
    [ -n "$ha_pid" ] && [ "$ha_pid" != 0 ] && break
    sleep 1
done
[ -n "$ha_pid" ] && [ "$ha_pid" != 0 ] || fail "host-agent: no main PID: $(systemctl status --no-pager host-agent.service 2>&1 | tail -10)"
for p in NoNewPrivileges LockPersonality; do
    [ "$(systemctl show host-agent.service -p "$p" --value 2>/dev/null)" = yes ] \
        || fail "host-agent: $p is '$(systemctl show host-agent.service -p "$p" --value 2>/dev/null)', want yes"
done
grep -qE '^NoNewPrivs:[[:space:]]+1$' "/proc/$ha_pid/status" \
    || fail "host-agent: the running process (pid $ha_pid) has no no_new_privs: $(grep NoNewPrivs "/proc/$ha_pid/status" 2>&1)"
ha_mnt="$(readlink "/proc/$ha_pid/ns/mnt" 2>/dev/null)"
[ -n "$ha_mnt" ] && [ "$ha_mnt" = "$(readlink /proc/1/ns/mnt)" ] \
    || fail "host-agent: runs in mount namespace '$ha_mnt', not the host's '$(readlink /proc/1/ns/mnt)'. Its folder pins would not reach Docker"
echo "cloud-assertions: host-agent runs with NoNewPrivileges and LockPersonality, in the host mount namespace $ha_mnt"

# --- 1b. the A/B layout (#561, BUILD.md # 1b). Every boot, both firmwares.
# The image carries 3 partitions (ESP 128 MiB, BIOS boot, slot A: a 1 GiB
# squashfs); the initramfs (state-setup, via the
# initramfs-tools hook) made slot B and the state partition at first boot,
# grew the state partition to fill the disk (the harness gives the box a disk
# far bigger than the image), and set up the /etc overlay, the pinned files and
# the bind mounts before systemd started. The slot is read-only.
layout_fail() { fail "layout: $*"; }
root_src="$(findmnt -no SOURCE / 2>/dev/null)"
root_disk="/dev/$(lsblk -no PKNAME "$root_src" 2>/dev/null | head -n1)"
[ -b "$root_disk" ] || layout_fail "cannot find the disk under / (source '$root_src')"
nparts="$(lsblk -nr -o TYPE "$root_disk" | grep -c '^part$')"
[ "$nparts" = 5 ] || layout_fail "$root_disk has $nparts partitions, want 5 (ESP, BIOS boot, slot A, slot B, state): $(lsblk -nr -o NAME,SIZE,PARTLABEL "$root_disk" | tr '\n' ';')"
for pair in "1:esp" "3:moose-slot-a" "4:moose-slot-b" "5:moose-state"; do
    n="${pair%%:*}"; want="${pair#*:}"
    got="$(lsblk -nr -o PARTN,PARTLABEL "$root_disk" | awk -v n="$n" '$1==n{print $2}')"
    [ "$got" = "$want" ] || layout_fail "partition $n is labelled '$got', want '$want'"
done
esp_bytes="$(lsblk -bnr -o PARTN,SIZE "$root_disk" | awk '$1==1{print $2}')"
slot_a_bytes="$(lsblk -bnr -o PARTN,SIZE "$root_disk" | awk '$1==3{print $2}')"
slot_b_bytes="$(lsblk -bnr -o PARTN,SIZE "$root_disk" | awk '$1==4{print $2}')"
[ "$esp_bytes" = 134217728 ] || layout_fail "the ESP is $esp_bytes bytes, want 128 MiB"
[ "$slot_a_bytes" = 1073741824 ] && [ "$slot_b_bytes" = 1073741824 ] \
    || layout_fail "slots are A=$slot_a_bytes B=$slot_b_bytes bytes, want 1 GiB each"
if [ "$BOOTED" = B ]; then booted_uuid=21212121-2121-4121-8121-212121212121; booted_idx=1; else booted_uuid=20202020-2020-4020-8020-202020202020; booted_idx=0; fi
[ "$root_src" = "/dev/disk/by-partuuid/$booted_uuid" ] || [ "$(lsblk -no PARTUUID "$root_src")" = "$booted_uuid" ] \
    || layout_fail "/ is $root_src, not slot $BOOTED"
# Grown: the state partition reaches the end of the disk, and its ext4 fills it.
disk_bytes="$(lsblk -bdn -o SIZE "$root_disk")"
state_dev="$(findmnt -no SOURCE /state 2>/dev/null)"
[ -n "$state_dev" ] || layout_fail "/state is not mounted"
state_part_bytes="$(lsblk -bdn -o SIZE "$state_dev")"
state_fs_bytes="$(df -B1 --output=size /state | tail -n1 | tr -d ' ')"
# ESP 128 MiB + BIOS 1 MiB + two 1 GiB slots + GPT and alignment.
used_before_state=$(( (128 + 1 + 2048 + 4) * 1024 * 1024 ))
[ "$state_part_bytes" -ge $(( disk_bytes - used_before_state )) ] \
    || layout_fail "state partition is $state_part_bytes bytes on a $disk_bytes byte disk: it did not grow to the end"
# ext4 reserves its metadata and journal, so the filesystem is a little smaller.
[ "$state_fs_bytes" -ge $(( state_part_bytes * 95 / 100 )) ] \
    || layout_fail "state ext4 is $state_fs_bytes bytes in a $state_part_bytes byte partition: it was not grown"
echo "cloud-assertions: layout: $nparts partitions on $root_disk (${disk_bytes} bytes), ESP 128 MiB, slots 1 GiB each, state partition $state_dev ${state_part_bytes} bytes with ext4 ${state_fs_bytes} bytes"
# The slot is a read-only squashfs, and it is the slot GRUB chose.
findmnt -no OPTIONS / | tr ',' '\n' | grep -qx ro || layout_fail "/ is not mounted read-only: $(findmnt -no OPTIONS /)"
[ "$(findmnt -no FSTYPE /)" = squashfs ] || layout_fail "/ is $(findmnt -no FSTYPE /), want squashfs"
# A squashfs keeps file owners as the build saw them. If the build had mapped
# them wrong, sudo would be neither root's nor setuid.
[ "$(stat -c '%u %a' /usr/bin/sudo)" = "0 4755" ] || layout_fail "/usr/bin/sudo is $(stat -c '%u %a' /usr/bin/sudo), want root-owned 4755"
# The measured numbers for the disk budget (BUILD.md # 1b # Disk budget): the
# squashfs's own size from its superblock (bytes_used, offset 40), the ESP's
# use, and the state partition's use at this point of the boot.
slot_a_dev=/dev/disk/by-partuuid/20202020-2020-4020-8020-202020202020
sq_bytes="$(dd if="$slot_a_dev" bs=96 count=1 2>/dev/null | od -An -t u8 -j 40 -N 8 | tr -d ' ')"
[ -n "$sq_bytes" ] && [ "$sq_bytes" -gt 0 ] || layout_fail "cannot read the squashfs size from slot A's superblock"
esp_used="$(df -B1 --output=used /efi | tail -n1 | tr -d ' ')"
state_used="$(df -B1 --output=used /state | tail -n1 | tr -d ' ')"
echo "cloud-assertions: layout: measured: squashfs ${sq_bytes} bytes ($(( sq_bytes * 1000 / slot_a_bytes / 10 )).$(( sq_bytes * 1000 / slot_a_bytes % 10 ))% of the slot), ESP used ${esp_used} of ${esp_bytes} bytes, state partition used ${state_used} of ${state_fs_bytes} bytes"
cmdline="$(cat /proc/cmdline)"
for w in "rauc.slot=$BOOTED" panic=10 ro psi=1 BOOT_IMAGE=/usr/lib/moose/boot/vmlinuz; do
    grep -qw -- "$w" <<<"$cmdline" || layout_fail "kernel command line lacks '$w': $cmdline"
done
echo "cloud-assertions: layout: / is slot $BOOTED read-only, booted by GRUB from the slot's own kernel ($cmdline)"
# The slot's initramfs can find a provider's disk. Hetzner Cloud presents the
# boot disk as virtio-SCSI, which needs virtio_scsi and the SCSI disk driver
# sd_mod; without sd_mod no /dev/sda appears and the boot hangs in the
# initramfs (diagnosed once on a live Hetzner box, when mkosi built the
# initrd). Debian's initramfs-tools (MODULES=most) carries them; this lane
# boots virtio-blk, so only this check would notice them gone.
initrd_mods="$(lsinitramfs /usr/lib/moose/boot/initrd.img 2>/dev/null)" || layout_fail "lsinitramfs cannot read /usr/lib/moose/boot/initrd.img"
for m in sd_mod virtio_scsi virtio_blk squashfs overlay ext4; do
    grep -qE "/${m}\.ko(\.[a-z]+)?$" <<<"$initrd_mods" || layout_fail "the slot's initramfs has no ${m} module"
done
echo "cloud-assertions: layout: the slot's initramfs carries sd_mod, virtio_scsi, virtio_blk, squashfs, overlay and ext4"
# /etc is an overlay with its upper layer on the state partition.
etc_opts="$(findmnt -no FSTYPE,OPTIONS /etc)"
grep -q '^overlay' <<<"$etc_opts" && grep -q 'upperdir=/state/etc/upper' <<<"$etc_opts" \
    || layout_fail "/etc is not the overlay on /state: $etc_opts"
# Every bind mount is the state partition.
state_devno="$(stat -c %d /state)"
for d in /home /var/lib/docker /var/lib/containerd /var/lib/moose /var/log /var/lib/systemd /var/lib/rauc /var/lib/sudo /srv/moose; do
    [ "$(stat -c %d "$d")" = "$state_devno" ] || layout_fail "$d is not on the state partition ($(findmnt -no SOURCE,TARGET "$d" | tr '\n' ' '))"
done
# User files live under /srv/moose, as on the appliance; the databases have
# their own bind mounts and never sit under it (ENVIRONMENT.md # Storage
# (hosted)).
findmnt -no SOURCE /home | grep -q '\[/srv/moose/home\]$' || layout_fail "/home is not bound from the state partition's srv/moose/home: $(findmnt -no SOURCE /home)"
findmnt -no SOURCE /var/lib/moose | grep -q '\[/var/lib/moose\]$' || layout_fail "/var/lib/moose is not its own bind mount: $(findmnt -no SOURCE /var/lib/moose)"
findmnt -no FSTYPE /var/tmp | grep -qx tmpfs || layout_fail "/var/tmp is not a tmpfs"
echo "cloud-assertions: layout: /etc overlay and the bind mounts are on the state partition, /var/tmp is a tmpfs"
# The per-box state is on the state partition: the four pinned files (the
# userns-remap), the SSH host keys and machine-id, all in the upper layer.
up=/state/etc/upper
for f in docker/daemon.json subuid subgid login.defs; do
    [ -s "$up/$f" ] || layout_fail "pinned file /etc/$f is not in the upper layer"
done
grep -q '"userns-remap": "moose-remap"' "$up/docker/daemon.json" || layout_fail "pinned daemon.json lost the remap"
grep -q '^moose-remap:' "$up/subuid" && grep -q '^moose-remap:' "$up/subgid" || layout_fail "pinned subuid/subgid lost the moose-remap range"
[ -e /state/etc/.moose-pinned ] || layout_fail "no pin marker on the state partition"
for _ in $(seq 1 30); do [ -s "$up/ssh/ssh_host_ed25519_key" ] && break; sleep 1; done
for k in ssh_host_ed25519_key ssh_host_ecdsa_key ssh_host_rsa_key; do
    [ -s "$up/ssh/$k" ] || layout_fail "SSH host key $k is not on the state partition"
done
[ -s "$up/machine-id" ] && [ "$(cat "$up/machine-id")" = "$(cat /etc/machine-id)" ] \
    || layout_fail "machine-id is not on the state partition (upper '$(cat "$up/machine-id" 2>/dev/null)', /etc '$(cat /etc/machine-id)')"
echo "cloud-assertions: layout: pinned daemon.json/subuid/subgid/login.defs, SSH host keys and machine-id ($(cat /etc/machine-id)) are on the state partition"
# The bootloader side: RAUC reads the slot config and the grubenv, and the
# box reboots rather than waits in emergency or rescue mode.
rauc_out="$(rauc status 2>&1)" || layout_fail "rauc status failed: $(tail -n3 <<<"$rauc_out" | tr '\n' ' ')"
grep -qi "booted from: *rootfs.${booted_idx} (${BOOTED})" <<<"$rauc_out" || layout_fail "rauc does not see slot $BOOTED as booted: $(tr '\n' ' ' <<<"$rauc_out")"
# The keyring a bundle must chain to (#562) comes from the slot, never from the
# state partition: a new image's keyring must reach the box, so the box never
# writes it into the /etc upper layer.
[ -s /etc/rauc/keyring.pem ] || layout_fail "no /etc/rauc/keyring.pem: rauc install would refuse every bundle"
[ ! -e "$up/rauc/keyring.pem" ] || layout_fail "/etc/rauc/keyring.pem is in the /etc upper layer, so it no longer follows the image"
grep -qx 'check-purpose=codesign' /etc/rauc/system.conf || layout_fail "/etc/rauc/system.conf does not ask for check-purpose=codesign"
echo "cloud-assertions: layout: rauc keyring from the slot: $(openssl x509 -in /etc/rauc/keyring.pem -noout -subject 2>/dev/null || head -c 40 /etc/rauc/keyring.pem)"
# Read once, then match: `grub-editenv list | grep -q` under pipefail fails
# when grep exits before grub-editenv has written everything (run 37063254219).
grubenv_now="$(grub-editenv /efi/grub/grubenv list 2>&1)"
grep -qx "${BOOTED}_OK=1" <<<"$grubenv_now" || layout_fail "grubenv does not mark slot $BOOTED good: $(tr '\n' ' ' <<<"$grubenv_now")"
for u in emergency.service rescue.service; do
    systemctl cat "$u" 2>/dev/null | grep -q 'systemctl --no-block reboot' || layout_fail "$u has no reboot drop-in"
done
# A slot that hangs (#486 point 3, BUILD.md # 1b # As built): systemd feeds a
# hardware watchdog, so a hung PID 1 or kernel resets the box. This lane is
# QEMU q35, like a Hetzner Cloud VM, so it has the ICH9 TCO watchdog
# (iTCO_wdt) that a real box has.
wd_dev="$(systemctl show -p WatchdogDevice --value)"
wd_sec="$(systemctl show -p RuntimeWatchdogUSec --value)"
[ -n "$wd_dev" ] && [ -e /sys/class/watchdog/watchdog0 ] \
    || layout_fail "no hardware watchdog in use (WatchdogDevice='$wd_dev', /sys/class/watchdog: $(ls /sys/class/watchdog 2>/dev/null | tr '\n' ' '))"
[ "$wd_sec" = 1min ] || layout_fail "RuntimeWatchdogUSec is '$wd_sec', want 1min"
# systemd logs this before journald runs, so it is in the kernel log (the
# probe of run 37358065628 found it there and not under _PID=1).
wd_log="$(dmesg 2>/dev/null; journalctl -k -b --no-pager -o cat 2>/dev/null; journalctl -b _PID=1 --no-pager -o cat 2>/dev/null)"
grep -q 'Using hardware watchdog' <<<"$wd_log" \
    || layout_fail "systemd does not feed the hardware watchdog (no 'Using hardware watchdog' in the boot's log)"
echo "cloud-assertions: layout: systemd feeds the hardware watchdog $wd_dev ($(cat /sys/class/watchdog/watchdog0/identity 2>/dev/null)) with a $wd_sec timeout"
dmesg 2>/dev/null | grep -q 'moose-state: bind mounts done' || journalctl -k -b --no-pager 2>/dev/null | grep -q 'moose-state: bind mounts done' \
    || layout_fail "no 'moose-state: bind mounts done' in the kernel log"
# state-setup looked for the state partition on the boot disk only.
journalctl -k -b --no-pager 2>/dev/null | grep -q "moose-state: boot disk is $root_disk " \
    || dmesg 2>/dev/null | grep -q "moose-state: boot disk is $root_disk " \
    || layout_fail "state-setup did not report $root_disk as the boot disk"
[ "$(lsblk -no PKNAME "$state_dev")" = "$(basename "$root_disk")" ] || layout_fail "the state partition $state_dev is not on the boot disk $root_disk"
echo "cloud-assertions: layout: rauc sees slot $BOOTED booted, grubenv has ${BOOTED}_OK=1, emergency and rescue reboot"
boot_env="$(journalctl -u moose-test-grubenv.service -b --no-pager -o cat 2>/dev/null | grep 'grubenv at boot' | tail -1)"
echo "cloud-assertions: layout: $boot_env"
# GRUB saved the booted slot's try flag before it booted it (#575), under both
# firmwares. This is what skips a slot that dies before userspace.
grep -qw "${BOOTED}_TRY=1" <<<"$boot_env" || layout_fail "GRUB did not save ${BOOTED}_TRY=1 for the slot it booted (${boot_env:-no grubenv at boot line})"
# No firmware wrote the ESP (#575). OVMF without a writable VARS store saves
# its variables to an NvVars file there, and that write undid GRUB's.
mountpoint -q /efi || layout_fail "ESP not mounted at /efi, so the NvVars check would prove nothing"
[ ! -e /efi/NvVars ] || layout_fail "the firmware wrote /efi/NvVars: the harness gave OVMF no writable VARS store, and that write undoes GRUB's grubenv save"
echo "cloud-assertions: layout: GRUB saved ${BOOTED}_TRY=1 before booting slot $BOOTED; no NvVars on the ESP"

# --- 1c. the baked host-agent carries a real build stamp (BUILD.md # Versioning:
# "every build stamps two fields"). An unstamped build reports internal/version's
# "dev" default; the brain's minimumAgentVersion check hands that to semver, an
# unparseable core sorts before every valid version, and the box raises
# version-mismatch — blocking app installs on a box that is otherwise perfectly
# healthy. v0.4.0 shipped exactly that: stage-control-plane.sh built the agent
# without the Makefile's -ldflags, so the image's agent reported "dev".
#
# This has to be asserted on a BUILT IMAGE, which makes this lane the only place
# it can be caught. No unit test can: the stamp is applied by the build command,
# so a `go test` binary is unstamped by construction and asserting anything about
# version.Version in one only ever pins the default. The release workflow's
# tag-vs-VERSION assert doesn't reach it either — it checks the file, not what
# landed in the binary.
ha_version="$(/usr/lib/moose/host-agent-real --version 2>&1 || true)"
grep -qE '^moose [0-9]+\.[0-9]+\.[0-9]+ ' <<<"$ha_version" || \
    fail "baked host-agent is not version-stamped: --version reports '$ha_version' (want 'moose X.Y.Z (g<sha>)'; an unstamped 'dev' build raises version-mismatch and blocks app installs on a healthy box)"
echo "cloud-assertions: host-agent build stamp ok ($ha_version)"

# --- 2. PSI is live (BUILD.md # 1 — psi=1 on the cmdline). Without it the
# ram-pressure health detector silently reads zeros; a boot test must catch that.
# NB: read the CONTENT — /proc/pressure/memory reports st_size=0 like most proc
# files, so `test -s` always sees it as empty even when PSI is active. When PSI is
# OFF the file does not exist (the directory is absent), so cat fails / is empty.
psi_mem="$(cat /proc/pressure/memory 2>/dev/null || true)"
[ -n "$psi_mem" ] || fail "/proc/pressure/memory unreadable/empty — PSI not active (psi=1 missing?)"
grep -q '^some ' <<<"$psi_mem" || fail "/proc/pressure/memory malformed: $psi_mem"

# --- 3. the single NIC came up via systemd-networkd DHCP (no NetworkManager).
command -v nmcli >/dev/null 2>&1 && fail "NetworkManager present — hosted must bring the NIC up via networkd only"
nwd_state="$(systemctl is-active systemd-networkd.service 2>&1 || true)"
[ "$nwd_state" = active ] || fail "systemd-networkd is '$nwd_state' (want active)"

# --- 4. docker up and the four control-plane images loaded from the baked bundle.
docker_state="$(systemctl is-active docker.service 2>&1 || true)"
[ "$docker_state" = active ] || fail "docker.service is '$docker_state' (want active)"
for _i in $(seq 1 60); do
    [ -f /var/lib/moose/.control-plane-images-loaded ] && break
    systemctl is-failed --quiet moose-load-images.service && \
        fail "moose-load-images.service failed: $(journalctl -u moose-load-images.service -b --no-pager 2>/dev/null | tail -10)"
    sleep 1
done
[ -f /var/lib/moose/.control-plane-images-loaded ] || fail "control-plane image-load marker never appeared after 60s"
cp_images="$(docker images --format '{{.Repository}}' 2>&1 || true)"
# Hosted bakes the caddy-dns/acmedns Caddy build (moose-caddy-acmedns), not stock
# caddy:2-alpine — the wildcard cert needs the DNS-01 module (os #207/C3b).
for repo in moose-brain moose-ui moose-caddy-acmedns tecnativa/docker-socket-proxy; do
    grep -qx "$repo" <<<"$cp_images" || fail "baked image '$repo' not loaded (have: $(tr '\n' ' ' <<<"$cp_images"))"
done

# --- 5. the brain brought the control plane up: four containers running. The
# brain bootstrap + compose up race this unit, so poll.
want="moose-brain moose-caddy moose-ui moose-docker-proxy"
running=""
for _i in $(seq 1 120); do
    running="$(docker ps --format '{{.Names}}' 2>/dev/null | tr '\n' ' ')"
    miss=0
    for c in $want; do grep -qw "$c" <<<"$running" || miss=1; done
    [ "$miss" = 0 ] && break
    sleep 1
done
for c in $want; do
    grep -qw "$c" <<<"$running" || fail "control-plane container '$c' not running after 120s (have: $running)"
done

# --- 5a. the brain and UI that run are the ones the image baked (#566). The
# build records which control plane it baked, and the image ID each one loads
# as (dev/control-plane/bundle-record.sh): a build of this commit, or the last
# released pair pulled from ghcr by digest. Checking the RUNNING containers, not
# only the loaded images, is what makes this boot proof a proof of those bytes.
# Docker's image ID here is the sha256 of the image config, because the remap
# keeps Docker on its classic store (BUILD.md # 1).
cp_record=/usr/lib/moose/control-plane.env
[ -f "$cp_record" ] || fail "no ${cp_record}: the image does not say which control plane it baked"
baked_source="$(. "$cp_record"; echo "${MOOSE_BAKED_CP_SOURCE:-}")"
baked_version="$(. "$cp_record"; echo "${MOOSE_BAKED_CP_VERSION:-}")"
for pair in "moose-brain:$(. "$cp_record"; echo "${MOOSE_BAKED_BRAIN_ID:-}")" "moose-ui:$(. "$cp_record"; echo "${MOOSE_BAKED_UI_ID:-}")"; do
    c="${pair%%:*}"; want_id="${pair#*:}"
    [ -n "$want_id" ] || fail "${cp_record} names no image ID for ${c}"
    img_id="$(docker image inspect -f '{{.Id}}' "${c}:dev" 2>/dev/null || true)"
    run_id="$(docker inspect -f '{{.Image}}' "$c" 2>/dev/null || true)"
    [ "$img_id" = "$want_id" ] || fail "baked ${c}:dev loaded as '${img_id}', but the image recorded ${want_id} (${baked_source} ${baked_version})"
    [ "$run_id" = "$want_id" ] || fail "container ${c} runs image '${run_id}', not the baked ${want_id} (${baked_source} ${baked_version})"
done
echo "cloud-assertions: control plane baked: ${baked_source} ${baked_version}; moose-brain and moose-ui run the recorded images"
case "$baked_source" in
    released) echo "layout: control plane baked from ghcr: $(. "$cp_record"; echo "${MOOSE_BAKED_BRAIN_REF} ${MOOSE_BAKED_UI_REF}")" ;;
esac

# --- 5b. container stdout is readable through journald by CONTAINER_NAME — the
# EXACT query host-agent-real's per-app log tail runs
# (internal/hostagent/journalsource: `journalctl CONTAINER_NAME=<container>`).
# This is deliberately not a `docker logs` read: `docker logs` works on every log
# driver, which is precisely why the driver being wrong went unnoticed and every
# app's Logs tab hung on "Waiting for log output…" on a real box. Assert the
# driver, then assert the query it exists to serve actually returns lines.
log_driver="$(docker info --format '{{.LoggingDriver}}' 2>/dev/null || true)"
[ "$log_driver" = journald ] || \
    fail "docker log driver is '$log_driver' (want journald) — the per-app Logs tab reads journalctl CONTAINER_NAME=, which only the journald driver populates"
# moose-brain is the safe probe: it is up by now (step 5) and always writes
# startup milestones to stdout. Poll — journald ingest can lag container start
# by a beat under a loaded TCG boot, same race wait_brain_log documents.
brain_journal=""
for _i in $(seq 1 60); do
    brain_journal="$(journalctl CONTAINER_NAME=moose-brain -b --no-pager -n 5 -o cat 2>/dev/null || true)"
    [ -n "$brain_journal" ] && break
    sleep 1
done
[ -n "$brain_journal" ] || \
    fail "journalctl CONTAINER_NAME=moose-brain returned nothing after 60s — container stdout is not reaching journald, so the per-app Logs tab will hang for every app"
echo "cloud-assertions: container logs readable via journalctl CONTAINER_NAME= (driver=journald)"

# --- 5c. the control-plane containers run the app sandbox (#431). Apps get
# cap_drop ALL + no-new-privileges from the brain's override, in code; the
# control plane declares the same posture by hand (compose for caddy + moose-ui,
# brainlaunch.proxyRunSpec for the proxy), so this checks what the box actually
# booted rather than what the file says. Caddy binds :80/:443, so it keeps
# CAP_NET_BIND_SERVICE and nothing else; the proxy needs no capability at all.
# The brain is knowingly absent from this list — it needs CAP_CHOWN for app data
# dirs (CONTROL_PLANE.md # Locked: control-plane container hardening).
for c in moose-caddy moose-ui moose-docker-proxy; do
    caps="$(docker inspect "$c" --format '{{json .HostConfig.CapDrop}}' 2>/dev/null || true)"
    [ "$caps" = '["ALL"]' ] || \
        fail "$c cap_drop is '${caps:-<nothing>}', want [\"ALL\"] (#431 — the control-plane sandbox is gone)"
    secopt="$(docker inspect "$c" --format '{{json .HostConfig.SecurityOpt}}' 2>/dev/null || true)"
    grep -q 'no-new-privileges:true' <<<"$secopt" || \
        fail "$c security_opt is '${secopt:-<nothing>}', want no-new-privileges:true (#431)"
done
for c in moose-caddy moose-ui; do
    ro="$(docker inspect "$c" --format '{{.HostConfig.ReadonlyRootfs}}' 2>/dev/null || true)"
    [ "$ro" = true ] || fail "$c does not have a read-only root filesystem (#431)"
    capadd="$(docker inspect "$c" --format '{{json .HostConfig.CapAdd}}' 2>/dev/null || true)"
    [ "$capadd" = '["NET_BIND_SERVICE"]' ] || [ "$capadd" = '["CAP_NET_BIND_SERVICE"]' ] || \
        fail "$c cap_add is '${capadd:-<nothing>}', want only NET_BIND_SERVICE (#431)"
done
echo "cloud-assertions: control-plane containers sandboxed — cap_drop ALL, no-new-privileges, read-only root on caddy + moose-ui (#431)"

# --- 5d. the daemon runs with the userns-remap (#530, BUILD.md # User-namespace
# remap), and the control plane splits across it. The image sets the remap, so
# every boot runs on it and every boot checks it. docker info must list
# name=userns and the classic overlay2 store (the remap turns the containerd
# store off). The socket proxy and the brain opt out with --userns=host
# (brainlaunch), so they run as real host root. Caddy and moose-ui keep the daemon
# default, the remap, so their root is host uid 1000000.
remap_base=1000000
# The host uid a container's init process runs as (the lean image has no procps).
host_uid_of() { awk '/^Uid:/{print $2}' "/proc/$(docker inspect -f '{{.State.Pid}}' "$1" 2>/dev/null)/status" 2>/dev/null; }
sec_opts="$(docker info --format '{{json .SecurityOptions}}' 2>/dev/null || true)"
store_driver="$(docker info --format '{{.Driver}}' 2>/dev/null || true)"
docker_root="$(docker info --format '{{.DockerRootDir}}' 2>/dev/null || true)"
echo "cloud-assertions: docker info: security options: $sec_opts"
echo "cloud-assertions: docker info: storage driver: $store_driver, root dir: $docker_root"
grep -q 'name=userns' <<<"$sec_opts" || fail "userns-remap is not on: docker info security options are $sec_opts, want name=userns (#530)"
[ "$store_driver" = overlay2 ] || fail "docker storage driver is '$store_driver', want overlay2 (the store the remap uses, #530)"
[ "$docker_root" = "/var/lib/docker/${remap_base}.${remap_base}" ] \
    || fail "docker root dir is '$docker_root', want /var/lib/docker/${remap_base}.${remap_base} (the remapped root, #530)"
for f in /etc/subuid /etc/subgid; do
    grep -qx "moose-remap:${remap_base}:65536" "$f" || fail "$f has no moose-remap:${remap_base}:65536 line: $(cat "$f" 2>&1 | tr '\n' ' ')"
done
for k in SUB_UID_COUNT SUB_GID_COUNT; do
    grep -qE "^${k}[[:space:]]+0$" /etc/login.defs || fail "/etc/login.defs does not set $k 0: $(grep -E "$k" /etc/login.defs | tr '\n' ' ')"
done
for c in moose-docker-proxy moose-brain; do
    um="$(docker inspect "$c" --format '{{.HostConfig.UsernsMode}}' 2>/dev/null || true)"
    [ "$um" = host ] || fail "$c UsernsMode is '${um:-<empty>}', want host (#526)"
    puid="$(host_uid_of "$c")"
    [ "$puid" = 0 ] || fail "$c runs as host uid '${puid:-<none>}', want 0 (host userns, #526)"
done
for c in moose-caddy moose-ui; do
    um="$(docker inspect "$c" --format '{{.HostConfig.UsernsMode}}' 2>/dev/null || true)"
    [ -z "$um" ] || fail "$c UsernsMode is '$um', want the daemon default (remapped)"
    puid="$(host_uid_of "$c")"
    [ "$puid" = "$remap_base" ] || fail "$c runs as host uid '${puid:-<none>}', want $remap_base (remapped root)"
done
echo "cloud-assertions: userns-remap on (moose-remap:${remap_base}:65536, SUB_UID_COUNT 0); proxy + brain in the host userns (host uid 0), caddy + moose-ui remapped (host uid ${remap_base})"

# --- 5e. every container runs under Docker's default AppArmor profile (#688,
# THREAT_MODEL.md # Container escape). Read from the running process, because
# docker info lists name=apparmor even when apparmor_parser is missing and every
# container runs unconfined.
aa_profile_of() { tr -d '\0' < "/proc/$(docker inspect -f '{{.State.Pid}}' "$1" 2>/dev/null)/attr/current" 2>/dev/null; }
aa_bad=""
for c in moose-docker-proxy moose-brain moose-caddy moose-ui; do
    aa="$(aa_profile_of "$c")"
    echo "cloud-assertions: apparmor: $c runs under '${aa:-<none>}'"
    [ "$aa" = "docker-default (enforce)" ] || aa_bad="$aa_bad $c"
done
[ -z "$aa_bad" ] || fail "containers not under docker-default (enforce):$aa_bad"

# --- 5f. the control plane starts from fixed bytes, never from a local tag that
# `docker load` can move (#688, CONTROL_PLANE.md # Locked: control-plane images
# start by ID or digest).
by_tag=""
for c in moose-docker-proxy moose-brain moose-caddy moose-ui; do
    ref="$(docker inspect -f '{{.Config.Image}}' "$c" 2>/dev/null || true)"
    echo "cloud-assertions: image: $c was started from '$ref'"
    case "$ref" in *sha256:*) ;; *) by_tag="$by_tag $c" ;; esac
done
[ -z "$by_tag" ] || fail "containers started from a tag:$by_tag"

# --- 5g. what a build of a user's own app needs from the boot (#727,
# APP_HOSTING.md # Who does what): the builder's AppArmor profile, its firewall
# rules, and io_uring off. host-agent refuses a build without the first two.
grep -q '^moose-builder (enforce)$' /sys/kernel/security/apparmor/profiles \
    || fail "build sandbox: the moose-builder AppArmor profile is not loaded (moose-build-sandbox.service is $(systemctl is-active moose-build-sandbox.service 2>&1))"
nft list table inet moose_build 2>/dev/null | grep -q 'br-moose-build' || fail "build sandbox: the moose_build firewall rules are not loaded"
[ "$(cat /proc/sys/kernel/io_uring_disabled 2>/dev/null)" = 2 ] || fail "io_uring is not off"
echo "cloud-assertions: build sandbox: AppArmor profile and firewall loaded, io_uring off"

# --- 6. proxy boundary: the brain reaches Docker only through the socket-proxy,
# never the raw socket (CONTROL_PLANE.md # Docker socket exposure).
brain_sock="$(docker inspect moose-brain --format '{{range .Mounts}}{{println .Source}}{{end}}' 2>/dev/null | grep -c 'docker.sock' || true)"
[ "$brain_sock" = 0 ] || fail "raw docker.sock mounted into moose-brain (proxy boundary breached)"

# --- 6b. metadata SSRF block (#251): forwarded / app-container egress to the cloud
# metadata endpoint (169.254.169.254) is dropped, while the host-root first-boot
# seed fetch (OUTPUT path) is not. The QEMU lane delivers the seed over SMBIOS, so
# there is no real 169.254.169.254 server to positively probe host reachability —
# instead assert the rule's SHAPE (a forward hook, never an output hook, matching
# the metadata IP) plus that a real container packet HITS the drop: probe from
# inside the brain's netns (a genuine forward-path source over moose-ingress) and
# require the drop counter to increment. Together: containers blocked, the host
# OUTPUT path structurally untouched (so the seed fetch still works).
fw_rules="$(nft list table inet moose_metadata 2>/dev/null)" || \
    fail "metadata firewall: nft table 'inet moose_metadata' absent — egress block not loaded (#251; moose-metadata-firewall.service is $(systemctl is-active moose-metadata-firewall.service 2>&1))"
grep -q 'hook forward' <<<"$fw_rules" || \
    fail "metadata firewall: drop chain is not a forward hook (#251) — rules: $(tr '\n' ' ' <<<"$fw_rules")"
grep -q 'hook output' <<<"$fw_rules" && \
    fail "metadata firewall: an output hook is present — would break the host-root first-boot seed fetch (#251)"
grep -q '169\.254\.169\.254' <<<"$fw_rules" || \
    fail "metadata firewall: no rule matches 169.254.169.254 (#251) — rules: $(tr '\n' ' ' <<<"$fw_rules")"

# Drop-counter probe: read packets matched before/after a container-origin connect.
md_packets() { nft list table inet moose_metadata 2>/dev/null | awk '/169\.254\.169\.254/{for(i=1;i<=NF;i++) if($i=="packets") print $(i+1)}' | head -1; }
md_pid="$(docker inspect -f '{{.State.Pid}}' moose-brain 2>/dev/null)"
[ -n "$md_pid" ] || fail "metadata firewall: moose-brain pid not found for the egress probe (#251)"
# The live drop-counter probe needs the HOST to have a route to the metadata IP, so
# the container's forwarded packet is actually routed (and so traverses the forward
# hook) rather than rejected at the routing stage. The host does on a real cloud (it
# reaches 169.254.169.254 to fetch the seed) and under QEMU slirp (DHCP hands out a
# default route that covers it). If a routeless lane ever lacks it, fall back to the
# shape assertions above (rule loaded + forward-only) rather than a false-fail.
if ip route get 169.254.169.254 >/dev/null 2>&1; then
    md_before="$(md_packets)"
    # A DROP gives no RST, so the connect would hang — bound it; the SYN is emitted
    # (and counted) immediately, so 3s is ample. The probe is EXPECTED not to connect.
    # stderr is NOT suppressed so nsenter infrastructure failures (stale PID, permission
    # denied) appear in the serial log and are distinguishable from "DROP working".
    timeout 3 nsenter -t "$md_pid" -n bash -c 'exec 3<>/dev/tcp/169.254.169.254/80' 2>&1 || true
    md_after="$(md_packets)"
    [ -n "$md_before" ] && [ -n "$md_after" ] || fail "metadata firewall: could not read the drop counter (#251)"
    [ "$md_after" -gt "$md_before" ] || \
        fail "metadata firewall: a container probe to 169.254.169.254 did NOT hit the forward DROP (counter $md_before -> $md_after) — SSRF still open (#251)"
    echo "cloud-assertions: metadata SSRF block (#251) — forward-hook DROP loaded; container egress to 169.254.169.254 dropped (counter $md_before -> $md_after)"
else
    echo "cloud-assertions: metadata SSRF block (#251) — forward-hook DROP loaded (shape verified); live drop-probe skipped — host has no route to 169.254.169.254 in this lane"
fi

# HTTP over Caddy :80 via bash /dev/tcp (no curl in the lean image). Same idiom
# as medium-assertions. Prints the status line; HTTP/1.0 + Connection: close so
# the server closes the stream.
http_status() { # PATH HOST -> status line
    exec 3<>/dev/tcp/127.0.0.1/80 || return 1
    printf 'GET %s HTTP/1.0\r\nHost: %s\r\nConnection: close\r\n\r\n' "$1" "$2" >&3
    head -1 <&3
    exec 3>&- 3<&-
}
http_post_status() { # PATH HOST JSON -> status line
    local body="$3" len
    len="$(printf '%s' "$body" | wc -c | tr -d ' ')"
    exec 3<>/dev/tcp/127.0.0.1/80 || return 1
    printf 'POST %s HTTP/1.0\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s' \
        "$1" "$2" "$len" "$body" >&3
    head -1 <&3
    exec 3>&- 3<&-
}
# Full-response HTTP helpers (headers + body) over Caddy :80 — the status-only
# helpers above can't see Set-Cookie / Location / a response body. Used by the
# access boot (cookies, the whoami echo) and the update boot (the job id and the
# job's JSON status). ${N:-} keeps them safe under `set -u` when a cookie arg is
# omitted.
full_get() { # PATH HOST [COOKIE] -> full response
    exec 3<>/dev/tcp/127.0.0.1/80 || return 1
    if [ -n "${3:-}" ]; then
        printf 'GET %s HTTP/1.0\r\nHost: %s\r\nCookie: %s\r\nConnection: close\r\n\r\n' "$1" "$2" "$3" >&3
    else
        printf 'GET %s HTTP/1.0\r\nHost: %s\r\nConnection: close\r\n\r\n' "$1" "$2" >&3
    fi
    cat <&3
    exec 3>&- 3<&-
}
# Like full_get, plus one arbitrary extra request header. The path-scoped
# exposure probes (#415) need to send a FORGED X-Moose-User and see what the app
# upstream received, which no cookie-only helper can do.
full_get_hdr() { # PATH HOST HEADER-LINE [COOKIE] -> full response
    exec 3<>/dev/tcp/127.0.0.1/80 || return 1
    if [ -n "${4:-}" ]; then
        printf 'GET %s HTTP/1.0\r\nHost: %s\r\n%s\r\nCookie: %s\r\nConnection: close\r\n\r\n' "$1" "$2" "$3" "$4" >&3
    else
        printf 'GET %s HTTP/1.0\r\nHost: %s\r\n%s\r\nConnection: close\r\n\r\n' "$1" "$2" "$3" >&3
    fi
    cat <&3
    exec 3>&- 3<&-
}
full_send() { # METHOD PATH HOST COOKIE JSON -> full response
    local len; len="$(printf '%s' "$5" | wc -c | tr -d ' ')"
    exec 3<>/dev/tcp/127.0.0.1/80 || return 1
    printf '%s %s HTTP/1.0\r\nHost: %s\r\nCookie: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s' \
        "$1" "$2" "$3" "$4" "$len" "$5" >&3
    cat <&3
    exec 3>&- 3<&-
}
status_of() { head -1 <<<"$1" | tr -d '\r'; }
# A WebSocket upgrade through Caddy, then one masked text frame "mooseping"
# (mask key 0, so the payload is plain). The answer is the response head and,
# after a 101, the frames the app sent back (#660). HTTP/1.1, so it reads
# until the timeout: the connection stays open after an upgrade.
ws_send() { # PATH HOST [COOKIE] -> response (NUL bytes dropped)
    exec 3<>/dev/tcp/127.0.0.1/80 || return 1
    if [ -n "${3:-}" ]; then
        printf 'GET %s HTTP/1.1\r\nHost: %s\r\nCookie: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n' "$1" "$2" "$3" >&3
    else
        printf 'GET %s HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n' "$1" "$2" >&3
    fi
    sleep 1
    printf '\x81\x89\x00\x00\x00\x00mooseping' >&3
    timeout 3 cat <&3 | tr -d '\0'
    exec 3>&- 3<&-
}
# Extract NAME=VALUE from the first Set-Cookie carrying NAME (drops attributes).
cookie_val() { grep -i '^Set-Cookie:' <<<"$1" | grep -oE "$2=[^;[:space:]]+" | head -1; }
# The WHOLE raw Set-Cookie line for NAME, attributes included — cookie_val above
# deliberately drops them, but the Domain attribute is exactly what the two-cookie
# safety model rests on, so it has to be asserted, not just carried.
cookie_line() { grep -i '^Set-Cookie: *'"$2"'=' <<<"$1" | head -1 | tr -d '\r'; }

# Status line from an arbitrary address, not just Caddy on :80 — the update boot
# probes the brain container's own /healthz and the in-guest registry, neither of
# which is reachable through Caddy.
http_status_addr() { # IP PORT PATH -> status line
    exec 3<>"/dev/tcp/$1/$2" || return 1
    printf 'GET %s HTTP/1.0\r\nHost: %s\r\nConnection: close\r\n\r\n' "$3" "$1" >&3
    head -1 <&3
    exec 3>&- 3<&-
}

# Extract a JSON string field's value from a compact one-line document. The seed
# the harness generates is compact and its fields (box_id, assertion_verification_key)
# are plain strings with no embedded quotes, so a targeted sed is sufficient (no
# jq in the lean image).
json_str() { # FILE KEY -> value
    sed -n "s/.*\"$2\"[[:space:]]*:[[:space:]]*\"\([^\"]*\)\".*/\1/p" "$1" | head -1
}
# Same, over a document already in a variable — an HTTP response, headers and all.
# The update boot reads the job id out of the trigger's 202 body this way.
json_str_of() { # DOC KEY -> value
    sed -n "s/.*\"$2\"[[:space:]]*:[[:space:]]*\"\([^\"]*\)\".*/\1/p" <<<"$1" | head -1
}

# Caddy's admin API is a unix socket in the staged control-plane dir (#608): no
# TCP listener, so nothing on any network reaches it, the apps Caddy joins
# included. The lean image has no curl, and bash cannot open a unix socket, so
# this speaks HTTP/1.0 on it with perl-base (in every Debian image). Host
# 127.0.0.1 is one of the values Caddy accepts on a unix socket.
CADDY_ADMIN_SOCK=/var/lib/moose/control-plane/caddy/admin.sock
caddy_admin_get() { # PATH -> full response
    perl -MIO::Socket::UNIX -e '
        my $s = IO::Socket::UNIX->new(Peer => $ARGV[0]) or die "connect $ARGV[0]: $!\n";
        print $s "GET $ARGV[1] HTTP/1.0\r\nHost: 127.0.0.1\r\n\r\n";
        print while <$s>;' "$CADDY_ADMIN_SOCK" "$1"
}
# Caddy's probe server (#610) listens on a second socket in the same dir: every
# app route, with no forward-auth gate, for the brain's app-unresponsive probe.
# Same perl as above, with any method, Host and an optional body.
CADDY_PROBE_SOCK=/var/lib/moose/control-plane/caddy/probe.sock
caddy_probe() { # METHOD PATH HOST [BODY] -> full response
    perl -MIO::Socket::UNIX -e '
        my ($sock, $m, $p, $h, $b) = @ARGV; $b = "" unless defined $b;
        my $s = IO::Socket::UNIX->new(Peer => $sock) or die "connect $sock: $!\n";
        print $s "$m $p HTTP/1.0\r\nHost: $h\r\nContent-Length: " . length($b) . "\r\n\r\n$b";
        print while <$s>;' "$CADDY_PROBE_SOCK" "$@"
}

# host-agent's own socket, for the few calls only the brain makes, such as the
# hold on the OS switch (#632). Same perl as above: any method, an optional
# JSON body.
AGENT_SOCK=/var/run/moose/agent.sock
agent_req() { # METHOD PATH [BODY] -> full response
    perl -MIO::Socket::UNIX -e '
        my ($sock, $m, $p, $b) = @ARGV; $b = "" unless defined $b;
        my $s = IO::Socket::UNIX->new(Peer => $sock) or die "connect $sock: $!\n";
        print $s "$m $p HTTP/1.0\r\nHost: agent\r\nContent-Type: application/json\r\nContent-Length: " . length($b) . "\r\n\r\n$b";
        print while <$s>;' "$AGENT_SOCK" "$@"
}

# Wait for a line matching a fixed pattern in the brain's container log. The brain
# writes each milestone to stdout ONCE at startup, but `docker logs` reads the
# daemon's json-file, which buffers the container's stream before flushing to disk
# — under a loaded TCG boot that flush can lag the brain's own log timestamp by
# several seconds. A single-shot (or short) grep therefore loses a genuine race:
# the line is emitted but not yet readable (a seeded boot's milestone has been seen
# in the brain log 3s before the check that "failed" to find it). Poll generously.
# The lag is bounded (seconds), so the default 90s window makes a miss effectively
# impossible; the happy path breaks on the first read, so the wide window costs no
# real time. Callers pair this with a deterministic co-signal (serving under the
# box-id host, :443 bound) that already proves the milestone causally happened —
# this only pins that the exact code path logged it. Returns 0 on match.
wait_brain_log() { # pattern [timeout_s]
    local pat="$1" timeout="${2:-90}" _i
    for _i in $(seq 1 "$timeout"); do
        docker logs moose-brain 2>&1 | grep -qF "$pat" && return 0
        sleep 1
    done
    return 1
}

# Resolve the Host the brain actually serves the dashboard under for this scenario
# (see DASH_HOST above). A provisioned box (seeded/frozen) serves at its wildcard apex
# "<box-id>.onmoose.io", not "moose.local" — so steps 7–9 must probe that host or
# Caddy's catch-all answers 404. Seeded
# reads the box-id from the just-materialized seed; frozen uses the persisted identity
# carried in MODE (the brain ignores this boot's re-delivered seed, so the route stays
# under the original box-id).
case "$MODE" in
seeded)   DASH_HOST="$(json_str "$SEED" box_id).onmoose.io" ;;
frozen:*) DASH_HOST="${MODE#frozen:}.onmoose.io" ;;
access)   DASH_HOST="$(json_str "$SEED" box_id).onmoose.io" ;;
update)   DASH_HOST="$(json_str "$SEED" box_id).onmoose.io" ;;
ssh)      DASH_HOST="$(json_str "$SEED" box_id).onmoose.io" ;;
remap|remap-reboot) DASH_HOST="$(json_str "$SEED" box_id).onmoose.io" ;;
os-update|os-revert) DASH_HOST="$(json_str "$SEED" box_id).onmoose.io" ;;
app-update) DASH_HOST="$(json_str "$SEED" box_id).onmoose.io" ;;
esac
echo "cloud-assertions: probing control plane at Host=$DASH_HOST (mode=$MODE)"

# --- 7. the dashboard SPA answers through Caddy (the control-plane-up proof).
# The brain flips/installs the dashboard route a beat after Caddy comes up, so poll.
spa=""
for _i in $(seq 1 60); do
    spa="$(http_status / "$DASH_HOST" 2>/dev/null || true)"
    grep -q ' 200' <<<"$spa" && break
    sleep 1
done
grep -q ' 200' <<<"$spa" || fail "dashboard SPA not reachable through Caddy: status='$spa'"

# --- 8. /api routes to the brain (not the catch-all). /api/v1/me is a real brain
# route: 200 (with the setup flag) or 401. A 404 = catch-all swallowed it; a 502
# = route installed but the brain's listener isn't up yet, so poll.
api=""
for _i in $(seq 1 60); do
    api="$(http_status /api/v1/me "$DASH_HOST" 2>/dev/null || true)"
    grep -qE ' (200|401)' <<<"$api" && break
    sleep 1
done
grep -qE ' (200|401)' <<<"$api" || fail "/api not routed to the brain through Caddy: status='$api'"

# --- 8a. the shared ingress (#685, ENVIRONMENT.md # Shared ingress). The host
# proxy in front of a hosted box connects from the box's default gateway, and
# Caddy takes a PROXY protocol header from that address and no other.
# This lane runs QEMU's user network with restrict=on, whose DHCP offers no
# router, so the box boots with no default route. That is the "gateway not
# known" case, checked first. Then the check adds the default route a real
# lease would give, via QEMU's gateway 10.0.2.2 (restrict=on still drops every
# packet out, so the air gap holds), and the brain must follow it at runtime,
# on its next health tick. The route is removed again at the end of # 8b.
# (a) with no default route, host-agent reports no gateway and Caddy has no
#     wrapper; with one, host-agent reports it.
# (b) the brain wrote it into Caddy as the one allowed source, header optional.
# (c) from any other address a header is refused with 400 and a plain request
#     is served. This box connecting to its own NIC address is such a source.
#     The gateway's own half (a header used, not refused) cannot be sent from
#     inside the box: it was checked against the same Caddy by hand.
route_gw=10.0.2.2
added_route=""
if ! ip -4 route show default 2>/dev/null | grep -q .; then
    agent_gw="$(json_str_of "$(agent_req GET /v1/network/gateway 2>&1)" ipv4)"
    [ -z "$agent_gw" ] || fail "ingress: no default route, but host-agent reports gateway '$agent_gw'"
    wrappers="$(caddy_admin_get /config/apps/http/servers/moose/listener_wrappers 2>&1 | tr -d '\r' | tail -1)"
    grep -qF proxy_protocol <<<"$wrappers" && fail "ingress: no gateway is known, but caddy has a PROXY wrapper: $wrappers"
    ip -4 route add default via "$route_gw" || fail "ingress: could not add the default route via $route_gw"
    added_route=1
fi
route_gw="$(ip -4 route show default 2>/dev/null | awk '{for(i=1;i<NF;i++) if($i=="via") {print $(i+1); exit}}')"
[ -n "$route_gw" ] || fail "ingress: the box has no IPv4 default route: $(ip -4 route 2>&1 | tr '\n' ';')"
agent_gw="$(json_str_of "$(agent_req GET /v1/network/gateway 2>&1)" ipv4)"
[ "$agent_gw" = "$route_gw" ] || fail "ingress: host-agent reports gateway '${agent_gw:-<none>}', the default route is via $route_gw"
# The brain asks on its health tick (60 s), so allow a little over one.
wrappers=""
for _i in $(seq 1 90); do
    wrappers="$(caddy_admin_get /config/apps/http/servers/moose/listener_wrappers 2>&1 | tr -d '\r' | tail -1)"
    grep -qF "\"allow\":[\"$route_gw/32\"]" <<<"$wrappers" && break
    sleep 1
done
grep -qF "\"allow\":[\"$route_gw/32\"]" <<<"$wrappers" || fail "ingress: caddy does not take the PROXY protocol from $route_gw: listener_wrappers=$wrappers"
grep -qF '"fallback_policy":"skip"' <<<"$wrappers" || fail "ingress: the PROXY header must be optional from the gateway: listener_wrappers=$wrappers"
grep -qE '"wrapper":"proxy_protocol".*"wrapper":"tls"' <<<"$wrappers" || fail "ingress: proxy_protocol must come before tls: listener_wrappers=$wrappers"
nic_ip="$(ip -4 route get "$route_gw" 2>/dev/null | awk '{for(i=1;i<NF;i++) if($i=="src") {print $(i+1); exit}}')"
[ -n "$nic_ip" ] || fail "ingress: could not find the NIC's own address"
pp_status() { # IP PROXY-LINE-OR-EMPTY -> status line
    perl -MIO::Socket::INET -e '
        my ($ip, $pp, $host) = @ARGV;
        my $s = IO::Socket::INET->new(PeerAddr => $ip, PeerPort => 80, Timeout => 5) or die "connect $ip: $!\n";
        print $s "$pp\r\n" if length $pp;
        print $s "GET / HTTP/1.0\r\nHost: $host\r\nConnection: close\r\n\r\n";
        my $l = <$s>; print $l;' "$1" "$2" "$DASH_HOST"
}
with_hdr="$(pp_status "$nic_ip" "PROXY TCP4 203.0.113.7 $nic_ip 40000 80" 2>&1 | tr -d '\r')"
grep -q ' 400' <<<"$with_hdr" || fail "ingress: a PROXY header from $nic_ip (not the gateway) must be refused with 400, got '$with_hdr'"
no_hdr="$(pp_status "$nic_ip" "" 2>&1 | tr -d '\r')"
grep -qE '^HTTP/[0-9.]+ [0-9]+' <<<"$no_hdr" && ! grep -q ' 400' <<<"$no_hdr" || fail "ingress: a plain request from $nic_ip must be served, got '$no_hdr'"
echo "cloud-assertions: ingress: proxy protocol from the gateway $route_gw only (header from $nic_ip: 400, plain: ${no_hdr#HTTP/* })"

# --- 8b. the pinned IPv6 settings (#685). The host accepts traffic only from the
# box's MAC-derived (EUI-64) addresses, so the NIC must take router
# advertisements itself (networkd, whatever Docker does to forwarding) and
# never use a temporary privacy address. The harness gives QEMU's user network
# a global prefix, so SLAAC yields a global address here.
nic="$(ip -4 route show default 2>/dev/null | awk '{for(i=1;i<NF;i++) if($i=="dev") {print $(i+1); exit}}')"
mac="$(cat "/sys/class/net/$nic/address" 2>/dev/null)"
[ -n "$mac" ] || fail "ipv6: could not read the MAC of '$nic'"
# EUI-64 interface id: flip the universal/local bit of the first octet, put
# ff:fe in the middle.
IFS=: read -r m1 m2 m3 m4 m5 m6 <<<"$mac"
eui="$(printf '%x:%x:%x:%x' $(( (0x$m1 ^ 2) << 8 | 0x$m2 )) $(( 0x$m3 << 8 | 0xff )) $(( 0xfe << 8 | 0x$m4 )) $(( 0x$m5 << 8 | 0x$m6 )))"
v6=""
for _i in $(seq 1 30); do
    v6="$(ip -6 addr show dev "$nic" scope global 2>/dev/null)"
    grep -qE "inet6 [0-9a-f:]*:$eui/64" <<<"$v6" && break
    sleep 1
done
grep -qE "inet6 [0-9a-f:]*:$eui/64" <<<"$v6" || fail "ipv6: no global EUI-64 address (::$eui) on $nic, with docker running: $(tr '\n' ';' <<<"$v6")"
grep -q temporary <<<"$v6" && fail "ipv6: $nic has a temporary privacy address, which the host would drop: $(tr '\n' ';' <<<"$v6")"
other="$(grep -oE 'inet6 [0-9a-f:]+/[0-9]+' <<<"$v6" | grep -vE ":$eui/64$" || true)"
[ -z "$other" ] || fail "ipv6: $nic has a global address that is not EUI-64, which the host would drop: $other"
echo "cloud-assertions: ipv6: global EUI-64 address only on $nic (forwarding=$(cat /proc/sys/net/ipv6/conf/all/forwarding 2>/dev/null))"
[ -n "$added_route" ] && ip -4 route del default via 10.0.2.2

# --- 9. the hosted portal-to-box SSO gate (#275; ENVIRONMENT.md # Admin bootstrap).
# The hosted box bootstraps its first admin through the portal-to-box SSO handshake,
# not a /setup secret. /setup is disabled on hosted, and GET /_moose/sso verifies a
# portal-signed ownership assertion against the seed-delivered verification key.
# For the unseeded/seeded/frozen boots this lane has no portal private key, so it
# asserts the *negative* gate properties (the verifier is armed and refuses every
# token it shouldn't accept); the positive path against the REAL production portal —
# owner auto-create → session → wizard — is the joint cloud on-ramp acceptance (cloud
# docs/ops/e2e-onramp.md), not this box-only boot lane. The `access` boot (#308) is
# the deliberate exception: it seeds a *test-portal* key whose private half the
# harness holds, so it drives the positive session path here to prove the per-app
# forward-auth access modes (see the access case below).

# /setup is disabled on every hosted boot (the owner uses SSO): 403, never the
# appliance's open empty-box 200/409. Proof the profile marker reached the container.
# Break only on a definitive brain answer (403, or the appliance-mode 409/200 we
# want to catch below) — NOT on a 502/503. Those are Caddy's "no ready upstream for
# /api" during the first second after the stack comes up (the brain's listener /
# dashboard route land a beat behind the container), a transient this poll must ride
# through exactly as the /api/v1/me poll above does. Breaking on a transient 503 was
# a latent race: the box is correct (the brain returns 403 once its upstream is
# ready), but a probe that caught the startup window failed the proof. A genuinely
# stuck /setup still fails — the loop exhausts its 30s window holding the last 503,
# and the 403 assertion below rejects it.
setup=""
for _i in $(seq 1 30); do
    setup="$(http_post_status /api/v1/setup "$DASH_HOST" \
        '{"display_name":"probe","password":"probe-pw-once"}' 2>/dev/null || true)"
    grep -qE ' (403|409|200)' <<<"$setup" && break
    sleep 1
done
grep -q ' 403' <<<"$setup" || fail "hosted /setup not disabled: status='$setup' (want 403; an appliance-mode brain would 409/200 — profile marker not reaching the container?)"
echo "cloud-assertions: hosted /setup disabled (403 — bootstrap is via SSO)"

case "$MODE" in
unseeded)
    # No seed ingested → no verification key → GET /_moose/sso returns 503, NOT a
    # redirect or a fall-through. Proof the SSO gate stays closed until a seed lands.
    sso="$(http_status '/_moose/sso?token=x.y' "$DASH_HOST" 2>/dev/null || true)"
    grep -q ' 503' <<<"$sso" || fail "unseeded /_moose/sso gate not armed: status='$sso' (want 503, unprovisioned)"
    echo "cloud-assertions: hosted SSO gate armed (503, unprovisioned)"
    ;;
seeded)
    [ -f "$SEED" ] || fail "seeded mode but $SEED absent (seed materializer did not run?)"
    box_id="$(json_str "$SEED" box_id)"
    key="$(json_str "$SEED" assertion_verification_key)"
    [ -n "$box_id" ] && [ -n "$key" ] || fail "could not read box_id/assertion_verification_key from $SEED"

    # The seed's verification key was ingested: GET /_moose/sso now runs the verifier
    # and a syntactically-valid-but-unsigned token fails the signature check → 401
    # (not 503). Proof the key loaded and the verifier is wired on this box. Poll:
    # the route is served (step 8 passed) but the verifier arms a beat behind the
    # listener, so a single-shot read can catch a transient 503 before the key loads.
    sso=""
    for _i in $(seq 1 30); do
        sso="$(http_status '/_moose/sso?token=ZmFrZQ.ZmFrZXNpZw' "$DASH_HOST" 2>/dev/null || true)"
        grep -q ' 401' <<<"$sso" && break
        sleep 1
    done
    grep -q ' 401' <<<"$sso" || fail "seeded /_moose/sso with a bad token: status='$sso' (want 401 — key loaded, signature rejected)"
    echo "cloud-assertions: hosted SSO verifier armed (bad token 401, key loaded from seed; box_id=$box_id)"

    # The synchronous seed ingestion ran before the brain served — in fact it ran
    # before steps 7-8 above could pass: the dashboard + /api answered under
    # DASH_HOST=<box_id>.onmoose.io, and the brain only installs that box-id route
    # AFTER reading the seed and learning its box-id (cmd/brain loadHostedEnvironment).
    # So the milestone has causally already been logged by now; this confirms the
    # exact line was emitted. Use the flush-lag-tolerant waiter — a single-shot grep
    # loses the docker json-log race even though the line is present moments later.
    wait_brain_log 'provisioning seed ingested' || \
        fail "brain did not log 'provisioning seed ingested' on the seeded boot"
    echo "cloud-assertions: seed ingested (box_id=$box_id persisted)"

    # The seed's complete acme-dns enrollment drives the brain's wildcard-TLS pass
    # (cmd/brain EnsureWildcardTLS): it configures Caddy's acme-dns DNS-01 issuer for
    # the apex + "*.$box_id.onmoose.io" and adds the :443 listener. Real issuance
    # can't run here — air-gapped (restrict=on), no reach to acme-dns or Let's Encrypt
    # — so no cert is obtained; what this asserts is that the brain REACHES and APPLIES
    # the config and :443 actually binds. That application is the exact step a booted
    # hosted box was failing (#278: box-id site unrouted, :443 never bound, no wildcard
    # cert), and the air-gapped lane never exercised it before — the prior seed carried
    # no enrollment, so EnsureWildcardTLS was skipped.

    # Two proofs the brain APPLIED the wildcard-TLS config. Order matters: assert the
    # deterministic socket signal FIRST, then the log line. EnsureWildcardTLS binds
    # :443 as part of phase 1 and logs "caddy: wildcard TLS configured" in the same
    # synchronous call, so once :443 is listening the milestone has already been
    # emitted — the log grep is then a same-call confirmation the daemon has had ample
    # time to flush, not a race we start cold.

    # (a) The :443 listener actually bound. A plain TCP connect to Caddy's HTTPS port
    # succeeds even with no cert (the TLS handshake would fail, but the socket is
    # listening) — the ":443 never binds" symptom from #278, asserted positively. Poll:
    # the listener is patched in a beat after the config PUT.
    bound=""
    for _i in $(seq 1 30); do
        if timeout 3 bash -c 'exec 3<>/dev/tcp/127.0.0.1/443' 2>/dev/null; then bound=1; break; fi
        sleep 1
    done
    [ -n "$bound" ] || fail "Caddy :443 listener not bound on the seeded boot (#278 — :443 never came up)"
    echo "cloud-assertions: Caddy :443 listener bound"

    # (b) The brain logged the wildcard-TLS milestone. Flush-lag-tolerant waiter: the
    # line is emitted once during the (now-proven-complete) phase-1 call, and a
    # single-shot grep can still lose the race to the docker json-log flush.
    wait_brain_log 'caddy: wildcard TLS configured' || \
        fail "brain did not configure wildcard TLS on the seeded boot (#278 — EnsureWildcardTLS not reached/applied)"
    echo "cloud-assertions: wildcard TLS configured (acme-dns DNS-01 issuer + :443 set for *.$box_id.onmoose.io)"

    # (c) Caddy's certificate store survives a container recreate (#433). The cert
    # this box would obtain lands in /data; on the writable layer it dies with the
    # container and the box has to place a NEW Let's Encrypt order — not a renewal,
    # so no ARI exemption, and against a "50 new certificates per 7 days" budget
    # that every hosted box shares because they are all under one registered domain
    # (onmoose.io). This lane is air-gapped, so it cannot watch for the absence
    # of an issuance; what it CAN prove is the property that absence rests on — the
    # store is on a named volume with a life of its own, not in the container.
    mount_name="$(docker inspect moose-caddy \
        --format '{{range .Mounts}}{{if eq .Destination "/data"}}{{.Type}}:{{.Name}}{{end}}{{end}}' 2>/dev/null || true)"
    [ "$mount_name" = "volume:moose-caddy-data" ] || \
        fail "moose-caddy /data is not the moose-caddy-data volume: got '${mount_name:-<nothing>}' (#433 — a recreate would drop the wildcard cert)"
    docker volume inspect moose-caddy-data >/dev/null 2>&1 || \
        fail "docker volume moose-caddy-data does not exist (#433)"

    # The mount is live in both directions, not just declared: a file Caddy writes
    # under /data is visible to a SEPARATE container mounting the same volume, so it
    # outlives this container by construction. Reads the image moose-caddy runs, so
    # nothing is pulled in the air gap.
    caddy_img="$(docker inspect moose-caddy --format '{{.Config.Image}}' 2>/dev/null || true)"
    [ -n "$caddy_img" ] || fail "could not read the moose-caddy image ref (#433 probe)"
    docker exec moose-caddy sh -c 'echo moose-433 > /data/.moose-persist-probe' 2>/dev/null || \
        fail "could not write a probe into moose-caddy /data (#433)"
    probe="$(docker run --rm --entrypoint sh -v moose-caddy-data:/probe "$caddy_img" \
        -c 'cat /probe/.moose-persist-probe' 2>/dev/null || true)"
    docker exec moose-caddy rm -f /data/.moose-persist-probe 2>/dev/null || true
    [ "$probe" = "moose-433" ] || \
        fail "moose-caddy /data writes do not land in the moose-caddy-data volume: probe read back '${probe:-<nothing>}' (#433)"
    echo "cloud-assertions: Caddy cert store on the moose-caddy-data volume, survives a container recreate (#433)"
    ;;
frozen:*)
    expect="${MODE#frozen:}"
    [ -n "$expect" ] || fail "frozen mode missing the expected box-id (MODE='$MODE')"
    # A DIFFERENT seed was delivered this boot, but the brain's identity is frozen in
    # SQLite: it loads the persisted box-id and ignores the new seed. Two proofs that
    # need no admin session:
    #   1. The dashboard + /api checks above ran against DASH_HOST=<expect>.onmoose.io
    #      (the ORIGINAL box-id) and passed — if a re-delivered seed had re-keyed the
    #      box, Caddy's dashboard route would be under this boot's box-id and those
    #      probes would have 404'd. So serving under <expect> *is* the frozen-identity
    #      proof.
    #   2. This boot does NOT re-ingest: the brain loads the persisted identity and
    #      never logs 'provisioning seed ingested' (that line is first-boot-only).
    sso="$(http_status '/_moose/sso?token=ZmFrZQ.ZmFrZXNpZw' "$DASH_HOST" 2>/dev/null || true)"
    grep -q ' 401' <<<"$sso" || fail "frozen mode: /_moose/sso bad token status='$sso' (want 401 — verifier still armed from the persisted key)"
    if docker logs moose-brain 2>&1 | grep -q 'provisioning seed ingested'; then
        fail "frozen mode: brain re-ingested a seed — a re-delivered seed must be ignored on a frozen-identity boot"
    fi
    # Confirm the on-disk seed really is this boot's distinct seed (a no-op overwrite
    # would make the frozen assertion vacuous). A warning, not a failure: the identity
    # proof above is the real signal.
    if [ -f "$SEED" ]; then
        disk_box="$(json_str "$SEED" box_id)"
        [ -n "$disk_box" ] && [ "$disk_box" = "$expect" ] && \
            echo "cloud-assertions: WARN frozen seed.json box_id ($disk_box) == frozen identity — re-delivery not distinct" >&2
    fi
    echo "cloud-assertions: frozen identity held across reboot — served under box_id $expect, re-delivered seed ignored"
    ;;
access)
    # Per-app forward-auth access-mode proof (#308), the positive path the box-only
    # SSO gate above can't reach: it needs a real owner session, so this scenario is
    # seeded with a TEST-PORTAL key (the harness holds the matching private key —
    # dev/cloud/mkassertion) and the harness delivers a valid owner assertion over
    # the moose.sso_token credential. The box verifies it exactly as a real portal
    # assertion, auto-creates the owner, and mints both cookies. We then install a
    # real app and drive every access mode end-to-end through the box's own Caddy:
    #   - restricted (the hosted default): unauthenticated ⇒ 302 to the box login;
    #     the owner's forward-auth cookie ⇒ proxied through with no second login;
    #   - public (after the exposure toggle): reachable with no session;
    #   - moose_forward_auth never reaches the app upstream in EITHER mode, while an
    #     app's own cookie DOES (#335's per-cookie strip — the whole-header delete it
    #     replaced made every third-party app with a browser login unusable, #306).
    [ -f "$SEED" ] || fail "access mode but $SEED absent (seed materializer did not run?)"
    box_id="$(json_str "$SEED" box_id)"
    [ -n "$box_id" ] || fail "access mode: could not read box_id from $SEED"
    apex="${box_id}.onmoose.io"
    app_host="whoami.${apex}"

    # The signed owner assertion the harness minted with the test-portal private key,
    # delivered over SMBIOS (ImportCredential=moose.sso_token in the unit).
    sso_token="$(tr -d '\r\n' < "${CREDENTIALS_DIRECTORY:-/nonexistent}/moose.sso_token" 2>/dev/null || true)"
    [ -n "$sso_token" ] || fail "access mode: moose.sso_token credential missing (harness did not mint/deliver the owner assertion)"

    # The full-response HTTP + cookie helpers this scenario needs (full_get,
    # full_send, status_of, cookie_val, cookie_line) are defined once above, beside
    # the status-only helpers — the update boot (#382) drives the same SSO landing.

    # 1. portal-to-box SSO, driven ONCE (the jti is single-use — a retry replays and
    #    401s). Steps 7-9 already proved the control plane up + the verifier armed, so
    #    a valid token now lands the owner. Expect 303 + both cookies: the host-only
    #    session and the Domain-scoped forward-auth credential.
    sso_resp="$(full_get "/_moose/sso?token=${sso_token}" "$apex" 2>/dev/null || true)"
    sso_status="$(status_of "$sso_resp")"
    grep -q ' 303' <<<"$sso_status" \
        || fail "access: SSO landing did not 303 to the dashboard (owner auto-create failed?): status='$sso_status'"
    session_cookie="$(cookie_val "$sso_resp" moose_session)"
    fa_cookie="$(cookie_val "$sso_resp" moose_forward_auth)"
    [ -n "$session_cookie" ] || fail "access: no moose_session cookie from the SSO landing"
    [ -n "$fa_cookie" ] || fail "access: no moose_forward_auth cookie from the SSO landing"
    echo "cloud-assertions: SSO owner session established (session + forward-auth cookies minted; box_id=$box_id)"

    # 1a. THE TWO-COOKIE SAFETY MODEL, asserted on the wire (#304's headline claim).
    #     The whole design rests on the two cookies having DIFFERENT scopes, and until
    #     now that was only ever asserted structurally in unit tests — this lane
    #     captured the real Set-Cookie headers and then looked only at their values.
    #     Assert the attributes:
    #       - moose_session carries NO Domain ⇒ host-only, scoped to the dashboard host
    #         alone. A Domain here would send the ADMIN session to every app subdomain,
    #         where a third-party app could replay it as the owner. This is the single
    #         most dangerous regression in the whole epic and it is one attribute wide.
    #       - moose_forward_auth carries Domain=<box-id>.onmoose.io ⇒ deliberately
    #         domain-wide, which is what lets the browser present it to an app subdomain
    #         (and is why the app route must strip it — probed below).
    sess_line="$(cookie_line "$sso_resp" moose_session)"
    fa_line="$(cookie_line "$sso_resp" moose_forward_auth)"
    grep -qiE 'Domain=' <<<"$sess_line" \
        && fail "access: SESSION COOKIE IS DOMAIN-SCOPED — the dashboard session must be host-only or an app subdomain receives it and can replay it as the owner: $sess_line"
    grep -qiE "Domain=\.?${apex}(;|$)" <<<"$fa_line" \
        || fail "access: forward-auth cookie is not Domain-scoped to the box apex (${apex}); the browser would never present it to an app subdomain: $fa_line"
    echo "cloud-assertions: cookie scopes correct on the wire (moose_session host-only, moose_forward_auth Domain=${apex})"

    # 2. install whoami air-gapped: offline mode trusts the catalog-promised digest of
    #    the docker-loaded image (no pull). 202 starts the async install job.
    inst_status="$(status_of "$(full_send POST /api/v1/apps "$apex" "$session_cookie" '{"manifest_id":"whoami","scope":"personal"}' 2>/dev/null)")"
    case "$inst_status" in
        *" 202"*|*" 200"*) ;;
        *) fail "access: install whoami did not start: status='$inst_status' (offline bundle/catalog cache missing?)" ;;
    esac

    # 3. RESTRICTED (the hosted default), with the owner's forward-auth cookie ⇒ the
    #    app proxies through. Poll until whoami actually answers (install + compose up
    #    + the route flip from splash to app race this): a 200 whose body is the
    #    whoami echo (Hostname:) means the whole transaction converged AND the
    #    forward_auth verify let the owner through. Send an extra throwaway cookie:
    #    the strip assertion below proves the strip is PER-COOKIE (#335) — the probe
    #    must survive to the app upstream, and moose_forward_auth must not.
    a_resp=""; a_status=""
    for _i in $(seq 1 150); do
        a_resp="$(full_get / "$app_host" "${fa_cookie}; probe=leakcheck" 2>/dev/null || true)"
        a_status="$(status_of "$a_resp")"
        grep -q ' 200' <<<"$a_status" && grep -qi 'Hostname:' <<<"$a_resp" && break
        sleep 1
    done
    grep -q ' 200' <<<"$a_status" && grep -qi 'Hostname:' <<<"$a_resp" \
        || fail "access: restricted app with the owner forward-auth cookie never proxied through to whoami after 150s: status='$a_status'"
    grep -qiE '^X-Moose-User:' <<<"$a_resp" \
        || fail "access: forward-auth identity header X-Moose-User was not forwarded to the app upstream"
    grep -qiE '^Cookie:.*moose_forward_auth=' <<<"$a_resp" \
        && fail "access: COOKIE LEAK (restricted) — the app upstream received moose_forward_auth; the #335 per-cookie strip is broken"
    grep -qiE '^Cookie:.*probe=leakcheck' <<<"$a_resp" \
        || fail "access: restricted app upstream did not receive its own cookie (probe=leakcheck) — the strip is removing more than moose_forward_auth: $(grep -i '^Cookie:' <<<"$a_resp" | tr -d '\r')"
    echo "cloud-assertions: restricted app proxies the owner through with no second login (identity forwarded, only moose_forward_auth stripped)"

    # 3a. RESTRICTED, NO session ⇒ 302 to the box login. Now that the app has
    #     converged, an unauthenticated GET exercises the forward_auth gate's closed
    #     path: the brain verify 401s and Caddy turns it into a redirect to the box
    #     dashboard (https://<box-id>.onmoose.io/, the login).
    n_resp="$(full_get / "$app_host" 2>/dev/null || true)"
    n_status="$(status_of "$n_resp")"
    grep -q ' 302' <<<"$n_status" \
        || fail "access: restricted app without a session did not 302 to the box login: status='$n_status'"
    grep -iE "^Location: *https://${apex}/" <<<"$n_resp" >/dev/null \
        || fail "access: restricted-app 302 Location is not the box login: $(grep -i '^Location:' <<<"$n_resp" | tr -d '\r')"
    echo "cloud-assertions: restricted app gates an unauthenticated request (302 → box login)"

    # 3w. WEBSOCKETS THROUGH THE GATE (#660). A terminal app's browser page
    #     talks to ttyd over a WebSocket, so the upgrade must pass forward_auth
    #     for the owner and be gated for anyone else. whoami's /echo is a
    #     WebSocket echo: a 101 and the frame coming back prove the whole path.
    ws_resp="$(ws_send /echo "$app_host" "${fa_cookie}; probe=leakcheck" 2>/dev/null || true)"
    grep -q ' 101' <<<"$(status_of "$ws_resp")" \
        || fail "access: WebSocket upgrade with the owner's forward-auth cookie was not switched: status='$(status_of "$ws_resp")'"
    grep -aq 'mooseping' <<<"$ws_resp" \
        || fail "access: WebSocket upgraded but the echo frame never came back through Caddy"
    ws_anon="$(ws_send /echo "$app_host" 2>/dev/null || true)"
    grep -q ' 302' <<<"$(status_of "$ws_anon")" \
        || fail "access: WebSocket upgrade with no session was not sent to the box login: status='$(status_of "$ws_anon")'"
    #     The strip holds on an upgrade request too. whoami's / answers an
    #     upgrade request with its normal echo of the headers it received.
    ws_dump="$(ws_send / "$app_host" "${fa_cookie}; probe=leakcheck" 2>/dev/null || true)"
    grep -qi 'Hostname:' <<<"$ws_dump" || fail "access: upgrade-header probe did not reach whoami: status='$(status_of "$ws_dump")'"
    grep -qiE '^Upgrade: *websocket' <<<"$ws_dump" \
        || fail "access: the app upstream did not receive the Upgrade header; Caddy is not passing WebSocket upgrades through"
    grep -qiE '^Cookie:.*moose_forward_auth=' <<<"$ws_dump" \
        && fail "access: COOKIE LEAK (WebSocket): an upgrade request reached the app upstream with moose_forward_auth"
    grep -qiE '^Cookie:.*probe=leakcheck' <<<"$ws_dump" \
        || fail "access: the upgrade request lost the app's own cookie; the strip is removing more than moose_forward_auth"
    echo "cloud-assertions: a WebSocket passes the forward-auth gate for the owner (101 + echo), is gated without a session, and only moose_forward_auth is stripped"

    # 3t. A TERMINAL APP'S FLAGS (#660). termwho sets personal_only,
    #     hosted_only and access.owner_only. A household install is refused,
    #     an install with no scope (an admin's default is household) comes up
    #     personal, the access mode cannot be made public, and the app says so.
    tw_house="$(status_of "$(full_send POST /api/v1/apps "$apex" "$session_cookie" '{"manifest_id":"termwho","scope":"household"}' 2>/dev/null)")"
    grep -q ' 409' <<<"$tw_house" || fail "access: a household install of a personal_only app answered '$tw_house'; wanted 409"
    tw_inst="$(status_of "$(full_send POST /api/v1/apps "$apex" "$session_cookie" '{"manifest_id":"termwho"}' 2>/dev/null)")"
    case "$tw_inst" in
        *" 202"*|*" 200"*) ;;
        *) fail "access: install termwho with no scope did not start: status='$tw_inst'" ;;
    esac
    tw_host="termwho.${apex}"
    tw_resp=""
    for _i in $(seq 1 150); do
        tw_resp="$(full_get / "$tw_host" "$fa_cookie" 2>/dev/null || true)"
        grep -q ' 200' <<<"$(status_of "$tw_resp")" && grep -qi 'Hostname:' <<<"$tw_resp" && break
        sleep 1
    done
    grep -qi 'Hostname:' <<<"$tw_resp" || fail "access: termwho never answered the owner after 150s: status='$(status_of "$tw_resp")'"
    tw_cname="$(docker ps --format '{{.Names}}' | grep -i termwho | head -1)"
    tw_id="$(docker inspect "$tw_cname" --format '{{ index .Config.Labels "moose.instance_id" }}' 2>/dev/null)"
    [ -n "$tw_id" ] || fail "access: no moose.instance_id label on the termwho container '$tw_cname'"
    tw_app="$(full_get "/api/v1/apps/${tw_id}" "$apex" "$session_cookie" 2>/dev/null || true)"
    grep -qF '"scope":"personal"' <<<"$tw_app" || fail "access: termwho was not installed as a personal app: $(grep -oE '"scope":"[a-z]*"' <<<"$tw_app" | head -1)"
    grep -qF '"exposure_locked":true' <<<"$tw_app" || fail "access: termwho does not report exposure_locked"
    tw_pub="$(status_of "$(full_send PUT "/api/v1/apps/${tw_id}/exposure" "$apex" "$session_cookie" '{"exposure":"public"}' 2>/dev/null)")"
    grep -q ' 409' <<<"$tw_pub" || fail "access: making an owner_only app public answered '$tw_pub'; wanted 409"
    tw_anon="$(status_of "$(full_get / "$tw_host" 2>/dev/null || true)")"
    grep -q ' 302' <<<"$tw_anon" || fail "access: termwho answered '$tw_anon' with no session after the refused toggle; wanted 302"
    echo "cloud-assertions: a terminal app's flags hold on a booted box (household refused, personal by default, Only me locked)"

    # 3b. PATH-SCOPED EXPOSURE (#415). The app is still restricted, and its manifest
    #     declares access.public_paths ["/v1", "/v1/*"]. The claim: those paths
    #     answer anonymously (an external SDK can post to the API) while every other
    #     path keeps the box login in front of it. This is the half a unit test
    #     cannot prove — Caddy matches a normalized path, the app sees the original
    #     URI, and that gap is where this bug class lives.
    for p in /v1 /v1/traces "/v1/traces?x=1"; do
        pp_resp="$(full_get "$p" "$app_host" 2>/dev/null || true)"
        grep -q ' 200' <<<"$(status_of "$pp_resp")" && grep -qi 'Hostname:' <<<"$pp_resp" \
            || fail "access: declared public path $p did not reach the app anonymously: status='$(status_of "$pp_resp")'"
    done
    echo "cloud-assertions: declared public paths answer with no session (the token-authed API works while the UI stays gated)"

    # 3c. THE FORGERY GUARD, and the reason the scrub is unconditional. The gate does
    #     not run on a public path, so nothing there would overwrite a caller-supplied
    #     X-Moose-User. If the app got a brain-vouched header on one path and a forged
    #     one on another it could not tell them apart, and "moose says this is the
    #     owner" would become "anyone on the internet says so".
    fg_resp="$(full_get_hdr /v1/traces "$app_host" 'X-Moose-User: attacker' 2>/dev/null || true)"
    grep -qi 'Hostname:' <<<"$fg_resp" || fail "access: forged-header probe did not reach the app on a public path"
    grep -qiE '^X-Moose-User:' <<<"$fg_resp" \
        && fail "access: IDENTITY FORGERY — a client-supplied X-Moose-User survived to the app upstream on a public path: $(grep -i '^X-Moose-User:' <<<"$fg_resp" | tr -d '\r')"
    # Same forgery on the GATED path, with the owner's cookie: the app must receive
    # the brain's value, never the caller's.
    fg2_resp="$(full_get_hdr / "$app_host" 'X-Moose-User: attacker' "$fa_cookie" 2>/dev/null || true)"
    grep -qi 'Hostname:' <<<"$fg2_resp" || fail "access: forged-header probe did not reach the app on the gated path"
    grep -qiE '^X-Moose-User: *attacker' <<<"$fg2_resp" \
        && fail "access: IDENTITY FORGERY — a client-supplied X-Moose-User survived the gate: $(grep -i '^X-Moose-User:' <<<"$fg2_resp" | tr -d '\r')"
    grep -qiE '^X-Moose-User:' <<<"$fg2_resp" \
        || fail "access: the gated path lost the vouched X-Moose-User entirely (the scrub is deleting the brain's own value)"
    echo "cloud-assertions: identity headers scrubbed on both branches (forged X-Moose-User never reaches the app; the vouched one still does)"

    # 3d. The #335 per-cookie strip holds on the public branch too — it is the same
    #     proxy handler on both sides of the subroute, and this proves it.
    pc_resp="$(full_get /v1/traces "$app_host" "${fa_cookie}; probe=leakcheck" 2>/dev/null || true)"
    grep -qi 'Hostname:' <<<"$pc_resp" || fail "access: public-path cookie probe did not reach the app"
    grep -qiE '^Cookie:.*moose_forward_auth=' <<<"$pc_resp" \
        && fail "access: COOKIE LEAK (public path) — the app upstream received moose_forward_auth on a declared public path"
    grep -qiE '^Cookie:.*probe=leakcheck' <<<"$pc_resp" \
        || fail "access: public path lost the app's own cookie; the strip is removing more than moose_forward_auth"
    echo "cloud-assertions: public paths strip only moose_forward_auth (same proxy handler as the gated branch)"

    # 3e. THE BYPASS TABLE — the point of running this through real Caddy. Every
    #     entry is a request that must NOT be treated as a public path. The requests
    #     are written raw onto the socket (no client-side normalization), so what
    #     Caddy matches is exactly what is asserted here:
    #       /v1extra          "/v1/*" must not behave like a bare "/v1*" prefix, or
    #                         a sibling route would be exposed by accident;
    #       /v1/../ and //v1/ path traversal and slash-merging: Caddy matches the
    #                         cleaned path, so these resolve to the app root;
    #       /v1/%2e%2e/       the encoded form of the same, the case where a matcher
    #                         and an app can disagree about what the path is;
    #       /V1x, /admin      plain non-matches, the control.
    #     A 302 to the box login is the pass condition: the gate ran.
    #     The claim asserted for every entry is the one that matters: the app is
    #     NOT reached without a session. How the box says no differs by entry:
    #       gate  — the forward_auth gate ran and 302'd to the box login;
    #       merge — Caddy collapses the duplicate slash and 301's to the
    #               normalized path BEFORE matching, so the app is never reached
    #               and the redirect target is then judged on its own merits
    #               (`/v1/` is genuinely public, `//admin` normalizes to a gated
    #               `/admin`). This was the one real correction the first CI run
    #               produced: the probe is safe, the expectation was wrong.
    for probe in "/v1extra|gate" "/v1/../|gate" "//v1/|merge" "/v1/%2e%2e/|gate" "/V1x|gate" "/admin|gate"; do
        bad="${probe%|*}"; want="${probe#*|}"
        bp_resp="$(full_get "$bad" "$app_host" 2>/dev/null || true)"
        bp_status="$(status_of "$bp_resp")"
        grep -qi 'Hostname:' <<<"$bp_resp" \
            && fail "access: UNGATED PATH — '$bad' reached the app upstream with no session; it is not a declared public path"
        case "$want:$bp_status" in
            gate:*" 302"*) ;;
            merge:*" 301"*)
                grep -qiE '^Location:.*//v1/' <<<"$bp_resp" \
                    && fail "access: UNGATED PATH — '$bad' redirected without collapsing the duplicate slash: $(grep -i '^Location:' <<<"$bp_resp" | tr -d '\r')"
                ;;
            *) fail "access: UNGATED PATH — '$bad' answered '$bp_status', wanted $want; an undeclared path must never be served anonymously" ;;
        esac
    done
    echo "cloud-assertions: undeclared paths stay closed (prefix footgun, traversal, encoded traversal, double slash, case variant)"

    # 4. flip to PUBLIC via the exposure toggle (owner session; the endpoint is
    #    hosted-only + owner-or-admin). Resolve the instance id from the running
    #    container's moose.instance_id label (whoami is FROM-scratch — no shell to
    #    exec — so read it host-side, as the medium lane does).
    cname="$(docker ps --format '{{.Names}}' | grep -i whoami | head -1)"
    [ -n "$cname" ] || fail "access: no running whoami container to resolve the instance id (docker ps: $(docker ps --format '{{.Names}}' | tr '\n' ' '))"
    inst_id="$(docker inspect "$cname" --format '{{ index .Config.Labels "moose.instance_id" }}' 2>/dev/null)"
    [ -n "$inst_id" ] || fail "access: whoami container $cname has no moose.instance_id label"
    exp_status="$(status_of "$(full_send PUT "/api/v1/apps/${inst_id}/exposure" "$apex" "$session_cookie" '{"exposure":"public"}' 2>/dev/null)")"
    grep -q ' 200' <<<"$exp_status" || fail "access: exposure toggle to public failed: status='$exp_status'"

    # 4a. PUBLIC, NO session ⇒ reachable (200), no gate. The route flip from
    #     forward_auth to a bare proxy lands a beat after the PUT, so poll.
    p_resp=""; p_status=""
    for _i in $(seq 1 30); do
        p_resp="$(full_get / "$app_host" 2>/dev/null || true)"
        p_status="$(status_of "$p_resp")"
        grep -q ' 200' <<<"$p_status" && grep -qi 'Hostname:' <<<"$p_resp" && break
        sleep 1
    done
    grep -q ' 200' <<<"$p_status" && grep -qi 'Hostname:' <<<"$p_resp" \
        || fail "access: public app not reachable without a session after the toggle: status='$p_status'"
    echo "cloud-assertions: public app reachable with no session (200)"

    # 4b. PUBLIC + a forward-auth cookie ⇒ STILL stripped before the app upstream. A
    #     public app must never receive the Domain-scoped cookie, or it could replay
    #     it against the owner's restricted apps — the reason the route builder
    #     strips moose_forward_auth on every hosted route, public included (#335
    #     narrows this from #306's whole-header delete to just that one cookie; the
    #     probe cookie must still reach a public app, same as a restricted one).
    pl_resp="$(full_get / "$app_host" "${fa_cookie}; probe=leakcheck" 2>/dev/null || true)"
    grep -qi 'Hostname:' <<<"$pl_resp" || fail "access: public-app cookie-leak probe did not reach whoami"
    grep -qiE '^Cookie:.*moose_forward_auth=' <<<"$pl_resp" \
        && fail "access: COOKIE LEAK (public) — the app upstream received moose_forward_auth; the #335 per-cookie strip is broken"
    grep -qiE '^Cookie:.*probe=leakcheck' <<<"$pl_resp" \
        || fail "access: public app upstream did not receive its own cookie (probe=leakcheck) — the strip is removing more than moose_forward_auth: $(grep -i '^Cookie:' <<<"$pl_resp" | tr -d '\r')"
    echo "cloud-assertions: public app also strips only moose_forward_auth (no forward-auth cookie leaks to a public upstream, app's own cookie intact)"

    # 4c. FOLDER APPS ON BOTH SOURCES (#519). A folder app is the path the other
    #     steps never touch: before compose up the folder source must exist on
    #     the HOST, owned so the app's identity can write it. The brain runs in a
    #     container, so this only works if the shared tree is mounted into it
    #     (household) and host-agent prepares the home folder (personal). Until
    #     #519 a household install failed with "stat /srv/moose/shared: no such
    #     file or directory", and a personal folder was made inside the brain's
    #     own container. filedrop writes one file into its Documents folder at
    #     start, as the identity moose runs it as. The proof is that file, on the
    #     host, with the expected owner.
    brain_mounts="$(docker inspect moose-brain --format '{{range .Mounts}}{{.Source}}->{{.Destination}} {{end}}' 2>/dev/null)"
    grep -q '/srv/moose/shared->/srv/moose/shared' <<<"$brain_mounts" \
        || fail "folders: the brain does not mount the shared tree at the same path: $brain_mounts"
    grep -qE '(^| )/home->' <<<"$brain_mounts" \
        && fail "folders: the brain mounts /home; personal folders are host-agent's job and the brain must not hold every home: $brain_mounts"
    sr_stat="$(stat -c '%u:%g %a' /srv/moose/shared 2>/dev/null)"
    [ "$sr_stat" = "0:2001 2770" ] \
        || fail "folders: /srv/moose/shared is '$sr_stat', want '0:2001 2770' (root:moose-shared, setgid) before any app installs"
    echo "cloud-assertions: shared tree ready before the first install (root:moose-shared 2770) and mounted into the brain; /home is not"

    # filedrop_install BODY LABEL sets FD_ID to the new instance id, or fails. It
    # polls the install job so a red run names the brain's own error, not just a
    # timeout. These helpers set globals instead of printing: a fail inside $(...)
    # would only leave the subshell, and the scenario would carry on.
    filedrop_install() {
        local resp job st jr
        resp="$(full_send POST /api/v1/apps "$apex" "$session_cookie" "$1" 2>/dev/null)"
        grep -qE ' 20[02]' <<<"$(status_of "$resp")" \
            || fail "folders: install filedrop ($2) did not start: status='$(status_of "$resp")' body=$(tail -1 <<<"$resp" | cut -c1-400)"
        job="$(json_str_of "$resp" job_id)"
        [ -n "$job" ] || fail "folders: install filedrop ($2) returned no job id: $(tail -1 <<<"$resp" | cut -c1-400)"
        st=""; jr=""
        for _i in $(seq 1 240); do
            jr="$(full_get "/api/v1/jobs/${job}" "$apex" "$session_cookie" 2>/dev/null || true)"
            st="$(json_str_of "$jr" status)"
            case "$st" in completed|failed|cancelled) break ;; esac
            sleep 1
        done
        [ "$st" = "completed" ] \
            || fail "folders: install filedrop ($2) ended '$st': $(grep -o '"error":{[^}]*}' <<<"$jr" | cut -c1-600)"
        FD_ID="$(json_str_of "$jr" instance_id)"
        [ -n "$FD_ID" ] || fail "folders: install filedrop ($2) completed with no instance id: $(tail -1 <<<"$jr" | cut -c1-400)"
    }

    # filedrop_user INSTANCE_ID sets FD_USER to the running container's "uid:gid".
    filedrop_user() {
        local c=""
        for _i in $(seq 1 60); do
            c="$(docker ps --filter "label=moose.instance_id=$1" --format '{{.Names}}' | head -1)"
            [ -n "$c" ] && break
            sleep 1
        done
        [ -n "$c" ] || fail "folders: no running container for filedrop instance $1: $(docker ps -a --format '{{.Names}} {{.Status}}' | grep -i filedrop | tr '\n' ' ')"
        FD_USER="$(docker inspect "$c" --format '{{.Config.User}}')"
    }

    # wait_file PATH returns 0 once PATH exists (the app writes it at start).
    wait_file() {
        for _i in $(seq 1 30); do [ -f "$1" ] && return 0; sleep 1; done
        return 1
    }

    # folder_job METHOD PATH BODY runs a stop/start job and waits for it to end.
    # Sets FJ_STATUS, FJ_ERROR and FJ_JOB. FJ_ERROR is the job's own error
    # object, so a refusal test reads the reason the brain gave.
    folder_job() {
        local method="$1" path="$2" body="$3" resp job st jr
        FJ_STATUS=""; FJ_ERROR=""; FJ_JOB=""
        resp="$(full_send "$method" "$path" "$apex" "$session_cookie" "$body" 2>/dev/null)"
        if ! grep -qE ' 20[02]' <<<"$(status_of "$resp")"; then
            FJ_STATUS="http-error"
            FJ_ERROR="$(tail -1 <<<"$resp" | cut -c1-800)"
            return 0
        fi
        job="$(json_str_of "$resp" job_id)"
        if [ -z "$job" ]; then
            FJ_STATUS="no-job"
            FJ_ERROR="$(tail -1 <<<"$resp" | cut -c1-800)"
            return 0
        fi
        st=""
        for _i in $(seq 1 240); do
            jr="$(full_get "/api/v1/jobs/${job}" "$apex" "$session_cookie" 2>/dev/null || true)"
            st="$(json_str_of "$jr" status)"
            case "$st" in completed|failed|cancelled) break ;; esac
            sleep 1
        done
        FJ_STATUS="$st"
        FJ_JOB="$jr"
        FJ_ERROR="$(grep -o '"error":{[^}]*}' <<<"$jr" | cut -c1-1000)"
    }

    # folder_state ID prints the app row's state.
    folder_state() {
        json_str_of "$(full_get "/api/v1/apps/${1}" "$apex" "$session_cookie" 2>/dev/null || true)" state
    }

    # folder_wait_down ID waits until the row is stopped or failed.
    folder_wait_down() {
        local st=""
        for _i in $(seq 1 60); do
            st="$(folder_state "$1")"
            case "$st" in stopped|failed|update_failed) return 0 ;; esac
            sleep 1
        done
        return 1
    }

    # Household: the admin default. Runs as moose-app (2000) with the moose-shared
    # group (2001) added, and binds /srv/moose/shared/Documents, which the brain
    # creates root:moose-shared 2770 through its mount.
    filedrop_install '{"manifest_id":"filedrop","scope":"household"}' household
    filedrop_user "$FD_ID"; hh_user="$FD_USER"
    [ "$hh_user" = "2000:2000" ] || fail "folders: household filedrop runs as '$hh_user', want moose-app 2000:2000"
    hh_file=/srv/moose/shared/Documents/filedrop.txt
    wait_file "$hh_file" \
        || fail "folders: household filedrop wrote no file at $hh_file on the host: $(ls -la /srv/moose/shared /srv/moose/shared/Documents 2>&1 | tr '\n' ' ')"
    hh_dir_stat="$(stat -c '%u:%g %a' /srv/moose/shared/Documents)"
    [ "$hh_dir_stat" = "0:2001 2770" ] \
        || fail "folders: /srv/moose/shared/Documents is '$hh_dir_stat', want '0:2001 2770' (made by the brain, root:moose-shared, setgid)"
    hh_file_owner="$(stat -c '%u:%g' "$hh_file")"
    [ "$hh_file_owner" = "2000:2001" ] \
        || fail "folders: $hh_file is owned '$hh_file_owner', want 2000:2001 (moose-app, group moose-shared by the setgid folder)"
    grep -q 'uid=2000' "$hh_file" || fail "folders: $hh_file does not say the app ran as 2000: $(cat "$hh_file")"
    echo "cloud-assertions: household folder app wrote $hh_file on the host as $hh_file_owner (Documents $hh_dir_stat)"

    # Personal: the owner's own copy (confirm, because the household copy above
    # triggers the duplicate warning). Runs as the owner, and binds ~/Documents,
    # which host-agent creates owned by the owner. The SSO owner is a new
    # account, so ~/Documents does not exist until this install asks for it.
    filedrop_install '{"manifest_id":"filedrop","scope":"personal","confirm":true}' personal
    filedrop_user "$FD_ID"; pp_user="$FD_USER"
    pp_uid="${pp_user%%:*}"; pp_gid="${pp_user##*:}"
    pp_home="$(getent passwd "$pp_uid" | cut -d: -f6)"
    # Not a uid range check: the hosted image sets no UID_MIN, so the SSO owner
    # gets the next free uid (2001 in CI), not one from the 3000+ range. What
    # matters here is that the app runs as a real login account with a home
    # under /home, not as root or the shared moose-app identity.
    case "$pp_uid" in ''|0|2000|*[!0-9]*) pp_home="" ;; esac
    case "$pp_home" in /home/?*) ;; *) pp_home="" ;; esac
    [ -n "$pp_home" ] \
        || fail "folders: personal filedrop runs as '$pp_user', want the owner's own account with a home under /home; getent: $(getent passwd "$pp_uid")"
    pp_file="$pp_home/Documents/filedrop.txt"
    wait_file "$pp_file" \
        || fail "folders: personal filedrop wrote no file at $pp_file on the host: $(ls -la "$pp_home" "$pp_home/Documents" 2>&1 | tr '\n' ' ')"
    pp_dir_owner="$(stat -c '%u:%g' "$pp_home/Documents")"
    [ "$pp_dir_owner" = "$pp_user" ] \
        || fail "folders: $pp_home/Documents is owned '$pp_dir_owner', want the owner $pp_user (made by host-agent, not root:root by Docker)"
    pp_file_owner="$(stat -c '%u:%g' "$pp_file")"
    [ "$pp_file_owner" = "$pp_uid:$pp_gid" ] \
        || fail "folders: $pp_file is owned '$pp_file_owner', want the owner $pp_uid:$pp_gid"
    echo "cloud-assertions: personal folder app wrote $pp_file on the host as $pp_file_owner (Documents owned by the owner)"

    # 4c-2. A FOLDER SOURCE IS PINNED BY INODE (#604). The exact issue case:
    #       the app binds ~/Documents/Notebooks, a terminal app stops it and
    #       swaps that folder for a symlink to ~/.ssh, then starts it again.
    #       Before #604 Docker followed the link and the app wrote into the
    #       owner's keys. Now host-agent pins the source's inode, the container
    #       binds the pin, and a start with a swapped source is refused with a
    #       reason. The same proof runs for the household shared tree.
    filedrop_install '{"manifest_id":"filedropsub","scope":"personal"}' personal-sub
    sub_id="$FD_ID"
    filedrop_user "$sub_id"; sub_user="$FD_USER"
    sub_uid="${sub_user%%:*}"; sub_gid="${sub_user##*:}"
    sub_home="$(getent passwd "$sub_uid" | cut -d: -f6)"
    case "$sub_home" in /home/?*) ;; *) sub_home="" ;; esac
    [ -n "$sub_home" ] \
        || fail "folders: personal sub app runs as '$sub_user', want the owner's own account with a home under /home; getent: $(getent passwd "$sub_uid")"
    sub_dir="$sub_home/Documents/Notebooks"
    wait_file "$sub_dir/filedrop.txt" \
        || fail "folders: personal sub app wrote no file at $sub_dir/filedrop.txt: $(ls -la "$sub_home" "$sub_home/Documents" 2>&1 | tr '\n' ' ')"
    echo "cloud-assertions: personal sub app wrote $sub_dir/filedrop.txt"

    # The container's source is the pin, and the pin is the source's inode.
    # docker inspect reports the path as written, so compare device:inode.
    sub_c="$(docker ps --filter "label=moose.instance_id=$sub_id" --format '{{.Names}}' | head -1)"
    [ -n "$sub_c" ] || fail "folders: no running container for personal sub app $sub_id"
    sub_src="$(docker inspect "$sub_c" --format '{{range .Mounts}}{{if eq .Destination "/moose/documents"}}{{.Source}}{{end}}{{end}}')"
    case "$sub_src" in /run/moose/folder-pins/*) ;; *) fail "folders: personal sub app binds '$sub_src', want a /run/moose/folder-pins/ pin" ;; esac
    [ "$(stat -c '%d:%i' "$sub_src")" = "$(stat -c '%d:%i' "$sub_dir")" ] \
        || fail "folders: the pin $sub_src is not the folder $sub_dir (stat $(stat -c '%d:%i' "$sub_src") vs $(stat -c '%d:%i' "$sub_dir"))"

    # The pin is a mount in the host's namespace, not only in host-agent's
    # (#667). This script runs in the host namespace, as Docker does. A pin
    # made in a private namespace leaves an empty directory here, and Docker
    # binds that. Then the app sees none of the folder's files, so check one
    # the host wrote, read from inside the app.
    grep -qF " ${sub_src} " /proc/self/mountinfo \
        || fail "folders: the pin $sub_src is not a mount in the host namespace (host-agent mounts in a private one?): $(grep -F folder-pins /proc/self/mountinfo | tr '\n' ' ')"
    echo "seen-by-the-app" > "$sub_dir/host-marker.txt"
    [ "$(docker exec "$sub_c" cat /moose/documents/host-marker.txt 2>&1)" = seen-by-the-app ] \
        || fail "folders: the app does not see $sub_dir/host-marker.txt through its pin: $(docker exec "$sub_c" ls -la /moose/documents 2>&1 | tr '\n' ' ')"
    # An app runs under Docker's AppArmor profile too, not only the control plane
    # (step 5e, #688).
    aa="$(aa_profile_of "$sub_c")"
    [ "$aa" = "docker-default (enforce)" ] || fail "apparmor: app container $sub_c runs under '${aa:-<none>}', want docker-default (enforce)"
    echo "cloud-assertions: apparmor: app container $sub_c runs under '$aa'"
    rm -f "$sub_dir/host-marker.txt"
    echo "cloud-assertions: the pin $sub_src is a host mount, and the app reads a file the host put in $sub_dir"

    folder_job POST "/api/v1/apps/${sub_id}/stop" '{}'
    [ "$FJ_STATUS" = completed ] || fail "folders: stopping the personal sub app ended '$FJ_STATUS': $FJ_ERROR"
    folder_wait_down "$sub_id" || fail "folders: personal sub app row did not go down after stop: $(folder_state "$sub_id")"

    # Plant the exact swap: the folder the app chose becomes a link to the
    # owner's own ~/.ssh. The app would run as that owner, so a followed link
    # would let it read the keys and write filedrop.txt there.
    mkdir -p "$sub_home/.ssh"
    chown "$sub_uid:$sub_gid" "$sub_home/.ssh"
    chmod 0700 "$sub_home/.ssh"
    echo "private key placeholder" > "$sub_home/.ssh/id_ed25519"
    chown "$sub_uid:$sub_gid" "$sub_home/.ssh/id_ed25519"
    mv "$sub_dir" "$sub_dir.real"
    ln -s "$sub_home/.ssh" "$sub_dir"

    folder_job POST "/api/v1/apps/${sub_id}/start" '{}'
    [ "$FJ_STATUS" = failed ] \
        || fail "folders: starting the personal sub app with a swapped folder ended '$FJ_STATUS', want failed; error=$FJ_ERROR"
    grep -qiE 'not a folder|link' <<<"$FJ_ERROR" \
        || fail "folders: the refusal did not name the link: $FJ_ERROR"
    [ "$(folder_state "$sub_id")" = failed ] \
        || fail "folders: personal sub app row is '$(folder_state "$sub_id")' after the refusal, want failed"
    [ ! -e "$sub_home/.ssh/filedrop.txt" ] \
        || fail "folders: SECURITY: the app wrote filedrop.txt into $sub_home/.ssh; the symlink was followed"
    [ -z "$(docker ps --filter "label=moose.instance_id=$sub_id" --format '{{.Names}}')" ] \
        || fail "folders: a container for $sub_id is running after the refusal"
    echo "cloud-assertions: the swapped personal sub folder was refused and ~/.ssh was not bound"

    # Put the real folder back and start again: the pin follows the inode.
    # Drop the file the first run wrote, so the proof below is the new start.
    rm -f "$sub_dir.real/filedrop.txt"
    rm -f "$sub_dir"
    mv "$sub_dir.real" "$sub_dir"
    folder_job POST "/api/v1/apps/${sub_id}/start" '{}'
    [ "$FJ_STATUS" = completed ] \
        || fail "folders: starting the personal sub app after restoring the folder ended '$FJ_STATUS': $FJ_ERROR"
    wait_file "$sub_dir/filedrop.txt" \
        || fail "folders: personal sub app wrote no file after the folder was restored"
    sub_c="$(docker ps --filter "label=moose.instance_id=$sub_id" --format '{{.Names}}' | head -1)"
    [ -n "$sub_c" ] || fail "folders: no running container for personal sub app $sub_id after the restart"
    sub_src="$(docker inspect "$sub_c" --format '{{range .Mounts}}{{if eq .Destination "/moose/documents"}}{{.Source}}{{end}}{{end}}')"
    echo "cloud-assertions: the personal sub folder started again after it was put back"

    # What the pin adds over a re-check at start: a swap made while the app
    # runs, followed by a restart Docker does on its own (restart:
    # unless-stopped after a crash, or a daemon restart), never reaches the
    # brain's check. The container must still bind the pinned inode, so the
    # file lands in the real folder under its new name, and nothing lands in
    # ~/.ssh.
    rm -f "$sub_dir/filedrop.txt" "$sub_home/.ssh/filedrop.txt"
    mv "$sub_dir" "$sub_dir.real"
    ln -s "$sub_home/.ssh" "$sub_dir"
    docker restart "$sub_c" >/dev/null \
        || fail "folders: docker restart of $sub_c failed"
    wait_file "$sub_dir.real/filedrop.txt" \
        || fail "folders: after a swap while pinned and a docker restart, the app wrote no file into the pinned folder: $(ls -la "$sub_dir.real" "$sub_home/.ssh" 2>&1 | tr '\n' ' ')"
    [ ! -e "$sub_home/.ssh/filedrop.txt" ] \
        || fail "folders: SECURITY: after a swap while pinned and a docker restart, the app wrote into $sub_home/.ssh"
    [ "$(docker inspect "$sub_c" --format '{{range .Mounts}}{{if eq .Destination "/moose/documents"}}{{.Source}}{{end}}{{end}}')" = "$sub_src" ] \
        || fail "folders: after docker restart, $sub_c no longer binds the pin $sub_src"
    rm -f "$sub_dir"
    mv "$sub_dir.real" "$sub_dir"
    echo "cloud-assertions: a swap while pinned and a docker restart kept the pinned folder and left ~/.ssh alone"

    # The boot restorer puts a pin back before Docker starts. Prove the unit is
    # ordered there and that one run remounts a pin that was detached.
    systemctl is-enabled moose-folder-pins.service >/dev/null 2>&1 \
        || fail "folders: moose-folder-pins.service is not enabled"
    grep -q 'docker.service' <<<"$(systemctl show moose-folder-pins.service -p Before --value 2>/dev/null)" \
        || fail "folders: moose-folder-pins.service is not ordered Before=docker.service"
    umount -l "$sub_src" 2>/dev/null || true
    # RemainAfterExit=yes: the unit is active from boot, so start would be a
    # no-op. Restart forces a fresh restore run.
    systemctl restart moose-folder-pins.service \
        || fail "folders: moose-folder-pins.service failed: $(systemctl status --no-pager moose-folder-pins.service 2>&1 | tail -20)"
    grep -qF " ${sub_src} " /proc/self/mountinfo \
        || fail "folders: the boot restorer did not remount $sub_src"
    [ "$(stat -c '%d:%i' "$sub_src")" = "$(stat -c '%d:%i' "$sub_dir")" ] \
        || fail "folders: the restored pin $sub_src is not the folder $sub_dir"
    echo "cloud-assertions: moose-folder-pins.service restored a detached pin on the right inode"

    # The same proof on the household shared tree. The shared source is
    # /srv/moose/shared/Documents/Notebooks; the secret the swap points at is a
    # real shared folder the app's group can write, so a followed link would
    # show up as a file there.
    filedrop_install '{"manifest_id":"filedropsub","scope":"household","confirm":true}' household-sub
    sh_id="$FD_ID"
    sh_dir=/srv/moose/shared/Documents/Notebooks
    wait_file "$sh_dir/filedrop.txt" \
        || fail "folders: household sub app wrote no file at $sh_dir/filedrop.txt: $(ls -la /srv/moose/shared/Documents 2>&1 | tr '\n' ' ')"
    sh_secret=/srv/moose/shared/NotebooksSecret
    mkdir -p "$sh_secret"
    chown 0:2001 "$sh_secret"
    chmod 2770 "$sh_secret"
    echo "shared secret placeholder" > "$sh_secret/marker"
    folder_job POST "/api/v1/apps/${sh_id}/stop" '{}'
    [ "$FJ_STATUS" = completed ] || fail "folders: stopping the household sub app ended '$FJ_STATUS': $FJ_ERROR"
    folder_wait_down "$sh_id" || fail "folders: household sub app row did not go down after stop: $(folder_state "$sh_id")"
    mv "$sh_dir" "$sh_dir.real"
    ln -s "$sh_secret" "$sh_dir"
    folder_job POST "/api/v1/apps/${sh_id}/start" '{}'
    [ "$FJ_STATUS" = failed ] \
        || fail "folders: starting the household sub app with a swapped shared folder ended '$FJ_STATUS', want failed; error=$FJ_ERROR"
    grep -qiE 'not a folder|link' <<<"$FJ_ERROR" \
        || fail "folders: the shared refusal did not name the link: $FJ_ERROR"
    [ ! -e "$sh_secret/filedrop.txt" ] \
        || fail "folders: SECURITY: the app wrote filedrop.txt into $sh_secret; the shared symlink was followed"
    rm -f "$sh_dir.real/filedrop.txt"
    rm -f "$sh_dir"
    mv "$sh_dir.real" "$sh_dir"
    folder_job POST "/api/v1/apps/${sh_id}/start" '{}'
    [ "$FJ_STATUS" = completed ] \
        || fail "folders: starting the household sub app after restoring the shared folder ended '$FJ_STATUS': $FJ_ERROR"
    wait_file "$sh_dir/filedrop.txt" \
        || fail "folders: household sub app wrote no file after the shared folder was restored"
    echo "cloud-assertions: the swapped shared sub folder was refused and started again after it was put back"

    # 4d. AN image_user APP RUNS AS ITS IMAGE'S OWN USER, REMAPPED (#537, #530).
    #     The image turns the userns remap on, so the brain puts this app in the
    #     image tier: no user: pin, no capability back, and the daemon's remap.
    #     Each service writes its id into its bind dir at start, as the user its
    #     image sets (1001 by number, app2 = 1002 by name). The proof is that
    #     file on the host, owned by base plus that uid. Until #530 this step
    #     checked the refusal on a box with no remap; that refusal is covered by
    #     the brain's tests (internal/lifecycle/userns_test.go) and no lane box
    #     runs without the remap any more.
    iu_resp="$(full_send POST /api/v1/apps "$apex" "$session_cookie" '{"manifest_id":"imageuser","scope":"household"}' 2>/dev/null)"
    iu_job="$(json_str_of "$iu_resp" job_id)"
    [ -n "$iu_job" ] || fail "image_user: install imageuser returned no job id: status='$(status_of "$iu_resp")' $(tail -1 <<<"$iu_resp" | cut -c1-400)"
    iu_st=""; iu_jr=""
    for _i in $(seq 1 240); do
        iu_jr="$(full_get "/api/v1/jobs/${iu_job}" "$apex" "$session_cookie" 2>/dev/null || true)"
        iu_st="$(json_str_of "$iu_jr" status)"
        case "$iu_st" in completed|failed|cancelled) break ;; esac
        sleep 1
    done
    [ "$iu_st" = completed ] \
        || fail "image_user: install imageuser on the remapped box ended '$iu_st', want completed: $(grep -o '"error":{[^}]*}' <<<"$iu_jr" | cut -c1-600)"
    iu_id="$(json_str_of "$iu_jr" instance_id)"
    [ -n "$iu_id" ] || fail "image_user: install imageuser completed with no instance id: $(tail -1 <<<"$iu_jr" | cut -c1-400)"
    for svc_dir_uid in imageuser:data:1001 named:work:1002; do
        svc="${svc_dir_uid%%:*}"; rest="${svc_dir_uid#*:}"; dir="${rest%%:*}"; want_uid="$((remap_base + ${rest#*:}))"
        c="$(docker ps --filter "label=moose.instance_id=$iu_id" --filter "label=com.docker.compose.service=$svc" --format '{{.Names}}' | head -1)"
        [ -n "$c" ] || fail "image_user: no running container for service $svc: $(docker ps -a --filter "label=moose.instance_id=$iu_id" --format '{{.Names}} {{.Status}}' | tr '\n' ' ')"
        c_um="$(docker inspect "$c" --format '{{.HostConfig.UsernsMode}}')"
        c_user="$(docker inspect "$c" --format '{{.Config.User}}')"
        c_capadd="$(docker inspect "$c" --format '{{json .HostConfig.CapAdd}}')"
        [ -z "$c_um" ] || fail "image_user: $svc UsernsMode is '$c_um', want the daemon default (remapped)"
        case "$c_capadd" in null|'[]') ;; *) fail "image_user: $svc cap_add is $c_capadd, want none (image tier)" ;; esac
        id_file="/var/lib/moose/state/instances/$iu_id/$dir/id.txt"
        wait_file "$id_file" || fail "image_user: $svc wrote no $id_file on the host: $(ls -lan "/var/lib/moose/state/instances/$iu_id" 2>&1 | tr '\n' ' ')"
        id_owner="$(stat -c '%u' "$id_file")"
        [ "$id_owner" = "$want_uid" ] || fail "image_user: $id_file is owned by host uid $id_owner, want $want_uid (base + the image's user)"
        echo "cloud-assertions: image_user $svc runs remapped as its image's user (Config.User='$c_user', cap_add=$c_capadd) and wrote $dir/id.txt as host uid $id_owner: $(cat "$id_file")"
    done

    # 4e. THE PROBE SOCKET (#610). The app-unresponsive probe has no box
    #     session, so on Caddy's :80 the gate of an owner-only app answers it
    #     with the login redirect and the probe never sees the app. The brain
    #     writes a second Caddy server, moose-probe, on a unix socket next to
    #     the admin socket, with a copy of every app route and no gate, and
    #     probes through it. probewho is whoami with a health_probe on /health,
    #     installed owner-only (the hosted default). whoami answers GET /health
    #     with the status a POST to /health sets, so the app can answer 502 and
    #     then 200 with its container running all along.
    pw_resp="$(full_send POST /api/v1/apps "$apex" "$session_cookie" '{"manifest_id":"probewho","scope":"household"}' 2>/dev/null)"
    pw_job="$(json_str_of "$pw_resp" job_id)"
    [ -n "$pw_job" ] || fail "probe: install probewho returned no job id: status='$(status_of "$pw_resp")' $(tail -1 <<<"$pw_resp" | cut -c1-400)"
    pw_st=""; pw_jr=""
    for _i in $(seq 1 240); do
        pw_jr="$(full_get "/api/v1/jobs/${pw_job}" "$apex" "$session_cookie" 2>/dev/null || true)"
        pw_st="$(json_str_of "$pw_jr" status)"
        case "$pw_st" in completed|failed|cancelled) break ;; esac
        sleep 1
    done
    [ "$pw_st" = completed ] || fail "probe: install probewho ended '$pw_st', want completed: $(grep -o '"error":{[^}]*}' <<<"$pw_jr" | cut -c1-600)"
    pw_id="$(json_str_of "$pw_jr" instance_id)"
    [ -n "$pw_id" ] || fail "probe: install probewho completed with no instance id: $(tail -1 <<<"$pw_jr" | cut -c1-400)"
    pw_host="probewho.${apex}"
    # Owner-only: with no session, Caddy's :80 sends the probe's own request to
    # the box login. That is all the old probe ever got for this app.
    pw_gate="$(full_get /health "$pw_host" 2>/dev/null || true)"
    grep -q ' 302' <<<"$(status_of "$pw_gate")" || fail "probe: probewho is not behind the gate on :80: status='$(status_of "$pw_gate")'"

    # 4e-1. The socket: in the 0700 dir only the brain and Caddy mount, and the
    #       probe server's only listener. No app container mounts that dir, and
    #       a unix socket is on no network, so no app can reach it.
    [ -S "$CADDY_PROBE_SOCK" ] || fail "probe: no probe socket at $CADDY_PROBE_SOCK: $(ls -la "$(dirname "$CADDY_PROBE_SOCK")" 2>&1 | tr '\n' ' ')"
    pw_listen="$(caddy_admin_get /config/apps/http/servers/moose-probe/listen 2>&1 | tail -1 | tr -d '\r')"
    [ "$pw_listen" = '["unix//run/moose-caddy/probe.sock"]' ] \
        || fail "probe: the probe server listens on '$pw_listen', want only the unix socket"
    for c in $(docker ps --filter label=moose.managed=true --format '{{.Names}}'); do
        c_mounts="$(docker inspect "$c" --format '{{range .Mounts}}{{.Source}} {{end}}' 2>/dev/null)"
        grep -qE '(^| )/var/lib/moose/control-plane(/| |$)' <<<"$c_mounts" \
            && fail "probe: APP REACHES THE PROBE SOCKET: $c mounts the control-plane dir: $c_mounts"
    done
    echo "cloud-assertions: probe server listens only on $CADDY_PROBE_SOCK, in a dir no app container mounts"

    # 4e-2. Through the socket the request reaches the app past the gate, with
    #       no identity header, and a host with no route gets the marked
    #       catch-all, not a bare 404 the probe would read as healthy.
    pw_echo="$(caddy_probe GET / "$pw_host" 2>&1)"
    grep -qi 'Hostname:' <<<"$pw_echo" || fail "probe: the probe socket did not reach probewho past the gate: $(head -3 <<<"$pw_echo" | tr '\r\n' '  ')"
    grep -qi '^X-Moose-User:' <<<"$pw_echo" && fail "probe: the probe socket sent an identity header to the app"
    pw_health="$(caddy_probe GET /health "$pw_host" 2>&1)"
    grep -q ' 200' <<<"$(status_of "$pw_health")" || fail "probe: probewho /health through the socket answered '$(status_of "$pw_health")', want 200"
    grep -qi '^X-Moose-Probe:' <<<"$pw_health" && fail "probe: a routed answer carries the no-route mark"
    pw_none="$(caddy_probe GET /health "nothing-here.${apex}" 2>&1)"
    grep -q ' 404' <<<"$(status_of "$pw_none")" && grep -qi '^X-Moose-Probe: no-route' <<<"$pw_none" \
        || fail "probe: a host with no probe route answered '$(status_of "$pw_none")' without the no-route mark"
    echo "cloud-assertions: the probe socket reaches probewho past the gate (no identity header), and a missing route answers 404 with X-Moose-Probe: no-route"

    # The brain's view of probewho, from GET /api/v1/health: raised, clear, or
    # error when the answer is not a 200 (so an error is never read as clear).
    pw_issue() {
        local r; r="$(full_get /api/v1/health "$apex" "$session_cookie" 2>/dev/null || true)"
        if ! grep -q ' 200' <<<"$(status_of "$r")"; then echo error; return; fi
        if grep -qF "\"id\":\"app-unresponsive\",\"instance_key\":\"${pw_id}\"" <<<"$r"; then echo raised; else echo clear; fi
    }
    pw_wait() { # WANT SECONDS -> 0 when pw_issue says WANT within SECONDS
        local want="$1" _i
        for _i in $(seq 1 "$2"); do
            [ "$(pw_issue)" = "$want" ] && return 0
            sleep 1
        done
        return 1
    }

    # 4e-3. Healthy through the socket: past its 1s start_period, across more
    #       than one 60s health tick, probewho is not flagged.
    sleep 70
    [ "$(pw_issue)" = clear ] || fail "probe: healthy probewho is flagged app-unresponsive (or the health API failed: $(pw_issue))"

    # 4e-4. The upstream answers 502. Raised on the 2nd failed tick: so not
    #       before about one tick (60s) has passed, and within three.
    caddy_probe POST /health "$pw_host" 502 >/dev/null 2>&1 || fail "probe: could not set probewho /health to 502"
    grep -q ' 502' <<<"$(status_of "$(caddy_probe GET /health "$pw_host" 2>&1)")" || fail "probe: probewho /health does not answer 502 after the POST"
    pw_t0="$(date +%s)"
    pw_wait raised 200 || fail "probe: probewho answering 502 was not flagged app-unresponsive within 200s: $(pw_issue)"
    pw_dt="$(( $(date +%s) - pw_t0 ))"
    [ "$pw_dt" -ge 50 ] || fail "probe: app-unresponsive raised ${pw_dt}s after the 502; the first failed tick alone must not raise it"
    echo "cloud-assertions: an owner-only app answering 502 was flagged app-unresponsive ${pw_dt}s later (2nd failed tick), through the probe socket"

    # 4e-5. It recovers: cleared on the first good tick.
    caddy_probe POST /health "$pw_host" 200 >/dev/null 2>&1 || fail "probe: could not set probewho /health back to 200"
    pw_wait clear 90 || fail "probe: app-unresponsive was not cleared within 90s of probewho answering 200 again: $(pw_issue)"
    echo "cloud-assertions: app-unresponsive cleared on the first good tick after probewho recovered"

    # 4f. AUTOMATIC RESTART (#598). An app whose app-unresponsive issue stays
    #     raised for 5 minutes is restarted by the brain, the same stop and
    #     start a person would do. whoami keeps the status a POST to /health
    #     set in memory only, so the restart itself brings probewho back to
    #     200: it recovers with nobody acting. A second copy of probewho has
    #     the per-app setting off, answers 502 for the same time, and must be
    #     left alone. The 3-in-an-hour limit, the backoff, and the stopped and
    #     busy apps are unit-tested (cmd/brain/autorestart_test.go).
    ar_issue() { # INSTANCE_ID -> raised | clear | error
        local r; r="$(full_get /api/v1/health "$apex" "$session_cookie" 2>/dev/null || true)"
        if ! grep -q ' 200' <<<"$(status_of "$r")"; then echo error; return; fi
        if grep -qF "\"id\":\"app-unresponsive\",\"instance_key\":\"$1\"" <<<"$r"; then echo raised; else echo clear; fi
    }
    ar_started() { docker inspect "moose-$1-probewho" --format '{{.State.StartedAt}}' 2>/dev/null; }
    ar_audit() { # INSTANCE_ID -> the app.restart.auto records for it, one per line
        local r; r="$(full_get '/api/v1/audit?limit=200' "$apex" "$session_cookie" 2>/dev/null || true)"
        grep -oF "\"action\":\"app.restart.auto\",\"target_kind\":\"app\",\"target_id\":\"$1\",\"success\":true" <<<"$r" || true
    }
    ar_resp="$(full_send POST /api/v1/apps "$apex" "$session_cookie" '{"manifest_id":"probewho","scope":"household","confirm":true}' 2>/dev/null)"
    ar_job="$(json_str_of "$ar_resp" job_id)"
    [ -n "$ar_job" ] || fail "auto-restart: install a second probewho returned no job id: status='$(status_of "$ar_resp")' $(tail -1 <<<"$ar_resp" | cut -c1-400)"
    ar_st=""; ar_jr=""
    for _i in $(seq 1 240); do
        ar_jr="$(full_get "/api/v1/jobs/${ar_job}" "$apex" "$session_cookie" 2>/dev/null || true)"
        ar_st="$(json_str_of "$ar_jr" status)"
        case "$ar_st" in completed|failed|cancelled) break ;; esac
        sleep 1
    done
    [ "$ar_st" = completed ] || fail "auto-restart: install a second probewho ended '$ar_st', want completed: $(grep -o '"error":{[^}]*}' <<<"$ar_jr" | cut -c1-600)"
    ar_off="$(json_str_of "$ar_jr" instance_id)"
    [ -n "$ar_off" ] || fail "auto-restart: the second probewho completed with no instance id"
    ar_slug="$(json_str_of "$(full_get "/api/v1/apps/${ar_off}" "$apex" "$session_cookie" 2>/dev/null)" slug)"
    [ -n "$ar_slug" ] || fail "auto-restart: no slug for the second probewho ($ar_off)"
    ar_off_host="${ar_slug}.${apex}"
    # The setting is on by default, and the owner turns it off for this copy.
    grep -qF '"auto_restart":true' <<<"$(full_get "/api/v1/apps/${ar_off}" "$apex" "$session_cookie" 2>/dev/null)" \
        || fail "auto-restart: a new app does not report auto_restart true"
    ar_put="$(full_send PUT "/api/v1/apps/${ar_off}/auto-restart" "$apex" "$session_cookie" '{"enabled":false}' 2>/dev/null)"
    grep -q ' 200' <<<"$(status_of "$ar_put")" && grep -qF '"auto_restart":false' <<<"$ar_put" \
        || fail "auto-restart: turning the setting off answered '$(status_of "$ar_put")': $(tail -1 <<<"$ar_put" | cut -c1-300)"

    ar_on_t0="$(ar_started "$pw_id")"
    ar_off_t0="$(ar_started "$ar_off")"
    [ -n "$ar_on_t0" ] && [ -n "$ar_off_t0" ] || fail "auto-restart: no StartedAt for the probewho containers ('$ar_on_t0', '$ar_off_t0')"
    [ -z "$(ar_audit "$pw_id")" ] || fail "auto-restart: probewho was restarted automatically before the test"
    caddy_probe POST /health "$pw_host" 502 >/dev/null 2>&1 || fail "auto-restart: could not set probewho /health to 502"
    caddy_probe POST /health "$ar_off_host" 502 >/dev/null 2>&1 || fail "auto-restart: could not set $ar_slug /health to 502"
    for _i in $(seq 1 200); do
        [ "$(ar_issue "$pw_id")" = raised ] && [ "$(ar_issue "$ar_off")" = raised ] && break
        sleep 1
    done
    [ "$(ar_issue "$pw_id")" = raised ] && [ "$(ar_issue "$ar_off")" = raised ] \
        || fail "auto-restart: both copies answering 502 were not flagged within 200s ($(ar_issue "$pw_id"), $(ar_issue "$ar_off"))"
    ar_raised="$(date +%s)"
    echo "cloud-assertions: both probewho copies answer 502 and are flagged app-unresponsive"

    # 4f-1. probewho is restarted once, not before the 5-minute window, and
    #       comes back answering 200 with the issue cleared, with nobody acting.
    ar_on_t1="$ar_on_t0"
    for _i in $(seq 1 480); do
        ar_on_t1="$(ar_started "$pw_id")"
        [ -n "$ar_on_t1" ] && [ "$ar_on_t1" != "$ar_on_t0" ] && break
        sleep 1
    done
    [ -n "$ar_on_t1" ] && [ "$ar_on_t1" != "$ar_on_t0" ] \
        || fail "auto-restart: probewho was not restarted within 480s of its issue being raised: $(ar_issue "$pw_id")"
    ar_dt="$(( $(date +%s) - ar_raised ))"
    [ "$ar_dt" -ge 280 ] || fail "auto-restart: probewho was restarted ${ar_dt}s after its issue was raised; the window is 5 minutes"
    for _i in $(seq 1 180); do
        [ "$(ar_issue "$pw_id")" = clear ] && break
        sleep 1
    done
    [ "$(ar_issue "$pw_id")" = clear ] || fail "auto-restart: app-unresponsive not cleared within 180s of the automatic restart: $(ar_issue "$pw_id")"
    grep -q ' 200' <<<"$(status_of "$(caddy_probe GET /health "$pw_host" 2>&1)")" \
        || fail "auto-restart: probewho does not answer 200 after the automatic restart"
    # The record lands when the restart ends, a beat after the route flip.
    for _i in $(seq 1 30); do
        [ "$(ar_audit "$pw_id" | wc -l)" -ge 1 ] && break
        sleep 1
    done
    [ "$(ar_audit "$pw_id" | wc -l)" -eq 1 ] \
        || fail "auto-restart: want exactly one successful app.restart.auto record for probewho, got: $(ar_audit "$pw_id" | tr '\n' ' ')"
    echo "cloud-assertions: probewho was restarted automatically ${ar_dt}s after its issue was raised, recovered, and the restart is in the audit log"

    # 4f-2. The copy with the setting off was left alone: same container start,
    #       still flagged, no record.
    [ "$(ar_started "$ar_off")" = "$ar_off_t0" ] || fail "auto-restart: $ar_slug was restarted with its setting off"
    [ "$(ar_issue "$ar_off")" = raised ] || fail "auto-restart: $ar_slug is no longer flagged: $(ar_issue "$ar_off")"
    [ -z "$(ar_audit "$ar_off")" ] || fail "auto-restart: $ar_slug has an app.restart.auto record with its setting off"
    echo "cloud-assertions: $ar_slug, with automatic restart off, was not restarted and stays flagged"
    # Leave it healthy for the steps below.
    caddy_probe POST /health "$ar_off_host" 200 >/dev/null 2>&1 || fail "auto-restart: could not set $ar_slug /health back to 200"
    for _i in $(seq 1 90); do
        [ "$(ar_issue "$ar_off")" = clear ] && break
        sleep 1
    done
    [ "$(ar_issue "$ar_off")" = clear ] || fail "auto-restart: $ar_slug was not cleared within 90s of answering 200"

    # 5. THE HOSTED CONFIRM STEP (os#469). Destructive admin writes sit behind a
    #    re-auth gate, and until now a hosted owner could not pass it: the portal
    #    signs them in and the box gives their PAM account a random password nobody
    #    has seen, so every elevation-class action was unreachable on a hosted box.
    #    The fix makes a second portal round-trip the proof. This drives it with a
    #    REAL assertion (the harness's second token) against the REAL handshake, and
    #    ends in a real elevation-class write — the only proof that matters.
    sso_token2="$(tr -d '\r\n' < "${CREDENTIALS_DIRECTORY:-/nonexistent}/moose.sso_token2" 2>/dev/null || true)"
    [ -n "$sso_token2" ] || fail "access: moose.sso_token2 credential missing (harness did not mint/deliver the second owner assertion)"

    new_user_body='{"display_name":"tester","password":"moose-cloud-lane-tester-pw"}'

    # 5a. The plain owner session is admin but NOT elevated, so the write is refused.
    #     This is the state a hosted box could never leave before #469.
    cu_status="$(status_of "$(full_send POST /api/v1/users "$apex" "$session_cookie" "$new_user_body" 2>/dev/null)")"
    grep -q ' 403' <<<"$cu_status" \
        || fail "access: create-user on a signed-in-but-unconfirmed owner session answered '$cu_status'; wanted 403 (the re-auth gate)"

    # 5b. The dashboard mints a one-time confirm challenge. It is what a cross-site
    #     page cannot supply: minting it takes an authenticated POST to the box's own
    #     API, so a drive-by navigation to the portal's open-box route cannot arm the
    #     window on the victim's box.
    ch_resp="$(full_send POST /api/v1/auth/elevate/challenge "$apex" "$session_cookie" '{}' 2>/dev/null)"
    grep -q ' 200' <<<"$(status_of "$ch_resp")" \
        || fail "access: mint confirm challenge answered '$(status_of "$ch_resp")'; wanted 200"
    challenge="$(json_str_of "$ch_resp" challenge)"
    [ -n "$challenge" ] || fail "access: confirm challenge response carried no challenge: $(tail -1 <<<"$ch_resp")"

    # 5c. The portal round-trip: a fresh assertion plus the return path the dashboard
    #     asked for, URL-encoded exactly as the portal forwards it. The box must land
    #     the owner back on the page they came from, with the spent challenge stripped
    #     out of the URL.
    cf_resp="$(full_get "/_moose/sso?token=${sso_token2}&return=%2Fsettings%2Fusers%3Fconfirm%3D${challenge}" "$apex" 2>/dev/null || true)"
    grep -q ' 303' <<<"$(status_of "$cf_resp")" \
        || fail "access: confirm landing answered '$(status_of "$cf_resp")'; wanted 303"
    cf_loc="$(grep -i '^Location:' <<<"$cf_resp" | head -1 | tr -d '\r' | awk '{print $2}')"
    [ "$cf_loc" = "/settings/users" ] \
        || fail "access: confirm landing sent the owner to '$cf_loc'; wanted /settings/users with the confirm stripped"
    confirm_cookie="$(cookie_val "$cf_resp" moose_session)"
    [ -n "$confirm_cookie" ] || fail "access: confirm landing minted no session cookie"

    # 5d. The same write now passes, and it really reached the host: the Linux
    #     account exists. A 200 alone would only prove the brain let it through.
    cu2_status="$(status_of "$(full_send POST /api/v1/users "$apex" "$confirm_cookie" "$new_user_body" 2>/dev/null)")"
    grep -q ' 200' <<<"$cu2_status" \
        || fail "access: create-user after the portal confirm answered '$cu2_status'; wanted 200 — the hosted owner still cannot pass the re-auth gate"
    id tester >/dev/null 2>&1 \
        || fail "access: create-user returned 200 but no PAM account 'tester' exists; the elevation-class write never reached the host"
    echo "cloud-assertions: hosted confirm step opened the elevation window through a real portal round-trip (create-user 403 before, 200 after, PAM account created)"

    # 5e. A return path naming another host must never be honoured: the landing hands
    #     out a live session, so an open redirect here would hand it to somebody
    #     else's page. The owner still signs in and still lands on their own front
    #     page. Driven with the third assertion — every token is single-use, and a
    #     rejected token would 401 before the redirect is ever built, which would
    #     prove nothing about the return path. The other refused shapes are covered
    #     per-shape by the brain's unit tests (internal/api # TestReturnTarget).
    sso_token3="$(tr -d '\r\n' < "${CREDENTIALS_DIRECTORY:-/nonexistent}/moose.sso_token3" 2>/dev/null || true)"
    [ -n "$sso_token3" ] || fail "access: moose.sso_token3 credential missing (harness did not mint/deliver the third owner assertion)"
    or_resp="$(full_get "/_moose/sso?token=${sso_token3}&return=%2F%2Fevil.example%2Fsteal" "$apex" 2>/dev/null || true)"
    grep -q ' 303' <<<"$(status_of "$or_resp")" \
        || fail "access: landing with an off-box return answered '$(status_of "$or_resp")'; wanted 303 (sign-in still works)"
    or_loc="$(grep -i '^Location:' <<<"$or_resp" | head -1 | tr -d '\r' | awk '{print $2}')"
    [ "$or_loc" = "/" ] \
        || fail "access: OPEN REDIRECT — an off-box return path became Location '$or_loc'; wanted the box's own front page"
    [ -n "$(cookie_val "$or_resp" moose_session)" ] \
        || fail "access: the off-box-return landing minted no session; sign-in must still succeed"
    echo "cloud-assertions: an off-box return path is refused and the owner lands on the box's own front page"

    # 6. APPS ARE OFF THE CONTROL-PLANE NETWORK (#608). whoami answered through
    #    Caddy above, owner-only and public. This checks the topology behind that:
    #    Caddy reaches the app by joining the app's own network, the app is on no
    #    network the brain, the socket proxy or Caddy's admin API is on, and the
    #    admin API listens on a unix socket only. Before #608 an app could reach
    #    docker-proxy:2375 (host root, THREAT_MODEL.md B2) and the unauthenticated
    #    moose-caddy:2019.
    app_net="moose-app-${inst_id}"

    # 6a. No app container is on moose-ingress, and Caddy is on the app network.
    on_ingress="$(docker network inspect moose-ingress --format '{{range .Containers}}{{.Name}}{{"\n"}}{{end}}' 2>/dev/null)"
    [ -n "$on_ingress" ] || fail "net: could not list the containers on moose-ingress"
    for c in $(docker ps --filter label=moose.managed=true --format '{{.Names}}'); do
        grep -qx "$c" <<<"$on_ingress" \
            && fail "net: APP ON THE CONTROL-PLANE NETWORK: $c is on moose-ingress (on it: $(tr '\n' ' ' <<<"$on_ingress"))"
    done
    caddy_on() { docker inspect moose-caddy --format '{{json .NetworkSettings.Networks}}' 2>/dev/null | grep -q "\"$1\""; }
    caddy_on "$app_net" || fail "net: caddy is not on the app network $app_net"
    echo "cloud-assertions: no app container is on moose-ingress; caddy is on $app_net"

    # 6b. From inside the app's own network namespace, nothing on the control
    #     plane answers: not by name, and not by its moose-ingress address. The
    #     probe joins whoami's netns (whoami is FROM scratch, no shell) and uses
    #     bash's /dev/tcp from the brain image, which is on the box already. Caddy's
    #     :80 is the positive control: it is the front door every app may use, and
    #     it shows the probe itself works.
    probe_img="$(docker inspect -f '{{.Config.Image}}' moose-brain)"
    ingress_ip() { docker inspect -f '{{with index .NetworkSettings.Networks "moose-ingress"}}{{.IPAddress}}{{end}}' "$1" 2>/dev/null; }
    reach() { # HOST PORT -> 0 when a TCP connect from the app's netns succeeds
        docker run --rm --network "container:${cname}" --entrypoint bash "$probe_img" \
            -c "timeout 3 bash -c '</dev/tcp/$1/$2'" >/dev/null 2>&1
    }
    reach moose-caddy 80 || fail "net: the probe in ${cname}'s netns cannot reach moose-caddy:80, so its negative results below would prove nothing"
    for target in moose-caddy:2019 docker-proxy:2375 moose-brain:8080 \
        "$(ingress_ip moose-caddy):2019" "$(ingress_ip moose-docker-proxy):2375" "$(ingress_ip moose-brain):8080"; do
        case "$target" in :*) fail "net: no moose-ingress address for the target behind '$target'" ;; esac
        reach "${target%:*}" "${target##*:}" \
            && fail "net: CONTROL PLANE REACHABLE FROM AN APP: ${cname} connected to $target"
    done
    echo "cloud-assertions: from inside the app, moose-caddy:2019, docker-proxy:2375 and moose-brain:8080 refuse, by name and by moose-ingress address; caddy :80 answers"

    # 6c. The admin API is a unix socket in a dir owned by Caddy's remapped root,
    #     mode 0700, and the brain drives Caddy through it (the routes above prove
    #     that). Caddy itself no longer listens on :2019 at all.
    sock_dir="$(dirname "$CADDY_ADMIN_SOCK")"
    [ "$(stat -c '%a %u' "$sock_dir" 2>/dev/null)" = "700 ${remap_base}" ] \
        || fail "net: $sock_dir is '$(stat -c '%a %u:%g' "$sock_dir" 2>&1)', want mode 700 owned by the remap base ${remap_base}"
    grep -q '"unix//run/moose-caddy/admin.sock"' <<<"$(caddy_admin_get /config/admin 2>&1)" \
        || fail "net: Caddy's admin API does not answer on $CADDY_ADMIN_SOCK: $(caddy_admin_get /config/admin 2>&1 | head -3 | tr '\r\n' '  ')"
    docker exec moose-caddy wget -qO- -T 3 http://127.0.0.1:2019/config/ >/dev/null 2>&1 \
        && fail "net: Caddy still serves its admin API on TCP :2019"
    docker logs moose-brain 2>&1 | grep -F 'caddy admin' | grep -qF "unix://${CADDY_ADMIN_SOCK}" \
        || fail "net: the brain did not pick the admin socket from the staged caddy.json: $(docker logs moose-brain 2>&1 | grep -F 'caddy admin' | tail -1)"
    echo "cloud-assertions: Caddy's admin API is on $CADDY_ADMIN_SOCK only (dir 700, owner ${remap_base}); no TCP :2019"

    # 6d. A Caddy RECREATE drops its networks (a restart does not). The brain
    #     must put Caddy back on every running app's network within one health
    #     tick (60s), without running compose itself. The recreate here is the
    #     same compose run host-agent's updater does, on the same project.
    cp_project="$(docker inspect -f '{{index .Config.Labels "com.docker.compose.project"}}' moose-caddy)"
    caddy_img="$(docker inspect -f '{{.Config.Image}}' moose-caddy)"
    old_caddy="$(docker inspect -f '{{.Id}}' moose-caddy)"
    # For 6d-1: what must not change across the recreate and the brain's
    # restore. The brain is not restarted, and no app is restarted (#598):
    # a restart, automatic or not, gives the container a new start time.
    rs_brain0="$(docker inspect -f '{{.State.StartedAt}}' moose-brain)"
    rs_whoami0="$(docker inspect -f '{{.State.StartedAt}}' "$cname")"
    rs_pw0="$(ar_started "$pw_id")"
    # Read the whole log first, then count: grep -q on a live pipe would cut
    # docker logs short, which pipefail reads as a failure.
    brain_log_count() { local l; l="$(docker logs moose-brain 2>&1)"; grep -cF "$1" <<<"$l"; }
    rs_lost0="$(brain_log_count "caddy: lost the brain's config")"
    rs_done0="$(brain_log_count 'caddy: config written again')"
    [ -n "$rs_brain0" ] && [ -n "$rs_whoami0" ] && [ -n "$rs_pw0" ] \
        || fail "restore: no StartedAt for the brain, whoami or probewho ('$rs_brain0', '$rs_whoami0', '$rs_pw0')"
    # A stopped app, so the restore of a splash is proved too. The brain
    # route goes through Caddy, which is still whole here.
    st_resp="$(full_send POST "/api/v1/apps/${ar_off}/stop" "$apex" "$session_cookie" '{}' 2>/dev/null)"
    grep -qE ' 20[02]' <<<"$(status_of "$st_resp")" || fail "restore: stop $ar_slug answered '$(status_of "$st_resp")'"
    for _i in $(seq 1 60); do
        grep -qF 'is stopped.' <<<"$(full_get / "$ar_off_host" 2>/dev/null)" && break
        sleep 1
    done
    grep -qF 'is stopped.' <<<"$(full_get / "$ar_off_host" 2>/dev/null)" \
        || fail "restore: $ar_slug does not show its stopped splash before the recreate: $(status_of "$(full_get / "$ar_off_host" 2>/dev/null)")"
    rc_out="$(cd /var/lib/moose/control-plane && MOOSE_CADDY_IMAGE="$caddy_img" docker compose -f compose.yml -p "$cp_project" up -d --force-recreate --no-deps caddy 2>&1)" \
        || fail "net: recreating caddy failed: $rc_out"
    [ "$(docker inspect -f '{{.Id}}' moose-caddy)" != "$old_caddy" ] || fail "net: caddy was not recreated (same container id)"
    back=""
    for _i in $(seq 1 90); do
        caddy_on "$app_net" && { back=1; break; }
        sleep 1
    done
    [ -n "$back" ] || fail "net: caddy was not back on $app_net within 90s of a recreate (one health tick is 60s)"
    echo "cloud-assertions: after a caddy recreate, the brain put caddy back on $app_net within ${_i}s"

    # 6d-1. THE BRAIN WRITES CADDY'S CONFIG AGAIN, WITH NO RESTART (#613). The
    #       recreated Caddy started from the staged caddy.json: no app route,
    #       no dashboard route, no probe server and no TLS policy. On the
    #       health tick that put Caddy back on the app network, the brain sees
    #       that its mark is gone and writes all of it again. So within one
    #       more tick at most: whoami answers through :80, the stopped app
    #       shows its splash, the dashboard answers at the apex, :443 is bound
    #       again, and the probe socket reaches whoami and probewho. The brain
    #       was not restarted, and no app was restarted or flagged.
    for _i in $(seq 1 90); do
        [ "$(brain_log_count "caddy: lost the brain's config")" -gt "$rs_lost0" ] && break
        sleep 1
    done
    [ "$(brain_log_count "caddy: lost the brain's config")" -gt "$rs_lost0" ] \
        || fail "restore: the brain did not see that the recreated caddy lost its config"
    rs_ok=""
    for _i in $(seq 1 90); do
        rs_who="$(full_get / "$app_host" 2>/dev/null || true)"
        if grep -q ' 200' <<<"$(status_of "$rs_who")" && grep -qi 'Hostname:' <<<"$rs_who"; then rs_ok=1; break; fi
        sleep 1
    done
    [ -n "$rs_ok" ] || fail "restore: whoami does not answer through the recreated caddy with no brain restart: status='$(status_of "$rs_who")'"
    for _i in $(seq 1 30); do
        [ "$(brain_log_count 'caddy: config written again')" -gt "$rs_done0" ] && break
        sleep 1
    done
    [ "$(brain_log_count 'caddy: config written again')" -gt "$rs_done0" ] \
        || fail "restore: the brain did not log that it wrote the config again: $(docker logs moose-brain 2>&1 | grep -F 'caddy restore' | tail -3)"
    grep -qF 'is stopped.' <<<"$(full_get / "$ar_off_host" 2>/dev/null)" \
        || fail "restore: $ar_slug lost its stopped splash: $(status_of "$(full_get / "$ar_off_host" 2>/dev/null)")"
    grep -q ' 200' <<<"$(status_of "$(full_get /api/v1/health "$apex" "$session_cookie" 2>/dev/null)")" \
        || fail "restore: the dashboard route is not back: /api/v1/health at the apex answered '$(status_of "$(full_get /api/v1/health "$apex" "$session_cookie" 2>/dev/null)")'"
    timeout 3 bash -c 'exec 3<>/dev/tcp/127.0.0.1/443' 2>/dev/null \
        || fail "restore: :443 is not bound again after the restore (the TLS policy is not back)"
    [ "$(caddy_admin_get /config/apps/http/servers/moose/listen 2>&1 | tail -1 | tr -d '\r')" = '[":80",":443"]' ] \
        || fail "restore: the moose server listens on '$(caddy_admin_get /config/apps/http/servers/moose/listen 2>&1 | tail -1)', want :80 and :443"
    grep -qF "\"*.${box_id}.onmoose.io\"" <<<"$(caddy_admin_get /config/apps/tls/certificates/automate 2>&1)" \
        || fail "restore: the wildcard is not in Caddy's automate list again: $(caddy_admin_get /config/apps/tls/certificates/automate 2>&1 | tail -1 | cut -c1-300)"
    grep -qi 'Hostname:' <<<"$(caddy_probe GET / "$app_host" 2>&1)" \
        || fail "restore: the probe socket does not reach whoami: $(caddy_probe GET / "$app_host" 2>&1 | head -1)"
    grep -q ' 200' <<<"$(status_of "$(caddy_probe GET /health "$pw_host" 2>&1)")" \
        || fail "restore: the probe socket does not reach probewho: $(caddy_probe GET /health "$pw_host" 2>&1 | head -1)"
    grep -qi '^X-Moose-Probe: splash' <<<"$(caddy_probe GET / "$ar_off_host" 2>&1)" \
        || fail "restore: the probe copy of $ar_slug is not its marked splash: $(caddy_probe GET / "$ar_off_host" 2>&1 | head -3 | tr '\r\n' '  ')"
    [ "$(docker inspect -f '{{.State.StartedAt}}' moose-brain)" = "$rs_brain0" ] \
        || fail "restore: the brain was restarted; the point is that it is not"
    # Give the probe one more tick on the restored routes before reading the
    # issues, so a wrong route would have had its chance to fail.
    sleep 65
    [ "$(docker inspect -f '{{.State.StartedAt}}' "$cname")" = "$rs_whoami0" ] || fail "restore: whoami was restarted"
    [ "$(ar_started "$pw_id")" = "$rs_pw0" ] || fail "restore: probewho was restarted"
    for rs_id in "$inst_id" "$pw_id"; do
        [ "$(ar_issue "$rs_id")" = clear ] || fail "restore: $rs_id is flagged app-unresponsive after the restore: $(ar_issue "$rs_id")"
    done
    echo "cloud-assertions: after a caddy recreate, the brain wrote its config again with no restart: app route, splash, dashboard, TLS and probe copies are back, and no app was restarted or flagged"

    # 6e. The updater starts the brain last, after any Caddy recreate. Restart
    #     the brain the same way and check the app answers through the
    #     recreated Caddy: the admin socket a new Caddy made is one the brain
    #     can use, and the startup writes every route again.
    #     Since #613 Caddy still holds the routes the brain wrote back in
    #     6d-1, so whoami answers before the new brain is done starting. Wait
    #     for the end of its startup (the dashboard route is its last Caddy
    #     write) first: its compose up on the control-plane project must be
    #     over before 6g runs compose on the same project.
    rr_dash0="$(brain_log_count 'caddy: dashboard route installed')"
    docker restart moose-brain >/dev/null || fail "net: could not restart the brain"
    for _i in $(seq 1 120); do
        [ "$(brain_log_count 'caddy: dashboard route installed')" -gt "$rr_dash0" ] && break
        sleep 1
    done
    [ "$(brain_log_count 'caddy: dashboard route installed')" -gt "$rr_dash0" ] \
        || fail "net: the restarted brain did not finish its startup within 120s"
    rr_resp=""
    for _i in $(seq 1 120); do
        rr_resp="$(full_get / "$app_host" 2>/dev/null || true)"
        grep -q ' 200' <<<"$(status_of "$rr_resp")" && grep -qi 'Hostname:' <<<"$rr_resp" && break
        sleep 1
    done
    grep -qi 'Hostname:' <<<"$rr_resp" \
        || fail "net: whoami did not answer through the recreated caddy after a brain restart: status='$(status_of "$rr_resp")'"
    echo "cloud-assertions: whoami answers through the recreated caddy"
    # The restart wrote the probe server and every copy again (#610). Each
    # copy is written just after its app route, so give it a moment.
    for _i in $(seq 1 15); do
        grep -qi 'Hostname:' <<<"$(caddy_probe GET / "$app_host" 2>&1)" && break
        sleep 1
    done
    grep -qi 'Hostname:' <<<"$(caddy_probe GET / "$app_host" 2>&1)" \
        || fail "probe: after the brain restart the probe socket does not reach whoami: $(caddy_probe GET / "$app_host" 2>&1 | head -1)"
    echo "cloud-assertions: after the brain restart the probe socket reaches whoami again"

    # 6g. A BOX MADE BEFORE #608 MOVES ITSELF TO THE SOCKET (#612). Such a box
    #     kept the staged files it got at first boot: caddy.json with the admin
    #     API on TCP 0.0.0.0:2019 and a compose.yml with no bind for caddy/.
    #     Put this box in that state, with Caddy really running on TCP, then
    #     restart the brain twice: once with the socket made to fail, where the
    #     brain must put the files back and stay on TCP, and once normally,
    #     where it must move the box to the socket.
    cp_dir=/var/lib/moose/control-plane
    caddy_tcp_ok() { docker exec moose-caddy wget -qO- -T 3 http://127.0.0.1:2019/config/ >/dev/null 2>&1; }
    whoami_answers() { # LABEL
        local resp="" _i
        for _i in $(seq 1 120); do
            resp="$(full_get / "$app_host" 2>/dev/null || true)"
            grep -q ' 200' <<<"$(status_of "$resp")" && grep -qi 'Hostname:' <<<"$resp" && return 0
            sleep 1
        done
        fail "migrate: whoami did not answer through caddy $1: status='$(status_of "$resp")'"
    }
    sed -i 's#"listen": "unix//run/moose-caddy/admin.sock"#"listen": "0.0.0.0:2019"#' "$cp_dir/caddy.json"
    sed -i '\#^ *- \./caddy:/run/moose-caddy$#d' "$cp_dir/compose.yml"
    grep -q '"listen": "0.0.0.0:2019"' "$cp_dir/caddy.json" || fail "migrate: could not stage the pre-#608 caddy.json: $(grep -F listen "$cp_dir/caddy.json")"
    grep -qF './caddy:/run/moose-caddy' "$cp_dir/compose.yml" && fail "migrate: could not stage the pre-#608 compose.yml"
    pre_out="$(cd "$cp_dir" && MOOSE_CADDY_IMAGE="$caddy_img" docker compose -f compose.yml -p "$cp_project" up -d --no-deps caddy 2>&1)" \
        || fail "migrate: bringing caddy up on the pre-#608 files failed: $pre_out"
    for _i in $(seq 1 30); do caddy_tcp_ok && break; sleep 1; done
    caddy_tcp_ok || fail "migrate: caddy on the pre-#608 files does not answer on TCP :2019"
    echo "cloud-assertions: migrate: caddy runs on the pre-#608 files, admin API on TCP :2019"

    # 6g-1. The socket fails. A non-empty dir owned by host root where the
    #       socket goes: Caddy's remapped root cannot remove it, so Caddy's admin
    #       API cannot start on the socket. The brain sets the owner of caddy/
    #       itself, so a wrong owner on the dir would not do.
    rm -f "$cp_dir/caddy/admin.sock"
    mkdir -p "$cp_dir/caddy/admin.sock/blocker"
    docker restart moose-brain >/dev/null || fail "migrate: could not restart the brain"
    wait_brain_log 'caddy admin: could not move to the unix socket' 180 \
        || fail "migrate: the brain did not report a failed move with the socket blocked: $(docker logs moose-brain 2>&1 | grep -F 'caddy admin' | tail -3)"
    # This error comes only after the files were written and Caddy recreated on
    # them, so the move got as far as the socket and failed there.
    # No grep -q: it would exit at the first match, docker logs would get
    # SIGPIPE, and pipefail would read that as no match.
    docker logs moose-brain 2>&1 | grep -F 'caddy admin socket did not come up' >/dev/null \
        || fail "migrate: the move failed before it reached the socket: $(docker logs moose-brain 2>&1 | grep -F 'could not move' | tail -1)"
    grep -q '"listen": "0.0.0.0:2019"' "$cp_dir/caddy.json" || fail "migrate: caddy.json was not put back after the failed move: $(grep -F listen "$cp_dir/caddy.json")"
    grep -qF './caddy:/run/moose-caddy' "$cp_dir/compose.yml" && fail "migrate: compose.yml was not put back after the failed move"
    whoami_answers "after the failed move"
    caddy_tcp_ok || fail "migrate: after the failed move caddy does not answer on TCP :2019"
    reach moose-caddy 2019 || fail "migrate: after the failed move the box should still be on TCP, but moose-caddy:2019 refuses from ${cname}"
    echo "cloud-assertions: migrate: with the socket blocked the brain put the files back; the box stays on TCP and whoami answers"

    # 6g-2. The move. caddy/ removed as well, as on a box whose host-agent
    #       predates #608: the brain must make it, for the remap base.
    rm -rf "$cp_dir/caddy"
    docker restart moose-brain >/dev/null || fail "migrate: could not restart the brain"
    wait_brain_log 'caddy admin: moved to the unix socket' 180 \
        || fail "migrate: the brain did not move the box to the socket: $(docker logs moose-brain 2>&1 | grep -F 'caddy admin' | tail -3)"
    grep -q '"listen": "unix//run/moose-caddy/admin.sock"' "$cp_dir/caddy.json" || fail "migrate: caddy.json does not name the socket: $(grep -F listen "$cp_dir/caddy.json")"
    grep -qF -- '- ./caddy:/run/moose-caddy' "$cp_dir/compose.yml" || fail "migrate: compose.yml does not bind caddy/"
    grep -q '"listen": "0.0.0.0:2019"' "$cp_dir/caddy.json.tcp-admin" || fail "migrate: no copy of the TCP caddy.json was kept"
    [ "$(stat -c '%a %u' "$cp_dir/caddy" 2>/dev/null)" = "700 ${remap_base}" ] \
        || fail "migrate: $cp_dir/caddy is '$(stat -c '%a %u:%g' "$cp_dir/caddy" 2>&1)', want mode 700 owned by the remap base ${remap_base}"
    grep -q '"unix//run/moose-caddy/admin.sock"' <<<"$(caddy_admin_get /config/admin 2>&1)" \
        || fail "migrate: Caddy's admin API does not answer on $CADDY_ADMIN_SOCK: $(caddy_admin_get /config/admin 2>&1 | head -3 | tr '\r\n' '  ')"
    caddy_tcp_ok && fail "migrate: Caddy still serves its admin API on TCP :2019 after the move"
    whoami_answers "after the move"
    reach moose-caddy 80 || fail "migrate: the probe in ${cname}'s netns cannot reach moose-caddy:80 after the move"
    reach moose-caddy 2019 && fail "migrate: ADMIN API REACHABLE FROM AN APP after the move: ${cname} connected to moose-caddy:2019"
    # A moved box gets the probe server too, from the same brain start (#610).
    for _i in $(seq 1 15); do
        grep -q ' 200' <<<"$(status_of "$(caddy_probe GET /health "$pw_host" 2>&1)")" && break
        sleep 1
    done
    grep -q ' 200' <<<"$(status_of "$(caddy_probe GET /health "$pw_host" 2>&1)")" \
        || fail "migrate: after the move the probe socket does not reach probewho: $(caddy_probe GET /health "$pw_host" 2>&1 | head -1)"
    echo "cloud-assertions: migrate: the brain moved a pre-#608 box to the socket: no TCP :2019, admin API on the socket, whoami answers, moose-caddy:2019 refuses from inside the app"

    # 6f. Uninstall removes the app network cleanly: the brain takes Caddy off it
    #     first, or Docker refuses to remove a network a container is still on.
    #     The owner session survives the brain restart (sessions are in SQLite).
    un_status="$(status_of "$(full_send DELETE "/api/v1/apps/${inst_id}" "$apex" "$session_cookie" '{}' 2>/dev/null)")"
    grep -q ' 202' <<<"$un_status" || fail "net: uninstall whoami answered '$un_status'; wanted 202"
    gone=""
    for _i in $(seq 1 90); do
        docker network inspect "$app_net" >/dev/null 2>&1 || { gone=1; break; }
        sleep 1
    done
    [ -n "$gone" ] || fail "net: $app_net still exists 90s after uninstall (on it: $(docker network inspect "$app_net" --format '{{range .Containers}}{{.Name}} {{end}}' 2>&1))"
    caddy_on "$app_net" && fail "net: caddy is still attached to the removed $app_net"
    echo "cloud-assertions: uninstall removed $app_net, with caddy taken off it first"

    echo "cloud-assertions: hosted per-app access modes verified end-to-end (restricted gate + owner proxy-through, WebSockets through the gate, the terminal-app flags, public reachability, per-cookie strip in both modes), folder apps write to the host on both sources, and apps are off the control-plane network (#608)"
    ;;
ssh)
    # SSH end-to-end on a booted hosted box (#467). #464 built the whole path from
    # the brain's API down to the rendered sshd config, but every proof of it stopped
    # at a rendered string: no test had ever watched :22 open, watched a real sshd
    # accept a key and refuse a password, or watched the port close again. That is
    # what this scenario is for, and it is the acceptance condition #463 left unmet.
    #
    # Everything happens inside the guest. The box makes its own keypair with
    # ssh-keygen and connects to itself, so the air gap costs nothing. The owner
    # session comes from the same signed test-portal credential the access boot uses.
    [ -f "$SEED" ] || fail "ssh mode but $SEED absent (seed materializer did not run?)"
    box_id="$(json_str "$SEED" box_id)"
    [ -n "$box_id" ] || fail "ssh mode: could not read box_id from $SEED"
    apex="${box_id}.onmoose.io"

    DROPIN=/etc/ssh/sshd_config.d/moose-allowed.conf
    KEYSDIR=/etc/ssh/moose-authorized-keys
    # The hosted owner's prompt-free sudo rule (#602). It exists only while the
    # owner has SSH on.
    SUDOERS=/etc/sudoers.d/moose-owner

    # A TCP connect to :22, as the answer to "is the port open". /dev/tcp fails on a
    # closed port, which is exactly the signal — no ss/netstat parsing.
    port22_open() { (exec 3<>/dev/tcp/127.0.0.1/22) 2>/dev/null; }
    unit_active() { [ "$(systemctl is-active ssh.service 2>/dev/null)" = active ]; }
    # The daemon's run state and the port change a beat after the API returns (the
    # brain calls host-agent, which runs systemctl), so poll rather than sample.
    wait_port22() { # want=open|closed
        local want="$1" _i
        for _i in $(seq 1 30); do
            if [ "$want" = open ]; then port22_open && return 0
            else port22_open || return 0; fi
            sleep 1
        done
        return 1
    }

    # --- 1. at boot: nothing listening, nothing enabled.
    # On hosted the daemon IS the port control — no moose firewall, and the provider
    # attaches none — so a box that boots with sshd running has no control over :22
    # at all. Debian's openssh-server postinst enables ssh.service on install, so
    # this is a live check on the image's own wiring (dev/cloud/mkosi.postinst.chroot
    # undoes it), not a restatement of a config file.
    unit_active && fail "ssh: ssh.service is active at boot — the image enabled sshd; on hosted that leaves :22 open for the life of the box"
    port22_open && fail "ssh: :22 answers at boot with no account enabled"
    [ -f "$DROPIN" ] && fail "ssh: $DROPIN exists at boot — nothing should be rendered before an account opts in"
    [ -e "$SUDOERS" ] && fail "ssh: $SUDOERS exists at boot, before any account turned SSH on"

    # Host keys are this box's own, not the image's. Debian's postinst generates
    # them at IMAGE BUILD time, so every box provisioned from one image would share
    # them and any holder of the published image could impersonate a box to its
    # owner's ssh client. The build deletes them and moose-sshd-keygen.service
    # makes per-box ones at boot.
    #
    # Their presence is not the question — they have to be here, because host-agent
    # validates the rendered config with `sshd -t` before it ever starts the daemon
    # and that needs keys. The question is WHEN they were written. A key this box
    # generated has an mtime at or after this boot; a key baked into the image
    # carries the build's timestamp, hours or days earlier. The 300s slack absorbs
    # clock jitter and still separates the two cases by a wide margin.
    hostkey=/etc/ssh/ssh_host_ed25519_key
    [ -f "$hostkey" ] \
        || fail "ssh: no host keys at boot — moose-sshd-keygen.service did not run, so the first enable will fail 'sshd -t' with 'no hostkeys available'"
    btime="$(awk '/^btime /{print $2}' /proc/stat)"
    kmtime="$(stat -c %Y "$hostkey" 2>/dev/null || echo 0)"
    [ -n "$btime" ] && [ "$kmtime" -ge "$((btime - 300))" ] \
        || fail "ssh: HOST KEY WAS BAKED INTO THE IMAGE — written $((btime - kmtime))s before this boot, so every box from this image shares it"
    echo "cloud-assertions: :22 closed and ssh.service inactive at boot, nothing rendered, host keys generated by this box"

    # --- 2. owner session, then elevation.
    # Every SSH write is elevation-class (it changes who can get a shell on the box),
    # so the session has to pass the re-auth gate. Elevation re-verifies the account's
    # password through PAM, and a hosted owner's password is generated by the SSO
    # auto-create and thrown away — nobody, including this harness, knows it. So set
    # one here as host root, which is the only side that can. This is harness setup,
    # not a product path: the box is ours and PAM is the source of truth
    # (AUTH.md # Identity primitive), so chpasswd is the same write the brain would
    # make through host-agent. A real hosted owner has no way past this gate at all
    # today; that is #469, not something this scenario can fix.
    # The SSO landing runs first: it is what creates the owner's PAM account, so
    # there is nothing to set a password on before it. Driven ONCE — the jti is
    # single-use, so a retry replays and 401s.
    sso_token="$(tr -d '\r\n' < "${CREDENTIALS_DIRECTORY:-/nonexistent}/moose.sso_token" 2>/dev/null || true)"
    [ -n "$sso_token" ] || fail "ssh: moose.sso_token credential missing (harness did not mint/deliver the owner assertion)"
    sso_resp="$(full_get "/_moose/sso?token=${sso_token}" "$apex" 2>/dev/null || true)"
    grep -q ' 303' <<<"$(status_of "$sso_resp")" \
        || fail "ssh: SSO landing did not 303 to the dashboard: status='$(status_of "$sso_resp")'"
    owner_cookie="$(cookie_val "$sso_resp" moose_session)"
    [ -n "$owner_cookie" ] || fail "ssh: no moose_session cookie from the SSO landing"

    owner=owner
    OWNER_PW='moose-cloud-lane-owner-pw'
    id "$owner" >/dev/null 2>&1 \
        || fail "ssh: the SSO landing did not create the PAM account '$owner' (mkassertion's -email local-part)"
    printf '%s:%s\n' "$owner" "$OWNER_PW" | chpasswd || fail "ssh: could not set a known password for '$owner'"

    # Every SSH write below re-elevates first. The window is five minutes
    # (USERS_AND_GROUPS.md # Elevation in the UI) and this scenario drives three
    # sshd reloads, three real ssh connections and a user create + delete, each
    # waiting on a systemctl round-trip through host-agent — under CI's TCG-only
    # QEMU that can outlast the window, and an expired one fails as a 403 that says
    # nothing about SSH. Re-elevating is one PAM verify and removes the flake.
    elevate() { # HOST COOKIE PASSWORD -> 0 when the session is elevated
        local r
        r="$(full_send POST /api/v1/auth/elevate "$1" "$2" "{\"password\":\"$3\"}" 2>/dev/null)"
        grep -q ' 200' <<<"$(status_of "$r")"
    }
    elevate "$apex" "$owner_cookie" "$OWNER_PW" \
        || fail "ssh: elevate as the owner failed (PAM did not accept the password we just set?)"
    echo "cloud-assertions: owner session established and elevated"

    # --- 3. turning SSH on with no key is refused.
    # The key is the MANDATORY factor on hosted (DECISIONS.md 2026-09-09): a
    # household password on a port the open internet can reach is not a credential,
    # and sshd knows nothing of the login throttling the brain applies to that same
    # password. Enforced server-side, not only in the dashboard.
    elevate "$apex" "$owner_cookie" "$OWNER_PW" || fail "ssh: re-elevate before the key-less enable failed"
    # PUT /me/ssh takes the whole state, keys included (#501), so an empty key
    # list is sent on purpose: a body with no "keys" is refused for being
    # malformed, which would pass this check for the wrong reason.
    nokey="$(full_send PUT /api/v1/me/ssh "$apex" "$owner_cookie" '{"enabled":true,"keys":[]}' 2>/dev/null)"
    grep -q ' 422' <<<"$(status_of "$nokey")" \
        || fail "ssh: enabling SSH with no key was not refused: status='$(status_of "$nokey")' (want 422 — the key is mandatory on hosted)"
    port22_open && fail "ssh: :22 opened after a refused enable"
    echo "cloud-assertions: enabling SSH with no key refused (422), :22 still closed"

    # --- 4. add a key and turn SSH on, in one save.
    KEYFILE=/run/moose-ssh-lane  # /run, because the OS slot is read-only (BUILD.md # 1b)
    rm -f "$KEYFILE" "${KEYFILE}.pub"
    ssh-keygen -t ed25519 -N '' -C 'moose-cloud-lane' -f "$KEYFILE" >/dev/null 2>&1 \
        || fail "ssh: ssh-keygen failed (is openssh-client in the image?)"
    pubkey="$(tr -d '\n' < "${KEYFILE}.pub")"
    elevate "$apex" "$owner_cookie" "$OWNER_PW" || fail "ssh: re-elevate before turning SSH on failed"
    on="$(full_send PUT /api/v1/me/ssh "$apex" "$owner_cookie" \
        "{\"enabled\":true,\"keys\":[{\"public_key\":\"${pubkey}\",\"label\":\"cloud lane\"}]}" 2>/dev/null)"
    grep -q ' 200' <<<"$(status_of "$on")" \
        || fail "ssh: turning SSH on with a new key failed: status='$(status_of "$on")'"
    # The answer is the whole state; its one key is the one just added. Later
    # saves keep it by this id.
    key_id="$(json_str_of "$on" id)"
    [ -n "$key_id" ] || fail "ssh: could not read the new key's id out of the save response"
    wait_port22 open || fail "ssh: :22 never opened after the account was enabled"
    unit_active || fail "ssh: ssh.service is not active after the account was enabled"
    [ -f "$DROPIN" ] || fail "ssh: $DROPIN was not rendered after the account was enabled"
    grep -qE "^AllowUsers .*\b${owner}\b" "$DROPIN" \
        || fail "ssh: rendered drop-in does not name '$owner' in AllowUsers: $(cat "$DROPIN")"
    grep -qE "^Match User ${owner}\$" "$DROPIN" \
        || fail "ssh: rendered drop-in has no Match block for '$owner': $(cat "$DROPIN")"
    [ -f "${KEYSDIR}/${owner}" ] || fail "ssh: managed key file ${KEYSDIR}/${owner} was not written"
    echo "cloud-assertions: SSH on — ssh.service active, :22 listening, drop-in names $owner"

    # --- 5. a real connection: the key gets in, a password alone does not.
    # This is the step that makes the whole scenario worth booting a VM for. Up to
    # here everything is a rendered string; from here a real sshd decides.
    SSH_OPTS="-o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=10 -o BatchMode=yes"
    # Poll: sshd was just started/reloaded and may not have finished binding.
    conn=""
    for _i in $(seq 1 30); do
        conn="$(ssh $SSH_OPTS -i "$KEYFILE" "${owner}@127.0.0.1" 'echo MOOSE_SSH_OK' 2>&1)"
        grep -q MOOSE_SSH_OK <<<"$conn" && break
        sleep 1
    done
    grep -q MOOSE_SSH_OK <<<"$conn" \
        || fail "ssh: key-based login as '$owner' failed: $conn"
    echo "cloud-assertions: real ssh login with the key succeeded, on host keys this box generated itself"

    # Password alone must not be a way in. Ask sshd directly rather than trying to
    # type a password without a terminal: a client that offers no key gets back the
    # server's list of methods that may continue, and with AuthenticationMethods
    # publickey that list is `publickey` — sshd saying, on the wire, that no password
    # is accepted here. The connection must also actually fail.
    # Normalise line endings before matching. The methods list is read out of ssh's
    # -v output, and matching it is where this assertion has actually gone wrong
    # before: an anchored pattern failed against a line that printed identically.
    # Match on what the line says, not on where it ends.
    pw_out="$(ssh $SSH_OPTS -v -o PubkeyAuthentication=no -o PreferredAuthentications=password \
        "${owner}@127.0.0.1" 'echo MOOSE_SSH_PW' 2>&1 | tr -d '\r')"
    grep -q MOOSE_SSH_PW <<<"$pw_out" \
        && fail "ssh: PASSWORD-ONLY LOGIN SUCCEEDED — the key is supposed to be the mandatory factor on hosted: $pw_out"
    pw_methods="$(grep -i 'Authentications that can continue' <<<"$pw_out" | tail -1)"
    [ -n "$pw_methods" ] \
        || fail "ssh: sshd never sent a methods list on the password-only attempt; cannot tell what it would accept: $pw_out"
    # The property, stated directly: password is not among the ways in. Asserting
    # the absence is what "a password alone does not get in" means — a list that
    # merely contains publickey would still be satisfied by publickey,password.
    grep -qi 'password' <<<"$pw_methods" \
        && fail "ssh: PASSWORD IS AN ACCEPTED METHOD — sshd offers '$pw_methods'; on hosted the key is the mandatory factor, not one of two doors"
    grep -qi 'publickey' <<<"$pw_methods" \
        || fail "ssh: sshd does not offer publickey either: '$pw_methods'"
    echo "cloud-assertions: password-only login refused — sshd offers '${pw_methods#*continue: }' and nothing else"

    # --- 5b. the owner can use sudo over SSH with no password (#602).
    # The portal sign-in gives the owner a random password nobody knows, so a
    # sudo prompt would be a dead end on the one account the rescue path is
    # for. The harness set a password above only to pass the dashboard's
    # re-auth; NOPASSWD must not need it, and `sudo -n` fails rather than
    # prompts, so a success here means the rule did the work.
    [ -f "$SUDOERS" ] || fail "ssh: the owner turned SSH on but $SUDOERS was not written"
    [ "$(stat -c '%u %a' "$SUDOERS")" = "0 440" ] \
        || fail "ssh: $SUDOERS is $(stat -c '%u %a' "$SUDOERS"), want root-owned 440 (sudo refuses a file anyone can write)"
    grep -qx "${owner} ALL=(ALL) NOPASSWD: ALL" "$SUDOERS" \
        || fail "ssh: $SUDOERS does not hold the owner's rule: $(cat "$SUDOERS")"
    visudo -c >/dev/null 2>&1 || fail "ssh: the box's sudo config does not pass visudo -c with the owner's rule in it: $(visudo -c 2>&1 | tail -3)"
    sudo_out="$(ssh $SSH_OPTS -i "$KEYFILE" "${owner}@127.0.0.1" 'sudo -n true && echo MOOSE_SUDO_OK' 2>&1)"
    grep -q MOOSE_SUDO_OK <<<"$sudo_out" \
        || fail "ssh: the owner could not run sudo without a password over SSH: $sudo_out"
    echo "cloud-assertions: the owner, with SSH on, runs sudo over SSH with no password ($SUDOERS is root 440 and passes visudo)"

    # --- 6. the optional second factor makes the key alone insufficient.
    # The optional factor is a second lock, never a second door: AuthenticationMethods
    # becomes publickey,password, so sshd demands BOTH and neither alone gets in
    # (AUTH.md # Device access). The proof is the same key that just worked no longer
    # working, and sshd asking for a password after accepting it.
    elevate "$apex" "$owner_cookie" "$OWNER_PW" || fail "ssh: re-elevate before the second-factor toggle failed"
    both="$(full_send PUT /api/v1/me/ssh "$apex" "$owner_cookie" \
        "{\"enabled\":true,\"require_password\":true,\"keys\":[{\"id\":\"${key_id}\"}]}" 2>/dev/null)"
    grep -q ' 200' <<<"$(status_of "$both")" \
        || fail "ssh: turning on the optional second factor failed: status='$(status_of "$both")'"
    grep -qE '^ *AuthenticationMethods +publickey,password$' "$DROPIN" \
        || fail "ssh: drop-in does not require publickey,password after the second factor was turned on: $(cat "$DROPIN")"

    # BatchMode means the client can never supply a password, so a success here would
    # mean the key alone was enough. Poll the other way round: give the reload a
    # moment, but require every attempt in the window to fail.
    sleep 3
    keyonly="$(ssh $SSH_OPTS -v -i "$KEYFILE" "${owner}@127.0.0.1" 'echo MOOSE_SSH_KEYONLY' 2>&1 | tr -d '\r')"
    grep -q MOOSE_SSH_KEYONLY <<<"$keyonly" \
        && fail "ssh: THE KEY ALONE STILL GETS IN with the second factor on — publickey,password is not being enforced: $keyonly"
    # Partial success is the AND, in sshd's own words: the key was accepted and was
    # not enough. Stronger than reading the methods list, because it says the key
    # got through and the connection still did not.
    grep -qi 'partial success' <<<"$keyonly" \
        || fail "ssh: sshd did not report partial success, so the key was not even accepted: $(grep -iE 'can continue|denied' <<<"$keyonly" | tail -3)"
    key_methods="$(grep -i 'Authentications that can continue' <<<"$keyonly" | tail -1)"
    grep -qi 'password' <<<"$key_methods" \
        || fail "ssh: sshd did not demand a password after accepting the key: '$key_methods'"
    echo "cloud-assertions: second factor enforced — the key is accepted, then a password is still demanded"

    # --- 7. a save that leaves SSH on with no key is refused.
    # The guard checks the state the save ends in (#501), so a save that drops the
    # only key and adds its replacement goes through, and one that only drops it
    # is refused rather than silently turning SSH off.
    elevate "$apex" "$owner_cookie" "$OWNER_PW" || fail "ssh: re-elevate before the key removal failed"
    delk="$(full_send PUT /api/v1/me/ssh "$apex" "$owner_cookie" '{"enabled":true,"require_password":true,"keys":[]}' 2>/dev/null)"
    grep -q ' 422' <<<"$(status_of "$delk")" \
        || fail "ssh: removing the only key while SSH is on was not refused: status='$(status_of "$delk")' (want 422)"
    [ -f "${KEYSDIR}/${owner}" ] || fail "ssh: the managed key file disappeared on a refused delete"
    echo "cloud-assertions: removing the only key while SSH is on refused (422)"

    # --- 8. turn SSH off: the port closes and the key file goes.
    elevate "$apex" "$owner_cookie" "$OWNER_PW" || fail "ssh: re-elevate before turning SSH off failed"
    off="$(full_send PUT /api/v1/me/ssh "$apex" "$owner_cookie" \
        "{\"enabled\":false,\"keys\":[{\"id\":\"${key_id}\"}]}" 2>/dev/null)"
    grep -q ' 200' <<<"$(status_of "$off")" \
        || fail "ssh: turning SSH off failed: status='$(status_of "$off")'"
    wait_port22 closed || fail "ssh: :22 STILL ANSWERS after the last account turned SSH off — on hosted the daemon is the only port control"
    unit_active && fail "ssh: ssh.service is still active after the last account turned SSH off"
    [ -f "${KEYSDIR}/${owner}" ] \
        && fail "ssh: the managed key file ${KEYSDIR}/${owner} survived the account being turned off"
    echo "cloud-assertions: SSH off — ssh.service stopped, :22 closed, managed key file removed"

    # --- 8b. SSH off takes the sudo rule with it (#602).
    [ -e "$SUDOERS" ] && fail "ssh: $SUDOERS survived the owner turning SSH off: $(cat "$SUDOERS")"
    # Assert the reason, not only the failure: `sudo -n` fails for many
    # reasons, and only "a password is required" says the rule is gone.
    osudo="$(runuser -u "$owner" -- sudo -n true 2>&1 && echo MOOSE_SUDO_OK)"
    grep -q MOOSE_SUDO_OK <<<"$osudo" \
        && fail "ssh: the owner can still run sudo with no password after turning SSH off"
    grep -qi 'password is required' <<<"$osudo" \
        || fail "ssh: after SSH off the owner's sudo failed, but not by asking for a password: $osudo"
    echo "cloud-assertions: SSH off removed $SUDOERS, and the owner's sudo asks for a password again"

    # --- 8c. a host-agent restart removes a stale rule (#602).
    # host-agent keeps no state, so at start it checks the rule against the
    # sshd drop-in and removes it when the account it names does not have SSH
    # on. This is what stops a crash between two steps, or an older /etc, from
    # leaving root with no prompt behind. Plant the rule a crash would leave and
    # restart.
    printf '# planted by the boot lane\n%s ALL=(ALL) NOPASSWD: ALL\n' "$owner" > "$SUDOERS" \
        && chmod 0440 "$SUDOERS" || fail "ssh: could not plant a stale $SUDOERS"
    systemctl restart host-agent.service || fail "ssh: could not restart host-agent"
    stale_gone=""
    for _i in $(seq 1 60); do
        if systemctl is-active -q host-agent.service && [ ! -e "$SUDOERS" ] && [ -S /run/moose/agent.sock ]; then
            stale_gone=1; break
        fi
        sleep 1
    done
    [ -n "$stale_gone" ] \
        || fail "ssh: after a host-agent restart the stale $SUDOERS is still there (the owner has SSH off): $(journalctl -u host-agent.service -b --no-pager 2>&1 | grep -i sudo | tail -5)"
    # Give the brain a moment to see the new socket before the next API call.
    sleep 5
    echo "cloud-assertions: a host-agent restart removed a stale sudo rule for an account with SSH off"

    # --- 9. deleting a user who had SSH on takes their access with them.
    # This cleanup landed in #464 and nothing outside a booted box can check it: a
    # name left in AllowUsers or a key file left in ${KEYSDIR} is a credential for an
    # account that no longer exists. Needs a second account, because the owner cannot
    # delete itself.
    #
    # The second account is an admin, so it is in the sudo group and also proves
    # the other half of #602: an account the owner creates has a real password and
    # keeps the sudo prompt. Only the owner gets the rule.
    GONE_USER=sshgone
    GONE_PW='moose-cloud-lane-gone-pw'
    elevate "$apex" "$owner_cookie" "$OWNER_PW" || fail "ssh: re-elevate before creating the second account failed"
    mk="$(full_send POST /api/v1/users "$apex" "$owner_cookie" \
        "{\"display_name\":\"${GONE_USER}\",\"password\":\"${GONE_PW}\",\"role\":\"admin\"}" 2>/dev/null)"
    grep -qE ' (200|201)' <<<"$(status_of "$mk")" \
        || fail "ssh: could not create the second account: status='$(status_of "$mk")'"
    gone_id="$(json_str_of "$mk" id)"
    [ -n "$gone_id" ] || fail "ssh: could not read the new user's id out of the create response"

    # That account turns its own SSH on — /me/ssh is self-service, so it needs its own
    # session and its own elevation.
    glogin="$(full_send POST /api/v1/login "$apex" 'probe=login' \
        "{\"username\":\"${GONE_USER}\",\"password\":\"${GONE_PW}\"}" 2>/dev/null)"
    grep -q ' 200' <<<"$(status_of "$glogin")" \
        || fail "ssh: '$GONE_USER' could not log in: status='$(status_of "$glogin")'"
    gone_cookie="$(cookie_val "$glogin" moose_session)"
    [ -n "$gone_cookie" ] || fail "ssh: no session cookie for '$GONE_USER'"
    elevate "$apex" "$gone_cookie" "$GONE_PW" || fail "ssh: '$GONE_USER' could not elevate"

    elevate "$apex" "$gone_cookie" "$GONE_PW" || fail "ssh: re-elevate as '$GONE_USER' before turning SSH on failed"
    # This enable is also the re-enable regression test. SSH was turned off in step
    # 8, which stops the unit — and Debian's ssh.service declares
    # RuntimeDirectory=sshd, so systemd deletes /run/sshd on that stop. sshd will
    # not read a config without it, and host-agent runs `sshd -t` before starting
    # anything, so without the RuntimeDirectoryPreserve drop-in no account can ever
    # turn SSH back on until the box reboots. Only the SECOND enable of a boot
    # catches it.
    gon="$(full_send PUT /api/v1/me/ssh "$apex" "$gone_cookie" \
        "{\"enabled\":true,\"keys\":[{\"public_key\":\"${pubkey}\",\"label\":\"cloud lane\"}]}" 2>/dev/null)"
    grep -q ' 200' <<<"$(status_of "$gon")" \
        || fail "ssh: '$GONE_USER' could not turn SSH on AFTER a previous account turned it off: status='$(status_of "$gon")' — if host-agent logged 'Missing privilege separation directory', the ssh.service RuntimeDirectoryPreserve drop-in is missing and SSH is one-shot per boot"
    wait_port22 open || fail "ssh: :22 never re-opened for '$GONE_USER'"
    grep -qE "^AllowUsers .*\b${GONE_USER}\b" "$DROPIN" \
        || fail "ssh: drop-in does not name '$GONE_USER' after they turned SSH on: $(cat "$DROPIN")"
    [ -f "${KEYSDIR}/${GONE_USER}" ] || fail "ssh: no managed key file for '$GONE_USER'"

    # A second admin with SSH on still gets the sudo prompt (#602). `sudo -n`
    # fails instead of prompting, and says a password is required. Check the
    # group first, or a refusal would only prove the account cannot sudo at all.
    id -nG "$GONE_USER" | grep -qw sudo \
        || fail "ssh: the second admin '$GONE_USER' is not in the sudo group ($(id -nG "$GONE_USER")), so the prompt check below would prove nothing"
    [ -e "$SUDOERS" ] && fail "ssh: $SUDOERS exists while only the second admin has SSH on: $(cat "$SUDOERS")"
    gsudo=""
    for _i in $(seq 1 30); do
        gsudo="$(ssh $SSH_OPTS -i "$KEYFILE" "${GONE_USER}@127.0.0.1" 'echo MOOSE_SSH_OK; sudo -n true && echo MOOSE_SUDO_OK' 2>&1)"
        grep -q MOOSE_SSH_OK <<<"$gsudo" && break
        sleep 1
    done
    grep -q MOOSE_SSH_OK <<<"$gsudo" || fail "ssh: key login as the second admin '$GONE_USER' failed: $gsudo"
    grep -q MOOSE_SUDO_OK <<<"$gsudo" \
        && fail "ssh: THE SECOND ADMIN GOT SUDO WITH NO PASSWORD, only the hosted owner may: $gsudo"
    grep -qi 'password is required' <<<"$gsudo" \
        || fail "ssh: the second admin's sudo did not ask for a password: $gsudo"
    echo "cloud-assertions: a second admin with SSH on still gets the sudo password prompt"

    elevate "$apex" "$owner_cookie" "$OWNER_PW" || fail "ssh: re-elevate before deleting the second account failed"
    rmu="$(full_send DELETE "/api/v1/users/${gone_id}" "$apex" "$owner_cookie" '{}' 2>/dev/null)"
    grep -qE ' (204|200)' <<<"$(status_of "$rmu")" \
        || fail "ssh: deleting '$GONE_USER' failed: status='$(status_of "$rmu")'"
    id "$GONE_USER" >/dev/null 2>&1 \
        && fail "ssh: the Linux account '$GONE_USER' still exists after the user was deleted"
    [ -f "${KEYSDIR}/${GONE_USER}" ] \
        && fail "ssh: KEY LEFT BEHIND — ${KEYSDIR}/${GONE_USER} outlived the deleted account; it authenticates a name that could be re-created"
    if [ -f "$DROPIN" ]; then
        grep -qw "$GONE_USER" "$DROPIN" \
            && fail "ssh: the deleted account '$GONE_USER' is still named in $DROPIN: $(cat "$DROPIN")"
    fi
    wait_port22 closed \
        || fail "ssh: :22 still answers after the last enabled account was deleted"
    echo "cloud-assertions: deleting an account with SSH on removed its name, its key file, and closed :22"

    echo "cloud-assertions: hosted SSH verified end-to-end (port opens and closes with the toggle, key required, second factor enforced, owner sudo with no password only while SSH is on, deleted account leaves nothing behind)"
    ;;
update)
    # Control-plane update proof (#382): a REAL update and a REAL failed-update-
    # then-revert, on a booted box, driven through the real admin trigger
    # (POST /api/v1/system/update → host-agent's system-update job → internal/
    # hostagent/cpupdate). Everything under that endpoint was proven only against a
    # fake Docker: no real daemon, no real registry, no real brain restart, no real
    # revert. This scenario is where those meet.
    #
    # The riskiest step in the whole design is here: **host-agent recreates the
    # brain while the brain is what served the request that asked for it.** So the
    # happy-path assertions are written to make a failure there unmistakable — the
    # brain container id must change, the running brain must carry the marker label
    # only the new image has, and the box must answer again on the new pair.
    #
    # Pull-by-digest is proven, not simulated: the guest runs its own registry on
    # 127.0.0.1:5000, the target images are pushed into it and then DROPPED from the
    # local image store, so the updater's `docker pull <ref>@sha256:…` has to fetch
    # them back. Docker treats a localhost registry as insecure by default, so this
    # needs no daemon config.
    [ -f "$SEED" ] || fail "update mode but $SEED absent (seed materializer did not run?)"
    box_id="$(json_str "$SEED" box_id)"
    [ -n "$box_id" ] || fail "update mode: could not read box_id from $SEED"
    apex="${box_id}.onmoose.io"

    # 1. owner session. The trigger is admin-only, so this boot is seeded with the
    #    test-portal key and given a signed owner assertion, exactly as the access
    #    boot is (dev/cloud/mkassertion). Driven once — the jti is single-use.
    sso_token="$(tr -d '\r\n' < "${CREDENTIALS_DIRECTORY:-/nonexistent}/moose.sso_token" 2>/dev/null || true)"
    [ -n "$sso_token" ] || fail "update mode: moose.sso_token credential missing (harness did not mint/deliver the owner assertion)"
    sso_resp="$(full_get "/_moose/sso?token=${sso_token}" "$apex" 2>/dev/null || true)"
    grep -q ' 303' <<<"$(status_of "$sso_resp")" \
        || fail "update: SSO landing did not 303 to the dashboard: status='$(status_of "$sso_resp")'"
    session_cookie="$(cookie_val "$sso_resp" moose_session)"
    [ -n "$session_cookie" ] || fail "update: no moose_session cookie from the SSO landing"
    echo "cloud-assertions: update — owner session established (box_id=$box_id)"

    # 2. the in-guest registry. Loaded from the test-only tarball (the production
    #    image ships none of this) and run on the host loopback, where the Docker
    #    daemon that does the pulling can reach it.
    docker load -i /var/lib/moose/test-images/registry.tar >/dev/null 2>&1 \
        || fail "update: could not docker-load the test registry image (/var/lib/moose/test-images/registry.tar missing from the boot-proof image?)"
    docker rm -f moose-test-registry >/dev/null 2>&1 || true
    docker run -d --name moose-test-registry -p 127.0.0.1:5000:5000 registry:2 >/dev/null 2>&1 \
        || fail "update: could not start the in-guest registry container"
    reg=""
    for _i in $(seq 1 90); do
        reg="$(http_status_addr 127.0.0.1 5000 /v2/ 2>/dev/null || true)"
        grep -qE ' (200|401)' <<<"$reg" && break
        sleep 1
    done
    grep -qE ' (200|401)' <<<"$reg" || fail "update: in-guest registry never answered on 127.0.0.1:5000 (last status='$reg'): $(docker logs moose-test-registry 2>&1 | tail -5)"
    echo "cloud-assertions: update — in-guest registry serving on 127.0.0.1:5000"

    # 3. publish a new generation of an image and print the digest ref to update to.
    #    `docker commit`, not `docker build`: the guest is air-gapped and has no Go
    #    toolchain, and commit derives from the image the box is ALREADY running, so
    #    the new brain is the real brain plus one changed thing. Labels merge on
    #    commit, so the derived brain keeps moose.protocol.major and passes the
    #    lockstep guard the way a real release would.
    #
    #    Both local references are dropped after the push. That is what makes the
    #    updater's pull a genuine fetch instead of a no-op over an image that never
    #    left the box — and it is asserted, not assumed.
    publish_gen() { # BASE_REF REPO_TAG [dockerfile-change...] -> prints the digest ref
        local base="$1" repotag="$2"; shift 2
        local tmp=moose-cpupdate-src target="127.0.0.1:5000/${repotag}" args=(commit) c digest
        docker rm -f "$tmp" >/dev/null 2>&1 || true
        docker create --name "$tmp" "$base" >/dev/null 2>&1 || return 1
        for c in "$@"; do args+=(--change "$c"); done
        args+=("$tmp" "$target")
        docker "${args[@]}" >/dev/null 2>&1 || { docker rm -f "$tmp" >/dev/null 2>&1; return 1; }
        docker rm -f "$tmp" >/dev/null 2>&1 || true
        docker push "$target" >/dev/null 2>&1 || return 1
        digest="$(docker inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$target" 2>/dev/null | grep '^127\.0\.0\.1:5000/' | head -1)"
        [ -n "$digest" ] || return 1
        docker rmi "$target" >/dev/null 2>&1 || true
        docker rmi "$digest" >/dev/null 2>&1 || true
        printf '%s' "$digest"
    }

    brain_before_id="$(docker inspect -f '{{.Id}}' moose-brain 2>/dev/null || true)"
    brain_before_ref="$(docker inspect -f '{{.Config.Image}}' moose-brain 2>/dev/null || true)"
    ui_before_ref="$(docker inspect -f '{{.Config.Image}}' moose-ui 2>/dev/null || true)"
    [ -n "$brain_before_id" ] && [ -n "$brain_before_ref" ] && [ -n "$ui_before_ref" ] \
        || fail "update: could not read the running control-plane pair (brain id='$brain_before_id' brain='$brain_before_ref' ui='$ui_before_ref')"

    brain_v2="$(publish_gen "$brain_before_ref" moose-brain:v2 'LABEL moose.test.generation=v2')" \
        || fail "update: could not publish the gen-2 brain image to the in-guest registry"
    ui_v2="$(publish_gen "$ui_before_ref" moose-ui:v2 'LABEL moose.test.generation=v2')" \
        || fail "update: could not publish the gen-2 ui image to the in-guest registry"
    # The pull has to be real. If either image is still in the local store the
    # digest pull would be satisfied without the registry, and this whole scenario
    # would prove recreate/revert while quietly skipping what production does.
    for r in "$brain_v2" "$ui_v2"; do
        docker image inspect "$r" >/dev/null 2>&1 \
            && fail "update: $r is still in the local image store before the update — the updater's pull would not be a real registry fetch"
    done
    echo "cloud-assertions: update — gen-2 pair published by digest and dropped locally (brain=$brain_v2 ui=$ui_v2)"

    # Poll one update job to a terminal state. The brain is recreated in the middle
    # of this, so /api is briefly gone: ride through every non-200 rather than
    # treating it as a verdict. The job record lives in host-agent, which stays up,
    # which is the whole reason the job id is host-agent's and not the brain's.
    JOB_RESP=""
    poll_job() { # JOB_ID TIMEOUT_S -> 0 when the job reached completed/failed
        local id="$1" timeout="$2" _i resp=""
        for _i in $(seq 1 "$timeout"); do
            resp="$(full_get "/api/v1/system/update/${id}" "$apex" "$session_cookie" 2>/dev/null || true)"
            if grep -q ' 200' <<<"$(status_of "$resp")" \
                && grep -qE '"status"[[:space:]]*:[[:space:]]*"(completed|failed)"' <<<"$resp"; then
                JOB_RESP="$resp"
                return 0
            fi
            sleep 1
        done
        JOB_RESP="$resp"
        return 1
    }

    # 4. THE HAPPY PATH. Both refs move, so this is the coordinated ship: pull both,
    #    snapshot, declare, recreate both, health-check both, commit.
    up_resp="$(full_send POST /api/v1/system/update "$apex" "$session_cookie" \
        "{\"brain_image\":\"${brain_v2}\",\"ui_image\":\"${ui_v2}\"}" 2>/dev/null || true)"
    grep -q ' 202' <<<"$(status_of "$up_resp")" \
        || fail "update: POST /api/v1/system/update was not accepted: status='$(status_of "$up_resp")'"
    job_id="$(json_str_of "$up_resp" job_id)"
    [ -n "$job_id" ] || fail "update: no job_id in the accepted update response: $(tail -1 <<<"$up_resp")"
    echo "cloud-assertions: update — update job ${job_id} accepted (the brain is now replacing itself)"

    poll_job "$job_id" 420 || fail "update: job $job_id never reached a terminal state (last: $(status_of "$JOB_RESP")) — is the box serving at all after the brain was recreated? $(docker ps --format '{{.Names}} {{.Status}}' | tr '\n' ';')"
    grep -qE '"status"[[:space:]]*:[[:space:]]*"completed"' <<<"$JOB_RESP" \
        || fail "update: the happy-path job did not complete: $(tail -1 <<<"$JOB_RESP")"
    grep -qE '"brain_changed"[[:space:]]*:[[:space:]]*true' <<<"$JOB_RESP" \
        || fail "update: job reports brain_changed=false on a moved brain ref: $(tail -1 <<<"$JOB_RESP")"
    grep -qE '"ui_changed"[[:space:]]*:[[:space:]]*true' <<<"$JOB_RESP" \
        || fail "update: job reports ui_changed=false on a moved ui ref: $(tail -1 <<<"$JOB_RESP")"
    grep -qE '"reverted"[[:space:]]*:[[:space:]]*true' <<<"$JOB_RESP" \
        && fail "update: the happy-path update reverted: $(tail -1 <<<"$JOB_RESP")"

    # 4a. the brain really was replaced — not left running and merely re-declared.
    brain_after_id="$(docker inspect -f '{{.Id}}' moose-brain 2>/dev/null || true)"
    [ -n "$brain_after_id" ] || fail "update: no moose-brain container after the update"
    [ "$brain_after_id" != "$brain_before_id" ] \
        || fail "update: the brain container was NEVER recreated (same id $brain_before_id) — the update reported success without replacing the brain"
    brain_after_ref="$(docker inspect -f '{{.Config.Image}}' moose-brain 2>/dev/null || true)"
    [ "$brain_after_ref" = "$brain_v2" ] \
        || fail "update: the running brain is on '$brain_after_ref', not the target '$brain_v2'"
    gen="$(docker inspect -f '{{index .Config.Labels "moose.test.generation"}}' moose-brain 2>/dev/null || true)"
    [ "$gen" = v2 ] \
        || fail "update: the running brain does not carry the gen-2 marker label (got '$gen') — it is not the image this update targeted"
    ui_after_ref="$(docker inspect -f '{{.Config.Image}}' moose-ui 2>/dev/null || true)"
    [ "$ui_after_ref" = "$ui_v2" ] \
        || fail "update: the running ui is on '$ui_after_ref', not the target '$ui_v2'"
    echo "cloud-assertions: update — both containers recreated on the new pair (brain id $brain_before_id -> $brain_after_id)"

    # 4b. the declaration, in BOTH files (UPDATES.md # 8.3): images.json is what
    #     host-agent reads at the next boot, compose.yml is what the brain
    #     reconciles to. A box whose containers moved but whose declaration did not
    #     silently rolls back on its next reboot.
    ledger=/var/lib/moose/control-plane/images.json
    [ -f "$ledger" ] || fail "update: no ledger at $ledger after a successful update"
    grep -qF "$brain_v2" "$ledger" || fail "update: ledger does not name the new brain ref: $(tr -d '\n' < "$ledger")"
    grep -qF "$ui_v2" "$ledger" || fail "update: ledger does not name the new ui ref: $(tr -d '\n' < "$ledger")"
    grep -qF "$brain_before_ref" "$ledger" \
        || fail "update: ledger does not record the previous brain ref '$brain_before_ref' — there is nothing to roll back to: $(tr -d '\n' < "$ledger")"
    grep -qE "^[[:space:]]*image:[[:space:]]*${ui_v2}\$" /var/lib/moose/control-plane/compose.yml \
        || fail "update: the staged compose does not pin the new ui ref '$ui_v2': $(grep -n 'image:' /var/lib/moose/control-plane/compose.yml | tr '\n' ' ')"
    echo "cloud-assertions: update — declaration written in both files (images.json current+previous, compose.yml ui image)"

    # 4c. the new brain is really serving: /healthz on the container itself (the
    #     same probe the updater uses), and the box answering through Caddy again.
    brain_ip="$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}' moose-brain 2>/dev/null | awk '{print $1}')"
    [ -n "$brain_ip" ] || fail "update: the recreated brain has no address on the ingress network"
    hz=""
    for _i in $(seq 1 60); do
        hz="$(http_status_addr "$brain_ip" 8080 /healthz 2>/dev/null || true)"
        grep -q ' 200' <<<"$hz" && break
        sleep 1
    done
    grep -q ' 200' <<<"$hz" || fail "update: the updated brain does not answer /healthz on $brain_ip:8080 (status='$hz')"
    ver_resp="$(full_get /api/v1/system/version "$apex" "$session_cookie" 2>/dev/null || true)"
    grep -q ' 200' <<<"$(status_of "$ver_resp")" \
        || fail "update: GET /api/v1/system/version after the update: status='$(status_of "$ver_resp")'"
    grep -qF "$ui_v2" <<<"$ver_resp" \
        || fail "update: system/version does not report the new ui image '$ui_v2': $(tail -1 <<<"$ver_resp")"
    echo "cloud-assertions: update — HAPPY PATH OK (brain replaced itself, /healthz 200 on the new image, system/version reports the new pair)"

    # 5. THE REVERT. Point an update at a brain that starts but never serves, and
    #    make it do damage on the way: it truncates the brain's SQLite database and
    #    leaves a marker file. That turns two silent claims into observable facts —
    #    the bad brain really ran (marker present) and the snapshot really came back
    #    (the database is a valid SQLite file again, and the owner session still
    #    works). A revert that restored nothing would leave the clobbered file.
    broken_marker=/var/lib/moose/broken-brain-ran
    rm -f "$broken_marker"
    brain_bad="$(publish_gen "$brain_v2" moose-brain:bad \
        'ENTRYPOINT ["/bin/sh","-c","echo BROKEN > /var/lib/moose/state/moose.db; touch /var/lib/moose/broken-brain-ran; sleep 900"]')" \
        || fail "update: could not publish the deliberately-broken brain image"

    bad_resp="$(full_send POST /api/v1/system/update "$apex" "$session_cookie" \
        "{\"brain_image\":\"${brain_bad}\"}" 2>/dev/null || true)"
    grep -q ' 202' <<<"$(status_of "$bad_resp")" \
        || fail "update: POST of the failing update was not accepted: status='$(status_of "$bad_resp")'"
    bad_job="$(json_str_of "$bad_resp" job_id)"
    [ -n "$bad_job" ] || fail "update: no job_id for the failing update: $(tail -1 <<<"$bad_resp")"

    # The health wait is 60s (UPDATES.md # 3 step 3d) and the revert runs after it,
    # so this window is deliberately wide.
    poll_job "$bad_job" 420 || fail "update: the failing job $bad_job never reached a terminal state (last: $(status_of "$JOB_RESP")) — the box may not have come back from the revert: $(docker ps --format '{{.Names}} {{.Status}}' | tr '\n' ';')"
    grep -qE '"status"[[:space:]]*:[[:space:]]*"failed"' <<<"$JOB_RESP" \
        || fail "update: an update to a brain that never serves was reported as success: $(tail -1 <<<"$JOB_RESP")"
    grep -qE '"reverted"[[:space:]]*:[[:space:]]*true' <<<"$JOB_RESP" \
        || fail "update: the failed update did not revert: $(tail -1 <<<"$JOB_RESP")"
    grep -qE '"failure_mode"[[:space:]]*:[[:space:]]*"health"' <<<"$JOB_RESP" \
        || fail "update: the failed update blames the wrong step (want failure_mode=health): $(tail -1 <<<"$JOB_RESP")"
    grep -q '"revert_error"' <<<"$JOB_RESP" \
        && fail "update: the revert itself failed: $(tail -1 <<<"$JOB_RESP")"

    # 5a. the bad brain really ran. Without this the whole revert half could pass on
    #     a box where the broken image never started, which would prove nothing.
    [ -f "$broken_marker" ] \
        || fail "update: the broken brain never started (no $broken_marker) — the revert proof would be vacuous"

    # 5b. images and declaration are back on the good pair.
    brain_reverted_ref="$(docker inspect -f '{{.Config.Image}}' moose-brain 2>/dev/null || true)"
    [ "$brain_reverted_ref" = "$brain_v2" ] \
        || fail "update: after the revert the brain is on '$brain_reverted_ref', not the previous good ref '$brain_v2'"
    grep -qF "$brain_v2" "$ledger" \
        || fail "update: after the revert the ledger does not name the good brain ref again: $(tr -d '\n' < "$ledger")"
    grep -qF "$brain_bad" "$ledger" \
        && fail "update: after the revert the ledger still names the failed brain ref '$brain_bad' — the next boot would launch it: $(tr -d '\n' < "$ledger")"

    # 5c. the SQLite snapshot was restored over what the bad brain wrote.
    ls -d /var/lib/moose/brain-snapshots/* >/dev/null 2>&1 \
        || fail "update: no pre-update snapshot under /var/lib/moose/brain-snapshots (UPDATES.md # 3 step 3b)"
    db_head="$(head -c 15 /var/lib/moose/state/moose.db 2>/dev/null || true)"
    [ "$db_head" = "SQLite format 3" ] \
        || fail "update: the brain database was NOT restored after the revert (starts with '$db_head', the broken brain's write is still there)"

    # 5d. the box is serving again on the restored pair, with the SAME session — a
    #     restored database that could not answer a signed-in request would be a
    #     restore in name only.
    me=""
    for _i in $(seq 1 90); do
        me="$(status_of "$(full_get /api/v1/me "$apex" "$session_cookie" 2>/dev/null || true)")"
        grep -q ' 200' <<<"$me" && break
        sleep 1
    done
    grep -q ' 200' <<<"$me" \
        || fail "update: after the revert the box does not answer an authenticated /api/v1/me (status='$me') — the restored database or the restored brain is not serving"
    spa_after="$(http_status / "$DASH_HOST" 2>/dev/null || true)"
    grep -q ' 200' <<<"$spa_after" || fail "update: after the revert the dashboard does not answer: status='$spa_after'"
    echo "cloud-assertions: update — REVERT OK (health failure detected, both refs and the SQLite snapshot restored, box serving on the old pair with the same session)"

    # 5e. THE RECORD (#488). The job above lives in host-agent's memory. The
    #     dashboard reads the outcome from the update-target read instead, which
    #     host-agent keeps on disk so it outlives the brain the update replaced.
    #     It must name the failed job, its step, and that the box went back.
    last_read=""
    for _i in $(seq 1 60); do
        last_read="$(full_get /api/v1/system/update-target "$apex" "$session_cookie" 2>/dev/null || true)"
        grep -q "\"id\":\"${bad_job}\"" <<<"$last_read" && break
        sleep 1
    done
    grep -q "\"id\":\"${bad_job}\"" <<<"$last_read" \
        || fail "update: the update-target read does not report the failed job ${bad_job} as the last update: $(tail -1 <<<"$last_read")"
    grep -q '"outcome":"failed"' <<<"$last_read" && grep -q '"failure_mode":"health"' <<<"$last_read" && grep -q '"reverted":true' <<<"$last_read" \
        || fail "update: the last update is not a reverted health failure: $(tail -1 <<<"$last_read")"
    [ -s "$(dirname "$ledger")/last-update.json" ] \
        || fail "update: no last-update.json beside the ledger, so the outcome would not survive a host-agent restart"
    # The zone the window is read in, named the way the loop reads it.
    grep -qE '"zone":"[^"]+"' <<<"$last_read" \
        || fail "update: the update-target read names no time zone: $(tail -1 <<<"$last_read")"
    echo "cloud-assertions: update — LAST OK (the read reports the reverted health failure of ${bad_job} from disk, zone $(json_str_of "$last_read" zone))"

    # 6. THE TARGET-DRIVEN PATH (os#401). Everything above was driven by an admin
    #    POSTing two refs. On a hosted box nobody types them: host-agent reads an
    #    update-target source and applies what it is handed, in the update window,
    #    with no prompt (UPDATES.md # 8.4). This proves that loop against a real
    #    source, a real registry pull and the real transaction — and, first, proves
    #    it REFUSES an answer that is not pinned to a digest.
    #    The target URL itself is NOT set here. It arrives in this boot's seed
    #    (run-cloud-tests.sh, seed_cred_keyed's third argument), because the seed
    #    is the only channel a real box has for a per-box fact and an environment
    #    drop-in would prove a path production never takes (os#407). The address
    #    below must stay in step with the one that script seeds.
    target_dir=/var/lib/moose/test-target
    mkdir -p "$target_dir"

    write_target() { # BRAIN_REF UI_REF VERSION [WINDOW] -> the answer the box reads
        # The window is optional on the wire (os#408). Left out, the answer has
        # no opinion and the box keeps MOOSE_UPDATE_WINDOW; set, it wins.
        local window=""
        if [ -n "${4:-}" ]; then window=",\"window\":\"$4\""; fi
        printf '{"version":"%s","channel":"stable","brain_image":"%s","brain_digest":"%s","ui_image":"%s","ui_digest":"%s","published_at":"2026-01-01T00:00:00Z"%s,"an_unknown_field":true}\n' \
            "$3" "$1" "${1##*@}" "$2" "${2##*@}" "$window" > "$target_dir/target.json"
    }

    # Restarting host-agent is how a tick is forced: the loop polls every 15
    # minutes but ticks once immediately at startup, and a boot proof cannot wait
    # a quarter of an hour. The drop-in points the repository assertion at the
    # in-guest registry, which is the same configurability a box under test gets
    # in production. The target URL is not here — it comes from the seed.
    #
    # **The window in the drop-in is one minute wide and almost certainly shut.**
    # That is the point (os#408): the apply below can only happen if the window in
    # the ANSWER outranks this variable. A whole-day variable here would let the
    # apply pass whether the box read the answer's window or ignored it.
    mkdir -p /etc/systemd/system/host-agent.service.d
    cat > /etc/systemd/system/host-agent.service.d/30-update-target.conf <<EOF
[Service]
Environment=MOOSE_UPDATE_WINDOW=04:00-04:01
Environment=MOOSE_UPDATE_BRAIN_REPO=127.0.0.1:5000/moose-brain
Environment=MOOSE_UPDATE_UI_REPO=127.0.0.1:5000/moose-ui
EOF
    systemctl daemon-reload || fail "update-target: systemctl daemon-reload failed"

    # The source: a file server on the loopback, run from the Caddy image the box
    # already has, so this needs nothing the boot-proof image does not ship.
    caddy_image="$(docker inspect -f '{{.Config.Image}}' moose-caddy 2>/dev/null || true)"
    [ -n "$caddy_image" ] || fail "update-target: no moose-caddy container to borrow a file-server image from"
    docker rm -f moose-test-target >/dev/null 2>&1 || true
    write_target "127.0.0.1:5000/moose-brain:v3" "127.0.0.1:5000/moose-ui:v3" "v0.0.0-unpinned"
    docker run -d --name moose-test-target -p 127.0.0.1:5001:80 \
        -v "$target_dir":/srv:ro "$caddy_image" \
        caddy file-server --root /srv --listen :80 >/dev/null 2>&1 \
        || fail "update-target: could not start the in-guest update-target file server"
    tgt=""
    for _i in $(seq 1 60); do
        tgt="$(http_status_addr 127.0.0.1 5001 /target.json 2>/dev/null || true)"
        grep -q ' 200' <<<"$tgt" && break
        sleep 1
    done
    grep -q ' 200' <<<"$tgt" || fail "update-target: the in-guest source never answered on 127.0.0.1:5001 (last status='$tgt'): $(docker logs moose-test-target 2>&1 | tail -5)"

    # 6a. THE REFUSAL. The answer names TAGS. A box that pulled them would be
    #     trusting a movable label, so it must refuse and stay exactly where it is.
    brain_id_before_target="$(docker inspect -f '{{.Id}}' moose-brain 2>/dev/null || true)"
    # The baseline for the os#447 check below. Read a host-backed endpoint while
    # host-agent is still the process the brain has always talked to, so the
    # "after" read has something to be compared against — without this, a box
    # that never served this endpoint at all would pass by failing twice.
    target_before="$(status_of "$(full_get /api/v1/system/update-target "$apex" "$session_cookie" 2>/dev/null || true)")"
    grep -q ' 200' <<<"$target_before" \
        || fail "update-target: the brain did not serve a host-backed endpoint BEFORE the host-agent restart (status='$target_before')"
    systemctl restart host-agent.service || fail "update-target: could not restart host-agent"
    sleep 30
    # The channel, before the behaviour: host-agent must have taken this URL out of
    # the seed. Without this the apply below would still pass on a box that read the
    # target from anywhere at all, which is exactly how the credential mechanism
    # stayed green while doing nothing on a real box (os#404 → os#407).
    journalctl -u host-agent.service -b --no-pager 2>&1 | grep -q 'from=seed' \
        || fail "update-target: host-agent did not resolve its target from the seed: $(journalctl -u host-agent.service -b --no-pager 2>&1 | grep -i 'update target' | tail -5)"
    echo "cloud-assertions: update-target — SEED OK (the box took its update target from the provisioning seed)"
    # The box says which box it is. Without the id in the ask, the answer is the
    # same for every box and one box can never be moved on its own (os#408).
    journalctl -u host-agent.service -b --no-pager 2>&1 | grep -q "update target.*box_id=$box_id" \
        || fail "update-target: host-agent did not resolve a box_id to send with its ask: $(journalctl -u host-agent.service -b --no-pager 2>&1 | grep -i 'update target' | tail -5)"
    echo "cloud-assertions: update-target — IDENTITY OK (the box asks as box_id=$box_id)"
    journalctl -u host-agent.service -b --no-pager 2>&1 | grep -q "refusing the answer" \
        || fail "update-target: host-agent did not log a refusal for an unpinned answer: $(journalctl -u host-agent.service -b --no-pager 2>&1 | grep -i 'update target' | tail -5)"
    [ "$(docker inspect -f '{{.Id}}' moose-brain 2>/dev/null || true)" = "$brain_id_before_target" ] \
        || fail "update-target: the box acted on an UNPINNED answer — the brain container was replaced"
    echo "cloud-assertions: update-target — REFUSAL OK (a tagged answer was refused, box unchanged)"

    # 6a-bis. THE SOCKET SURVIVES A PLAIN RESTART (os#447). host-agent was
    #     restarted above. Before the fix, systemd deleted /run/moose when the
    #     unit stopped and made a fresh inode on start, while the brain's bind
    #     mount still pointed at the deleted one — so the brain saw an empty
    #     directory, never saw the new agent.sock, and every host-backed call
    #     answered 502. Nothing closed that window: the brain runs
    #     restart=unless-stopped and host-agent does not touch a running brain,
    #     so the box stayed unable to log ANYONE in until a reboot. The unit now
    #     carries RuntimeDirectoryPreserve=yes, which keeps the inode.
    #
    #     Two halves, and the second is what makes this an assertion rather than
    #     a coincidence: the endpoint answers 200 again, AND it is the same
    #     brain container. A recreate also produces a 200 — that is precisely
    #     how the box "recovers" today — so without the id check this would pass
    #     on the broken build. (6a asserts the same id for the refusal; repeated
    #     here so this check does not depend on that one staying put.)
    target_after=""
    for _i in $(seq 1 60); do
        target_after="$(status_of "$(full_get /api/v1/system/update-target "$apex" "$session_cookie" 2>/dev/null || true)")"
        grep -q ' 200' <<<"$target_after" && break
        sleep 1
    done
    grep -q ' 200' <<<"$target_after" \
        || fail "update-target: the brain cannot reach host-agent after a plain host-agent restart (status='$target_after') — os#447 regression. /run/moose inode now: $(stat -c %i /run/moose 2>&1); RuntimeDirectoryPreserve=$(systemctl show host-agent.service -p RuntimeDirectoryPreserve --value 2>&1); brain mounts: $(docker inspect -f '{{range .Mounts}}{{.Source}} {{end}}' moose-brain 2>&1)"
    [ "$(docker inspect -f '{{.Id}}' moose-brain 2>/dev/null || true)" = "$brain_id_before_target" ] \
        || fail "update-target: the brain container was replaced across the host-agent restart, so the 200 above says nothing about os#447"
    echo "cloud-assertions: update-target — SOCKET SURVIVES OK (a plain host-agent restart left the SAME brain container able to reach it)"

    # 6b. THE APPLY. A pinned gen-3 pair, published and dropped locally like the
    #     ones above, so the loop's apply is a real registry pull.
    brain_v3="$(publish_gen "$(docker inspect -f '{{.Config.Image}}' moose-brain)" moose-brain:v3 'LABEL moose.test.generation=v3')" \
        || fail "update-target: could not publish the gen-3 brain image"
    ui_v3="$(publish_gen "$(docker inspect -f '{{.Config.Image}}' moose-ui)" moose-ui:v3 'LABEL moose.test.generation=v3')" \
        || fail "update-target: could not publish the gen-3 ui image"
    # The answer carries a whole-day window. The drop-in above says 04:00-04:01,
    # so the apply below is only possible if the box took the window from here.
    write_target "$brain_v3" "$ui_v3" "v0.0.0-target-test" "00:00-23:59"
    systemctl restart host-agent.service || fail "update-target: could not restart host-agent for the pinned answer"

    # The window, before the apply it enables. from=answer is the whole claim:
    # where the box got the hour from, not just that it updated.
    window_taken=""
    for _i in $(seq 1 60); do
        journalctl -u host-agent.service -b --no-pager 2>&1 \
            | grep -q 'taking the update window from the answer.*from=answer' && { window_taken=yes; break; }
        sleep 1
    done
    [ -n "$window_taken" ] \
        || fail "update-target: host-agent did not take the update window from the answer: $(journalctl -u host-agent.service -b --no-pager 2>&1 | grep -i 'update target\|window' | tail -5)"
    echo "cloud-assertions: update-target — WINDOW OK (the answer's window outranked MOOSE_UPDATE_WINDOW)"

    applied=""
    for _i in $(seq 1 420); do
        if grep -qF "$brain_v3" "$ledger" 2>/dev/null && grep -qF "$ui_v3" "$ledger" 2>/dev/null; then
            applied=yes
            break
        fi
        sleep 1
    done
    [ -n "$applied" ] \
        || fail "update-target: nothing applied the pinned target within 420s (ledger: $(tr -d '\n' < "$ledger")): $(journalctl -u host-agent.service -b --no-pager 2>&1 | grep -i 'update target\|system-update' | tail -10)"

    # The containers really moved, not just the declaration.
    gen3=""
    for _i in $(seq 1 120); do
        gen3="$(docker inspect -f '{{index .Config.Labels "moose.test.generation"}}' moose-brain 2>/dev/null || true)"
        [ "$gen3" = v3 ] && break
        sleep 1
    done
    [ "$gen3" = v3 ] \
        || fail "update-target: the running brain does not carry the gen-3 marker (got '$gen3') — the ledger moved but the container did not"
    me_after=""
    for _i in $(seq 1 90); do
        me_after="$(status_of "$(full_get /api/v1/me "$apex" "$session_cookie" 2>/dev/null || true)")"
        grep -q ' 200' <<<"$me_after" && break
        sleep 1
    done
    grep -q ' 200' <<<"$me_after" \
        || fail "update-target: after the target-driven update the box does not answer an authenticated /api/v1/me (status='$me_after')"
    echo "cloud-assertions: update-target — APPLY OK (the box read its target, pulled the pinned pair and applied it with no prompt)"

    # 6c. THE READ (os#443). Everything above is journal lines and container
    #     state. The dashboard reads neither, so the same facts have to come
    #     back through the brain. Asserted after the apply so the read covers the
    #     pair the box actually moved to. (It no longer has to be here: os#447 is
    #     fixed, and 6a-bis asserts the brain reaches host-agent across a plain
    #     restart, with no recreate to lean on.)
    #
    #     The claim is end-to-end: the pair the in-guest control plane served is
    #     the pair the brain names. The box is on that pair now, so the state is
    #     `current`; `available` is accepted too, for the tick that has not
    #     re-read the ledger yet.
    target_read=""
    for _i in $(seq 1 120); do
        target_read="$(full_get /api/v1/system/update-target "$apex" "$session_cookie" 2>/dev/null || true)"
        grep -qE '"state":"(available|current)"' <<<"$target_read" && break
        sleep 1
    done
    grep -q ' 200' <<<"$(status_of "$target_read")" \
        || fail "update-target: the brain did not serve /api/v1/system/update-target (status='$(status_of "$target_read")'): $(docker ps --format '{{.Names}} {{.Status}}' 2>&1 | tr '\n' '; ')"
    grep -qF "$brain_v3" <<<"$target_read" && grep -qF "$ui_v3" <<<"$target_read" \
        || fail "update-target: the read does not name the pinned pair the source served: $(tail -1 <<<"$target_read")"
    # The channel, through the read: from=seed is how an operator sees that this
    # box is not following the fleet without opening the journal (os#407).
    grep -q '"from":"seed"' <<<"$target_read" \
        || fail "update-target: the read does not name the seed as the target's source: $(tail -1 <<<"$target_read")"
    # The window came from the answer, and it is a separate field from the one
    # above - two settings whose values only look alike (os#443).
    grep -q '"window_from":"answer"' <<<"$target_read" \
        || fail "update-target: the read does not say the window came from the answer: $(tail -1 <<<"$target_read")"
    # A caller with no session must not learn what this box is being moved to.
    anon_read="$(status_of "$(full_get /api/v1/system/update-target "$apex" "" 2>/dev/null || true)")"
    grep -qE ' (401|403)' <<<"$anon_read" \
        || fail "update-target: the read answered an unauthenticated caller (status='$anon_read')"
    echo "cloud-assertions: update-target — READ OK (the brain reports the pinned pair the in-guest source served, from=seed, window from the answer, admin-only)"

    # 6d. UPDATE NOW (#488). An admin applies an available target without waiting
    #     for the window. The answer names a window twelve hours away, so only the
    #     apply route can move the box. The route takes no refs: host-agent
    #     applies the target its own loop checked.
    brain_v4="$(publish_gen "$brain_v3" moose-brain:v4 'LABEL moose.test.generation=v4')" \
        || fail "update-now: could not publish the gen-4 brain image"
    ui_v4="$(publish_gen "$ui_v3" moose-ui:v4 'LABEL moose.test.generation=v4')" \
        || fail "update-now: could not publish the gen-4 ui image"
    shut_h=$(( ( 10#$(date +%H) + 12 ) % 24 ))
    shut_window="$(printf '%02d:00-%02d:01' "$shut_h" "$shut_h")"
    write_target "$brain_v4" "$ui_v4" "v0.0.0-update-now" "$shut_window"
    systemctl restart host-agent.service || fail "update-now: could not restart host-agent for the gen-4 answer"

    avail_read=""
    for _i in $(seq 1 120); do
        avail_read="$(full_get /api/v1/system/update-target "$apex" "$session_cookie" 2>/dev/null || true)"
        grep -q '"state":"available"' <<<"$avail_read" && grep -qF "$brain_v4" <<<"$avail_read" && break
        sleep 1
    done
    grep -q '"state":"available"' <<<"$avail_read" && grep -qF "$brain_v4" <<<"$avail_read" \
        || fail "update-now: the read never offered the gen-4 pair as available: $(tail -1 <<<"$avail_read")"
    grep -qF "$brain_v4" "$ledger" \
        && fail "update-now: the box applied gen-4 before anyone asked, with its window ($shut_window) shut"

    apply_resp="$(full_send POST /api/v1/system/update-target/apply "$apex" "$session_cookie" "" 2>/dev/null || true)"
    grep -q ' 202' <<<"$(status_of "$apply_resp")" \
        || fail "update-now: POST /api/v1/system/update-target/apply was not accepted: status='$(status_of "$apply_resp")' $(tail -1 <<<"$apply_resp")"
    now_job="$(json_str_of "$apply_resp" job_id)"
    [ -n "$now_job" ] || fail "update-now: no job_id in the accepted apply: $(tail -1 <<<"$apply_resp")"
    poll_job "$now_job" 420 || fail "update-now: job $now_job never reached a terminal state (last: $(status_of "$JOB_RESP"))"
    grep -qE '"status"[[:space:]]*:[[:space:]]*"completed"' <<<"$JOB_RESP" \
        || fail "update-now: the update did not complete: $(tail -1 <<<"$JOB_RESP")"
    grep -qF "$brain_v4" "$ledger" && grep -qF "$ui_v4" "$ledger" \
        || fail "update-now: the ledger does not name the gen-4 pair after the apply: $(tr -d '\n' < "$ledger")"
    gen4="$(docker inspect -f '{{index .Config.Labels "moose.test.generation"}}' moose-brain 2>/dev/null || true)"
    [ "$gen4" = v4 ] || fail "update-now: the running brain does not carry the gen-4 marker (got '$gen4')"

    # The new brain reports the outcome of the job that replaced it.
    now_read=""
    for _i in $(seq 1 90); do
        now_read="$(full_get /api/v1/system/update-target "$apex" "$session_cookie" 2>/dev/null || true)"
        grep -q "\"id\":\"${now_job}\"" <<<"$now_read" && break
        sleep 1
    done
    grep -q "\"id\":\"${now_job}\"" <<<"$now_read" && grep -q '"outcome":"good"' <<<"$now_read" \
        || fail "update-now: the read does not report ${now_job} as a good last update: $(tail -1 <<<"$now_read")"
    # Nothing is left to apply, and the route says so rather than starting a job.
    again="$(status_of "$(full_send POST /api/v1/system/update-target/apply "$apex" "$session_cookie" "" 2>/dev/null || true)")"
    grep -q ' 409' <<<"$again" || fail "update-now: a second apply with nothing to apply answered '$again', want 409"
    echo "cloud-assertions: update-now — APPLY OK (Update now applied the checked gen-4 target outside its window; the new brain reports ${now_job} as good)"
    ;;
remap|remap-reboot)
    # The user-namespace tiers on the booted image (#531, APP_ISOLATION.md #
    # User-namespace tiers). Step 5d above has already checked the daemon side
    # on this boot: name=userns and overlay2, the proxy and the brain in the
    # host userns, Caddy and moose-ui remapped. This scenario checks the apps.
    #
    # `remap` signs the owner in and installs one app per tier: remapdrop
    # (folderless, default tier, root inside), svcdrop (service_user, default
    # tier), rootsetup (root_setup, caps tier), pgnote (default tier, on the
    # managed Postgres) and filedrop household (a folder app, host tier). It
    # checks each one, recreates the caps-tier container and checks that its
    # data is kept. `remap-reboot` boots the same disk again and runs the same
    # checks on what came back. The ids the second boot needs are left in
    # REMAP_STATE on the overlay. Each boot signs in with its own single-use
    # owner assertion, so no session crosses the reboot.
    REMAP_STATE=/var/lib/moose/test/remap-state  # on the state partition, so it survives the reboot
    [ -f "$SEED" ] || fail "remap: $MODE mode but $SEED absent (seed materializer did not run?)"
    box_id="$(json_str "$SEED" box_id)"
    [ -n "$box_id" ] || fail "remap: could not read box_id from $SEED"
    apex="${box_id}.onmoose.io"

    sso_token="$(tr -d '\r\n' < "${CREDENTIALS_DIRECTORY:-/nonexistent}/moose.sso_token" 2>/dev/null || true)"
    [ -n "$sso_token" ] || fail "remap: moose.sso_token credential missing (harness did not mint/deliver the owner assertion)"
    sso_resp="$(full_get "/_moose/sso?token=${sso_token}" "$apex" 2>/dev/null || true)"
    grep -q ' 303' <<<"$(status_of "$sso_resp")" \
        || fail "remap: SSO landing did not 303: status='$(status_of "$sso_resp")'"
    session_cookie="$(cookie_val "$sso_resp" moose_session)"
    fa_cookie="$(cookie_val "$sso_resp" moose_forward_auth)"
    [ -n "$session_cookie" ] && [ -n "$fa_cookie" ] || fail "remap: the SSO landing minted no session or forward-auth cookie"

    # A new SSO owner gets no subordinate id range. The image sets
    # SUB_UID_COUNT 0 and SUB_GID_COUNT 0 before any user exists, so useradd
    # gives the owner none, and no account can use newuidmap to reach the
    # remap range (BUILD.md # User-namespace remap). Checked on both boots: the
    # owner is created on the first.
    owner="$(json_str_of "$(full_get /api/v1/me "$apex" "$session_cookie" 2>/dev/null || true)" username)"
    [ -n "$owner" ] || fail "remap: /api/v1/me named no username for the SSO owner"
    owner_uid="$(id -u "$owner" 2>/dev/null)" || fail "remap: the SSO owner '$owner' has no host account"
    for f in /etc/subuid /etc/subgid; do
        grep -q "^${owner}:" "$f" && fail "remap: the SSO owner '$owner' has a subordinate id range in $f: $(grep "^${owner}:" "$f")"
        f_lines="$(grep -cv '^[[:space:]]*$' "$f")"
        [ "$f_lines" = 1 ] || fail "remap: $f has $f_lines entries, want only moose-remap:${remap_base}:65536: $(tr '\n' ' ' < "$f")"
    done
    echo "cloud-assertions: remap: the SSO owner '$owner' (host uid $owner_uid) has no /etc/subuid or /etc/subgid range; each file holds only moose-remap:${remap_base}:65536"

    # remap_install MANIFEST SCOPE sets R_ID and R_SLUG, or fails with the
    # brain's own error. These helpers set globals instead of printing: a fail
    # inside $(...) would only leave the subshell.
    remap_install() {
        local resp job st="" jr=""
        resp="$(full_send POST /api/v1/apps "$apex" "$session_cookie" "{\"manifest_id\":\"$1\",\"scope\":\"$2\"}" 2>/dev/null)"
        job="$(json_str_of "$resp" job_id)"
        [ -n "$job" ] || fail "remap: install $1 did not start: status='$(status_of "$resp")' body=$(tail -1 <<<"$resp" | cut -c1-400)"
        for _i in $(seq 1 300); do
            jr="$(full_get "/api/v1/jobs/${job}" "$apex" "$session_cookie" 2>/dev/null || true)"
            st="$(json_str_of "$jr" status)"
            case "$st" in completed|failed|cancelled|stalled) break ;; esac
            sleep 1
        done
        [ "$st" = completed ] || fail "remap: install $1 ended '$st': $(grep -o '"error":{[^}]*}' <<<"$jr" | cut -c1-600)"
        R_ID="$(json_str_of "$jr" instance_id)"
        R_SLUG="$(json_str_of "$jr" slug)"
        [ -n "$R_ID" ] && [ -n "$R_SLUG" ] || fail "remap: install $1 completed with no instance id or slug: $(tail -1 <<<"$jr" | cut -c1-400)"
    }
    # remap_ctr INSTANCE_ID SERVICE sets R_CTR to that service's running
    # container, waiting for it (an app comes back a while after a reboot).
    remap_ctr() {
        R_CTR=""
        for _i in $(seq 1 180); do
            R_CTR="$(docker ps --filter "label=moose.instance_id=$1" --filter "label=com.docker.compose.service=$2" --filter status=running --format '{{.Names}}' | head -1)"
            [ -n "$R_CTR" ] && return 0
            sleep 1
        done
        fail "remap: no running container for $2 (instance $1): $(docker ps -a --filter "label=moose.instance_id=$1" --format '{{.Names}} {{.Status}}' | tr '\n' ' ')"
    }
    # remap_get SLUG PATH sets R_BODY to the body of a 200 from the app,
    # through Caddy with the owner's forward-auth cookie.
    remap_get() {
        local r=""
        for _i in $(seq 1 180); do
            r="$(full_get "$2" "$1.$apex" "$fa_cookie" 2>/dev/null || true)"
            if grep -q ' 200' <<<"$(status_of "$r")"; then
                R_BODY="$(sed '1,/^\r*$/d' <<<"$r" | tr -d '\r')"
                return 0
            fi
            sleep 1
        done
        fail "remap: GET $2 on $1.$apex through Caddy never answered 200: status='$(status_of "$r")'; caddy route ids: $(caddy_admin_get /config/apps/http/servers/moose/routes 2>&1 | grep -o '"@id":"[^"]*"' | tr '\n' ' ')"
    }
    remap_wait_file() { for _i in $(seq 1 60); do [ -s "$1" ] && return 0; sleep 1; done; return 1; }
    remap_owner() { stat -c '%u:%g' "$1" 2>/dev/null || echo "<missing $1>"; }
    remap_nocaps() { case "$1" in null|'[]') return 0 ;; *) return 1 ;; esac; }
    remap_inst() { echo "/var/lib/moose/state/instances/$1"; }

    # remap_checks runs every per-tier check. Both boots run it: after the
    # install, and after the reboot on what the box brought back.
    remap_checks() {
        local c um user capadd puid dir owner f_owner want

        # 1. Folderless, default tier: remapped, root inside, so the process
        #    and its data are host uid base.
        remap_ctr "$RD_ID" remapdrop; c="$R_CTR"
        um="$(docker inspect "$c" --format '{{.HostConfig.UsernsMode}}')"
        user="$(docker inspect "$c" --format '{{.Config.User}}')"
        capadd="$(docker inspect "$c" --format '{{json .HostConfig.CapAdd}}')"
        [ -z "$um" ] || fail "remap: remapdrop UsernsMode is '$um', want the daemon default (remapped)"
        [ "$user" = "0:0" ] || fail "remap: remapdrop runs as '$user', want 0:0 (the brain's own uid)"
        remap_nocaps "$capadd" || fail "remap: remapdrop cap_add is $capadd, want none (default tier)"
        puid="$(host_uid_of "$c")"
        [ "$puid" = "$remap_base" ] || fail "remap: remapdrop runs as host uid '$puid', want $remap_base"
        dir="$(remap_inst "$RD_ID")/data"
        owner="$(remap_owner "$dir")"
        [ "$owner" = "$remap_base:$remap_base" ] || fail "remap: remapdrop data dir is owned $owner, want $remap_base:$remap_base"
        remap_wait_file "$dir/id.txt" || fail "remap: remapdrop wrote no $dir/id.txt"
        f_owner="$(remap_owner "$dir/id.txt")"
        [ "$f_owner" = "$remap_base:$remap_base" ] || fail "remap: remapdrop id.txt is owned $f_owner, want $remap_base:$remap_base"
        remap_get "$RD_SLUG" /id.txt
        grep -q 'uid=0(root)' <<<"$R_BODY" || fail "remap: remapdrop /id.txt through Caddy says '$R_BODY', want uid=0(root)"
        echo "cloud-assertions: remap [$MODE]: default tier, folderless: remapdrop UsernsMode='' user=$user cap_add=$capadd host uid $puid; data dir $owner, id.txt $f_owner; through Caddy: $R_BODY"

        # 2. service_user, default tier: its own identity from the app-service
        #    band, shifted by base on the host.
        remap_ctr "$SD_ID" svcdrop; c="$R_CTR"
        um="$(docker inspect "$c" --format '{{.HostConfig.UsernsMode}}')"
        user="$(docker inspect "$c" --format '{{.Config.User}}')"
        capadd="$(docker inspect "$c" --format '{{json .HostConfig.CapAdd}}')"
        local su_uid="${user%%:*}" su_gid="${user#*:}"
        [ -z "$um" ] || fail "remap: svcdrop UsernsMode is '$um', want the daemon default (remapped)"
        case "$su_uid:$su_gid" in *[!0-9:]*|:*|*:) fail "remap: svcdrop user is '$user', want a numeric uid:gid" ;; esac
        [ "$su_uid" -ge 2100 ] && [ "$su_uid" -lt 3000 ] || fail "remap: svcdrop runs as uid $su_uid, want one from the app-service band (2100 to 2999)"
        remap_nocaps "$capadd" || fail "remap: svcdrop cap_add is $capadd, want none (default tier)"
        puid="$(host_uid_of "$c")"
        [ "$puid" = "$((remap_base + su_uid))" ] || fail "remap: svcdrop runs as host uid '$puid', want $((remap_base + su_uid))"
        dir="$(remap_inst "$SD_ID")/data"
        want="$((remap_base + su_uid)):$((remap_base + su_gid))"
        owner="$(remap_owner "$dir")"
        [ "$owner" = "$want" ] || fail "remap: svcdrop data dir is owned $owner, want $want (base + its uid:gid)"
        remap_wait_file "$dir/id.txt" || fail "remap: svcdrop wrote no $dir/id.txt"
        f_owner="$(remap_owner "$dir/id.txt")"
        [ "$f_owner" = "$want" ] || fail "remap: svcdrop id.txt is owned $f_owner, want $want"
        remap_get "$SD_SLUG" /id.txt
        grep -q "uid=${su_uid}" <<<"$R_BODY" || fail "remap: svcdrop /id.txt through Caddy says '$R_BODY', want uid=$su_uid"
        echo "cloud-assertions: remap [$MODE]: default tier, service_user: svcdrop UsernsMode='' user=$user cap_add=$capadd host uid $puid; data dir $owner, id.txt $f_owner; through Caddy: $R_BODY"

        # 3. root_setup, caps tier: remapped, no user: pin, the five
        #    capabilities back and nothing more. Its start chowns its data to
        #    www-data (33) as root, then drops, so the running process is host
        #    uid base+33 and its data lands there.
        remap_ctr "$RS_ID" rootsetup; c="$R_CTR"
        um="$(docker inspect "$c" --format '{{.HostConfig.UsernsMode}}')"
        user="$(docker inspect "$c" --format '{{.Config.User}}')"
        capadd="$(docker inspect "$c" --format '{{json .HostConfig.CapAdd}}')"
        local caps capdrop secopt
        caps="$(tr -d '[]" ' <<<"$capadd" | tr ',' '\n' | sed 's/^CAP_//' | sort | tr '\n' ' ')"
        capdrop="$(docker inspect "$c" --format '{{json .HostConfig.CapDrop}}')"
        secopt="$(docker inspect "$c" --format '{{json .HostConfig.SecurityOpt}}')"
        [ -z "$um" ] || fail "remap: rootsetup UsernsMode is '$um', want the daemon default (remapped); the caps tier must never be in the host userns"
        [ -z "$user" ] || fail "remap: rootsetup runs with user '$user', want no user: pin (caps tier)"
        [ "$caps" = "CHOWN DAC_OVERRIDE FOWNER SETGID SETUID " ] || fail "remap: rootsetup cap_add is $capadd, want exactly CHOWN SETUID SETGID DAC_OVERRIDE FOWNER"
        grep -q '"ALL"' <<<"$capdrop" || fail "remap: rootsetup cap_drop is $capdrop, want ALL"
        grep -q 'no-new-privileges' <<<"$secopt" || fail "remap: rootsetup security_opt is $secopt, want no-new-privileges"
        puid="$(host_uid_of "$c")"
        [ "$puid" = "$((remap_base + 33))" ] || fail "remap: rootsetup runs as host uid '$puid', want $((remap_base + 33)) (www-data, after the root start)"
        dir="$(remap_inst "$RS_ID")/data"
        owner="$(remap_owner "$dir")"
        [ "$owner" = "$remap_base:$remap_base" ] || fail "remap: rootsetup data dir is owned $owner, want $remap_base:$remap_base (the container's root, caps tier)"
        want="$((remap_base + 33)):$((remap_base + 33))"
        f_owner="$(remap_owner "$dir/db")"
        [ "$f_owner" = "$want" ] || fail "remap: rootsetup data/db is owned $f_owner, want $want (chowned by its root start)"
        remap_wait_file "$dir/db/token" || fail "remap: rootsetup wrote no $dir/db/token"
        [ "$(remap_owner "$dir/db/token")" = "$want" ] || fail "remap: rootsetup token is owned $(remap_owner "$dir/db/token"), want $want"
        remap_get "$RS_SLUG" /token
        RS_TOKEN_NOW="$R_BODY"
        [ -n "$RS_TOKEN_NOW" ] && [ "$RS_TOKEN_NOW" = "$(cat "$dir/db/token")" ] \
            || fail "remap: rootsetup /token through Caddy says '$RS_TOKEN_NOW', the file says '$(cat "$dir/db/token")'"
        echo "cloud-assertions: remap [$MODE]: caps tier, root_setup: rootsetup UsernsMode='' user='$user' cap_add=$capadd cap_drop=$capdrop security_opt=$secopt host uid $puid; data dir $owner, data/db $f_owner; token through Caddy: $RS_TOKEN_NOW"

        # 4. Managed Postgres, default tier: the service runs remapped and its
        #    entrypoint gives PGDATA to postgres (999), so host uid base+999.
        #    pgnote, a folderless app on it, runs remapped as root inside and
        #    its row is in its own database.
        remap_ctr "$PG_ID" pgnote; c="$R_CTR"
        um="$(docker inspect "$c" --format '{{.HostConfig.UsernsMode}}')"
        user="$(docker inspect "$c" --format '{{.Config.User}}')"
        [ -z "$um" ] || fail "remap: pgnote UsernsMode is '$um', want the daemon default (remapped)"
        [ "$user" = "0:0" ] || fail "remap: pgnote runs as '$user', want 0:0"
        puid="$(host_uid_of "$c")"
        [ "$puid" = "$remap_base" ] || fail "remap: pgnote runs as host uid '$puid', want $remap_base"
        local pg=moose-svc-postgres-16 pg_um pg_puid pg_owner pg_db pg_row=""
        for _i in $(seq 1 120); do
            [ "$(docker inspect "$pg" --format '{{.State.Health.Status}}' 2>/dev/null)" = healthy ] && break
            sleep 1
        done
        [ "$(docker inspect "$pg" --format '{{.State.Health.Status}}' 2>/dev/null)" = healthy ] \
            || fail "remap: $pg never became healthy: $(docker ps -a --filter "name=$pg" --format '{{.Status}}') log: $(docker logs --tail 5 "$pg" 2>&1 | tr '\n' ' ')"
        pg_um="$(docker inspect "$pg" --format '{{.HostConfig.UsernsMode}}' 2>/dev/null)"
        [ -z "$pg_um" ] || fail "remap: $pg UsernsMode is '$pg_um', want the daemon default (remapped)"
        pg_puid="$(host_uid_of "$pg")"
        [ "$pg_puid" = "$((remap_base + 999))" ] || fail "remap: $pg runs as host uid '$pg_puid', want $((remap_base + 999))"
        pg_owner="$(remap_owner /var/lib/moose/state/services/postgres-16/data)"
        [ "${pg_owner%%:*}" = "$((remap_base + 999))" ] || fail "remap: postgres-16 data dir is owned $pg_owner, want uid $((remap_base + 999))"
        pg_db="$(sed -n 's/^MOOSE_SERVICE_DATABASE_NAME=//p' "$(remap_inst "$PG_ID")/.env")"
        [ -n "$pg_db" ] || fail "remap: pgnote .env names no MOOSE_SERVICE_DATABASE_NAME"
        for _i in $(seq 1 120); do
            pg_row="$(docker exec "$pg" psql -U postgres -d "$pg_db" -tAc 'select v from moose_notes' 2>&1)"
            [ "$pg_row" = moose-531-note ] && break
            sleep 1
        done
        [ "$pg_row" = moose-531-note ] || fail "remap: pgnote's row is not in database $pg_db: '$pg_row'; pgnote log: $(docker logs --tail 5 "$c" 2>&1 | tr '\n' ' ')"
        echo "cloud-assertions: remap [$MODE]: managed Postgres, default tier: $pg UsernsMode='' host uid $pg_puid, data dir $pg_owner; pgnote UsernsMode='' user=$user host uid $puid; its row in database $pg_db: $pg_row"

        # 5. A folder app, host tier: it acts as the real moose-app identity on
        #    the shared tree, so no remap and no capability.
        remap_ctr "$FD_ID" filedrop; c="$R_CTR"
        um="$(docker inspect "$c" --format '{{.HostConfig.UsernsMode}}')"
        user="$(docker inspect "$c" --format '{{.Config.User}}')"
        capadd="$(docker inspect "$c" --format '{{json .HostConfig.CapAdd}}')"
        [ "$um" = host ] || fail "remap: filedrop (household) UsernsMode is '${um:-<empty>}', want host (folder app)"
        [ "$user" = "2000:2000" ] || fail "remap: filedrop (household) runs as '$user', want moose-app 2000:2000"
        remap_nocaps "$capadd" || fail "remap: filedrop cap_add is $capadd, want none (host tier)"
        puid="$(host_uid_of "$c")"
        [ "$puid" = 2000 ] || fail "remap: filedrop runs as host uid '$puid', want the real 2000"
        remap_wait_file /srv/moose/shared/Documents/filedrop.txt || fail "remap: filedrop wrote no /srv/moose/shared/Documents/filedrop.txt"
        f_owner="$(remap_owner /srv/moose/shared/Documents/filedrop.txt)"
        [ "$f_owner" = "2000:2001" ] || fail "remap: /srv/moose/shared/Documents/filedrop.txt is owned $f_owner, want the real 2000:2001"
        echo "cloud-assertions: remap [$MODE]: host tier, folder app: filedrop UsernsMode=host user=$user cap_add=$capadd host uid $puid; /srv/moose/shared/Documents/filedrop.txt $f_owner"
    }

    if [ "$MODE" = remap ]; then
        # The managed service and pgnote run postgres:16. It is test-only and
        # outside the first-boot loader's dir, so only this boot loads it.
        docker load -i /var/lib/moose/test-images/postgres-16.tar >/dev/null 2>&1 \
            || fail "remap: docker load postgres-16.tar failed: $(docker load -i /var/lib/moose/test-images/postgres-16.tar 2>&1 | tail -2)"

        remap_install remapdrop personal; RD_ID="$R_ID"; RD_SLUG="$R_SLUG"
        remap_install svcdrop personal; SD_ID="$R_ID"; SD_SLUG="$R_SLUG"
        remap_install rootsetup personal; RS_ID="$R_ID"; RS_SLUG="$R_SLUG"
        remap_install pgnote personal; PG_ID="$R_ID"
        remap_install filedrop household; FD_ID="$R_ID"
        echo "cloud-assertions: remap: installed remapdrop, svcdrop, rootsetup, pgnote and filedrop (household)"

        remap_checks
        # A restart loop would mean the root start failed at least once.
        rs_restarts="$(docker inspect "$(docker ps --filter "label=moose.instance_id=$RS_ID" --format '{{.Names}}' | head -1)" --format '{{.RestartCount}}')"
        [ "$rs_restarts" = 0 ] || fail "remap: rootsetup restarted $rs_restarts times; its root start should work the first time in the caps tier"
        rs_token="$RS_TOKEN_NOW"

        # The caps-tier app keeps its data across a recreate. Recreate it the
        # way the brain runs compose, so the container is new and its start
        # runs as root again on the data it left.
        remap_ctr "$RS_ID" rootsetup; old_cid="$(docker inspect "$R_CTR" --format '{{.Id}}')"
        rc_out="$(cd "$(remap_inst "$RS_ID")" && docker compose -f compose.yml -f compose.override.yml --env-file .env -p "moose-$RS_ID" up -d --force-recreate 2>&1)" \
            || fail "remap: recreating rootsetup failed: $(tail -3 <<<"$rc_out" | tr '\n' ' ')"
        remap_ctr "$RS_ID" rootsetup; new_cid="$(docker inspect "$R_CTR" --format '{{.Id}}')"
        [ -n "$new_cid" ] && [ "$new_cid" != "$old_cid" ] || fail "remap: rootsetup was not recreated (${old_cid:0:12} -> ${new_cid:0:12})"
        remap_checks
        [ "$RS_TOKEN_NOW" = "$rs_token" ] || fail "remap: rootsetup lost its data on a recreate: token '$rs_token' became '$RS_TOKEN_NOW'"
        echo "cloud-assertions: remap: the caps-tier app kept its data across a container recreate (${old_cid:0:12} -> ${new_cid:0:12}), token $rs_token"

        mkdir -p "$(dirname "$REMAP_STATE")" && chmod 700 "$(dirname "$REMAP_STATE")"
        printf 'RD_ID=%q\nRD_SLUG=%q\nSD_ID=%q\nSD_SLUG=%q\nRS_ID=%q\nRS_SLUG=%q\nPG_ID=%q\nFD_ID=%q\nrs_token=%q\n' \
            "$RD_ID" "$RD_SLUG" "$SD_ID" "$SD_SLUG" "$RS_ID" "$RS_SLUG" "$PG_ID" "$FD_ID" "$rs_token" > "$REMAP_STATE"
        sync
        echo "cloud-assertions: remap: every tier checked on the first boot; ids left for the reboot"
    else
        [ -f "$REMAP_STATE" ] || fail "remap-reboot: no $REMAP_STATE from the first boot (did the remap boot run on this disk?)"
        # shellcheck disable=SC1090
        . "$REMAP_STATE"
        remap_checks
        [ "$RS_TOKEN_NOW" = "$rs_token" ] || fail "remap-reboot: rootsetup lost its data on a reboot: token '$rs_token' became '$RS_TOKEN_NOW'"
        echo "cloud-assertions: remap-reboot: every tier checked again after a real reboot of the same disk; the caps-tier app kept its data (token $rs_token)"
    fi
    ;;
app-update)
    # APP UPDATES ON A BOOTED BOX (#630, UPDATES.md # 4, APP_LIFECYCLE.md #
    # update + rollback). The only proof of the app update path with the
    # socket proxy, the userns remap and a real managed Postgres together. The
    # app is upnote (dev/cloud/test/catalog/upnote): each version adds the row
    # row-<version> to its database and its version to data/starts.txt. A new
    # catalog version reaches the box as a file the boot copies over the
    # staged catalog, then a brain restart, which reads it and checks for
    # updates. Two stages, one per slot:
    #   1 (slot A) A: update 1.0 to 2.0 by hand; B: 3.0 is broken and rolls
    #              back, 3.1 asks for internet and waits for the owner's yes,
    #              then Go back to 2.0; C: the nightly window applies 4.0
    #              while the app's hold keeps the OS switch waiting, then the
    #              box switches to slot B and reboots.
    #   2 (slot B) the app on 4.0 on its data, marked as updated overnight,
    #              and the owner told.
    # On a run that publishes the OS (os_mode=refuse) RAUC refuses the test
    # bundle, so stage 1 runs the night with no OS part and ends there.
    [ -f "$SEED" ] || fail "app-update: $SEED absent"
    box_id="$(json_str "$SEED" box_id)"
    apex="${box_id}.onmoose.io"
    os_cred="$(tr -d '\r\n' < "${CREDENTIALS_DIRECTORY:-/nonexistent}/moose.os_test" 2>/dev/null || true)"
    IFS=: read -r os_mode os_ver os_sum <<<"$os_cred"
    [ -n "$os_ver" ] && [ -n "$os_sum" ] || fail "app-update: moose.os_test credential missing or malformed ('$os_cred')"
    stage="$(os_stage)"
    target_dir=/var/lib/moose/test-target
    au_inst() { echo "/var/lib/moose/state/instances/$AU_ID"; }
    ha_log() { journalctl -u host-agent.service -b --no-pager -o short-unix 2>&1; }
    # The admin read of what host-agent decided, body only.
    au_read() { sed '1,/^\r*$/d' <<<"$(full_get /api/v1/system/update-target "$apex" "$session_cookie" 2>/dev/null || true)" | tr -d '\r'; }
    # The app as the brain reports it, body only (one line of JSON).
    au_app() { sed '1,/^\r*$/d' <<<"$(full_get "/api/v1/apps/$AU_ID" "$apex" "$session_cookie" 2>/dev/null || true)" | tr -d '\r'; }
    # au_has DOC KEY VALUE: the document has "KEY":VALUE (VALUE as JSON).
    au_has() { grep -qF "\"$2\":$3" <<<"$1"; }
    au_rows() { docker exec moose-svc-postgres-16 psql -U postgres -d "$AU_DB" -tAc 'select v from upnote_rows order by v' 2>&1 | tr '\n' ' ' | sed 's/ $//'; }
    au_starts() { tr '\n' ' ' < "$(au_inst)/data/starts.txt" 2>/dev/null | sed 's/ $//'; }
    au_ctr() {
        AU_CTR=""
        for _i in $(seq 1 180); do
            AU_CTR="$(docker ps --filter "label=moose.instance_id=$AU_ID" --filter "label=com.docker.compose.service=upnote" --filter status=running --format '{{.Names}}' | head -1)"
            [ -n "$AU_CTR" ] && return 0
            sleep 1
        done
        fail "app-update: no running upnote container: $(docker ps -a --filter "label=moose.instance_id=$AU_ID" --format '{{.Names}} {{.Status}}' | tr '\n' ' ')"
    }
    # au_job RESPONSE WHAT waits for the job the response started and sets
    # AU_ST and AU_JR. WATCH, when set, runs every second while it waits.
    au_job() {
        local job; AU_ST=""; AU_JR=""
        job="$(json_str_of "$1" job_id)"
        [ -n "$job" ] || fail "app-update: $2 did not start: status='$(status_of "$1")' body=$(tail -1 <<<"$1" | cut -c1-400)"
        for _i in $(seq 1 600); do
            AU_JR="$(full_get "/api/v1/jobs/${job}" "$apex" "$session_cookie" 2>/dev/null || true)"
            AU_ST="$(json_str_of "$AU_JR" status)"
            case "$AU_ST" in completed|failed|cancelled|stalled) return 0 ;; esac
            [ -n "${WATCH:-}" ] && $WATCH
            sleep 1
        done
        fail "app-update: $2 did not end in 600 s (last status '$AU_ST')"
    }
    # au_running VERSION: the app is running on VERSION, in its container.
    au_running() {
        local a=""
        for _i in $(seq 1 120); do
            a="$(au_app)"
            au_has "$a" state '"running"' && au_has "$a" version "\"$1\"" && break
            sleep 1
        done
        au_has "$a" state '"running"' && au_has "$a" version "\"$1\"" \
            || fail "app-update: the app is not running on $1: $(cut -c1-600 <<<"$a")"
        au_ctr
        [ "$(docker inspect "$AU_CTR" --format '{{range .Config.Env}}{{println .}}{{end}}' | sed -n 's/^UPNOTE_VERSION=//p')" = "$1" ] \
            || fail "app-update: the upnote container does not run $1: $(docker inspect "$AU_CTR" --format '{{.Config.Env}}' | cut -c1-300)"
        # Still in the default tier after the update: remapped, root inside.
        [ -z "$(docker inspect "$AU_CTR" --format '{{.HostConfig.UsernsMode}}')" ] && [ "$(host_uid_of "$AU_CTR")" = "$remap_base" ] \
            || fail "app-update: upnote $1 is not remapped: UsernsMode='$(docker inspect "$AU_CTR" --format '{{.HostConfig.UsernsMode}}')' host uid '$(host_uid_of "$AU_CTR")'"
    }
    # au_rows_are WANT: the database holds exactly these rows, once the app
    # has written its own.
    au_rows_are() {
        local r=""
        for _i in $(seq 1 120); do r="$(au_rows)"; [ "$r" = "$1" ] && return 0; sleep 1; done
        fail "app-update: the rows are '$r', want '$1'"
    }
    # au_catalog VERSION: the catalog now has upnote VERSION. The brain reads
    # the staged file at startup only, and checks for updates there.
    au_catalog() {
        cp "/var/lib/moose/test-catalogs/upnote-$1.json" /var/lib/moose/catalog-seed.json || fail "app-update: no test catalog for upnote $1"
        docker restart moose-brain >/dev/null || fail "app-update: could not restart the brain"
        local a=""
        for _i in $(seq 1 180); do
            a="$(au_app)"
            au_has "$a" available_version "\"$1\"" && return 0
            sleep 1
        done
        fail "app-update: after the catalog moved to $1 the brain offers no update to it: $(cut -c1-600 <<<"$a")"
    }
    # au_target WINDOW [os]: the answer the in-guest source serves, with the
    # OS bundle when the second word is os.
    au_target() {
        if [ "${2:-}" = os ]; then
            printf '{"version":"os-test","window":"%s","os":[{"version":"%s","bundle_url":"http://127.0.0.1:5001/bundles/os-test.raucb","bundle_sha256":"%s"}]}\n' \
                "$1" "$os_ver" "$os_sum" > "$target_dir/target.json"
        else
            printf '{"version":"os-test","window":"%s"}\n' "$1" > "$target_dir/target.json"
        fi
        systemctl restart host-agent.service || fail "app-update: could not restart host-agent"
        local rd=""
        for _i in $(seq 1 120); do rd="$(au_read)"; grep -qF "\"window\":\"$1\"" <<<"$rd" && return 0; sleep 1; done
        fail "app-update: host-agent did not take the window $1 from the answer: $(cut -c1-400 <<<"$rd")"
    }

    if [ "$stage" = 1 ]; then
        [ "$BOOTED" = A ] || fail "app-update: the first boot is on slot '$BOOTED', want A"
        sso_token="$(tr -d '\r\n' < "${CREDENTIALS_DIRECTORY:-/nonexistent}/moose.sso_token" 2>/dev/null || true)"
        [ -n "$sso_token" ] || fail "app-update: moose.sso_token credential missing"
        sso_resp="$(full_get "/_moose/sso?token=${sso_token}" "$apex" 2>/dev/null || true)"
        grep -q ' 303' <<<"$(status_of "$sso_resp")" || fail "app-update: SSO landing did not 303: status='$(status_of "$sso_resp")'"
        session_cookie="$(cookie_val "$sso_resp" moose_session)"
        [ -n "$session_cookie" ] || fail "app-update: no moose_session cookie from the SSO landing"

        # The in-guest update source, with a window twelve hours away, so
        # nothing updates on its own before phase C, whatever the hour of
        # the run. The default window (03:00-04:00) would otherwise be live
        # for a run that starts near 03:00. The bundle disk is mounted for
        # phase C; with os_mode=full host-agent installs it into slot B ahead
        # of the window, as on a real night.
        mkdir -p "$target_dir/bundles"
        bdev="$(blkid -L moose-os-test 2>/dev/null || true)"
        [ -n "$bdev" ] || fail "app-update: no disk labelled moose-os-test (the harness's bundle disk)"
        mount -o ro "$bdev" "$target_dir/bundles" || fail "app-update: cannot mount the bundle disk $bdev"
        mkdir -p /etc/systemd/system/host-agent.service.d
        printf '[Service]\nEnvironment=MOOSE_UPDATE_OS_URL_PREFIX=http://127.0.0.1:5001/\n' > /etc/systemd/system/host-agent.service.d/30-os-update-test.conf
        systemctl daemon-reload
        caddy_image="$(docker inspect -f '{{.Config.Image}}' moose-caddy 2>/dev/null || true)"
        docker rm -f moose-test-target >/dev/null 2>&1 || true
        printf '{"version":"os-test"}\n' > "$target_dir/target.json"
        docker run -d --restart unless-stopped --name moose-test-target -p 127.0.0.1:5001:80 -v "$target_dir":/srv:ro "$caddy_image" \
            caddy file-server --root /srv --listen :80 >/dev/null 2>&1 || fail "app-update: could not start the in-guest file server"
        for _i in $(seq 1 60); do grep -q ' 200' <<<"$(http_status_addr 127.0.0.1 5001 /target.json 2>/dev/null)" && break; sleep 1; done
        shut="$(printf '%02d:00-%02d:01' $(( (10#$(date +%H) + 12) % 24 )) $(( (10#$(date +%H) + 12) % 24 )))"
        au_target "$shut" "$([ "$os_mode" = full ] && echo os)"

        # The managed Postgres and upnote run postgres:16, test-only like
        # the remap boot's.
        docker load -i /var/lib/moose/test-images/postgres-16.tar >/dev/null 2>&1 \
            || fail "app-update: docker load postgres-16.tar failed: $(docker load -i /var/lib/moose/test-images/postgres-16.tar 2>&1 | tail -2)"
        resp="$(full_send POST /api/v1/apps "$apex" "$session_cookie" '{"manifest_id":"upnote","scope":"personal"}' 2>/dev/null)"
        au_job "$resp" "install upnote 1.0"
        [ "$AU_ST" = completed ] || fail "app-update: install upnote 1.0 ended '$AU_ST': $(grep -o '"error":{[^}]*}' <<<"$AU_JR" | cut -c1-600)"
        AU_ID="$(json_str_of "$AU_JR" instance_id)"
        [ -n "$AU_ID" ] || fail "app-update: install completed with no instance id"
        AU_DB="$(sed -n 's/^MOOSE_SERVICE_DATABASE_NAME=//p' "$(au_inst)/.env")"
        [ -n "$AU_DB" ] || fail "app-update: upnote's .env names no MOOSE_SERVICE_DATABASE_NAME"
        # Automatic updates off until phase C: phases A and B are by hand.
        au_off="$(full_send PUT "/api/v1/apps/$AU_ID/auto-update" "$apex" "$session_cookie" '{"enabled":false}' 2>/dev/null)"
        grep -q ' 200' <<<"$(status_of "$au_off")" || fail "app-update: turning automatic updates off failed: $(status_of "$au_off")"
        au_running 1.0
        au_rows_are "row-1.0"
        echo "cloud-assertions: app-update: upnote 1.0 installed ($AU_ID) on the managed Postgres (database $AU_DB), remapped; rows: $(au_rows); starts: $(au_starts)"

        # A. AN UPDATE BY HAND, 1.0 to 2.0. The new version runs on the old
        #    data, and the snapshot of that data is kept for Go back.
        au_catalog 2.0
        au_has "$(au_app)" status '"available"' || fail "app-update: 2.0 is not classified available: $(au_app | cut -c1-600)"
        resp="$(full_send POST "/api/v1/apps/$AU_ID/update" "$apex" "$session_cookie" '' 2>/dev/null)"
        au_job "$resp" "the update to 2.0"
        [ "$AU_ST" = completed ] || fail "app-update: the update to 2.0 ended '$AU_ST': $(grep -o '"error":{[^}]*}' <<<"$AU_JR" | cut -c1-600)"
        au_running 2.0
        au_rows_are "row-1.0 row-2.0"
        [ "$(au_starts)" = "1.0 2.0" ] || fail "app-update: data/starts.txt says '$(au_starts)' after the update to 2.0, want '1.0 2.0'"
        snap="$(au_inst)/snapshots/pre-update-1.0"
        [ -s "$snap.json" ] && [ -s "$snap.tar" ] && ls "$snap".*.pgdump >/dev/null 2>&1 \
            || fail "app-update: no complete snapshot of 1.0: $(ls -la "$(au_inst)/snapshots" 2>&1 | tr '\n' ' ')"
        echo "cloud-assertions: app-update: UPDATE OK (1.0 to 2.0 by hand: running 2.0 on the old row and file, snapshot pre-update-1.0 kept: $(cd "$(au_inst)/snapshots" && ls | tr '\n' ' '))"

        # B1. A BROKEN UPDATE, 2.0 to 3.0. 3.0 writes its row and its line,
        #     then reports unhealthy. The update must put 2.0 back on the data
        #     from before it: the restore goes through the socket proxy.
        au_catalog 3.0
        saw3=""
        au_watch3() { [ -n "$saw3" ] && return 0; grep -qw 'row-3.0' <<<"$(au_rows)" && grep -qx 3.0 "$(au_inst)/data/starts.txt" 2>/dev/null && saw3=yes; return 0; }
        resp="$(full_send POST "/api/v1/apps/$AU_ID/update" "$apex" "$session_cookie" '' 2>/dev/null)"
        WATCH=au_watch3 au_job "$resp" "the update to 3.0"
        [ -n "$saw3" ] || fail "app-update: 3.0 never wrote its row and its line, so the rollback proves nothing (job '$AU_ST')"
        au_running 2.0
        a="$(au_app)"
        au_has "$a" failed_version '"3.0"' || fail "app-update: the failed update to 3.0 is not recorded: $(cut -c1-600 <<<"$a")"
        au_rows_are "row-1.0 row-2.0"
        grep -qx 3.0 "$(au_inst)/data/starts.txt" && fail "app-update: data/starts.txt still has 3.0's line after the rollback: '$(au_starts)'"
        echo "cloud-assertions: app-update: ROLLBACK OK (3.0 wrote its row and line, went unhealthy, job '$AU_ST'; back on 2.0 with rows '$(au_rows)' and starts '$(au_starts)', failure recorded)"

        # B2. AN UPDATE THAT ASKS FOR MORE, 2.0 to 3.1 (internet). It waits
        #     for the owner, who is told, and a plain Update is refused.
        au_catalog 3.1
        a="$(au_app)"
        au_has "$a" status '"needs_approval"' || fail "app-update: 3.1 is not classified needs_approval: $(cut -c1-600 <<<"$a")"
        resp="$(full_send POST "/api/v1/apps/$AU_ID/update" "$apex" "$session_cookie" '' 2>/dev/null)"
        grep -qE ' 4[0-9][0-9]' <<<"$(status_of "$resp")" || fail "app-update: a plain Update of 3.1 was not refused: $(status_of "$resp")"
        au_running 2.0
        nb=""
        for _i in $(seq 1 60); do nb="$(full_get /api/v1/notifications "$apex" "$session_cookie" 2>/dev/null || true)"; grep -q ' 3.1 wants new access' <<<"$nb" && break; sleep 1; done
        grep -q ' 3.1 wants new access' <<<"$nb" || fail "app-update: the owner was not told that 3.1 wants new access: $(sed '1,/^\r*$/d' <<<"$nb" | cut -c1-400)"
        resp="$(full_send POST "/api/v1/apps/$AU_ID/update/approve" "$apex" "$session_cookie" '{"version":"3.1"}' 2>/dev/null)"
        au_job "$resp" "the approved update to 3.1"
        [ "$AU_ST" = completed ] || fail "app-update: the approved update to 3.1 ended '$AU_ST': $(grep -o '"error":{[^}]*}' <<<"$AU_JR" | cut -c1-600)"
        au_running 3.1
        au_rows_are "row-1.0 row-2.0 row-3.1"
        grep -qx 3.1 "$(au_inst)/data/starts.txt" || fail "app-update: 3.1 wrote no line to data/starts.txt: '$(au_starts)'"
        echo "cloud-assertions: app-update: APPROVAL OK (3.1 waited for the owner, a plain Update was refused, the owner was told; after the yes it runs 3.1)"

        # B3. GO BACK. The app returns to 2.0 with the data from just before
        #     3.1, and its automatic updates stay off.
        au_has "$(au_app)" can_rollback true || fail "app-update: no Go back offered after the update to 3.1: $(au_app | cut -c1-600)"
        resp="$(full_send POST "/api/v1/apps/$AU_ID/rollback" "$apex" "$session_cookie" '' 2>/dev/null)"
        au_job "$resp" "Go back"
        [ "$AU_ST" = completed ] || fail "app-update: Go back ended '$AU_ST': $(grep -o '"error":{[^}]*}' <<<"$AU_JR" | cut -c1-600)"
        au_running 2.0
        au_rows_are "row-1.0 row-2.0"
        grep -qx 3.1 "$(au_inst)/data/starts.txt" && fail "app-update: data/starts.txt still has 3.1's line after Go back: '$(au_starts)'"
        grep -qx 1.0 "$(au_inst)/data/starts.txt" || fail "app-update: data/starts.txt lost 1.0's line after Go back: '$(au_starts)'"
        au_has "$(au_app)" auto_update false || fail "app-update: automatic updates are on after Go back: $(au_app | cut -c1-600)"
        echo "cloud-assertions: app-update: GO BACK OK (back on 2.0 with rows '$(au_rows)' and starts '$(au_starts)', automatic updates off)"

        # C. THE NIGHT. First the work: the catalog moves to 4.0 and the
        #    owner turns automatic updates on, while the window is still 12
        #    hours away, so no brain restart sits between the window and the
        #    hold. Slot B must be installed by now (the setup's answer named
        #    the bundle), or the hold would have nothing to keep waiting.
        if [ "$os_mode" = full ]; then
            for _i in $(seq 1 300); do grep -q "installed into the other slot" <<<"$(ha_log)" && break; sleep 1; done
            grep -q "installed into the other slot" <<<"$(ha_log)" \
                || fail "app-update: the OS bundle is not installed into slot B before the night: $(ha_log | grep -i 'os update' | tail -4 | tr '\n' ' ')"
        fi
        au_catalog 4.0
        au_has "$(au_app)" status '"available"' || fail "app-update: 4.0 is not classified available: $(au_app | cut -c1-600)"
        au_on="$(full_send PUT "/api/v1/apps/$AU_ID/auto-update" "$apex" "$session_cookie" '{"enabled":true}' 2>/dev/null)"
        grep -q ' 200' <<<"$(status_of "$au_on")" || fail "app-update: turning automatic updates on failed: $(status_of "$au_on")"
        #    Then the window: it opens in about six minutes and lasts an
        #    hour. host-agent ticks once when au_target restarts it, before
        #    the window, and then sleeps about 15 minutes (13 to 17 with its
        #    jitter): a new hold does not wake it. So its first tick in the
        #    window comes 7 to 11 minutes after the window opens. With slot
        #    B installed, that tick would switch at once without the hold.
        #    The hour keeps the brain's cut-off (20 minutes before the end)
        #    well after that tick.
        # One reading of the clock, so the window and its open time agree.
        opens_min="$(date -d '+6 minutes' '+%Y-%m-%d %H:%M')"
        opens_at="$(date -d "${opens_min}:00" +%s)"
        opens="$(date -d "@$opens_at" +%H:%M)"; ends="$(date -d "@$((opens_at + 3600))" +%H:%M)"
        au_target "$opens-$ends" "$([ "$os_mode" = full ] && echo os)"
        # The brain reads the new window on its next one-minute step and
        # holds from 15 minutes before it opens.
        rd=""
        for _i in $(seq 1 150); do rd="$(au_read)"; grep -q '"hold_until":"20' <<<"$rd" && break; sleep 1; done
        grep -q '"hold_until":"20' <<<"$rd" || fail "app-update: the brain did not hold the OS switch before the window: $(cut -c1-400 <<<"$rd")"
        [ "$(date +%s)" -lt "$opens_at" ] || fail "app-update: the hold came only after the window opened, so this run does not prove the order"
        au_running 2.0
        echo "cloud-assertions: app-update: HOLD OK (the brain holds the OS switch before the window $opens-$ends opens; still on 2.0)"
        mkdir -p "$OS_STATE_DIR" && chmod 700 "$OS_STATE_DIR"
        printf 'session_cookie=%q\nAU_ID=%q\nAU_DB=%q\nos_mode=%q\n' "$session_cookie" "$AU_ID" "$AU_DB" "$os_mode" > "$OS_STATE_DIR/app-update" \
            || fail "app-update: could not keep the session and the app for slot B in $OS_STATE_DIR"
        [ "$os_mode" = full ] && set_os_stage 2
        a=""
        # Up to 30 minutes: the window opens in about five, and host-agent's
        # first tick in it can come 11 minutes after that.
        for _i in $(seq 1 1800); do
            a="$(au_app)"
            au_has "$a" version '"4.0"' && au_has "$a" state '"running"' && break
            sleep 1
        done
        au_has "$a" version '"4.0"' || fail "app-update: the window did not update the app to 4.0: $(cut -c1-600 <<<"$a"); brain: $(docker logs moose-brain 2>&1 | grep -i 'nightly' | tail -5 | tr '\n' ' ')"
        [ "$(date +%s)" -ge "$opens_at" ] || fail "app-update: the app updated before the window opened"
        echo "cloud-assertions: app-update: NIGHT OK (the window updated the app to 4.0 at $(date +%H:%M:%S), before any OS switch)"
        if [ "$os_mode" = full ]; then
            echo "cloud-assertions: app-update: waiting for host-agent to switch to slot B and reboot"
            sleep 900
            fail "app-update: host-agent never switched slots after the app update: $(ha_log | grep -i 'os update' | tail -6 | tr '\n' ' ')"
        fi
        # os_mode=refuse: no OS part, so the night ends here. The hold must
        # be gone once the app has no work left.
        for _i in $(seq 1 120); do rd="$(au_read)"; grep -q '"hold_until":"20' <<<"$rd" || break; sleep 1; done
        grep -q '"hold_until":"20' <<<"$rd" && fail "app-update: the hold is still live after the night's app work: $(cut -c1-400 <<<"$rd")"
        au_running 4.0
        au_rows_are "row-1.0 row-2.0 row-4.0"
        echo "cloud-assertions: app-update: NO OS PART (os_mode=refuse): the night ended with the app on 4.0 and the hold cleared"
    else
        # 2. SLOT B, after the switch the app's hold let go.
        [ "$stage" = 2 ] && [ "$BOOTED" = B ] || fail "app-update: stage $stage booted slot '$BOOTED', want stage 2 on slot B"
        [ -s "$OS_STATE_DIR/app-update" ] || fail "app-update: slot A left no session and app for slot B in $OS_STATE_DIR/app-update"
        # shellcheck disable=SC1090
        . "$OS_STATE_DIR/app-update"
        for _i in $(seq 1 300); do grep -q "the new slot is healthy and marked good" <<<"$(ha_log)" && break; sleep 1; done
        grep -q "the new slot is healthy and marked good" <<<"$(ha_log)" || fail "app-update: host-agent did not mark slot B good"
        me=""
        for _i in $(seq 1 90); do me="$(status_of "$(full_get /api/v1/me "$apex" "$session_cookie" 2>/dev/null || true)")"; grep -q ' 200' <<<"$me" && break; sleep 1; done
        grep -q ' 200' <<<"$me" || fail "app-update: the owner's session does not work on slot B (status '$me')"
        au_running 4.0
        au_rows_are "row-1.0 row-2.0 row-4.0"
        a="$(au_app)"
        au_has "$a" updated_overnight true && au_has "$a" updated_from '"2.0"' \
            || fail "app-update: the app does not say it was updated overnight from 2.0: $(cut -c1-600 <<<"$a")"
        # The order: the update ran on slot A, before this boot. A switch that
        # came too early would leave the update to slot B, inside the same
        # window, and every check above would still pass. updated_at is when
        # the update took its snapshot, at its start.
        up_at="$(json_str_of "$a" updated_at)"
        up_s="$(date -d "$up_at" +%s 2>/dev/null || true)"
        boot_s="$(awk '/^btime /{print $2}' /proc/stat)"
        [ -n "$up_s" ] && [ -n "$boot_s" ] && [ "$up_s" -lt "$boot_s" ] \
            || fail "app-update: the update to 4.0 did not run on slot A before the switch: updated_at '$up_at' ($up_s), slot B booted at $boot_s"
        nb=""
        for _i in $(seq 1 60); do nb="$(full_get /api/v1/notifications "$apex" "$session_cookie" 2>/dev/null || true)"; grep -q ' updated to 4.0' <<<"$nb" && break; sleep 1; done
        grep -q ' updated to 4.0' <<<"$nb" || fail "app-update: the owner was not told of the overnight update: $(sed '1,/^\r*$/d' <<<"$nb" | cut -c1-400)"
        echo "cloud-assertions: app-update: SLOT B OK (the box switched after the app update: updated at $up_at, slot B booted $(( boot_s - up_s )) s later and marked good; upnote 4.0 runs on rows '$(au_rows)', updated overnight from 2.0, the owner told)"
    fi
    ;;
os-update|os-revert)
    # THE A/B OS UPDATE (#563, UPDATES.md # 1). host-agent reads an OS target
    # from its update-target source, downloads the bundle, checks its sha256
    # against the target, has RAUC install it into slot B, switches in the
    # window, and on the next boot keeps or gives up the new slot. The bundle
    # is the boot-proof slot repacked with a host-agent one patch release up
    # (dev/cloud/test/build-os-test-bundle.sh), on a read-only second disk, and
    # served to host-agent by a file server inside the guest. One stage per
    # boot; the stage is on the state partition, so it survives the reboots.
    #   os-update: 1 (slot A) wrong digest refused, install ahead of the
    #              window, switch; 2 (slot B) marked good, everything intact.
    #   os-revert: 1 (slot A) install and switch, host-agent kept off slot B;
    #              2 (slot B) handled at the top of this script; 3 (slot A)
    #              reverted on its own, everything intact, then slot B made
    #              active again with a kernel panic planted for it (#575);
    #              4 (slot A) GRUB skipped slot B after it panicked.
    [ -f "$SEED" ] || fail "$MODE mode but $SEED absent"
    box_id="$(json_str "$SEED" box_id)"
    apex="${box_id}.onmoose.io"
    os_cred="$(tr -d '\r\n' < "${CREDENTIALS_DIRECTORY:-/nonexistent}/moose.os_test" 2>/dev/null || true)"
    IFS=: read -r os_mode os_ver os_sum <<<"$os_cred"
    [ -n "$os_ver" ] && [ -n "$os_sum" ] || fail "$MODE: moose.os_test credential missing or malformed ('$os_cred')"
    base_ver="$(/usr/lib/moose/host-agent-real --version | awk '{print $2}')"
    stage="$(os_stage)"
    target_dir=/var/lib/moose/test-target
    ha_log() { journalctl -u host-agent.service -b --no-pager -o short-unix 2>&1; }
    wait_ha() { # PATTERN SECONDS WHAT
        for _i in $(seq 1 "$2"); do ha_log | grep -q -- "$1" && return 0; sleep 1; done
        fail "$MODE: $3 within $2 s: $(ha_log | grep -i 'os update\|update target' | tail -8 | cut -c1-400 | tr '\n' ' ')"
    }
    # The admin read of what host-agent decided (BRAIN_UI_PROTOCOL: admin-only).
    os_read() { sed '1,/^\r*$/d' <<<"$(full_get /api/v1/system/update-target "$apex" "$session_cookie" 2>/dev/null || true)" | tr -d '\r'; }
    os_field() { grep -o "\"os\":{.*" <<<"$1" | json_str_of "$(cat)" "$2"; }
    rauc_slot_version() { rauc status --detailed --output-format=json 2>/dev/null | grep -o "\"bootname\":\"$1\"[^]]*" | grep -o '"version":"[^"]*"' | head -1 | cut -d'"' -f4; }
    grubvar() { grub-editenv /efi/grub/grubenv list | sed -n "s/^$1=//p"; }
    boot_gate() {
        local fu ro
        fu="$(systemctl list-units --state=failed --no-legend --plain 2>/dev/null | awk '{print $1}' | tr '\n' ' ')"
        [ -z "${fu// /}" ] || fail "$MODE: failed units before the switch: $fu"
        ro="$(journalctl -b --no-pager -o json 2>/dev/null | grep -v '"CONTAINER_NAME"' | grep -i 'read-only file system' | head -n 3 | cut -c1-400)"
        [ -z "$ro" ] || fail "$MODE: something tried to write to the read-only slot: $ro"
    }
    write_os_target() { # SHA256 WINDOW
        printf '{"version":"os-test","window":"%s","os":[{"version":"%s","bundle_url":"http://127.0.0.1:5001/bundles/os-test.raucb","bundle_sha256":"%s"}]}\n' \
            "$2" "$os_ver" "$1" > "$target_dir/target.json"
    }
    facts() { # the per-box state an OS update must not touch
        echo "shadow=$(grep "^${owner}:" /etc/shadow | cut -d: -f1-2)"
        echo "hostkey=$(ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub 2>/dev/null | awk '{print $2}')"
        echo "machineid=$(cat /etc/machine-id)"
        echo "data=$(cat "/home/${owner}/os-update-data.txt" 2>/dev/null)"
        echo "groups=$(id -nG "$owner" 2>/dev/null | tr ' ' '\n' | sort | tr '\n' ' ')"
    }

    # 4. os-revert, last stage: slot B died before userspace (#575). The
    #    test initramfs hook crashed the kernel on slot B (dev/cloud/test/
    #    bootstrap.sh), panic=10 rebooted, and GRUB skipped slot B because
    #    it had saved B_TRY=1 before booting it. Without that save, slot B
    #    would boot again and panic again for ever, and no verdict would come.
    if [ "$MODE" = os-revert ] && [ "$stage" = 4 ]; then
        [ "$BOOTED" = A ] || fail "os-revert: stage 4 booted slot '$BOOTED', want A: GRUB did not skip slot B after it panicked"
        [ -e /state/moose-test/panicked-slot-B ] || fail "os-revert: no panic note from slot B, so slot B never ran its initramfs: GRUB did not boot it"
        [ "$(grubvar B_OK)" = 1 ] && [ "$(grubvar B_TRY)" = 1 ] \
            || fail "os-revert: after the panic the grubenv should still have B_OK=1 B_TRY=1: $(grub-editenv /efi/grub/grubenv list | tr '\n' ' ')"
        rm -f /state/moose-test/panic-slot-B /state/moose-test/panicked-slot-B
        echo "cloud-assertions: os-revert: PANIC SKIP OK (slot B panicked in its initramfs, panic=10 rebooted, GRUB skipped slot B with B_TRY=1 and booted slot A)"
        boot_gate
        ok
    fi

    if [ "$stage" = 1 ]; then
        [ "$BOOTED" = A ] || fail "$MODE: the first boot is on slot '$BOOTED', want A"
        sso_token="$(tr -d '\r\n' < "${CREDENTIALS_DIRECTORY:-/nonexistent}/moose.sso_token" 2>/dev/null || true)"
        [ -n "$sso_token" ] || fail "$MODE: moose.sso_token credential missing"
        sso_resp="$(full_get "/_moose/sso?token=${sso_token}" "$apex" 2>/dev/null || true)"
        grep -q ' 303' <<<"$(status_of "$sso_resp")" || fail "$MODE: SSO landing did not 303: status='$(status_of "$sso_resp")'"
        session_cookie="$(cookie_val "$sso_resp" moose_session)"
        [ -n "$session_cookie" ] || fail "$MODE: no moose_session cookie from the SSO landing"
        owner="$(json_str_of "$(full_get /api/v1/me "$apex" "$session_cookie" 2>/dev/null || true)" username)"
        [ -n "$owner" ] && id -u "$owner" >/dev/null 2>&1 || fail "$MODE: the SSO owner '$owner' has no host account"
        if :; then
            # SSH on for the owner, so the faked major below must bring sshd
            # back on slot B (BUILD.md # 1b, rule 4: the tidy-up keeps the
            # drop-in, drops the enable links, and host-agent enables sshd once).
            # A known password first, for the elevation gate, as the ssh boot
            # does (harness setup, not a product path).
            printf '%s:%s\n' "$owner" 'moose-cloud-lane-owner-pw' | chpasswd || fail "$MODE: could not set a known password for '$owner'"
            el="$(full_send POST /api/v1/auth/elevate "$apex" "$session_cookie" '{"password":"moose-cloud-lane-owner-pw"}' 2>/dev/null)"
            grep -q ' 200' <<<"$(status_of "$el")" || fail "$MODE: elevate as the owner failed: status='$(status_of "$el")'"
            rm -f /run/moose-os-update-key /run/moose-os-update-key.pub
            ssh-keygen -t ed25519 -N '' -C 'moose-os-update' -f /run/moose-os-update-key >/dev/null 2>&1 || fail "$MODE: ssh-keygen failed"
            on="$(full_send PUT /api/v1/me/ssh "$apex" "$session_cookie" \
                "{\"enabled\":true,\"keys\":[{\"public_key\":\"$(tr -d '\n' < /run/moose-os-update-key.pub)\",\"label\":\"os-update\"}]}" 2>/dev/null)"
            grep -q ' 200' <<<"$(status_of "$on")" || fail "$MODE: turning SSH on for the owner failed: status='$(status_of "$on")'"
            [ "$(systemctl is-enabled ssh.service 2>/dev/null)" = enabled ] || fail "$MODE: ssh.service is not enabled after the owner turned SSH on"
            if [ "$MODE" = os-revert ]; then
                # An admin turns sshd off by hand while the owner keeps SSH on
                # in the drop-in. The tidy-up on the way back must not turn it
                # on again (no marker for host-agent).
                systemctl disable --now ssh.service >/dev/null 2>&1 || fail "$MODE: could not turn sshd off by hand"
                [ "$(systemctl is-enabled ssh.service 2>/dev/null)" != enabled ] || fail "$MODE: ssh.service still enabled after disable"
                echo "cloud-assertions: $MODE: SSH on for '$owner' in the drop-in, sshd turned off by hand before the faked major"
            else
                echo "cloud-assertions: $MODE: SSH on for '$owner' (ssh.service enabled) before the faked major"
            fi
        fi
        head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n' > "/home/${owner}/os-update-data.txt"
        chown "$owner" "/home/${owner}/os-update-data.txt"
        mkdir -p "$OS_STATE_DIR" && chmod 700 "$OS_STATE_DIR"
        app_id=""
        if [ "$MODE" = os-update ] && [ "$os_mode" = full ]; then
            # An app, so "apps intact" means a container that comes back.
            resp="$(full_send POST /api/v1/apps "$apex" "$session_cookie" '{"manifest_id":"whoami","scope":"personal"}' 2>/dev/null)"
            job="$(json_str_of "$resp" job_id)"
            [ -n "$job" ] || fail "$MODE: install whoami did not start: status='$(status_of "$resp")'"
            st=""; jr=""
            for _i in $(seq 1 300); do
                jr="$(full_get "/api/v1/jobs/${job}" "$apex" "$session_cookie" 2>/dev/null || true)"
                st="$(json_str_of "$jr" status)"
                case "$st" in completed|failed|cancelled|stalled) break ;; esac
                sleep 1
            done
            [ "$st" = completed ] || fail "$MODE: install whoami ended '$st'"
            app_id="$(json_str_of "$jr" instance_id)"
            docker ps --filter "label=moose.instance_id=${app_id}" --filter status=running --format '{{.Names}}' | grep -q . \
                || fail "$MODE: whoami has no running container"
        fi
        printf 'session_cookie=%q\nowner=%q\napp_id=%q\nbase_ver=%q\n' "$session_cookie" "$owner" "$app_id" "$base_ver" > "$OS_STATE_DIR/before"
        facts > "$OS_STATE_DIR/facts"
        echo "cloud-assertions: $MODE: owner '$owner' signed in, data written${app_id:+, whoami installed ($app_id)}; running OS $base_ver on slot A"

        # The bundle disk, the in-guest source, and host-agent pointed at it.
        mkdir -p "$target_dir/bundles"
        bdev="$(blkid -L moose-os-test 2>/dev/null || true)"
        [ -n "$bdev" ] || fail "$MODE: no disk labelled moose-os-test (the harness's bundle disk)"
        mount -o ro "$bdev" "$target_dir/bundles" || fail "$MODE: cannot mount the bundle disk $bdev"
        [ "$(sha256sum "$target_dir/bundles/os-test.raucb" | cut -d' ' -f1)" = "$os_sum" ] || fail "$MODE: the bundle on the disk is not the one the harness named"
        mkdir -p /etc/systemd/system/host-agent.service.d
        cat > /etc/systemd/system/host-agent.service.d/30-os-update-test.conf <<'UNIT'
[Service]
Environment=MOOSE_UPDATE_OS_URL_PREFIX=http://127.0.0.1:5001/
UNIT
        if [ "$MODE" = os-revert ]; then
            # The broken slot: host-agent is kept from starting on slot B
            # only, so the old slot still runs it after the revert.
            cat > /etc/systemd/system/host-agent.service.d/90-os-revert-test.conf <<'UNIT'
[Service]
ExecStartPre=/bin/sh -c 'if grep -qw rauc.slot=B /proc/cmdline; then echo "os-revert test: host-agent is kept off slot B"; exit 1; fi'
UNIT
        fi
        systemctl daemon-reload
        caddy_image="$(docker inspect -f '{{.Config.Image}}' moose-caddy 2>/dev/null || true)"
        docker rm -f moose-test-target >/dev/null 2>&1 || true
        # A shut window: twelve hours from now, one minute wide.
        shut="$(printf '%02d:00-%02d:01' $(( (10#$(date +%H) + 12) % 24 )) $(( (10#$(date +%H) + 12) % 24 )))"
        write_os_target "$(printf '%064d' 0)" "$shut"
        # --restart: the box reads its target again after each reboot, and the
        # last stage checks what it decided then.
        docker run -d --restart unless-stopped --name moose-test-target -p 127.0.0.1:5001:80 -v "$target_dir":/srv:ro "$caddy_image" \
            caddy file-server --root /srv --listen :80 >/dev/null 2>&1 || fail "$MODE: could not start the in-guest file server"
        for _i in $(seq 1 60); do grep -q ' 200' <<<"$(http_status_addr 127.0.0.1 5001 /target.json 2>/dev/null)" && break; sleep 1; done

        if [ "$MODE" = os-update ]; then
            # 1a. A WRONG DIGEST. The signature would pass; the digest the
            #     target names does not, so RAUC never sees the bundle.
            systemctl restart host-agent.service || fail "$MODE: could not restart host-agent"
            wait_ha "update target names; refusing it" 180 "host-agent did not refuse a bundle whose digest the target does not name"
            [ -z "$(rauc_slot_version B)" ] || fail "$MODE: slot B holds '$(rauc_slot_version B)' after a refused download"
            # host-agent logs the refusal just before it writes the state, so
            # one read can still see 'installing'. Poll, as 1b does.
            st=""; for _i in $(seq 1 30); do st="$(os_field "$(os_read)" state)"; [ "$st" = failed ] && break; sleep 1; done
            [ "$st" = failed ] || fail "$MODE: the update-target read says os.state '$st' after a wrong digest, want failed"
            echo "cloud-assertions: os-update: WRONG DIGEST OK (refused before RAUC saw it; slot B untouched; os.state=failed)"

            if [ "$os_mode" = refuse ]; then
                # 1b-refuse. A run that publishes the OS: the image trusts only
                #     the release root, so the throwaway-signed bundle must be
                #     refused by RAUC even with the right digest.
                write_os_target "$os_sum" "$shut"
                systemctl restart host-agent.service
                wait_ha 'install failed.*rauc install' 300 "RAUC did not refuse the throwaway-signed bundle"
                [ -z "$(rauc_slot_version B)" ] || fail "$MODE: an image with the release keyring INSTALLED a throwaway-signed bundle"
                echo "cloud-assertions: os-update: RELEASE KEYRING OK (the right digest, but RAUC refused the throwaway signature; slot B untouched)"
                boot_gate
                ok
            fi
        fi

        # 1b. INSTALL AHEAD OF THE WINDOW. The right digest and a shut
        #     window: the bundle goes into slot B, and the boot order stays.
        write_os_target "$os_sum" "$shut"
        systemctl restart host-agent.service
        wait_ha "installed into the other slot" 300 "the bundle was not installed into slot B"
        [ "$(rauc_slot_version B)" = "$os_ver" ] || fail "$MODE: slot B holds '$(rauc_slot_version B)', want $os_ver"
        [ "$(grubvar ORDER)" = "A B" ] || fail "$MODE: the boot order moved outside the window: ORDER='$(grubvar ORDER)'"
        for _i in $(seq 1 30); do [ "$(os_field "$(os_read)" state)" = installed ] && break; sleep 1; done
        [ "$(os_field "$(os_read)" state)" = installed ] || fail "$MODE: os.state is '$(os_field "$(os_read)" state)', want installed"
        t_dl="$(ha_log | grep 'downloading the bundle' | tail -1 | awk '{print $1}')"
        t_got="$(ha_log | grep 'bundle downloaded and its digest matches' | tail -1 | awk '{print $1}')"
        t_in="$(ha_log | grep 'installed into the other slot' | tail -1 | awk '{print $1}')"
        echo "cloud-assertions: $MODE: INSTALL AHEAD OK (slot B holds $os_ver, ORDER still 'A B', os.state=installed); measured: download+digest $(awk -v a="$t_dl" -v b="$t_got" 'BEGIN{printf "%.1f", b-a}') s, rauc install $(awk -v a="$t_got" -v b="$t_in" 'BEGIN{printf "%.1f", b-a}') s, bundle $(stat -c %s "$target_dir/bundles/os-test.raucb") bytes"

        # 1c. THE SWITCH. host-agent puts slot B first and reboots; the next
        #     stage runs on slot B. os-update asks for it with Update now
        #     while the window stays shut (#509); os-revert opens the window,
        #     so both ways in are proven.
        boot_gate
        if [ "$MODE" = os-update ]; then
            # A faked Debian major (BUILD.md # 1b, rule 4): the state partition
            # says the box last ran Debian 12, so slot B must tidy the /etc
            # upper layer before it mounts it. An admin's own edit goes to the
            # attic; the owner, the password hash, the host keys, machine-id and
            # the sudo membership must come through (stage 2 checks them).
            echo 12 > /state/etc/.moose-debian-major
            echo "# an admin's own edit (os-update boot)" > /etc/moose-test-hand-edit.conf
            sync
        fi
        date +%s > "$OS_STATE_DIR/switch-at"
        set_os_stage 2
        if [ "$MODE" = os-update ]; then
            # First THE BRAIN'S HOLD (#632). A hold on host-agent's socket, as
            #     the brain sends while it updates apps, keeps the switch
            #     waiting, Update now's included; clearing it lets the switch
            #     go at once. The brain itself has no app work here, so after
            #     its first wake it leaves the hold alone.
            hold_until="$(date -u -d '+10 minutes' +%Y-%m-%dT%H:%M:%SZ)"
            hold_resp="$(agent_req PUT /v1/system/update-hold "{\"until\":\"${hold_until}\"}" 2>&1 || true)"
            grep -q ' 200' <<<"$(status_of "$hold_resp")" && grep -q '"until":"20' <<<"$hold_resp" \
                || fail "$MODE: host-agent did not take the hold: $(tr -d '\r' <<<"$hold_resp" | tr '\n' ' ' | cut -c1-300)"
            # The answer carries only an OS part, so stream B has nothing to
            # do and Update now is the OS switch alone. With the hold live it
            # is accepted, and the switch waits.
            apply_resp="$(full_send POST /api/v1/system/update-target/apply "$apex" "$session_cookie" "" 2>/dev/null || true)"
            grep -q ' 202' <<<"$(status_of "$apply_resp")" \
                || fail "$MODE: Update now was not accepted with slot B installed and a hold: status='$(status_of "$apply_resp")' $(tail -1 <<<"$apply_resp")"
            wait_ha "an admin asked to switch now; waiting first" 60 "the switch did not wait for the hold"
            # Long enough for three of the loop's 10 s retries.
            for _i in $(seq 1 35); do
                ha_log | grep -q 'switching now, as an admin asked' && fail "$MODE: the box switched while the brain's hold was live"
                sleep 1
            done
            [ "$(grubvar ORDER)" = "A B" ] || fail "$MODE: the boot order moved while the hold was live: ORDER='$(grubvar ORDER)'"
            held_read="$(os_read)"
            grep -q '"hold_until":"' <<<"$held_read" || fail "$MODE: the update-target read does not show the hold: $(cut -c1-400 <<<"$held_read")"
            [ "$(os_field "$held_read" state)" = installed ] && grep -q 'the switch waits for app updates' <<<"$held_read" \
                || fail "$MODE: under the hold the read says os.state '$(os_field "$held_read" state)', detail '$(os_field "$held_read" detail)'; want installed and waiting for app updates"
            echo "cloud-assertions: $MODE: HOLD OK (with the brain's hold live, Update now was accepted and the switch waited 35 s; the read shows hold_until and says the switch waits for app updates)"
            clear_resp="$(agent_req DELETE /v1/system/update-hold 2>&1 || true)"
            grep -q ' 204' <<<"$(status_of "$clear_resp")" || fail "$MODE: host-agent did not clear the hold: $(status_of "$clear_resp")"
            echo "cloud-assertions: $MODE: hold cleared; waiting for host-agent to switch to slot B and reboot (window shut: $shut)"
        else
            write_os_target "$os_sum" "00:00-23:59"
            systemctl restart host-agent.service
            echo "cloud-assertions: $MODE: window open; waiting for host-agent to switch to slot B and reboot"
        fi
        sleep 900
        fail "$MODE: host-agent never switched slots and rebooted: $(ha_log | grep -i 'os update' | tail -6 | tr '\n' ' ')"
    fi

    # The last stage: back on a slot that must be healthy and marked good.
    # shellcheck disable=SC1090
    . "$OS_STATE_DIR/before"
    if [ "$MODE" = os-update ]; then
        [ "$stage" = 2 ] && [ "$BOOTED" = B ] || fail "os-update: stage $stage booted slot '$BOOTED', want stage 2 on slot B"
        wait_ha "the new slot is healthy and marked good" 300 "host-agent did not mark the new slot good"
        [ ! -e /var/lib/moose/os-update/trial-B ] || fail "os-update: the trial marker for slot B is still there"
        [ "$(grubvar ORDER)" = "B A" ] && [ "$(grubvar B_OK)" = 1 ] && [ "$(grubvar B_TRY)" = 0 ] \
            || fail "os-update: grubenv after mark-good: $(grub-editenv /efi/grub/grubenv list | tr '\n' ' ')"
        [ "$(/usr/lib/moose/host-agent-real --version | awk '{print $2}')" = "$os_ver" ] || fail "os-update: slot B's host-agent is not $os_ver"
        want_outcome=good; want_state=current; want_ver="$os_ver"
        t_good="$(ha_log | grep 'the new slot is healthy and marked good' | tail -1 | awk '{print $1}')"
        slot_major="$( . /usr/lib/os-release && echo "${VERSION_ID%%.*}" )"
        [ "$(cat /state/etc/.moose-debian-major 2>/dev/null)" = "$slot_major" ] \
            || fail "os-update: the state partition records Debian '$(cat /state/etc/.moose-debian-major 2>/dev/null)', want $slot_major after the tidy-up"
        # dmesg first, as the layout checks read the moose-state lines: the
        # journal's kernel log was empty here once (run 37374562648).
        tidy_log="$(dmesg 2>/dev/null; journalctl -k -b --no-pager -o cat 2>/dev/null)"
        grep -q "moose-state: tidied /etc for Debian 12 to $slot_major" <<<"$tidy_log" \
            || fail "os-update: slot B did not tidy the /etc upper layer for the faked major: $(grep 'moose-state' <<<"$tidy_log" | tail -5 | tr '\n' ' ')"
        [ ! -e /etc/moose-test-hand-edit.conf ] || fail "os-update: the admin's own /etc edit survived the faked major"
        attic_edit="$(ls -d /state/etc/attic/*-debian-12-to-"$slot_major"/moose-test-hand-edit.conf 2>/dev/null | head -1)"
        [ -n "$attic_edit" ] || fail "os-update: the admin's own /etc edit is not in the attic: $(ls /state/etc/attic 2>&1 | tr '\n' ' ')"
        # sshd comes back: the drop-in was kept, its enable links were not, and
        # host-agent enabled the unit once because of the tidy-up marker.
        grep -qE "^AllowUsers .*\b${owner}\b" /etc/ssh/sshd_config.d/moose-allowed.conf 2>/dev/null \
            || fail "os-update: the sshd drop-in does not name '$owner' after the faked major: $(cat /etc/ssh/sshd_config.d/moose-allowed.conf 2>&1 | tr '\n' ' ')"
        for _i in $(seq 1 60); do [ "$(systemctl is-enabled ssh.service 2>/dev/null)" = enabled ] && break; sleep 1; done
        [ "$(systemctl is-enabled ssh.service 2>/dev/null)" = enabled ] \
            || fail "os-update: ssh.service is '$(systemctl is-enabled ssh.service 2>&1)' after the faked major, want enabled: $(ha_log | grep -i 'sshd\|tidy' | tail -3 | tr '\n' ' ')"
        ha_log | grep -q "sshd turned on after a Debian-major tidy-up" || fail "os-update: host-agent did not log turning sshd on after the tidy-up"
        [ ! -e /state/etc/.moose-major-tidied ] || fail "os-update: host-agent did not remove the tidy-up marker"
        echo "cloud-assertions: os-update: SSHD BACK OK (drop-in names '$owner', ssh.service enabled again by host-agent after the tidy-up, marker removed)"
        echo "cloud-assertions: os-update: MAJOR TIDY OK (faked Debian 12 to $slot_major: the upper layer was rebuilt, the admin's edit is in $(dirname "$attic_edit"), $(grep -o 'kept [0-9]* files' <<<"$tidy_log" | tail -1))"
        echo "cloud-assertions: os-update: SWITCH OK (booted slot B, marked good, grubenv ORDER='B A' B_OK=1 B_TRY=0); measured: switch to marked good $(awk -v a="$(cat "$OS_STATE_DIR/switch-at")" -v b="$t_good" 'BEGIN{printf "%.0f", b-a}') s, the reboot included"
        note_pat="updated its system to $os_ver"
    else
        [ "$stage" = 3 ] && [ "$BOOTED" = A ] || fail "os-revert: stage $stage booted slot '$BOOTED', want stage 3 back on slot A"
        wait_ha "the box went back to the old slot" 120 "host-agent did not record the revert"
        # And it was the image's safety net that did it, the case under test.
        wait_ha "the image's safety net rebooted the new slot" 10 "the revert was not made by moose-os-trial.timer"
        [ ! -e /var/lib/moose/os-update/trial-B ] || fail "os-revert: the trial marker for slot B is still there"
        [ "$(grubvar B_OK)" = 0 ] && [ "$(grubvar A_OK)" = 1 ] || fail "os-revert: grubenv after the revert: $(grub-editenv /efi/grub/grubenv list | tr '\n' ' ')"
        [ "$(/usr/lib/moose/host-agent-real --version | awk '{print $2}')" = "$base_ver" ] || fail "os-revert: back on slot A, host-agent is not $base_ver"
        want_outcome=reverted; want_state=held; want_ver="$base_ver"
        # The revert direction of the tidy-up: slot B recorded a newer major,
        # so slot A tidied the upper layer on the way back.
        slot_major="$( . /usr/lib/os-release && echo "${VERSION_ID%%.*}" )"
        [ "$(cat /state/etc/.moose-debian-major 2>/dev/null)" = "$slot_major" ] \
            || fail "os-revert: the state partition records Debian '$(cat /state/etc/.moose-debian-major 2>/dev/null)' back on slot A, want $slot_major"
        tidy_log="$(dmesg 2>/dev/null; journalctl -k -b --no-pager -o cat 2>/dev/null)"
        grep -q "moose-state: tidied /etc for Debian $(( slot_major + 1 )) to $slot_major: .* sshd was off" <<<"$tidy_log" \
            || fail "os-revert: slot A did not tidy the upper layer on the way back (or saw sshd on): $(grep 'moose-state' <<<"$tidy_log" | tail -4 | tr '\n' ' ')"
        ls -d /state/etc/attic/*-debian-$(( slot_major + 1 ))-to-"$slot_major" >/dev/null 2>&1 || fail "os-revert: no attic entry for the tidy-up on the way back"
        # sshd was off by hand, so no marker, and host-agent left it off.
        [ ! -e /state/etc/.moose-major-tidied ] || fail "os-revert: the tidy-up left the sshd marker although sshd was off"
        grep -qE "^AllowUsers .*\b${owner}\b" /etc/ssh/sshd_config.d/moose-allowed.conf 2>/dev/null || fail "os-revert: the sshd drop-in lost '$owner' on the way back"
        sleep 5
        [ "$(systemctl is-enabled ssh.service 2>/dev/null)" != enabled ] || fail "os-revert: ssh.service is enabled again after the tidy-up, but the admin had turned it off"
        echo "cloud-assertions: os-revert: MAJOR TIDY BACK OK (Debian $(( slot_major + 1 )) to $slot_major on slot A, attic entry made, sshd left off as the admin set it)"
        echo "cloud-assertions: os-revert: REVERT OK (slot B never came up; back on slot A, B marked bad, A good); measured: switch to back on slot A $(( $(date +%s) - $(cat "$OS_STATE_DIR/switch-at") )) s, two reboots and the safety net included"
        note_pat="did not work, so moose went back"
    fi
    # What the brain reports, and what the box kept.
    me=""
    for _i in $(seq 1 90); do me="$(status_of "$(full_get /api/v1/me "$apex" "$session_cookie" 2>/dev/null || true)")"; grep -q ' 200' <<<"$me" && break; sleep 1; done
    grep -q ' 200' <<<"$me" || fail "$MODE: the owner's session does not work after the OS move (status '$me')"
    ver_body="$(full_get /api/v1/system/version "$apex" "$session_cookie" 2>/dev/null || true)"
    [ "$(json_str_of "$ver_body" os_version)" = "$want_ver" ] && [ "$(json_str_of "$ver_body" os_slot)" = "$BOOTED" ] \
        || fail "$MODE: /api/v1/system/version reports os_version '$(json_str_of "$ver_body" os_version)' os_slot '$(json_str_of "$ver_body" os_slot)', want $want_ver $BOOTED"
    rd=""; for _i in $(seq 1 60); do rd="$(os_read)"; [ "$(os_field "$rd" state)" = "$want_state" ] && break; sleep 2; done
    [ "$(os_field "$rd" state)" = "$want_state" ] && [ "$(os_field "$rd" outcome)" = "$want_outcome" ] \
        || fail "$MODE: the update-target read says os.state '$(os_field "$rd" state)' outcome '$(os_field "$rd" outcome)', want $want_state $want_outcome: $(grep -o '"os":{.*' <<<"$rd" | cut -c1-400)"
    now_facts="$(facts)"
    [ "$now_facts" = "$(cat "$OS_STATE_DIR/facts")" ] \
        || fail "$MODE: per-box state changed across the OS move: before [$(tr '\n' ' ' < "$OS_STATE_DIR/facts")] now [$(tr '\n' ' ' <<<"$now_facts")]"
    if [ -n "$app_id" ]; then
        for _i in $(seq 1 180); do docker ps --filter "label=moose.instance_id=${app_id}" --filter status=running --format '{{.Names}}' | grep -q . && break; sleep 1; done
        docker ps --filter "label=moose.instance_id=${app_id}" --filter status=running --format '{{.Names}}' | grep -q . \
            || fail "$MODE: the whoami app did not come back after the OS move"
    fi
    echo "cloud-assertions: $MODE: INTACT OK (owner '$owner', session, password hash, SSH host key, machine-id, data file${app_id:+ and the whoami app} unchanged; os_version $want_ver on slot $BOOTED; os.state=$want_state, last outcome $want_outcome)"
    nb=""
    for _i in $(seq 1 150); do nb="$(full_get /api/v1/notifications "$apex" "$session_cookie" 2>/dev/null || true)"; grep -q "$note_pat" <<<"$nb" && break; sleep 2; done
    grep -q "$note_pat" <<<"$nb" || fail "$MODE: no admin notification '$note_pat': $(sed '1,/^\r*$/d' <<<"$nb" | cut -c1-400)"
    echo "cloud-assertions: $MODE: NOTIFY OK (admins were told: '$note_pat')"
    if [ "$MODE" = os-revert ]; then
        # 3b. A SLOT THAT DIES BEFORE USERSPACE (#575). Make slot B active
        #     again (RAUC sets B_OK=1 B_TRY=0 and puts it first) and plant
        #     a kernel panic for it. The next stage must come up on slot A.
        #     Slot A must be marked good first, or GRUB would have no slot
        #     to fall back to but the fallback rule.
        for _i in $(seq 1 60); do [ "$(grubvar A_TRY)" = 0 ] && break; sleep 1; done
        [ "$(grubvar A_OK)" = 1 ] && [ "$(grubvar A_TRY)" = 0 ] || fail "os-revert: slot A is not marked good before the panic test: $(grub-editenv /efi/grub/grubenv list | tr '\n' ' ')"
        mkdir -p /state/moose-test
        rm -f /state/moose-test/panicked-slot-B
        touch /state/moose-test/panic-slot-B
        rauc status mark-active other >/dev/null 2>&1 || fail "os-revert: rauc status mark-active other failed"
        [ "$(grubvar ORDER)" = "B A" ] && [ "$(grubvar B_OK)" = 1 ] && [ "$(grubvar B_TRY)" = 0 ] \
            || fail "os-revert: after mark-active the grubenv is $(grub-editenv /efi/grub/grubenv list | tr '\n' ' ')"
        set_os_stage 4
        echo "cloud-assertions: os-revert: slot B is active again with a kernel panic planted for it; rebooting"
        systemctl reboot
        sleep 600
        fail "os-revert: the box did not reboot into the panic test"
    fi
    ;;
*)
    fail "unknown assert mode '$MODE'"
    ;;
esac

echo "cloud-assertions: control plane up, dashboard + /api served through Caddy; gate scenario '$MODE' OK"
ok
