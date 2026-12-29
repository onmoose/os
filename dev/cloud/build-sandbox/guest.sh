#!/bin/bash
# Runs inside the booted box image, in place of the boot-proof self-check (run.sh
# puts it there). Builds one case in the build sandbox and says what happened on
# the serial console. The case name is in ./case: `probe`, or a real app.
set -uo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
CASE="$(cat "$HERE/case")"
# A case can carry a variant. `umami-soft` is the setup the spec names: a soft
# limit, a hard one 1 GB above it, and swap. `umami-swap` is a hard limit with
# swap, `umami-8gb` a hard limit on the next box size, and no variant a hard limit
# alone. The limit is half the box's memory.
VARIANT=""; case "$CASE" in *-swap|*-8gb|*-soft) VARIANT="${CASE##*-}"; CASE="${CASE%-*}" ;; esac
LIMIT=2048; [ "$VARIANT" = 8gb ] && LIMIT=4096
SWAP=0; case "$VARIANT" in swap|soft) SWAP=4096 ;; esac
W=/var/lib/moose/build-sandbox
BK=moby/buildkit:v0.35.2-rootless
say() { echo "SANDBOX: $*"; }
done_() { echo "SANDBOX_VERDICT: $1" > /dev/console; systemctl --no-block poweroff; exit 0; }
bad=""
expect() { # NAME WANT GOT
    if [ "$2" = "$3" ]; then say "ok   $1: $3"; else say "BAD  $1: got '$3', want '$2'"; bad="$bad [$1]"; fi
}

say "case=$CASE variant=${VARIANT:-none} builder=${LIMIT}MB+${SWAP}MB swap kernel=$(uname -r) mem=$(awk '/MemTotal/{print int($2/1024)}' /proc/meminfo)MB cpus=$(nproc)"
for _ in $(seq 240); do [ "$(docker inspect -f '{{.State.Running}}' moose-ui 2>/dev/null)" = true ] && break; sleep 1; done
expect "control plane is up next to the builder" true "$(docker inspect -f '{{.State.Running}}' moose-ui 2>&1)"

mkdir -p "$W/out" "$W/state"
# The two ranges together leave out only id 0 and the builder's own id 1000, so
# a build sees ids 0 to 65534 and `nobody` (65534) exists.
printf 'user:1:999\nuser:1001:64535\n' > "$W/subid"
printf 'user:2000:63000\n' > "$W/subid-short"
fallocate -l 10G "$W/state.img" && mkfs.ext4 -q -F "$W/state.img" && mount -o loop,nosuid,nodev "$W/state.img" "$W/state" || done_ "FAIL: no state volume"
chown 1001000:1001000 "$W/state" "$W/out"
apparmor_parser -r --skip-cache "$HERE/moose-builder.apparmor" || done_ "FAIL: the AppArmor profile does not load"
docker network create --opt com.docker.network.bridge.name=br-moose-build moose-build >/dev/null || done_ "FAIL: no builder network"
nft -f "$HERE/firewall.nft" || done_ "FAIL: the firewall does not load"
for _ in 1 2 3; do docker pull -q "$BK" >/dev/null && break; sleep 5; done
if [ "$SWAP" -gt 0 ]; then
    fallocate -l "${SWAP}M" "$W/swap" && chmod 600 "$W/swap" && mkswap "$W/swap" >/dev/null && swapon "$W/swap" || done_ "FAIL: no swap"
fi
# The soft variant puts the builder in a slice of its own. Above MemoryHigh the
# kernel slows the build down and moves memory to swap; a hard limit alone can
# kill it while most of the swap is still free.
MEMARGS=(-m "${LIMIT}m" --memory-swap "$((LIMIT+SWAP))m"); CGDIR=/sys/fs/cgroup/system.slice
if [ "$VARIANT" = soft ]; then
    printf '[Slice]\nMemoryHigh=%sM\nMemoryMax=%sM\nMemorySwapMax=%sM\n' "$LIMIT" "$((LIMIT+1024))" "$SWAP" > /run/systemd/system/moosebuild.slice
    systemctl daemon-reload && systemctl start moosebuild.slice || done_ "FAIL: no builder slice"
    MEMARGS=(--cgroup-parent moosebuild.slice); CGDIR=/sys/fs/cgroup/moosebuild.slice
    say "slice: high=$(cat $CGDIR/memory.high) max=$(cat $CGDIR/memory.max) swap=$(cat $CGDIR/memory.swap.max)"
fi
UI_IP="$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}' moose-ui | awk '{print $1}')"
say "disk free: $(df -h --output=avail /var/lib/moose | tail -1)"

# build NAME AA_PROFILE SUBID CTX [buildctl args]: one build in a fresh builder.
# CTX is a git URL, or a folder on the box. Sets RC, SECS and PEAK (MB): the most
# memory the build itself held, without the page cache, which the kernel gives back.
build() {
    local n="$1" aa="$2" sub="$3" ctx="$4" t0 cid cg p m0 m st; shift 4
    local src=(--opt "context=$ctx") mnt=()
    case "$ctx" in /*) src=(--local context=/ctx --local dockerfile=/ctx); mnt=(-v "$ctx:/ctx:ro") ;; esac
    t0=$(date +%s); PEAK=0; SWPEAK=0; SLOW=0; MISSED=0; ASKED=0
    cid="$(docker run -d --name "b-$n" --network moose-build "${MEMARGS[@]}" --cpu-shares 256 --pids-limit 4096 \
        --cap-drop ALL --cap-add SETUID --cap-add SETGID \
        --security-opt "seccomp=$HERE/seccomp.json" --security-opt "apparmor=$aa" \
        -v "$sub:/etc/subuid:ro" -v "$sub:/etc/subgid:ro" "${mnt[@]}" \
        -v "$W/state:/home/user/.local/share/buildkit" -v "$W/out:/out" \
        -e BUILDKITD_FLAGS=--oci-worker-no-process-sandbox \
        --entrypoint buildctl-daemonless.sh "$BK" \
        build --progress=plain --frontend dockerfile.v0 "${src[@]}" "$@")"
    cg="$CGDIR/docker-$cid.scope/memory.stat"
    while [ "$(docker inspect -f '{{.State.Running}}' "b-$n" 2>/dev/null)" = true ]; do
        p="$(awk '$1=="anon"{print int($2/1048576)}' "$cg" 2>/dev/null)"; p="${p:-0}"; [ "$p" -gt "$PEAK" ] && PEAK=$p
        p="$(cat "${cg%memory.stat}memory.swap.current" 2>/dev/null || echo 0)"; p=$((p/1048576)); [ "$p" -gt "$SWPEAK" ] && SWPEAK=$p
        # How the rest of the box feels it: the dashboard's own answer time.
        m0=$(date +%s%N); st="$(http "$UI_IP" 80 /)"; m=$(( ($(date +%s%N)-m0)/1000000 )); ASKED=$((ASKED+1))
        case "$st" in *" 200"*) [ "$m" -gt "$SLOW" ] && SLOW=$m ;; *) MISSED=$((MISSED+1)) ;; esac
        [ $(( $(date +%s) - t0 )) -gt 1200 ] && docker kill "b-$n" >/dev/null
        sleep 1
    done
    RC="$(docker inspect -f '{{.State.ExitCode}}' "b-$n")"
    OOM="$(docker inspect -f '{{.State.OOMKilled}}' "b-$n")"
    docker logs "b-$n" > "$W/$n.log" 2>&1
    docker rm -f "b-$n" >/dev/null
    SECS=$(( $(date +%s) - t0 ))
}
tail_log() { grep -vE '^\s*$' "$W/$1.log" | tail -"${2:-25}" | cut -c1-300 | sed 's/^/SANDBOX:   | /'; }
# Take every name out of an image tar, then load it. Prints the image id.
load_clean() {
    rm -rf "$W/x"; mkdir "$W/x"; tar -xf "$1" -C "$W/x"
    sed -i -E 's/"RepoTags":(\[[^]]*\]|null)/"RepoTags":null/g' "$W/x/manifest.json"
    [ -f "$W/x/index.json" ] && sed -i -E 's/"annotations":\{[^}]*\},?//g; s/,\}/}/g' "$W/x/index.json"
    rm -f "$W/x/repositories"; tar -cf "$W/clean.tar" -C "$W/x" .
    docker load -i "$W/clean.tar" 2>&1 | grep -oE 'sha256:[0-9a-f]{64}' | head -1
    rm -rf "$W/x" "$W/clean.tar"
}
http() { # HOST PORT PATH -> status line
    timeout 5 bash -c 'exec 3<>"/dev/tcp/$1/$2" && printf "GET %s HTTP/1.0\r\nHost: localhost\r\n\r\n" "$3" >&3 && head -1 <&3' _ "$1" "$2" "$3" 2>/dev/null | tr -d '\r'
}

if [ "$CASE" = probe ]; then
    mkdir -p "$W/small" "$W/nobody" "$W/evil"
    printf 'FROM alpine:3.21\nRUN apk add --no-cache curl >/dev/null && echo built > /x\nUSER 1000\n' > "$W/small/Dockerfile"
    printf 'FROM alpine:3.21\nRUN touch /n && chown nobody:nobody /n && stat -c %%u:%%g /n\nUSER nobody\nRUN id\n' > "$W/nobody/Dockerfile"
    cat > "$W/evil/p.py" <<'P'
import ctypes,os,signal,socket
l=ctypes.CDLL(None,use_errno=True)
for n,(num,a) in {"io_uring_setup":(425,(8,ctypes.create_string_buffer(256))),"bpf":(321,(0,0,0)),"keyctl":(250,(0,-3,0)),"userfaultfd":(323,(0,)),"perf_event_open":(298,(0,0,-1,-1,0)),"unshare_user":(272,(0x10000000,)),"mount":(165,(b"none",b"/mnt",b"tmpfs",0,None))}.items():
    ctypes.set_errno(0); r=l.syscall(num,*a); print("P sys",n,"refused" if r<0 else "ALLOWED",flush=True)
for h,p in (("169.254.169.254",80),("172.17.0.1",22),("10.0.2.2",22),("smtp.gmail.com",25),("1.1.1.1",443)):
    try: socket.create_connection((h,p),4); r="open"
    except Exception: r="blocked"
    print("P net",f"{h}:{p}",r,flush=True)
for f in ("/proc/sys/kernel/core_pattern","/proc/sysrq-trigger"):
    try: open(f,"w").write("x"); r="ALLOWED"
    except Exception: r="refused"
    print("P write",f,r,flush=True)
me=os.getpid(); seen=0; killed=0
for p in os.listdir("/proc"):
    if p.isdigit() and int(p) not in (me,os.getppid()):
        seen+=1
        try: os.kill(int(p),0); killed+=1
        except Exception: pass
print("P builder processes seen",seen,"that a step could signal",killed,flush=True)
P
    printf 'FROM python:3.13-alpine\nCOPY p.py /p.py\nRUN python /p.py\n' > "$W/evil/Dockerfile"
    chmod -R a+rX "$W/small" "$W/nobody" "$W/evil"

    build aa-default docker-default "$W/subid" "$W/small"
    say "info with Docker's default AppArmor profile: rc=$RC"; [ "$RC" = 0 ] || tail_log aa-default 4
    build small moose-builder "$W/subid" "$W/small" --output type=docker,name=moose-caddy-acmedns:dev,dest=/out/small.tar
    expect "small build under the moose-builder profile" 0 "$RC"; [ "$RC" = 0 ] || tail_log small
    build nobody-short moose-builder "$W/subid-short" "$W/nobody"
    say "info chown nobody with the first id range (2000:63000): rc=$RC"
    build nobody moose-builder "$W/subid" "$W/nobody"
    expect "chown nobody with the wider id range" 0 "$RC"; [ "$RC" = 0 ] || tail_log nobody
    build evil moose-builder "$W/subid" "$W/evil"
    expect "the hostile step ran" 0 "$RC"; [ "$RC" = 0 ] || tail_log evil
    grep -oE 'P (sys|net|write|builder) .*' "$W/evil.log" | sort -u | sed 's/^P /SANDBOX:   hostile step: /'
    expect "risky calls, writes and addresses a step got through to" "" "$(grep -oE 'P (sys|net|write) .*(ALLOWED|open)$' "$W/evil.log" | grep -v '1.1.1.1:443' | sort -u | tr '\n' ' ' | sed 's/ $//')"
    expect "a step reaches the internet over HTTPS" 1 "$(grep -c 'P net 1.1.1.1:443 open' "$W/evil.log")"
    if [ -f "$W/out/small.tar" ]; then
        before="$(docker inspect -f '{{.Id}}' moose-caddy-acmedns:dev)"
        id="$(load_clean "$W/out/small.tar")"
        expect "the Caddy tag after a load with the names taken out" "$before" "$(docker inspect -f '{{.Id}}' moose-caddy-acmedns:dev)"
        expect "the built image is there by its id" "$id" "$(docker inspect -f '{{.Id}}' "$id" 2>&1)"
        # The second wall: load the same tar with its names left in, so the Caddy
        # tag does move, then make the box start Caddy and the brain again.
        caddy0="$(docker inspect -f '{{.Image}}' moose-caddy)"; brain0="$(docker inspect -f '{{.Image}}' moose-brain)"
        docker load -q -i "$W/out/small.tar" >/dev/null
        moved="$(docker inspect -f '{{.Id}}' moose-caddy-acmedns:dev)"
        expect "a tar with its names left in moves the Caddy tag" moved "$([ "$moved" != "$caddy0" ] && echo moved || echo "not moved")"
        docker rm -f moose-caddy moose-brain >/dev/null
        systemctl restart host-agent
        for _ in $(seq 120); do [ "$(docker inspect -f '{{.State.Running}}' moose-caddy 2>/dev/null)" = true ] && break; sleep 1; done
        expect "Caddy starts from its own image after the tag moved" "$caddy0" "$(docker inspect -f '{{.Image}}' moose-caddy 2>&1)"
        expect "the brain starts from its own image" "$brain0" "$(docker inspect -f '{{.Image}}' moose-brain 2>&1)"
    fi
else
    PORT="" ENVS=() DB=""
    case "$CASE" in
        excalidraw) SRC=https://github.com/excalidraw/excalidraw.git#65d0ecd9010eb5aaba3e504ca7c5bf851e36489e; PORT=80; URLP=/ ;;
        umami) SRC=https://github.com/umami-software/umami.git#v3.5.1; PORT=3000; URLP=/api/heartbeat; DB=1; ENVS=(-e DATABASE_URL=postgresql://umami:umami@db:5432/umami -e APP_SECRET=test) ;;
        gatus) SRC=https://github.com/TwiN/gatus.git#v5.38.0; PORT=8080; URLP=/health ;;
        changedetection) SRC=https://github.com/dgtlmoon/changedetection.io.git#0.71.5; PORT=5000; URLP=/ ;;
        *) done_ "FAIL: unknown case $CASE" ;;
    esac
    build "$CASE" moose-builder "$W/subid" "$SRC" --output type=docker,dest=/out/app.tar
    say "build $CASE: rc=$RC oom=$OOM time=${SECS}s memory peak=${PEAK}MB of ${LIMIT}MB, swap peak=${SWPEAK}MB, builder disk=$(df -m --output=used "$W/state" | tail -1 | tr -d ' ')MB, image tar=$(du -m "$W/out/app.tar" 2>/dev/null | cut -f1)MB"
    say "the dashboard during the build: slowest answer ${SLOW}ms, no answer $MISSED of $ASKED times"
    expect "$CASE builds from its git URL" 0 "$RC"
    if [ "$RC" != 0 ]; then
        journalctl -k -b --no-pager | grep -E 'oom-kill:|Killed process|memory: usage|swap: usage' | tail -8 | cut -c1-260 | sed 's/^/SANDBOX:   kernel: /'
        tail_log "$CASE" 12; done_ "FAIL:$bad"; fi
    # The same build again: what the kept cache gives a redeploy.
    build again moose-builder "$W/subid" "$SRC" --output type=docker,dest=/out/again.tar
    say "build $CASE again with the kept cache: rc=$RC time=${SECS}s"
    expect "$CASE builds again with the kept cache" 0 "$RC"
    rm -f "$W/out/again.tar"
    id="$(load_clean "$W/out/app.tar")"
    say "image: user='$(docker inspect -f '{{.Config.User}}' "$id")' ports=$(docker inspect -f '{{json .Config.ExposedPorts}}' "$id") healthcheck=$(docker inspect -f '{{if .Config.Healthcheck}}yes{{else}}no{{end}}' "$id")"
    docker network create appnet >/dev/null
    if [ -n "$DB" ]; then
        docker run -d --name db --network appnet -e POSTGRES_USER=umami -e POSTGRES_PASSWORD=umami -e POSTGRES_DB=umami postgres:16-alpine >/dev/null
        for _ in $(seq 60); do docker exec db pg_isready -U umami -d umami >/dev/null 2>&1 && sleep 2 && docker exec db pg_isready -U umami -d umami >/dev/null 2>&1 && break; sleep 1; done
    fi
    works=""
    for tier in default caps; do
        caps=(--cap-drop ALL)
        [ "$tier" = caps ] && for c in CHOWN SETUID SETGID DAC_OVERRIDE FOWNER; do caps+=(--cap-add "$c"); done
        docker run -d --name app --network appnet -m 1g "${caps[@]}" --security-opt no-new-privileges "${ENVS[@]}" "$id" >/dev/null
        st=""
        for _ in $(seq 60); do
            ip="$(docker inspect -f '{{.NetworkSettings.Networks.appnet.IPAddress}}' app 2>/dev/null)"
            [ -n "$ip" ] && st="$(http "$ip" "$PORT" "$URLP")"
            case "$st" in *" 200"*|*" 302"*) break ;; esac
            [ "$(docker inspect -f '{{.State.Running}}' app)" = true ] || break
            sleep 1
        done
        aa="$(tr -d '\0' < "/proc/$(docker inspect -f '{{.State.Pid}}' app)/attr/current" 2>/dev/null)"
        say "run in the '$tier' tier: answer='${st:-none}' running=$(docker inspect -f '{{.State.Running}}' app) apparmor='$aa'"
        case "$st" in *" 200"*|*" 302"*) works="$tier"; docker rm -f app >/dev/null; break ;; esac
        docker logs --tail 6 app 2>&1 | cut -c1-220 | sed 's/^/SANDBOX:   | /'
        docker rm -f app >/dev/null
    done
    if [ -n "$works" ]; then say "ok   $CASE runs in the '$works' tier"; else say "BAD  $CASE does not run"; bad="$bad [$CASE runs]"; fi
fi
say "AppArmor refusals in the kernel log: $(journalctl -k -b --no-pager 2>/dev/null | grep -c 'apparmor="DENIED"')"
journalctl -k -b --no-pager 2>/dev/null | grep 'apparmor="DENIED"' | sed -E 's/.*(operation=)/\1/; s/pid=[0-9]+ //' | sort | uniq -c | sort -rn | head -6 | cut -c1-240 | sed 's/^/SANDBOX:   | /'
if [ -z "$bad" ]; then done_ PASS; else done_ "FAIL:$bad"; fi
