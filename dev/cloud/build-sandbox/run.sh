#!/usr/bin/env bash
# Boot the hosted boot-proof image and run one build sandbox case in it.
#   sudo dev/cloud/build-sandbox/run.sh IMAGE.qcow2 CASE
# Unlike run-cloud-tests.sh, this box has internet and the size of a real one. guest.sh
# goes in on a second disk, and a systemd credential over SMBIOS points the
# self-check unit at it, so the image itself is not changed.
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
IMAGE="$(realpath "$1")"; CASE="$2"
# The box sizes: Small has 2 CPUs and 4 GB, Medium 4 CPUs and 8 GB.
MEM=4G; CPUS=2; case "$CASE" in *-8gb) MEM=8G; CPUS=4 ;; esac
RUN="$(mktemp -d)"; QPID=""
trap '[ -z "$QPID" ] || kill "$QPID" 2>/dev/null || true; rm -rf "$RUN"' EXIT
mkdir "$RUN/files"; cp "$HERE"/{guest.sh,publish.sh,projects.sh,evil.py} "$HERE/../../../internal/builder/seccomp.json" "$HERE"/../mkosi.extra/etc/moose/build-sandbox/* "$RUN/files/"
printf '%s' "$CASE" > "$RUN/files/case"
# The publish and projects cases play the portal: a seed with a key made here, and one sign-in
# token for it. host-agent gets the app domain, which no real box has yet; it is
# the box's own domain, where the sign-in works today.
cred() { echo "type=11,value=io.systemd.credential.binary:$1=$(base64 -w0)"; }
SMBIOS=()
if [ "$CASE" = publish ] || [ "$CASE" = projects ]; then
    { read -r key; read -r token; } < "${PORTAL:?run dev/cloud/mkassertion -box sandbox first and pass its output as PORTAL}"
    SMBIOS+=(-smbios "$(printf '{"box_id":"sandbox","assertion_verification_key":"%s"}' "$key" | cred moose.seed)"
        -smbios "$(printf '%s' "$token" | cred moose.sso_token)"
        -smbios "$(printf '[Service]\nEnvironment=MOOSE_APP_DOMAIN=onmoose.io\n' | cred systemd.unit-dropin.host-agent.service)")
fi
mke2fs -q -t ext4 -L mbsandbox -d "$RUN/files" "$RUN/files.img" 16M
qemu-img create -q -f qcow2 -b "$IMAGE" -F qcow2 "$RUN/disk.qcow2" 40G
dropin="$(printf '[Service]\nExecStart=\nExecStart=/bin/bash -c "mkdir -p /run/mbs && mount -o ro LABEL=mbsandbox /run/mbs && exec bash /run/mbs/guest.sh"\n' | base64 -w0)"
qemu-system-x86_64 -machine q35,accel=kvm -cpu host -m "$MEM" -smp "$CPUS" -nographic -monitor none -no-reboot \
    -serial "file:$RUN/serial.log" \
    -drive "file=$RUN/disk.qcow2,if=virtio,format=qcow2" -drive "file=$RUN/files.img,if=virtio,format=raw,readonly=on" \
    -netdev user,id=n0 -device virtio-net-pci,netdev=n0 \
    -smbios "type=11,value=io.systemd.credential.binary:systemd.unit-dropin.moose-cloud-assertions.service=$dropin" "${SMBIOS[@]}" &
QPID=$!
shown=0; v=""
for _ in $(seq "${TIMEOUT:-2700}"); do
    [ -f "$RUN/serial.log" ] || { sleep 1; continue; }
    grep -aoE 'SANDBOX: .*' "$RUN/serial.log" | tr -d '\r' > "$RUN/lines" || true
    n="$(wc -l < "$RUN/lines")"; tail -n +"$((shown+1))" "$RUN/lines" | head -n "$((n-shown))"; shown="$n"
    v="$(grep -aoE 'SANDBOX_VERDICT: .*' "$RUN/serial.log" | tail -1 | tr -d '\r' || true)"
    [ -z "$v" ] || break
    kill -0 "$QPID" 2>/dev/null || { v="SANDBOX_VERDICT: FAIL: the box stopped"; break; }
    sleep 1
done
echo "${v:-SANDBOX_VERDICT: FAIL: no verdict in time}"
[ "$v" = "SANDBOX_VERDICT: PASS" ] || { echo "--- serial tail"; tail -60 "$RUN/serial.log" | tr -d '\r' | cut -c1-250; exit 1; }
