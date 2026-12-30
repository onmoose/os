package recipe

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Dir is the folder in the copy of a project that moose's Dockerfile goes in.
const Dir = ".moose-build"

var settingName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type text struct{ strings.Builder }

func (t *text) line(format string, args ...any) {
	fmt.Fprintf(&t.Builder, format+"\n", args...)
}

// Dockerfile is the text of the Dockerfile for a. args and secrets are the names
// of the values the build is given: a plain one as a build argument, a secret
// one as a mount, so it is not in the image's history.
func (a App) Dockerfile(args, secrets []string) ([]byte, error) {
	var vars, mounts strings.Builder
	secret := map[string]bool{}
	// With NODE_ENV=production the install leaves out what the build needs. The
	// running app gets it all the same.
	build := func(names []string) []string {
		return slices.DeleteFunc(slices.Clone(names), func(n string) bool { return n == "NODE_ENV" })
	}
	for _, n := range build(secrets) {
		if !settingName.MatchString(n) {
			return nil, fmt.Errorf("%q cannot be the name of a build value", n)
		}
		secret[n] = true
		fmt.Fprintf(&mounts, "--mount=type=secret,id=%s,env=%s ", n, n)
	}
	for _, n := range build(args) {
		if !settingName.MatchString(n) {
			return nil, fmt.Errorf("%q cannot be the name of a build value", n)
		}
		if !secret[n] {
			fmt.Fprintf(&vars, "ARG %s\n", n)
		}
	}
	t := &text{}
	switch a.Kind {
	case Node, Nitro, Vite:
		a.node(t, vars.String(), mounts.String())
	case HTML:
		a.static(t, ".", "=404")
	case Flask, FastAPI, Django:
		a.python(t, vars.String(), mounts.String())
	default:
		return nil, fmt.Errorf("no Dockerfile for a %q project", a.Kind)
	}
	return []byte(t.String()), nil
}

const aptInstall = "apt-get update && apt-get install -y --no-install-recommends %s && rm -rf /var/lib/apt/lists/*"

// tool is what installs the package manager, "" when the image has it.
func (a App) tool() string {
	switch {
	case a.PM == "pnpm":
		major := a.PMMajor
		if major == 0 {
			major = 10
		}
		return fmt.Sprintf("RUN npm install -g pnpm@%d", major)
	case a.PM == "yarn" && a.PMMajor >= 2:
		// The image has yarn 1 under the same name.
		return fmt.Sprintf("RUN npm install -g --force @yarnpkg/cli-dist@%d", a.PMMajor)
	case a.PM == "yarn":
		// Newer Node images have no yarn.
		return "RUN command -v yarn || npm install -g yarn@1"
	case a.PM == "bun":
		return "RUN npm install -g bun"
	}
	return ""
}

func (a App) install() string {
	switch a.PM {
	case "pnpm":
		return "pnpm install --frozen-lockfile || pnpm install"
	case "yarn":
		return "yarn install"
	case "bun":
		return "bun install --frozen-lockfile || bun install"
	}
	return "npm ci || npm install"
}

const migrate = "npx prisma migrate deploy"

// serverAfterBuild finds what the build of a nitro project made, which is only
// known after it. %[1]s goes before the start command and %[2]s is what of an
// .output build is kept.
const serverAfterBuild = `RUN set -e; if [ -f .output/server/index.mjs ]; then mkdir /home/node/out; cp -a %[2]s /home/node/out/; echo '%[1]sexec node .output/server/index.mjs' > /home/node/out/moose-start; elif [ -f dist/server/server.js ]; then npm install --prefix .moose-srvx srvx@0.11; echo '%[1]sexec .moose-srvx/node_modules/.bin/srvx serve --prod -s ../client dist/server/server.js' > .moose-start; cp -a . /home/node/out; mv /home/node/out/.moose-start /home/node/out/moose-start; else echo 'moose found no server in .output or dist/server' >&2; exit 1; fi`

func (a App) node(t *text, vars, mounts string) {
	t.line("FROM node:%d AS build", a.Node)
	if tool := a.tool(); tool != "" {
		t.line("%s", tool)
	}
	t.line("WORKDIR /app")
	t.line("RUN chown node:node /app")
	t.line("USER node")
	switch {
	case a.PM == "pnpm":
		// pnpm skips the build of native packages without this. Version 10 reads
		// the first name, and 11 the second.
		t.line("ENV npm_config_dangerously_allow_all_builds=true pnpm_config_dangerously_allow_all_builds=true")
	case a.PM == "yarn" && a.PMMajor >= 2:
		// `npm start` and npx need a node_modules folder.
		t.line("ENV YARN_NODE_LINKER=node-modules")
	}
	if a.Kind == Nitro {
		t.line("ENV NITRO_PRESET=node-server")
	}
	t.WriteString(vars)
	t.line("COPY --chown=node:node . .")
	t.line("RUN %s%s", mounts, a.install())
	if a.Prisma {
		t.line("RUN %snpx prisma generate", mounts)
	}
	build := ""
	switch {
	case a.Build:
		build = a.PM + " run build"
	case a.Next:
		build = "npx next build"
	case a.Kind == Vite:
		build = "npx vite build"
	}
	if build != "" {
		if a.Kind == Node {
			build += " && rm -rf .next/cache"
		}
		t.line("RUN %s%s", mounts, build)
	}

	switch a.Kind {
	case Vite:
		t.line(`RUN set -e; for d in dist build; do if [ -f $d/index.html ]; then cp -a $d /home/node/site; exit 0; fi; done; echo 'moose found no built index.html' >&2; exit 1`)
		t.line("")
		a.static(t, "/home/node/site", "/index.html")
		return
	case Nitro:
		before, keep := "", ".output"
		if a.Migrate {
			// The migrations and Prisma's own tool are not in .output.
			before, keep = migrate+" && ", "."
		}
		t.line(serverAfterBuild, before, keep)
	}

	t.line("")
	t.line("FROM node:%d-slim", a.Node)
	if a.Prisma {
		t.line("RUN "+aptInstall, "openssl ca-certificates")
	}
	// A start script can call the package manager.
	if tool := a.tool(); tool != "" && a.Kind == Node {
		t.line("%s", tool)
	}
	if a.Bun && a.PM != "bun" {
		t.line("RUN npm install -g bun")
	}
	t.line("WORKDIR /app")
	t.line("RUN chown node:node /app")
	t.line("USER node")
	t.line("ENV NODE_ENV=production PORT=%d HOST=0.0.0.0", a.Port)
	t.line("EXPOSE %d", a.Port)
	if a.Kind == Nitro {
		t.line("COPY --from=build --chown=node:node /home/node/out ./")
		t.line(`CMD ["sh","./moose-start"]`)
		return
	}
	t.line("COPY --from=build --chown=node:node /app ./")
	start, plain := "npm start", `["npm","start"]`
	if a.NoStart {
		start, plain = "npx next start", `["npx","next","start"]`
	}
	if a.Migrate {
		t.line(`CMD ["sh","-c","%s && exec %s"]`, migrate, start)
		return
	}
	t.line("CMD %s", plain)
}

// static is nginx serving the folder from of the context, or of the build stage.
// last is what an unknown path gets.
func (a App) static(t *text, from, last string) {
	t.line("FROM nginxinc/nginx-unprivileged:stable-alpine")
	t.line(`COPY <<'EOF' /etc/nginx/conf.d/default.conf
server {
  listen %d;
  root /site;
  gzip on;
  gzip_types text/css application/javascript application/json image/svg+xml;
  location ~ /\.(?!well-known) { return 404; }
  location / { try_files $uri $uri.html $uri/index.html %s; }
}
EOF`, staticPort, last)
	// nginx's user owns the files: one of a home may be readable by its owner
	// only.
	if a.Kind == Vite {
		t.line("COPY --from=build --chown=101:101 %s /site", from)
	} else {
		t.line("COPY --chown=101:101 %s /site", from)
	}
	t.line("EXPOSE %d", staticPort)
}

// djangoSettings wraps the project's settings, which mostly allow only
// localhost and keep files next to the code.
const djangoSettings = `COPY --chown=app <<'EOF' /app/moose_settings.py
import os, shutil, urllib.parse as u
from %s import *
_data = os.environ.get("MOOSE_DATA_DIR", "/moose/data")
def _keep(old, name):
    # The files the project brings are the start of the ones moose keeps.
    old, new = str(old or ""), os.path.join(_data, name)
    if os.path.isdir(_data) and not os.path.exists(new) and os.path.exists(old) and old:
        # A start that was cut off can leave a part of the copy.
        shutil.rmtree(new + ".part", ignore_errors=True)
        (shutil.copytree if os.path.isdir(old) else shutil.copyfile)(old, new + ".part")
        os.rename(new + ".part", new)
    return new
ALLOWED_HOSTS = ["*"]
CSRF_TRUSTED_ORIGINS = [os.environ.get("MOOSE_APP_URL", "http://localhost")]
SECURE_PROXY_SSL_HEADER = ("HTTP_X_FORWARDED_PROTO", "https")
STATIC_ROOT = "/app/.moose-static"
STATIC_URL = "/" + (globals().get("STATIC_URL") or "static/").lstrip("/")
MEDIA_ROOT = _keep(globals().get("MEDIA_ROOT"), "media")
MIDDLEWARE = list(globals().get("MIDDLEWARE") or [])
if not any("whitenoise" in m for m in MIDDLEWARE):
    MIDDLEWARE.insert(1, "whitenoise.middleware.WhiteNoiseMiddleware")
DATABASES = globals().get("DATABASES") or {}
_db = DATABASES.get("default", {})
_url = u.urlsplit(os.environ.get("DATABASE_URL", ""))
_lite = "sqlite" in _db.get("ENGINE", "")
if _url.scheme in ("postgres", "postgresql", "mysql") and (_lite or _db.get("HOST") in (None, "", "localhost", "127.0.0.1")):
    DATABASES = {"default": {"ENGINE": "django.db.backends." + ("mysql" if _url.scheme == "mysql" else "postgresql"), "NAME": _url.path[1:], "USER": _url.username, "PASSWORD": _url.password, "HOST": _url.hostname, "PORT": _url.port}}
elif _lite:
    DATABASES["default"]["NAME"] = _keep(_db.get("NAME"), "db.sqlite3")
EOF`

func (a App) python(t *text, vars, mounts string) {
	t.line("FROM python:%s-slim", a.Python)
	t.line("RUN useradd -m app && mkdir /app && chown app /app")
	t.line("WORKDIR /app")
	t.WriteString(vars)
	t.line("COPY --chown=app . .")
	reqs := "requirements.txt"
	if a.PyProject {
		// `pip install .` fails on many apps with flat folders. tomllib is new
		// in 3.11; pip carries the same code.
		load := "import tomllib"
		if a.Python == "3.9" || a.Python == "3.10" {
			load = "from pip._vendor import tomli as tomllib"
		}
		reqs = "/tmp/r.txt"
		t.line(`RUN python -c '%s; print("\n".join(tomllib.load(open("pyproject.toml","rb"))["project"]["dependencies"]))' > %s`, load, reqs)
	}
	server := "gunicorn"
	switch a.Kind {
	case FastAPI:
		server = "uvicorn"
	case Django:
		server = "gunicorn whitenoise setuptools"
	}
	// The compiler and the headers of the databases are big, and only a package
	// with no ready-made build needs them.
	pip := "pip install --no-cache-dir -r " + reqs + " " + server
	t.line("RUN %s%s || (%s && %s)", mounts, pip, fmt.Sprintf(aptInstall, "build-essential pkg-config libpq-dev default-libmysqlclient-dev"), pip)
	if a.Kind == Django {
		t.line(djangoSettings, a.Settings)
	}
	t.line("USER app")
	t.line("ENV PORT=%d HOST=0.0.0.0 PYTHONUNBUFFERED=1", a.Port)
	// Set in the commands and not with ENV: a setting of that name would win
	// over ENV, and the app's files would be outside what moose keeps.
	const settings = "export DJANGO_SETTINGS_MODULE=moose_settings; "
	if a.Kind == Django {
		t.line("RUN %s"+settings+"python manage.py collectstatic --noinput", mounts)
	}
	t.line("EXPOSE %d", a.Port)
	switch a.Kind {
	case Flask:
		t.line(`CMD ["sh","-c","exec gunicorn --bind 0.0.0.0:$PORT --workers 1 --threads 8 '%s'"]`, a.Module)
	case FastAPI:
		t.line(`CMD ["sh","-c","exec uvicorn %s --host 0.0.0.0 --port $PORT --proxy-headers --forwarded-allow-ips='*'"]`, a.Module)
	case Django:
		t.line(`CMD ["sh","-c","%spython manage.py migrate --noinput && exec gunicorn --bind 0.0.0.0:$PORT %s"]`, settings, a.Module)
	}
}

var (
	ignored = []string{"**/node_modules", "**/.git", "**/.next", "**/.output", "**/__pycache__", "**/.venv", "**/venv", Dir}
	// A plain web page is served as it is, so what is not part of the page
	// stays out: dot files (.env), and what says how to build.
	notServed = []string{"**/node_modules", "**/.*", "!**/.well-known", "**/moose.yml", "**/[Dd]ockerfile*", "**/*.[Dd]ockerfile"}
)

// Ignore is the ignore file beside the Dockerfile, which BuildKit reads instead
// of the project's own. So it starts with that one, and moose's lines win.
func (a App) Ignore(own []byte) []byte {
	var out bytes.Buffer
	out.Write(own)
	if len(own) > 0 && own[len(own)-1] != '\n' {
		out.WriteByte('\n')
	}
	lines := ignored
	if a.Kind == HTML {
		lines = notServed
	}
	for _, l := range lines {
		out.WriteString(l + "\n")
	}
	return out.Bytes()
}
