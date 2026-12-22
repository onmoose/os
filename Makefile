# moose dev orchestration. The fast inner loop runs everything natively on the
# host (no VM): host-agent + brain as Go processes, Caddy as a container, the
# UI on Vite. The VM is the outer loop for host-integrated parts (boot, LUKS,
# systemd) and is not wired here yet.

GO ?= $(shell command -v go || echo $(HOME)/.local/go/bin/go)
# gofmt from the same toolchain as $(GO), so `make check` matches CI exactly
# regardless of what's on PATH.
GOFMT ?= $(shell $(GO) env GOROOT)/bin/gofmt
DEV_DIR := .dev
# HOSTED=1 runs the dev stack as a hosted box (see `make dev` below). It gets its
# own state dir, because the brain freezes a hosted box's id on first boot and an
# appliance state dir has none. `make dev-login` is always about the hosted box.
ifneq ($(filter dev-login,$(MAKECMDGOALS)),)
HOSTED := 1
endif
ifeq ($(HOSTED),1)
STATE_DIR := $(DEV_DIR)/state-hosted
else
STATE_DIR := $(DEV_DIR)/state
endif
AGENT_SOCK := $(abspath $(DEV_DIR)/agent.sock)

# Build identity (BUILD.md # Versioning): two version lines, one per update
# stream (DECISIONS.md 2026-10-01). VERSION is the moose (OS) release and stamps
# host-agent; CONTROL_PLANE_VERSION is the control-plane release and stamps the
# brain (and labels both control-plane images). Every build also stamps the git
# commit it was cut from, with no "-dev" suffix logic. The commit falls back to
# "unknown" outside a git checkout (e.g. a container build context with no .git)
# rather than failing the build.
MOOSE_VERSION := $(shell cat $(CURDIR)/VERSION)
CONTROL_PLANE_VERSION := $(shell cat $(CURDIR)/CONTROL_PLANE_VERSION)
MOOSE_COMMIT  := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
# The minisign public keys a host-agent build accepts for the appliance release
# manifest (RELEASE_MANIFEST.md # Signing). Comma-separated base64 key lines.
# EMPTY BY DEFAULT, and that is the safe state: a build with no key refuses every
# manifest and does not poll at all, rather than trusting one. There is no
# runtime override on purpose — changing which releases a box accepts should take
# a new, apt-signed binary, not an edit to a unit file.
MOOSE_RELEASE_KEYS ?=
LDFLAGS := -X github.com/onmoose/os/internal/version.Version=$(MOOSE_VERSION) \
           -X github.com/onmoose/os/internal/version.Commit=$(MOOSE_COMMIT) \
           -X github.com/onmoose/os/internal/hostagent/relmanifest.BakedKeys=$(MOOSE_RELEASE_KEYS)
# The brain is on the control-plane line, so it gets its own version stamp. It
# takes no release keys: those are host-agent's.
BRAIN_LDFLAGS := -X github.com/onmoose/os/internal/version.Version=$(CONTROL_PLANE_VERSION) \
           -X github.com/onmoose/os/internal/version.Commit=$(MOOSE_COMMIT)

export MOOSE_AGENT_SOCK := $(AGENT_SOCK)
export MOOSE_STATE_DIR := $(STATE_DIR)
# The brain syncs the catalog from the control plane (MOOSE_CATALOG_URL, default
# the public apex) and holds it in memory; only proxied icons and screenshots are
# cached, here. Point that at a writable dev path so `make dev` (native, non-root)
# can write it; set MOOSE_CATALOG_URL to a local control plane to develop the
# store offline. To boot against a local snapshot instead, see `make dev-app`.
export MOOSE_CATALOG_CACHE_DIR := ./.dev/catalog-cache

.PHONY: dev-hosted-setup dev-login
.PHONY: build host-agent brain host-agent-real host-agent-real-hosted brain-image ui-image control-plane-images control-plane-released control-plane-third-party caddy-acmedns-image build-cloud-image check check-web fmt fmt-check vet test test-nopam test-caddy test-avahi test-netstate test-health test-usermgr test-usermgr-nspawn test-boot-chain-nspawn test-medium-qemu test-cloud-qemu run-agent run-brain net caddy caddy-down ui dev dev-app seed-catalog stop openapi openapi-check clean check-state-owner help

# msteinert/pam v2.1.0 uses RTLD_NEXT, a GNU extension that requires
# _GNU_SOURCE at C compile time. Apply globally; harmless to non-cgo builds.
export CGO_CFLAGS := -D_GNU_SOURCE

help:
	@echo "make build       - compile brain + host-agent"
	@echo "make build-cloud-image - build the self-bootstrapping hosted cloud VM image via mkosi (needs sudo; #203/#242)"
	@echo "make caddy       - start the dev Caddy reverse proxy (container)"
	@echo "make caddy-down  - stop the dev Caddy"
	@echo "make check       - pre-PR gate: gofmt + vet + full test suite (Go). Run before every PR."
	@echo "make check-web   - pre-PR gate for frontend changes: web-ui typecheck + build"
	@echo "make clean       - stop apps, remove dev state"
	@echo "make control-plane-images - build moose-brain + moose-ui images and docker-save the control-plane bundle to .dev/"
	@echo "make control-plane-released - the same bundle with the last released brain + UI, pulled from ghcr by digest"
	@echo "make caddy-acmedns-image  - build the hosted Caddy (stock Caddy + the caddy-dns/acmedns module)"
	@echo "make dev         - all three foreground procs in one terminal (recommended); Go edits rebuild + restart the brain"
	@echo "make dev APP=<id> [APPS=\"<id> ...\"] [STORE=../store] - make dev with the named store apps seeded from a store checkout instead of the live catalog (make dev-app is the same)"
	@echo "make dev HOSTED=1 [APP=<id>] [BOX=devbox] - make dev as a hosted box at http://<box>.onmoose.io (needs /etc/hosts lines; it prints them)"
	@echo "                  with $(HOSTED_CLOUD) present it also registers with a local control plane and checks moose AI at startup"
	@echo "make dev-login   - print a fresh one-time sign-in URL for the hosted dev box"
	@echo "make seed-catalog APPS=\"<id> <id> ...\" [HOMEFILE=<path/to/home.yml>] - seed several store apps (+ optionally the curated landing) into a local snapshot file, without starting dev"
	@echo "make fmt         - rewrite Go sources into gofmt-canonical form (autofix)"
	@echo "make host-agent-real-hosted - build the slim hosted-cloud host-agent (-tags hosted; #204/C1c)"
	@echo "make net         - create the moose-ingress docker network"
	@echo "make openapi     - regenerate api/openapi.{json,yaml} from the brain (no server)"
	@echo "make run-agent   - run the fake host-agent (foreground)"
	@echo "make run-brain   - run the brain (foreground)"
	@echo "make stop        - stop the native dev stack (brain/host-agent/vite)"
	@echo "make test        - run the full Go test suite (needs libpam0g-dev)"
	@echo "make test-avahi  - Avahi DBus publisher integration test (needs avahi-daemon)"
	@echo "make test-boot-chain-nspawn - boot dist/systemd units in nspawn + assert shape (needs sudo)"
	@echo "make test-caddy  - end-to-end Caddy routing test (requires make dev)"
	@echo "make test-cloud-qemu - QEMU boot of the hosted cloud image; control plane up (needs sudo; no swtpm/LUKS)"
	@echo "make test-health - end-to-end storage-health pipeline (self-contained, ~3s)"
	@echo "make test-medium-qemu - QEMU+swtpm boot with real kernel + TPM (needs sudo; first run ~5 min)"
	@echo "make test-netstate - NetworkManager LAN-interface integration test"
	@echo "make test-nopam  - full test suite minus pamverifier (no libpam0g-dev needed)"
	@echo "make test-usermgr - LinuxUserManager integration test (needs sudo; nspawn lane recommended instead)"
	@echo "make test-usermgr-nspawn - run usermgrtest in systemd-nspawn (needs sudo)"
	@echo "make ui          - run the Vite dev server (web-ui/)"
	@echo ""
	@echo "One-terminal: make dev   (Caddy started detached; Ctrl-C stops the rest)"
	@echo "Four terminals: make caddy ; make run-agent ; make run-brain ; make ui"

# ---- Quality gate -------------------------------------------------------
# `make check` is the pre-PR gate. It mirrors CI's Go job and the
# definition-of-done in docs/dev/contributing.md: gofmt-clean, vet-clean, and
# the full test suite green. Cheapest checks run first so it fails fast.
# Frontend changes additionally need `make check-web`. The full test suite
# needs libpam0g-dev (see docs/dev/running-locally.md); use the individual
# targets if you don't have the headers.
check: fmt-check vet openapi-check test

# Web typecheck + production build (mirrors CI's web job). Needs node/npm.
# Regenerates the OpenAPI TS client from the committed spec and fails if the
# checked-in copy (web-ui/src/generated/openapi.ts) is stale — keeps the
# generated client honest the way openapi-check keeps the spec honest.
check-web:
	cd web-ui && npm ci && npm run gen:api
	@git diff --quiet web-ui/src/generated/openapi.ts || { \
	  echo "web-ui/src/generated/openapi.ts is stale — regenerate with: (cd web-ui && npm run gen:api)"; exit 1; }
	cd web-ui && npm run build

# Rewrite Go sources into gofmt-canonical form (autofix).
fmt:
	$(GOFMT) -w $$(git ls-files '*.go')

# Fail (listing offenders) if any Go source isn't gofmt-clean. Pure check —
# never mutates the tree; run `make fmt` to fix.
fmt-check:
	@out=$$($(GOFMT) -l $$(git ls-files '*.go')); \
	  if [ -n "$$out" ]; then \
	    echo "These files are not gofmt-clean:"; echo "$$out"; \
	    echo "Fix with: make fmt"; exit 1; \
	  fi

# `go vet ./...` does NOT compile a test file behind a build tag — it is excluded
# from the build, so a signature change can leave it uncompilable and the gate
# stays green. That is not hypothetical: the #434 lifecycle.Install signature
# change left dockerlive_test.go broken through a full green `make check`, and a
# PR reviewer caught it. Vet the tagged variants too. These need no hardware and
# run no test — vet only type-checks — so they are cheap and belong in the gate;
# actually RUNNING them still needs the real system each tag names (TESTING.md).
VET_TAGS := dockerlive usermgrtest avahitest nmtest pamtest

# The packages the gate covers: every directory holding a TRACKED .go file.
#
# Not `./...`, which walks the working tree and therefore also walks whatever a
# local build left behind. `dev/cloud/mkosi.tools/` is the real case — it is
# gitignored, it holds vendored third-party sample code, and `go vet ./...`
# reports that code and fails. CI never sees it (it is not in the repo), so the
# local gate went red for something CI is structurally incapable of catching,
# which is the fastest way to teach people to ignore a gate.
#
# `git ls-files` is the same idiom `fmt-check` already uses for exactly this
# reason. It also keeps covering any package added later, which a hardcoded
# list of top-level directories would not.
GOPKGS = $(shell git ls-files '*.go' | xargs -n1 dirname | sort -u | sed 's|^|./|')

# An empty GOPKGS would make `go test` fall back to testing the CURRENT
# directory and exit 0 — a gate that passes having covered nothing. That is the
# #375 failure exactly (a guard pointed at a path it never matched, green
# forever), so it fails loudly instead. It can only happen outside a git
# checkout, e.g. an unpacked tarball.
require-gopkgs:
	@if [ -z "$(GOPKGS)" ]; then \
	  echo "GOPKGS is empty — no tracked .go files found."; \
	  echo "This target derives its package list from git; run it inside a git checkout."; \
	  exit 1; \
	fi

vet: require-gopkgs
	$(GO) vet $(GOPKGS)
	@for tag in $(VET_TAGS); do 	  echo "$(GO) vet -tags $$tag <tracked packages>"; 	  $(GO) vet -tags $$tag $(GOPKGS) || exit 1; 	done

# `build` stays host-agent (fake) + brain, unchanged from before this slice.
# host-agent-real is deliberately NOT folded in: it's Linux + CGO +
# libpam0g-dev always (see its header comment — both its build tags need real
# PAM), so it already doesn't build on macOS/Windows/WSL2-without-headers.
# Making it part of the default `build` would break `make build` on exactly
# the machines the inner loop is supposed to work on with no platform-specific
# setup (AGENTS.md # Developing). It's still stamped — see its own target below
# — for anyone building it directly or via the cloud-image / nspawn lanes.
build: host-agent brain

# The fake host-agent is stamped too — it prints --version like the real
# binaries and its self-reported agent_version (internal/hostagent.AgentVersion)
# derives from the same stamped internal/version.Version, so a dev build's fake
# agent and dev brain agree without a separate hardcoded constant.
host-agent:
	$(GO) build -ldflags "$(LDFLAGS)" -o $(DEV_DIR)/host-agent ./cmd/host-agent

host-agent-real:
	$(GO) build -ldflags "$(LDFLAGS)" -o $(DEV_DIR)/host-agent-real ./cmd/host-agent-real

# Slim hosted-cloud host-agent (ENVIRONMENT.md # How the profile is realized —
# "A build-tagged slim cloud host-agent"; #204/C1c). The same production binary
# with the appliance's LAN/discovery stack — NetworkManager (netstate) + Avahi
# mDNS publish (avahipublisher) + the network watcher — compiled out via
# `-tags hosted`; the kept seams (PAM verify, user mgmt, health/system reporters,
# per-app logs, reboot, brain launch) are identical. Linux + CGO + libpam0g-dev,
# same as host-agent-real. The cloud image build (#203/C1b, #205/C2) consumes it.
host-agent-real-hosted:
	$(GO) build -tags hosted -ldflags "$(LDFLAGS)" -o $(DEV_DIR)/host-agent-real-hosted ./cmd/host-agent-real

brain:
	$(GO) build -ldflags "$(BRAIN_LDFLAGS)" -o $(DEV_DIR)/brain ./cmd/brain

# ---- Control-plane images (M0, #163) -----------------------------------
# Build the two moose OCI images and `docker save` them — together with the two
# third-party control-plane images the brain's compose names — into a tarball
# bundle under .dev/ (BUILD.md # 5 / # 5b; TESTING.md # Full-stack control-plane
# integration). The medium-lane VM bakes this bundle and docker-loads it at
# first boot; it has no network, so the third-party images must be in the bundle
# too. Needs only Docker (the images build hermetically — no host Go/Node).
CP_IMAGE_DIR := $(DEV_DIR)/control-plane
BRAIN_IMAGE  := moose-brain:dev
UI_IMAGE     := moose-ui:dev
CADDY_ACMEDNS_IMAGE := moose-caddy-acmedns:dev
# Every third-party build input — the two images the box ships, the bases all
# four moose/hosted images are built on, and the module compiled into the hosted
# Caddy — lives in one checked-in file, so a shipped box can be traced back to
# the exact bytes it runs (#432; BUILD.md # 5c).
include dev/control-plane/images.lock
# The tag half of a pin. We pull by digest but save under the plain tag, because
# a box loads the tarball and the compose file names the image by tag
# (dev/control-plane/compose.yml) — it never pulls, so the digest cannot be its
# lookup key there.
CADDY_TAG := $(firstword $(subst @, ,$(CADDY_IMAGE)))
PROXY_TAG := $(firstword $(subst @, ,$(PROXY_IMAGE)))

# BuildKit layer cache for the hosted Caddy build only (caddy-acmedns-image,
# #486). Every input of that build is pinned, so its cache hits on every run.
# The brain and UI copy the whole tree and rebuild on each commit, so a cache
# cost them more to upload than it saved; they always build plain. The default
# is a plain `docker build` with no cache. CI sets MOOSE_BUILD_CACHE=gha on a
# run that publishes nothing (ci-cloud-image.yml): the Caddy build then goes
# through the docker-container builder named by MOOSE_BUILD_CACHE_BUILDER and
# reads and writes the GitHub Actions cache. A run that publishes sets it to
# `none`, so what ships is always built fresh, with no cache read. A failed
# cache write never fails the build (ignore-error).
MOOSE_BUILD_CACHE ?= none
MOOSE_BUILD_CACHE_BUILDER ?= moose-cache
ifeq ($(MOOSE_BUILD_CACHE),gha)
docker_build = docker buildx build --builder $(MOOSE_BUILD_CACHE_BUILDER) --load \
	  --cache-from type=gha,scope=$(1) --cache-to type=gha,mode=max,scope=$(1),ignore-error=true
else
docker_build = docker build
endif

brain-image:
	docker build -f cmd/brain/Dockerfile --build-arg MOOSE_COMMIT=$(MOOSE_COMMIT) \
	  --build-arg CONTROL_PLANE_VERSION=$(CONTROL_PLANE_VERSION) \
	  --build-arg BRAIN_BUILDER_IMAGE=$(BRAIN_BUILDER_IMAGE) \
	  --build-arg BRAIN_RUNTIME_IMAGE=$(BRAIN_RUNTIME_IMAGE) \
	  -t $(BRAIN_IMAGE) .

# moose-ui's runtime base is CADDY_IMAGE, the same pin the proxy runs — one Caddy
# for both, not two pins to keep level.
ui-image:
	docker build -f web-ui/Dockerfile \
	  --build-arg MOOSE_COMMIT=$(MOOSE_COMMIT) \
	  --build-arg CONTROL_PLANE_VERSION=$(CONTROL_PLANE_VERSION) \
	  --build-arg UI_BUILDER_IMAGE=$(UI_BUILDER_IMAGE) \
	  --build-arg UI_RUNTIME_IMAGE=$(CADDY_IMAGE) \
	  -t $(UI_IMAGE) web-ui

control-plane-images: brain-image ui-image control-plane-third-party
	@rm -f $(CP_IMAGE_DIR)/control-plane.env
	docker save $(BRAIN_IMAGE) -o $(CP_IMAGE_DIR)/moose-brain.tar
	docker save $(UI_IMAGE)    -o $(CP_IMAGE_DIR)/moose-ui.tar
	./dev/control-plane/bundle-record.sh $(CP_IMAGE_DIR) local $(CONTROL_PLANE_VERSION)
	@echo "saved control-plane image bundle to $(CP_IMAGE_DIR)/"

# The same bundle with the LAST RELEASED brain and UI instead of a build of
# this commit (#566, BUILD.md # Versioning): ghcr.io/onmoose/{brain,ui} at
# v$(CONTROL_PLANE_VERSION), resolved to digests once and pulled by digest, then
# saved under the same local names. An OS-only release bakes this, so the pair
# in the image is a real control-plane release. Needs only Docker and network.
control-plane-released: control-plane-third-party
	./dev/control-plane/pull-released.sh $(CP_IMAGE_DIR) $(CONTROL_PLANE_VERSION)
	@echo "saved control-plane image bundle (released $(CONTROL_PLANE_VERSION)) to $(CP_IMAGE_DIR)/"

# The two third-party images the bundle carries, pulled by digest from the pin
# file and saved under their plain tags. Shared by both bundles above.
control-plane-third-party:
	@mkdir -p $(CP_IMAGE_DIR)
	docker pull $(CADDY_IMAGE)
	docker pull $(PROXY_IMAGE)
	docker tag $(CADDY_IMAGE) $(CADDY_TAG)
	docker tag $(PROXY_IMAGE) $(PROXY_TAG)
	docker save $(CADDY_TAG)   -o $(CP_IMAGE_DIR)/caddy.tar
	docker save $(PROXY_TAG)   -o $(CP_IMAGE_DIR)/docker-socket-proxy.tar

# The hosted profile's Caddy: stock Caddy plus the caddy-dns/acmedns module, for
# the wildcard cert's ACME DNS-01 (ENVIRONMENT.md # Networking & discovery). Both
# halves of the xcaddy build and the plugin module come from the pin file, so the
# Dockerfile carries no unpinned default — build it through this target, not `docker build` by hand.
# dev/cloud/stage-control-plane.sh calls it, then docker-saves the result.
caddy-acmedns-image:
	$(call docker_build,moose-caddy-acmedns) \
	  --build-arg CADDY_ACMEDNS_BUILDER_IMAGE=$(CADDY_ACMEDNS_BUILDER_IMAGE) \
	  --build-arg CADDY_ACMEDNS_BASE_IMAGE=$(CADDY_ACMEDNS_BASE_IMAGE) \
	  --build-arg CADDY_ACMEDNS_MODULE=$(CADDY_ACMEDNS_MODULE) \
	  -t $(CADDY_ACMEDNS_IMAGE) dev/control-plane/caddy-acmedns/

# Run the full suite. Requires libpam0g-dev for the pamverifier package.
# GOTESTFLAGS passes extra flags through to `go test` — CI sets it to -v so
# skipped tests are visible (a skip prints nothing without it, so a test that
# never runs reads exactly like one that passed). See .github/workflows/ci-go.yml.
test: require-gopkgs
	$(GO) test $(GOTESTFLAGS) $(GOPKGS)

# Skip the pamverifier package (no libpam0g-dev required).
test-nopam: require-gopkgs
	$(GO) test $(GOTESTFLAGS) $$($(GO) list $(GOPKGS) | grep -v pamverifier)

# Integration tests for the Avahi DBus publisher. Requires avahi-daemon
# running on the host. No sudo needed (default DBus policy allows it).
test-avahi:
	$(GO) test -tags avahitest ./internal/hostagent/avahipublisher/

# Integration tests for the NetworkManager LAN-interface provider. Requires
# NetworkManager running on the host. No sudo needed (read-only DBus calls).
test-netstate:
	$(GO) test -tags nmtest ./internal/hostagent/netstate/

# Integration tests for LinuxUserManager. Exercises real useradd + chpasswd
# against /etc/passwd and /etc/shadow. MUST run as root and is intended for
# the nspawn lane — do NOT run on a developer laptop. See
# docs/progress/0015-host-agent-set-password.md.
test-usermgr:
	sudo -E $(GO) test -tags usermgrtest ./internal/hostagent/usermgr/

# Run the usermgrtest-tagged tests inside systemd-nspawn (fast lane per
# docs/specs/TESTING.md). Bootstraps a minimal Debian rootfs at
# .dev/nspawn/rootfs on first run (cached after); each test invocation
# runs in an ephemeral overlay. Requires mmdebstrap + systemd-container.
# See docs/progress/0018-nspawn-usermgr-lane.md.
test-usermgr-nspawn:
	sudo -E ./dev/test-nspawn/run-usermgr-tests.sh

# Boot-chain fast-lane test: systemd-nspawn --boot of the dist/systemd
# units, asserting dependency shape, drop-in application, and end-to-end
# storage-verify reporter execution. Reuses the .dev/nspawn/rootfs
# bootstrapped by run-usermgr-tests.sh (bumped to v2 for systemd-sysv).
# See docs/progress/0020-nspawn-boot-chain-lane.md.
test-boot-chain-nspawn:
	sudo -E ./dev/test-nspawn/run-boot-chain-tests.sh

# Medium-lane test: QEMU+swtpm boot of a mkosi-built bookworm image
# with a real kernel, real systemd userspace, and an emulated TPM.
# Proves the scaffolding for the TESTING.md # Medium lane is operational.
# First run builds the image (~3-5 min); subsequent runs ~1-2 min.
# Requires mkosi v22+, swtpm, qemu-system-x86, ovmf — bootstrap.sh
# prints an install pointer if anything is missing.
# See docs/progress/0021-qemu-medium-lane-scaffolding.md.
test-medium-qemu:
	sudo -E ./dev/test-qemu/run-medium-tests.sh

# Cloud-lane boot proof (C2, #205): build the hosted cloud image, convert it to
# the qcow2 cloud artifact, and boot it ONCE in QEMU to prove the control plane
# comes up and serves — no swtpm, no LUKS, no installer ("the disk IS the
# installed system", ENVIRONMENT.md # Provisioning). The in-VM self-check
# (cloud-assertions.sh) asserts the baked images loaded, the four control-plane
# containers run, the dashboard answers through Caddy, and the hosted /setup gate
# returns 503 (no seed). Air-gapped (restrict=on) so a stray pull hard-fails.
# Requires mkosi v22+, qemu-system-x86, ovmf, docker, go, libpam0g-dev —
# bootstrap.sh prints an install pointer if anything is missing.
# NOTE: do not run test-cloud-qemu and build-cloud-image in parallel — both stage
# into dev/cloud/mkosi.extra.wiring/ and will race on the rm -rf at the start.
# See docs/progress/cloud-vm-boot-proof.md.
test-cloud-qemu:
	sudo -E ./dev/cloud/run-cloud-tests.sh

# Build the hosted cloud-VM image (C1b #203; first-boot wiring #242) via mkosi:
# the lean Debian + docker base PLUS the baked first-boot runtime wiring (slim
# host-agent, networkd DHCP config, control-plane image bundle, seed materializer)
# so a provisioned box self-bootstraps instead of booting network-less (#242). Then
# assert it is still lean (no NetworkManager/Avahi/Samba/mergerfs/cryptsetup/tpm2-
# tools — the wiring adds no apt packages) with /etc/moose/profile=hosted. Output: a
# raw GPT disk image under .dev/cloud/; the cloud repo snapshots it as the tenant
# image. Needs root (control-plane image build + mkosi disk ops) + mkosi v22+, go,
# docker, libpam0g-dev; bootstrap.sh prints an install pointer if anything is missing.
# NOTE: do not run build-cloud-image and test-cloud-qemu in parallel — both stage
# into dev/cloud/mkosi.extra.wiring/ and will race on the rm -rf at the start.
# See docs/progress/hosted-cloud-image.md, docs/progress/cloud-image-first-boot-wiring.md.
build-cloud-image:
	sudo -E ./dev/cloud/bootstrap.sh

# End-to-end Caddy routing verification. Assumes `make dev` is running.
# Tests Host-header routing, confirms path-based routing does NOT work,
# and verifies route withdrawal after uninstall.
test-caddy:
	./dev/test-caddy-routing.sh

# Self-contained end-to-end test of the storage-health pipeline
# (docs/progress/0019). Builds the three binaries, spins up the fake
# host-agent + brain in a tempdir, exercises six cases through the real
# wire format, and tears down. ~3 seconds. No daemons required.
test-health:
	./dev/test-health.sh

net:
	@docker network inspect moose-ingress >/dev/null 2>&1 || docker network create moose-ingress

caddy: net
	docker compose -f dev/docker-compose.yml up -d

caddy-down:
	docker compose -f dev/docker-compose.yml down

run-agent: host-agent
	@mkdir -p $(DEV_DIR)
	$(DEV_DIR)/host-agent

run-brain: brain net
	@mkdir -p $(STATE_DIR)
	$(DEV_DIR)/brain

# WEB_UI.md specifies pnpm; npm is used here until pnpm is set up on the box.
ui:
	cd web-ui && npm install && npm run dev

# Guard against a root-owned dev state dir. App containers run as root in the
# skeleton and write root-owned files into instances/<id>/; a privileged run or
# a half-finished manual `rm` (which can't remove that root-owned data) can leave
# instances/ itself root-owned. The brain then fails an install mid-transaction
# with a cryptic `mkdir … permission denied` (after a SQLite row already exists).
# Catch it up front with an actionable message. The supported reset is `make
# clean` (reclaims root-owned data via a throwaway root container), never a hand `rm`.
check-state-owner:
	@if [ -d "$(STATE_DIR)/instances" ] && [ "$$(stat -c %u "$(STATE_DIR)/instances")" != "$$(id -u)" ]; then \
	  echo "error: $(STATE_DIR)/instances is owned by uid $$(stat -c %u "$(STATE_DIR)/instances"), not you (uid $$(id -u))."; \
	  echo "       App installs will fail with 'mkdir … permission denied'."; \
	  echo "       Reset with:  make clean      (or: sudo chown -R $$(id -un) $(STATE_DIR))"; \
	  exit 1; \
	fi

# One-terminal dev loop. Pure bash: backgrounds the three foreground procs,
# prefixes their output with [agent]/[brain]/[ui], and the trap kills the
# whole process group on Ctrl-C. Caddy is started detached because it's
# already a long-running container — no point supervising it here.
dev: check-state-owner build caddy
	@mkdir -p $(STATE_DIR)
	@cd web-ui && [ -d node_modules ] || npm install
	@trap 'kill 0' INT TERM EXIT; \
	  if [ "$(HOSTED)" = 1 ]; then \
	    gw=host.docker.internal; \
	    [ "$$(uname)" != Linux ] || gw=$$(docker network inspect moose-ingress -f '{{range .IPAM.Config}}{{.Gateway}}{{end}}'); \
	    export MOOSE_DASHBOARD_BRAIN_UPSTREAM=$$gw:8080 MOOSE_DASHBOARD_UI_UPSTREAM=$$gw:5173; \
	  fi; \
	  (GO="$(GO)" DEV_DIR="$(DEV_DIR)" LDFLAGS="$(LDFLAGS)" BRAIN_LDFLAGS="$(BRAIN_LDFLAGS)" ./dev/dev-go.sh) & \
	  if [ "$(HOSTED)" = 1 ] && [ -f "$(HOSTED_CLOUD)" ]; then \
	    ( $(GO) run ./dev/cloud/devhosted check -db $(STATE_DIR)/moose.db -seed $(HOSTED_DIR)/seed.json 2>&1 | sed -u 's/^/[hosted] /'; \
	      $(MAKE) --no-print-directory dev-login HOSTED=1 2>&1 | sed -u 's/^/[hosted] sign in: /' ) & \
	  fi; \
	  (cd web-ui && npm run dev 2>&1 | sed -u 's/^/[ui]    /') & \
	  wait

# ---- Curate one or more store apps (+ optionally the landing) against the
# brain -------------------------------------------------------------------
# Post-catalog-cutover (cloud #62) there is no baked os/catalog/ to boot from —
# the brain is a thin HTTP client of the control plane. `make dev-app APP=<id>`
# restores the inner loop for authoring/curating a store app: it builds a local
# snapshot from a store checkout (STORE/apps/APP) with mkcatalog, then runs the
# normal dev stack with MOOSE_CATALOG_FILE pointing at it. The brain reads that
# file once at boot (internal/catalog/remote.go # loadSnapshotFile) and installs
# the app from it. The file is an input the brain never writes back — a box keeps
# no catalog on disk. A seed inlines each app's manifest and compose, because a
# staged file has no control plane behind it to serve the per-app document routes
# a real box fetches an install payload from (#434). Environment visibility is not
# in the seed either: a real box gets it from the ?env= on its own fetch, so a
# seeded store shows every app it was given.
#
# `make seed-catalog APPS="<id> <id> ..." [HOMEFILE=<path/to/home.yml>]` is the
# multi-app form: it seeds every named package into one snapshot and, when
# HOMEFILE is given, carries that home.yml's spotlight + groups too, so the
# curated landing page (docs/specs/APP_STORE.md # Landing page) is clickable
# locally. mkcatalog fails loudly if home.yml names an app that wasn't also
# passed in APPS — the point of seeding locally is to catch that before a real
# publish does. The store's categories.yml is picked up automatically when the
# checkout has one, so the seeded store renders the authored category labels
# rather than the readable-id fallback. (Named HOMEFILE, not HOME, so it can't
# collide with the shell's own $HOME.) APP=<id> keeps working unchanged — it is
# just the single-app case of the same underlying seed-catalog recipe.
#
# AIPROVIDERS=<path/to/providers.json> carries a JSON list of AI providers, in
# the published ai_providers shape, onto the seed, so the install setup page's
# provider tiles can be tried without a catalog service that serves them.
#
# It uses mkcatalog, NOT cloud's catalog-sync, on purpose: catalog-sync publishes
# only listed:true records, but an app under curation has no verdict yet — you
# boot it to *decide* whether it is full or degraded. mkcatalog reads the
# manifest+compose directly and ignores status.yml, so no provisional listed:true
# is ever needed (and can't be committed by accident).
STORE ?= ../store
# CATALOG_SEED is the local snapshot seed-catalog writes and dev-app boots from
# (MOOSE_CATALOG_FILE). It is dev scaffolding under .dev/, never a box path.
CATALOG_SEED := $(DEV_DIR)/catalog-seed.json

seed-catalog:
	@ids="$(APPS)"; [ -n "$$ids" ] || ids="$(APP)"; \
	  [ -n "$$ids" ] || { echo "usage: make seed-catalog APP=<id> | APPS=\"<id> <id> ...\" [STORE=../store] [HOMEFILE=path/to/home.yml] [AIPROVIDERS=path/to/providers.json]" >&2; exit 2; }; \
	  pkgflags=""; \
	  for id in $$ids; do \
	    [ -d "$(STORE)/apps/$$id" ] || { echo "error: no app package at $(STORE)/apps/$$id" >&2; exit 2; }; \
	    pkgflags="$$pkgflags -pkg $(STORE)/apps/$$id"; \
	  done; \
	  homeflag=""; \
	  [ -z "$(HOMEFILE)" ] || homeflag="-home $(HOMEFILE)"; \
	  catsflag=""; \
	  [ ! -f "$(STORE)/categories.yml" ] || catsflag="-categories $(STORE)/categories.yml"; \
	  aiflag=""; \
	  [ -z "$(AIPROVIDERS)" ] || aiflag="-ai-providers $(AIPROVIDERS)"; \
	  mkdir -p $(DEV_DIR) && \
	  $(GO) run ./dev/mkcatalog $$pkgflags -out $(CATALOG_SEED) $$homeflag $$catsflag $$aiflag && \
	  echo "seeded [$$ids] -> $(CATALOG_SEED)$${homeflag:+, landing from $(HOMEFILE)}$${catsflag:+, category labels from $(STORE)/categories.yml}"

# The inert catalog URL and the seed file are target-specific, exported
# variables, so they are in effect for the `dev` prerequisite's recipe too — the
# brain reads both from the env, and cmd/brain defaults MOOSE_CATALOG_URL to the
# real catalog origin (https://catalog.onmoose.io). Without the override the first
# sync would succeed and replace the seed with the published catalog, silently
# dropping the app(s) under test. Port 1 has nothing listening, so the sync fails
# fast (same inert-URL trick as dev/test-health.sh). seed-catalog runs first and
# aborts the whole target if no app was given, so `dev` never starts against a
# bad seed. Accepts APP or APPS (+ optional HOMEFILE) exactly like seed-catalog.
#
# MOOSE_DEV_ALLOW_HOSTED_ONLY lets this appliance-profile stack install a
# hosted_only app, so a terminal app (docs/specs/TERMINAL_APPS.md) can be
# curated here. Without it the brain refuses the install with a 409. It skips
# only that refusal: personal_only stays enforced, and owner_only means nothing
# off hosted anyway.
#
# `make dev APP=<id>` does the same as `make dev-app APP=<id>`: dev-app is kept
# so the name in older docs and habits still works, and it is the one that
# insists on an app.
ifneq ($(APP)$(APPS),)
dev: export MOOSE_CATALOG_URL := http://127.0.0.1:1
dev: export MOOSE_CATALOG_FILE := $(CATALOG_SEED)
ifneq ($(HOSTED),1)
dev: export MOOSE_DEV_ALLOW_HOSTED_ONLY := 1
endif
dev: seed-catalog
endif
dev-app: seed-catalog dev

# ---- A hosted box in the inner loop (make dev HOSTED=1) ------------------
# The stack runs with the hosted profile and a seed, the way a cloud box boots
# (ENVIRONMENT.md # Provisioning & first-boot). The dashboard is at
# http://<box>.onmoose.io and each app at http://<slug>.<box>.onmoose.io, served
# by the dev Caddy on :80. Sign-in is the portal SSO: dev/cloud/mkassertion
# plays the portal with a key pair kept in $(HOSTED_DIR)/portal.key, the seed
# carries its public key, and `make dev-login` signs a fresh one-time token.
#
# The dev Caddy is a container and the brain and Vite run on this machine, so
# the dashboard route and the per-app forward-auth check dial this machine. On
# Linux that is the moose-ingress gateway address, read when the stack starts:
# traffic to it always leaves Caddy on that network, so one firewall rule on its
# bridge covers it, even after Caddy has joined app networks. Docker Desktop has
# host.docker.internal for this instead. Vite listens on every address so the
# container can reach it. The fake host-agent hands out $(STATE_DIR)/home as every user's
# home, so an app that binds a personal folder never sees your real home.
#
# /etc/hosts has no wildcards, so each name needs its own line. The setup step
# checks them and prints the line to add if one is missing.
#
# A protected change (adding a user, SSH) asks the owner to confirm, and the
# dashboard sends them to the real portal for it, which cannot sign for a dev
# box. Copy the mooseos.com address it opened and run
# `make dev-login CONFIRM='<address>'`: the URL it prints carries that
# address's return path, with its one-time challenge, back to the box. The brain freezes
# the box id on first boot: to use another BOX, run `make clean HOSTED=1` first.
BOX ?= devbox
HOSTED_DIR := $(STATE_DIR)/hosted
#
# A local control plane (docs/dev/running-locally.md, "A local control plane"):
# when $(HOSTED_CLOUD) exists, `make dev HOSTED=1` writes its URL and the box's
# enrollment credentials into the seed, so the brain registers for moose AI the
# way a box does. The seed follows the file on every start, and the brain's note
# that it registered is cleared, so either side can restart in any order. The dev
# Caddy never orders a certificate, and the fake host-agent never asks the URL
# for an update. The file has the seed's field names: {"box_id", "update_target_url",
# "enrollment": {"subdomain", "username", "password"}}, mode 0600.
HOSTED_CLOUD ?= $(DEV_DIR)/hosted-cloud.json

ifeq ($(HOSTED),1)
export MOOSE_PROFILE_PATH := $(abspath $(HOSTED_DIR))/profile
export MOOSE_SEED_PATH := $(abspath $(HOSTED_DIR))/seed.json
export MOOSE_DEV_HOME := $(abspath $(STATE_DIR))/home
export MOOSE_UI_HOST := 0.0.0.0
export MOOSE_DEV_PLAIN_HTTP := 1
ifneq ($(wildcard $(HOSTED_CLOUD)),)
# moose is not in the published catalog's provider list yet: put a dev entry in front of it.
export MOOSE_DEV_AI_PROVIDERS ?= $(abspath dev/moose-ai-provider.json)
endif
dev: dev-hosted-setup
endif

dev-hosted-setup:
	@mkdir -p $(HOSTED_DIR) $(STATE_DIR)/home
	@[ -f $(HOSTED_DIR)/profile ] || printf 'hosted\n' > $(HOSTED_DIR)/profile
	@if [ -f $(HOSTED_DIR)/seed.json ]; then \
	  box=$$(sed -n 's/.*"box_id":"\([^"]*\)".*/\1/p' $(HOSTED_DIR)/seed.json); \
	  [ "$$box" = "$(BOX)" ] || { echo "error: $(STATE_DIR) is box $$box, not $(BOX). Run make clean HOSTED=1 to start a new box." >&2; exit 2; }; \
	fi
	@if [ -f "$(HOSTED_CLOUD)" ]; then \
	  key=$$($(GO) run ./dev/cloud/mkassertion -box $(BOX) -key $(HOSTED_DIR)/portal.key -tokens 0) || exit 1; \
	  $(GO) run ./dev/cloud/devhosted seed -box $(BOX) -verification-key "$$key" -connection "$(HOSTED_CLOUD)" -out $(HOSTED_DIR)/seed.json || exit 1; \
	  $(GO) run ./dev/cloud/devhosted sync-state -db $(STATE_DIR)/moose.db -seed $(HOSTED_DIR)/seed.json || exit 1; \
	elif [ ! -f $(HOSTED_DIR)/seed.json ]; then \
	  key=$$($(GO) run ./dev/cloud/mkassertion -box $(BOX) -key $(HOSTED_DIR)/portal.key -tokens 0) || exit 1; \
	  printf '{"box_id":"%s","assertion_verification_key":"%s"}\n' "$(BOX)" "$$key" > $(HOSTED_DIR)/seed.json; \
	  echo "hosted dev box $(BOX): seed written to $(HOSTED_DIR)/seed.json"; \
	else \
	  key=$$($(GO) run ./dev/cloud/mkassertion -box $(BOX) -key $(HOSTED_DIR)/portal.key -tokens 0) || exit 1; \
	  $(GO) run ./dev/cloud/devhosted plain-seed -box $(BOX) -verification-key "$$key" -out $(HOSTED_DIR)/seed.json || exit 1; \
	  $(GO) run ./dev/cloud/devhosted sync-state -db $(STATE_DIR)/moose.db -seed $(HOSTED_DIR)/seed.json || exit 1; \
	fi
	@box=$$(sed -n 's/.*"box_id":"\([^"]*\)".*/\1/p' $(HOSTED_DIR)/seed.json); \
	  [ "$$box" = "$(BOX)" ] || { echo "error: $(STATE_DIR) is box $$box, not $(BOX). Run make clean HOSTED=1 to start a new box." >&2; exit 2; }; \
	  missing=""; \
	  for h in $$box.onmoose.io $(foreach a,$(APP) $(APPS),$(a).$$box.onmoose.io); do \
	    if command -v getent >/dev/null; then ent=$$(getent hosts $$h); else ent=$$(grep -Ew "^[^#]*[[:space:]]$$h" /etc/hosts); fi; \
	    printf '%s\n' "$$ent" | grep -Eq '^(127\.0\.0\.1|::1)[[:space:]]' || missing="$$missing $$h"; \
	  done; \
	  if [ -n "$$missing" ]; then \
	    echo "error: these names do not point at this machine:$$missing" >&2; \
	    echo "       Add them once with:" >&2; \
	    echo "       echo '127.0.0.1$$missing' | sudo tee -a /etc/hosts" >&2; \
	    exit 2; \
	  fi; \
	  echo "hosted dev box: dashboard at http://$$box.onmoose.io. Sign in with: make dev-login"

dev-login:
	@[ -f $(HOSTED_DIR)/portal.key ] && [ -f $(HOSTED_DIR)/seed.json ] || { echo "error: no hosted dev box yet. Start one with: make dev HOSTED=1" >&2; exit 2; }
	@box=$$(sed -n 's/.*"box_id":"\([^"]*\)".*/\1/p' $(HOSTED_DIR)/seed.json); \
	  tok=$$($(GO) run ./dev/cloud/mkassertion -box "$$box" -key $(HOSTED_DIR)/portal.key -tokens 1 | sed -n 2p) || exit 1; \
	  ret=""; \
	  if [ -n '$(CONFIRM)' ]; then \
	    ret=$$(printf '%s\n' '$(CONFIRM)' | sed -n 's/.*[?&]return=\([^&]*\).*/\1/p'); \
	    [ -n "$$ret" ] || { echo "error: CONFIRM has no return= value. Paste the whole mooseos.com address the dashboard opened." >&2; exit 2; }; \
	    ret="&return=$$ret"; \
	  fi; \
	  echo "http://$$box.onmoose.io/_moose/sso?token=$$tok$$ret"

# Regenerate the committed OpenAPI spec (api/openapi.{json,yaml}) from the huma
# handler registrations — no running brain, no port (BRAIN_UI_PROTOCOL.md
# # Codegen). The spec is the substrate for the web-ui's generated TS client
# (web-ui `npm run gen:api`) and the freshness gate below.
openapi:
	@go run ./cmd/openapi-gen -o api && echo "wrote api/openapi.json, api/openapi.yaml"

# Fail if the committed spec is stale (re-emit to a scratch dir and diff). Pure
# check — never mutates the tree; run `make openapi` to refresh. Mirrors the
# fmt-check pattern; wired into `make check` and CI so a brain DTO change that
# isn't regenerated can't merge silently.
openapi-check:
	@tmp=$$(mktemp -d); \
	  go run ./cmd/openapi-gen -o $$tmp || { rm -rf $$tmp; exit 1; }; \
	  if ! diff -q api/openapi.json $$tmp/openapi.json >/dev/null || ! diff -q api/openapi.yaml $$tmp/openapi.yaml >/dev/null; then \
	    echo "api/openapi.{json,yaml} is stale — regenerate with: make openapi"; \
	    diff -u api/openapi.json $$tmp/openapi.json || true; \
	    rm -rf $$tmp; exit 1; \
	  fi; \
	  rm -rf $$tmp; echo "openapi spec is fresh"

# Stop the native dev stack (`make dev` runs brain/host-agent/vite outside
# Docker). Without this, `clean` leaves the brain running with the deleted
# moose.db still open (deleted-but-open inode), so it keeps serving the old
# state and the wiped DB silently comes back — `clean` looks like a no-op.
# Best-effort: pkill exits non-zero when nothing matches, hence the `-` prefix.
# The supervisor is matched by its MOOSE_DEV_AVAHI env prefix; the binaries by
# their $(DEV_DIR) path; vite by this repo's absolute path so we don't reap an
# unrelated Vite on the box.
stop:
	-@pkill -f 'MOOSE_DEV_AVAHI=1' 2>/dev/null
	-@pkill -f '$(DEV_DIR)/brain' 2>/dev/null
	-@pkill -f '$(DEV_DIR)/host-agent' 2>/dev/null
	-@pkill -f '$(CURDIR)/web-ui/node_modules/.bin/vite' 2>/dev/null
	@echo "stopped native dev stack (brain/host-agent/vite)"

# clean = back to a blank slate: stop the native stack (stop) and the Caddy
# container (caddy-down), remove app containers/networks, then wipe dev state.
# stop must run before the rm or the live brain keeps the DB inode alive.
clean: stop caddy-down
	-@docker ps -aq --filter "label=com.docker.compose.project" --filter "name=moose-" | xargs -r docker rm -f
	-@docker network ls -q --filter "name=moose-app-" | xargs -r docker network rm
	@# App containers (Postgres et al.) write their data as root inside bind
	@# mounts, so instances/<id>/data is root-owned on the host — same as prod,
	@# where the privileged uninstall path removes it. A plain `rm` as the dev
	@# user can't, so reclaim it via a throwaway root container first. No sudo.
	-@docker run --rm -v $(abspath $(STATE_DIR)):/state alpine:3 rm -rf /state 2>/dev/null || true
	rm -rf $(STATE_DIR) $(DEV_DIR)/next
