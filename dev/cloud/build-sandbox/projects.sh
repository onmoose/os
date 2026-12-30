# The `projects` case: real projects with no Dockerfile, at a fixed commit, so
# moose writes one (#688, APP_HOSTING.md # No Dockerfile). publish.sh signs in
# and has the helpers.
fetch() { # FOLDER REPO COMMIT
    docker run --rm --userns=host --user "$IDS" -e HOME=/tmp -v "$P:/w" --entrypoint sh alpine/git:v2.49.1 -c \
        'git init -q "/w/$1" && cd "/w/$1" && git fetch -q --depth 1 "https://github.com/$2.git" "$3" && git checkout -q FETCH_HEAD' _ "$1" "$2" "$3" 2>&1 | tail -2
}
project() { # FOLDER PATH CODE: publish it and ask for a page
    local id d t0 c; t0=$(date +%s)
    expect "$1 has no Dockerfile" no "$([ -e "$P/$1/Dockerfile" ] && echo yes || echo no)"
    id="$(str "$(body "$(api POST /apps/from-folder "{\"folder\":\"Projects/$1\"}")")" id)"
    d="$(wait_deploy "$id" 1)"
    say "$1: $(str "$d" state) after $(( $(date +%s) - t0 ))s $(str "$d" message)"
    expect "$1 is published" live "$(str "$d" state)"
    [ "$(str "$d" state)" = live ] || tail -25 "/var/lib/moose/state/builds/$id/1.log" | cut -c1-300 | sed 's/^/SANDBOX:   | /'
    for _ in $(seq 20); do c="$(code "$(page "$1" "$2")")"; [ "$c" = "$3" ] && break; sleep 1; done
    expect "$1 answers" "$3" "$c"
    expect "$1 does not run as root" no "$(docker inspect -f '{{.Config.User}}' "moose-$id-app" | grep -qE '^(0|root)?(:|$)' && echo yes || echo no)"
    expect "nothing was written into the folder" no "$([ -e "$P/$1/.moose-build" ] && echo yes || echo no)"
}

say "lovable: $(fetch lovable khyatiagrawal-2025/jan-mitra f21dc121327dd09bb42f24a471cdd93939159d6b)"
project lovable / 200
say "lovable-old: $(fetch lovable-old Naman-iitm/Seed-Smart-Trading-Portfolio-Tracking-Platform- 319df37c1c27ce637cef9fe2597ac61d31d3b94a)"
project lovable-old / 200
say "vite: $(fetch vite yenom4/Kairos-website 6e4053e26491c68eb988bcfc28e3a9c7c453ce03)"
project vite /some/page 200
say "flask: $(fetch flask meghana3147/InvoiceCheck 0c3b5fbd030ad30609c5c10b58631c7da644cf7c)"
project flask / 200
say "django: $(fetch django yoophi/django-sandbox 66095b7e7fdb6142ceca36fc9f3375b0f49d5707)"
project django /admin/login/ 200
say "v0: $(fetch v0 adewale635336/Paygo-fortnight-11 d420ff07d8b942da0ad7229539f0286f42862740)"
project v0 / 200
say "prisma: $(fetch prisma dhruv-sanan/bugtrack 41c5f773d91cd86fdb017ebcdd3ef4a2ff9104dd)"
# Until the rules find the database and the login secret.
cat > "$P/prisma/moose.yml" <<'YML'
moose: 1
services: {db: postgres}
secrets: [jwt]
env:
  DIRECT_URL: ${MOOSE_SERVICE_DB_DSN}
  JWT_SECRET: ${MOOSE_SECRET_JWT}
  APP_URL: ${MOOSE_APP_URL}
YML
chown "$IDS" "$P/prisma/moose.yml"
project prisma / 307
