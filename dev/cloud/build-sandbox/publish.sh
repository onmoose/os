#!/bin/bash
# The `publish` case: app hosting as a user has it (#727, APP_HOSTING.md #
# Publish a folder). It signs in as the box's owner, puts real apps in a folder,
# and does everything through the brain's API. run.sh gives the box a seed, a
# sign-in token and an app domain. guest.sh runs this and has the helpers.
APEX=sandbox.onmoose.io
send() { # METHOD PATH HOST COOKIE [JSON] -> the whole answer
    local body="${5:-}"
    timeout 60 bash -c 'exec 3<>/dev/tcp/127.0.0.1/80 && printf "%s %s HTTP/1.0\r\nHost: %s\r\nCookie: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s" "$1" "$2" "$3" "$4" "${#5}" "$5" >&3 && cat <&3' _ "$1" "$2" "$3" "$4" "$body" 2>/dev/null | tr -d '\r\0'
}
api() { send "$1" "/api/v1$2" "$APEX" "$SESSION" "${3:-}"; }
code() { head -1 <<<"$1" | awk '{print $2}'; }
body() { sed '1,/^$/d' <<<"$1"; }
str() { grep -oE "\"$2\":\"[^\"]*\"" <<<"$1" | head -1 | cut -d'"' -f4; }
page() { send GET "${2:-/}" "$1.$APEX" "$FA"; }
wait_deploy() { # APP NUMBER -> its final JSON
    local d
    for _ in $(seq 1500); do
        d="$(body "$(api GET "/apps/$1/deploys")" | grep -oE "\{\"number\":$2,[^}]*\}")"
        case "$(str "$d" state)" in live|failed|cancelled|replaced|needs_input) echo "$d"; return ;; esac
        sleep 1
    done
    echo "$d"
}
version_of() { str "$(body "$(api GET "/apps/$1")")" version; }

for _ in $(seq 120); do R="$(send GET /api/v1/auth/state "$APEX" "")"; [ "$(code "$R")" = 200 ] && break; sleep 1; done
expect "the brain answers" 200 "$(code "$R")"
# The dashboard's address can answer 404 for a moment while the box starts. The
# token works once, so it is sent again only when nobody took it.
SESSION=""; OWNER=""
for _ in $(seq 30); do
    if [ -z "$SESSION" ]; then
        R="$(send GET "/_moose/sso?token=$(cat "$CREDENTIALS_DIRECTORY/moose.sso_token")" "$APEX" "")"
        SESSION="$(grep -i '^set-cookie:' <<<"$R" | grep -oE 'moose_session=[^;]+' | head -1)"
        FA="$(grep -i '^set-cookie:' <<<"$R" | grep -oE 'moose_forward_auth=[^;]+' | head -1)"
    fi
    ME="$(body "$(api GET /me)")"; OWNER="$(str "$ME" username)"
    [ -z "$OWNER" ] || break
    sleep 1
done
expect "the owner signed in, and the box can host their apps" yes "$([ -n "$OWNER" ] && grep -q '"app_hosting":true' <<<"$ME" && echo yes || echo "no: $ME")"
[ -n "$OWNER" ] || done_ "FAIL:$bad"
HOME_DIR="$(getent passwd "$OWNER" | cut -d: -f6)"; IDS="$(id -u "$OWNER"):$(id -g "$OWNER")"
P="$HOME_DIR/Projects"; mkdir -p "$P"; chown "$IDS" "$P"
clone() { docker run --rm --userns=host --user "$IDS" -v "$P:/w" alpine/git:v2.49.1 clone -q --depth 1 -b "$1" "$2" "/w/$3" 2>&1 | tail -2; }

if [ "$CASE" = projects ]; then . "$HERE/projects.sh"; return; fi

# --- A small site that keeps a file, for the many short steps.
site() { # TEXT [extra Dockerfile lines]
    mkdir -p "$P/trip"
    printf '%s' "$1" > "$P/trip/index.txt"
    cat > "$P/trip/serve.py" <<'PY'
import http.server,os
f=os.environ["MOOSE_DATA_DIR"]+"/visits"
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(s):
        n=int(open(f).read()) if os.path.exists(f) else 0
        if s.path=="/add": n+=1; open(f,"w").write(str(n))
        b=f"{open('index.txt').read()} visits={n} uid={os.getuid()}".encode()
        s.send_response(200); s.end_headers(); s.wfile.write(b)
http.server.HTTPServer((os.environ.get("BIND","0.0.0.0"),8000),H).serve_forever()
PY
    printf 'FROM python:3.13-alpine\nWORKDIR /app\nCOPY . .\n%b\nEXPOSE 8000\nCMD ["python","serve.py"]\n' "${2:-}" > "$P/trip/Dockerfile"
    chown -R "$IDS" "$P/trip"
}
again() { api POST "/apps/$1/deploys" '{}' >/dev/null; wait_deploy "$1" "$2"; }

site one
R="$(api POST /apps/from-folder '{"folder":"Projects/trip"}')"; TRIP="$(str "$(body "$R")" id)"
expect "an app from a folder" 200 "$(code "$R")"
[ -n "$TRIP" ] || { say "answer: $(body "$R" | cut -c1-300)"; done_ "FAIL:$bad"; }
D="$(wait_deploy "$TRIP" 1)"
expect "its first publish" live "$(str "$D" state)"
[ "$(str "$D" state)" = live ] || { say "deploy: $D"; tail -30 "/var/lib/moose/state/builds/$TRIP/1.log" | cut -c1-300 | sed 's/^/SANDBOX:   | /'; journalctl -u host-agent -b --no-pager | tail -15 | cut -c1-300 | sed 's/^/SANDBOX:   | /'; done_ "FAIL:$bad"; }
expect "the owner opens it" "one visits=1 uid=0" "$(body "$(page trip /add)")"
expect "a stranger does not" 302 "$(code "$(send GET / "trip.$APEX" "")")"
CID="$(docker ps -q --filter "label=moose.instance_id=$TRIP")"
expect "it runs by image id" sha256 "$(docker inspect -f '{{.Config.Image}}' "$CID" | cut -d: -f1)"

site two 'USER 1000'
expect "publish again, now with a USER" live "$(str "$(again "$TRIP" 2)" state)"
expect "the data came along and can be written" "two visits=2 uid=1000" "$(body "$(page trip /add)")"
site three 'USER 1000\nENV BIND=127.0.0.1'
D="$(again "$TRIP" 3)"
expect "a version that listens on localhost only" no_answer "$(str "$D" failed_kind)"
expect "the old version is back with its data" "two visits=2 uid=1000" "$(body "$(page trip)")"
site four 'USER 1000\nRUN echo broken on purpose && exit 3'
D="$(again "$TRIP" 4)"
expect "a broken build" build "$(str "$D" failed_kind)"
expect "the log says why" yes "$(grep -q 'broken on purpose' "/var/lib/moose/state/builds/$TRIP/4.log" && echo yes)"
expect "the version in use" 2 "$(version_of "$TRIP")"

# --- The brain restarts in the middle of a build.
site five 'USER 1000\nRUN sleep 40'
api POST "/apps/$TRIP/deploys" '{}' >/dev/null
for _ in $(seq 60); do [ -n "$(docker ps -q --filter label=moose.build)" ] && break; sleep 1; done
sleep 5; docker restart moose-brain >/dev/null
for _ in $(seq 60); do [ "$(code "$(api GET /me)")" = 200 ] && break; sleep 1; done
expect "a publish the restart cut off" live "$(str "$(wait_deploy "$TRIP" 5)" state)"
expect "the version it made" "five visits=2 uid=1000" "$(body "$(page trip)")"

# --- Going back by hand, over a change of the image's user.
site six
expect "a version that runs as root again" live "$(str "$(again "$TRIP" 6)" state)"
expect "it writes to the data" "six visits=3 uid=0" "$(body "$(page trip /add)")"
expect "going back is accepted" 2 "$(code "$(api POST "/apps/$TRIP/rollback" '{}')" | cut -c1)"
for _ in $(seq 180); do [ "$(version_of "$TRIP")" = 5 ] && [ "$(str "$(body "$(api GET "/apps/$TRIP")")" state)" = running ] && break; sleep 1; done
# The row says running a moment before the app answers.
for _ in $(seq 60); do case "$(body "$(page trip)")" in five*) break ;; esac; sleep 1; done
expect "the version from before, with its data" "five visits=2 uid=1000" "$(body "$(page trip)")"
expect "its user can write the data again" "five visits=3 uid=1000" "$(body "$(page trip /add)")"

# The same files twice: one image with two tags, which must both go at the end.
again "$TRIP" 7 >/dev/null
expect "the same files published twice" live "$(str "$(again "$TRIP" 8)" state)"

# --- A build that attacks, through the real path.
mkdir -p "$P/evil"; cp "$HERE/evil.py" "$P/evil/p.py"
printf 'FROM python:3.13-alpine\nCOPY p.py /p.py\nRUN python /p.py\nEXPOSE 1\n' > "$P/evil/Dockerfile"; chown -R "$IDS" "$P/evil"
EVIL="$(str "$(body "$(api POST /apps/from-folder '{"folder":"Projects/evil"}')")" id)"
wait_deploy "$EVIL" 1 >/dev/null; L="/var/lib/moose/state/builds/$EVIL/1.log"
expect "the hostile step ran" yes "$(grep -q 'P builder' "$L" && echo yes)"
expect "what it got through to" "" "$(grep -oE 'P (sys|net|write) .*(ALLOWED|open)$' "$L" | grep -v '1.1.1.1:443' | sort -u | tr '\n' ' ')"
expect "it reached the internet over HTTPS" 1 "$(grep -c 'P net 1.1.1.1:443 open$' "$L")"
api DELETE "/apps/$EVIL" >/dev/null

# --- Real apps, from their own repos.
real() { # FOLDER TAG REPO PATH
    say "clone $1: $(clone "$2" "$3" "$1")"
    local id d t0; t0=$(date +%s)
    id="$(str "$(body "$(api POST /apps/from-folder "{\"folder\":\"Projects/$1\"}")")" id)"
    d="$(wait_deploy "$id" 1)"
    say "$1: $(str "$d" state) after $(( $(date +%s) - t0 ))s $(str "$d" message)"
    expect "$1 is published" live "$(str "$d" state)"
    [ "$(str "$d" state)" = live ] || tail -15 "/var/lib/moose/state/builds/$id/1.log" | cut -c1-300 | sed 's/^/SANDBOX:   | /'
    expect "$1 answers" 200 "$(code "$(page "$1" "$4")")"
}
real gatus v5.38.0 https://github.com/TwiN/gatus.git /health
real excalidraw v0.18.0 https://github.com/excalidraw/excalidraw.git /

# --- What an image keeps in a VOLUME, and what it writes next to its code.
mkdir -p "$P/keep"
cat > "$P/keep/serve.py" <<'PY'
import http.server,os
open("/app/notes","w").write("lost at the next publish")
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(s):
        if s.path=="/add": open("/store/own","a").write("x")
        b=f"seed={open('/store/seed').read()} own={open('/store/own').read() if os.path.exists('/store/own') else ''} uid={os.getuid()}".encode()
        s.send_response(200); s.end_headers(); s.wfile.write(b)
http.server.HTTPServer(("0.0.0.0",8000),H).serve_forever()
PY
printf 'FROM python:3.13-alpine\nWORKDIR /app\nCOPY serve.py .\nRUN mkdir /store && printf image > /store/seed && chown -R 1234:1234 /store /app\nUSER 1234\nVOLUME /store\nEXPOSE 8000\nCMD ["python","serve.py"]\n' > "$P/keep/Dockerfile"
chown -R "$IDS" "$P/keep"
KEEP="$(str "$(body "$(api POST /apps/from-folder '{"folder":"Projects/keep"}')")" id)"
expect "an app with a VOLUME is published" live "$(str "$(wait_deploy "$KEEP" 1)" state)"
expect "it has the image's file and writes in the VOLUME" "seed=image own=x uid=1234" "$(body "$(page keep /add)")"
expect "publish it again" live "$(str "$(again "$KEEP" 2)" state)"
expect "the VOLUME was kept" "seed=image own=x uid=1234" "$(body "$(page keep)")"
expect "what would be lost" '"folders":["/app"]' "$(body "$(api GET "/apps/$KEEP/at-risk")" | grep -oE '"folders":\[[^]]*\]')"
api DELETE "/apps/$KEEP" >/dev/null
for _ in $(seq 60); do [ "$(code "$(api GET "/apps/$KEEP")")" = 404 ] && break; sleep 1; done
expect "its volumes left" "" "$(docker volume ls -q --filter "label=moose.instance_id=$KEEP")"

# --- An app with a moose.yml: a database, its own name for the address, a secret
# setting and a data path.
mkdir -p "$P/notes"
cat > "$P/notes/moose.yml" <<'YML'
moose: 1
services: {db: postgres}
env: {NOTES_DB: "${MOOSE_SERVICE_DB_DSN}"}
data: /app/files
config: [{app_env: API_KEY, title: API key, secret: true}]
YML
cat > "$P/notes/serve.py" <<'PY'
import hashlib,http.server,os,subprocess
def sql(q): return subprocess.run(["psql",os.environ["NOTES_DB"],"-Atc",q],capture_output=True,text=True).stdout.strip()
sql("create table if not exists notes (id serial)")
f="/app/files/n"
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(s):
        if s.path=="/add": sql("insert into notes default values"); open(f,"a").write("x")
        key=hashlib.sha256(os.environ["API_KEY"].encode()).hexdigest()
        b=f"rows={sql('select count(*) from notes')} file={open(f).read() if os.path.exists(f) else ''} key={'ok' if key==open('/app/keyhash').read().strip() else 'other'} uid={os.getuid()}".encode()
        s.send_response(200); s.end_headers(); s.wfile.write(b)
http.server.HTTPServer(("0.0.0.0",8000),H).serve_forever()
PY
cat > "$P/notes/Dockerfile" <<'DOCKER'
FROM python:3.13-alpine
RUN apk add --no-cache postgresql-client
WORKDIR /app
COPY serve.py .
RUN --mount=type=secret,id=API_KEY,env=API_KEY printf %s "$API_KEY" | sha256sum | cut -d' ' -f1 > keyhash && echo "build saw $API_KEY"
USER 1000
EXPOSE 8000
CMD ["python","serve.py"]
DOCKER
chown -R "$IDS" "$P/notes"
databases() { docker exec moose-svc-postgres-18 psql -U postgres -Atc "select count(*) from pg_database where datname like 'built%'" 2>&1; }
NOTES="$(str "$(body "$(api POST /apps/from-folder '{"folder":"Projects/notes","slug":"my-notes"}')")" id)"
expect "an app at the address the owner picked" my-notes "$(str "$(body "$(api GET "/apps/$NOTES")")" slug)"
D="$(wait_deploy "$NOTES" 1)"
expect "it asks for the setting before it builds" needs_input "$(str "$D" state)"
expect "which one" yes "$(grep -q '"missing":\[{"name":"API_KEY"' <<<"$D" && echo yes || echo "$D")"
KEY="sk-sandbox-$RANDOM$RANDOM-secret"
R="$(api PUT "/apps/$NOTES/settings" "{\"set\":[{\"name\":\"API_KEY\",\"value\":\"$KEY\",\"secret\":true}]}")"
expect "the setting is taken" 200 "$(code "$R")"
expect "and not sent back" 0 "$(grep -c "$KEY" <<<"$R$(api GET "/apps/$NOTES/settings")")"
D="$(again "$NOTES" 2)"
expect "published with it" live "$(str "$D" state)"
[ "$(str "$D" state)" = live ] || { say "deploy: $D"; tail -30 "/var/lib/moose/state/builds/$NOTES/2.log" | cut -c1-300 | sed 's/^/SANDBOX:   | /'; }
expect "database, data path and secret" "rows=1 file=x key=ok uid=1000" "$(body "$(page my-notes /add)")"
expect "publish it again" live "$(str "$(again "$NOTES" 3)" state)"
expect "the database and the data path were kept" "rows=1 file=x key=ok uid=1000" "$(body "$(page my-notes)")"
IMG="$(docker inspect -f '{{.Config.Image}}' "$(docker ps -q --filter "label=moose.instance_id=$NOTES")")"
expect "the secret is not in the image's history or config" 0 "$( { docker history --no-trunc --format '{{.CreatedBy}}' "$IMG"; docker image inspect "$IMG"; } | grep -c "$KEY")"
expect "the step that printed it ran" yes "$(grep -qF 'build saw ***' "/var/lib/moose/state/builds/$NOTES/2.log" && echo yes)"
expect "the secret is not in a build log" 0 "$(cat /var/lib/moose/state/builds/$NOTES/*.log | grep -c "$KEY")"
expect "nor in the brain's log" 0 "$(docker logs moose-brain 2>&1 | grep -c "$KEY")"
expect "it has a database" 1 "$(databases)"
api DELETE "/apps/$NOTES" >/dev/null
for _ in $(seq 60); do [ "$(code "$(api GET "/apps/$NOTES")")" = 404 ] && break; sleep 1; done
# The brain drops it after the app is gone from the API.
for _ in $(seq 60); do [ "$(databases)" = 0 ] && break; sleep 1; done
expect "uninstall removes the database" 0 "$(databases)"

# --- Nothing is left behind.
expect "builders left" "" "$(docker ps -aq --filter label=moose.build)"
expect "copies of folders left" 0 "$(ls /var/lib/moose/build/src | wc -l)"
expect "swap left on" 0 "$(tail -n +2 /proc/swaps | wc -l)"
expect "the build disk is not mounted" "" "$(grep ' /var/lib/moose/build/state ' /proc/mounts)"
say "disk: build disk $(du -m /var/lib/moose/build/state.img | cut -f1)MB, free $(df -h --output=avail /var/lib/moose | tail -1)"
R="$(api DELETE "/apps/$TRIP")"; for _ in $(seq 60); do [ "$(code "$(api GET "/apps/$TRIP")")" = 404 ] && break; sleep 1; done
expect "the app is removed, with its data" 404 "$(code "$(api GET "/apps/$TRIP")")"
expect "its images left" "" "$(docker images -q "moose-build/$TRIP")"
expect "the control plane still runs from its own images" "ok" "$(docker inspect -f '{{.State.Running}}' moose-caddy moose-brain moose-ui | sort -u | tr '\n' ' ' | sed 's/true /ok/')"
