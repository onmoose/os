package recipe

import (
	"strings"
	"testing"
)

const nginx = `FROM nginxinc/nginx-unprivileged:stable-alpine
COPY <<'EOF' /etc/nginx/conf.d/default.conf
server {
  listen 8080;
  root /site;
  gzip on;
  gzip_types text/css application/javascript application/json image/svg+xml;
  location ~ /\.(?!well-known) { return 404; }
  location / { try_files $uri $uri.html $uri/index.html LAST; }
}
EOF
`

const compiler = "apt-get update && apt-get install -y --no-install-recommends build-essential pkg-config libpq-dev default-libmysqlclient-dev && rm -rf /var/lib/apt/lists/*"

func TestDockerfileText(t *testing.T) {
	args, secrets := []string{"PUBLIC", "TOKEN"}, []string{"TOKEN"}
	const m = "--mount=type=secret,id=TOKEN,env=TOKEN "
	for name, c := range map[string]struct {
		app  App
		want string
	}{
		"next with prisma": {App{Kind: Node, Node: 22, PM: "npm", Build: true, Port: 3000, Prisma: true, Migrate: true}, `FROM node:22 AS build
WORKDIR /app
RUN chown node:node /app
USER node
ARG PUBLIC
COPY --chown=node:node . .
RUN ` + m + `npm ci || npm install
RUN ` + m + `npx prisma generate
RUN ` + m + `npm run build && rm -rf .next/cache

FROM node:22-slim
RUN apt-get update && apt-get install -y --no-install-recommends openssl ca-certificates && rm -rf /var/lib/apt/lists/*
WORKDIR /app
RUN chown node:node /app
USER node
ENV NODE_ENV=production PORT=3000 HOST=0.0.0.0
EXPOSE 3000
COPY --from=build --chown=node:node /app ./
CMD ["sh","-c","npx prisma migrate deploy && exec npm start"]
`},
		"nitro": {App{Kind: Nitro, Node: 24, PM: "pnpm", Build: true, Port: 3000}, `FROM node:24 AS build
RUN npm install -g pnpm@10
WORKDIR /app
RUN chown node:node /app
USER node
ENV npm_config_dangerously_allow_all_builds=true pnpm_config_dangerously_allow_all_builds=true
ENV NITRO_PRESET=node-server
ARG PUBLIC
COPY --chown=node:node . .
RUN ` + m + `pnpm install --frozen-lockfile || pnpm install
RUN ` + m + `pnpm run build
RUN set -e; if [ -f .output/server/index.mjs ]; then mkdir /home/node/out; cp -a .output /home/node/out/; echo 'exec node .output/server/index.mjs' > /home/node/out/moose-start; elif [ -f dist/server/server.js ]; then npm install --prefix .moose-srvx srvx@0.11; echo 'exec .moose-srvx/node_modules/.bin/srvx serve --prod -s ../client dist/server/server.js' > .moose-start; cp -a . /home/node/out; mv /home/node/out/.moose-start /home/node/out/moose-start; else echo 'moose found no server in .output or dist/server' >&2; exit 1; fi

FROM node:24-slim
WORKDIR /app
RUN chown node:node /app
USER node
ENV NODE_ENV=production PORT=3000 HOST=0.0.0.0
EXPOSE 3000
COPY --from=build --chown=node:node /home/node/out ./
CMD ["sh","./moose-start"]
`},
		"vite": {App{Kind: Vite, Node: 24, PM: "yarn", Build: true, Port: 8080}, `FROM node:24 AS build
RUN command -v yarn || npm install -g yarn@1
WORKDIR /app
RUN chown node:node /app
USER node
ARG PUBLIC
COPY --chown=node:node . .
RUN ` + m + `yarn install
RUN ` + m + `yarn run build
RUN set -e; for d in dist build; do if [ -f $d/index.html ]; then cp -a $d /home/node/site; exit 0; fi; done; echo 'moose found no built index.html' >&2; exit 1

` + strings.Replace(nginx, "LAST", "/index.html", 1) + `COPY --from=build --chown=101:101 /home/node/site /site
EXPOSE 8080
`},
		"html": {App{Kind: HTML, Port: 8080}, strings.Replace(nginx, "LAST", "=404", 1) + `COPY --chown=101:101 . /site
EXPOSE 8080
`},
		"flask": {App{Kind: Flask, Python: "3.13", Port: 8000, Module: "app:create_app()"}, `FROM python:3.13-slim
RUN useradd -m app && mkdir /app && chown app /app
WORKDIR /app
ARG PUBLIC
COPY --chown=app . .
RUN ` + m + `pip install --no-cache-dir -r requirements.txt gunicorn || (` + compiler + ` && pip install --no-cache-dir -r requirements.txt gunicorn)
USER app
ENV PORT=8000 HOST=0.0.0.0 PYTHONUNBUFFERED=1
EXPOSE 8000
CMD ["sh","-c","exec gunicorn --bind 0.0.0.0:$PORT --workers 1 --threads 8 'app:create_app()'"]
`},
		"fastapi from pyproject": {App{Kind: FastAPI, Python: "3.10", Port: 9000, Module: "main:app", PyProject: true}, `FROM python:3.10-slim
RUN useradd -m app && mkdir /app && chown app /app
WORKDIR /app
ARG PUBLIC
COPY --chown=app . .
RUN python -c 'from pip._vendor import tomli as tomllib; print("\n".join(tomllib.load(open("pyproject.toml","rb"))["project"]["dependencies"]))' > /tmp/r.txt
RUN ` + m + `pip install --no-cache-dir -r /tmp/r.txt uvicorn || (` + compiler + ` && pip install --no-cache-dir -r /tmp/r.txt uvicorn)
USER app
ENV PORT=9000 HOST=0.0.0.0 PYTHONUNBUFFERED=1
EXPOSE 9000
CMD ["sh","-c","exec uvicorn main:app --host 0.0.0.0 --port $PORT --proxy-headers --forwarded-allow-ips='*'"]
`},
		"django": {App{Kind: Django, Python: "3.13", Port: 8000, Settings: "shop.settings", Module: "shop.wsgi:application"}, `FROM python:3.13-slim
RUN useradd -m app && mkdir /app && chown app /app
WORKDIR /app
ARG PUBLIC
COPY --chown=app . .
RUN ` + m + `pip install --no-cache-dir -r requirements.txt gunicorn whitenoise setuptools || (` + compiler + ` && pip install --no-cache-dir -r requirements.txt gunicorn whitenoise setuptools)
` + strings.Replace(djangoSettings, "%s", "shop.settings", 1) + `
USER app
ENV PORT=8000 HOST=0.0.0.0 PYTHONUNBUFFERED=1
RUN ` + m + `export DJANGO_SETTINGS_MODULE=moose_settings; python manage.py collectstatic --noinput
EXPOSE 8000
CMD ["sh","-c","export DJANGO_SETTINGS_MODULE=moose_settings; python manage.py migrate --noinput && exec gunicorn --bind 0.0.0.0:$PORT shop.wsgi:application"]
`},
	} {
		got, err := c.app.Dockerfile(args, secrets)
		if err != nil || string(got) != c.want {
			t.Errorf("%s: %v\n%s", name, err, got)
		}
	}
}

func TestDockerfileVariants(t *testing.T) {
	for _, c := range []struct {
		app       App
		want, not []string
	}{
		{app: App{Kind: Node, PM: "npm", Next: true, NoStart: true}, want: []string{`CMD ["npx","next","start"]`, "RUN npx next build && rm"}, not: []string{"prisma", "run build", "apt-get", "--mount"}},
		{app: App{Kind: Node, PM: "npm"}, want: []string{`CMD ["npm","start"]`}},
		{app: App{Kind: Node, PM: "npm", Bun: true}, want: []string{"-slim\nRUN npm install -g bun\n"}},
		{app: App{Kind: Node, PM: "bun", Bun: true}, want: []string{"bun install --frozen-lockfile || bun install"}},
		{app: App{Kind: Node, PM: "yarn", PMMajor: 4}, want: []string{"--force @yarnpkg/cli-dist@4", "YARN_NODE_LINKER=node-modules"}},
		{app: App{Kind: Node, PM: "pnpm", PMMajor: 9}, want: []string{"-slim\nRUN npm install -g pnpm@9\n"}},
		{app: App{Kind: Vite, PM: "npm"}, want: []string{"RUN npx vite build\n"}},
		{app: App{Kind: Nitro, PM: "npm", Prisma: true, Migrate: true}, want: []string{"cp -a . /home/node/out/", "echo 'npx prisma migrate deploy && exec node", "openssl"}},
	} {
		b, err := c.app.Dockerfile(nil, nil)
		got := string(b)
		for _, w := range c.want {
			if err != nil || !strings.Contains(got, w) {
				t.Errorf("%+v has no %q: %v\n%s", c.app, w, err, got)
			}
		}
		for _, n := range c.not {
			if strings.Contains(got, n) {
				t.Errorf("%+v has %q:\n%s", c.app, n, got)
			}
		}
		// A bun in the last image too, for the app that runs.
		if c.app.PM == "bun" && strings.Count(got, "npm install -g bun") != 2 {
			t.Errorf("bun:\n%s", got)
		}
	}
	// The install must bring what the build needs.
	b, err := App{Kind: Node, PM: "npm"}.Dockerfile([]string{"NODE_ENV"}, []string{"NODE_ENV"})
	if err != nil || strings.Contains(string(b), "ARG") || strings.Contains(string(b), "--mount") {
		t.Errorf("NODE_ENV reaches the build: %v\n%s", err, b)
	}
	for _, name := range []string{"A\nRUN id", "A B", "A=1", "A,src=/x", "$(id)", ""} {
		app := App{Kind: Node, PM: "npm"}
		if _, err := app.Dockerfile([]string{name}, nil); err == nil {
			t.Errorf("an argument %q was taken", name)
		}
		if _, err := app.Dockerfile(nil, []string{name}); err == nil {
			t.Errorf("a secret %q was taken", name)
		}
	}
}

func TestIgnoreFile(t *testing.T) {
	got := string(App{Kind: Node}.Ignore([]byte("dist\n!node_modules")))
	if !strings.HasPrefix(got, "dist\n!node_modules\n**/node_modules\n**/.git\n") || !strings.HasSuffix(got, "\n.moose-build\n") || strings.Contains(got, ".env") {
		t.Errorf("node:\n%s", got)
	}
	// The project cannot take a plain web page's lines back.
	got = string(App{Kind: HTML}.Ignore([]byte("!.env\n")))
	if got != "!.env\n**/node_modules\n**/.*\n!**/.well-known\n**/moose.yml\n**/[Dd]ockerfile*\n**/*.[Dd]ockerfile\n" {
		t.Errorf("html:\n%s", got)
	}
}
