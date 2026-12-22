# App hosting: the app domain, integrations and the build sandbox

- **Status:** done
- **Date:** 2026-12-17
- **Specs touched:** `docs/specs/APP_HOSTING.md`, `docs/specs/DECISIONS.md`, `docs/specs/NEXT.md`

Docs only, for #688. Follows [app-hosting-spec.md](app-hosting-spec.md), and makes the two decisions it left open, plus the security design of the build sandbox.

## What was done

- **The app domain.** User apps get their own domain on the Public Suffix List, with a second wildcard cert per box through acme-dns. Public stays off for built apps until it is live. Only me does not wait (`APP_HOSTING.md` # Public URLs and the app domain).
- **Integrations go through moose.** The control plane brokers one moose-registered app per provider. For GitHub it holds the App's key, gives a box short-lived installation tokens and passes webhooks on to boxes. The device-flow option is gone (`APP_HOSTING.md` # Private repos).
- **The build sandbox.** Why rootless BuildKit, and the options turned down. A fresh builder per build. The kernel risk and its four layers: a tight seccomp and AppArmor profile, `io_uring` off, fast kernel fixes, and gVisor for the builder only if the spike allows. The builder network's egress rules, caps and connection record. The brain tags the loaded image by its ID and ignores the names in the tar (`APP_HOSTING.md` # The build sandbox).
- **Abuse.** The takedown channel is named as open, and the egress limits apply to app networks too before public hosting ships (`APP_HOSTING.md` # Abuse).
- **`DECISIONS.md` 2026-12-17** records all of the above.
- **`NEXT.md` # App hosting from a repo** now holds what still blocks slice 1: the spike, the order of the first slices (a static-folder slice with no build is an option), the domain's name, and the list of points the build must define.

## Known gaps & deviations

- Nothing is built. The sandbox design is not tested on the cloud image yet; the spike does that.
- The domain, the GitHub App, token issuing and webhook forwarding are control-plane work, outside this repo.
- Private repos wait on `NEXT.md` # Box ↔ cloud API authentication (hosted).

## What's next

1. The spike on the build sandbox, on the cloud image.
2. Decide the order of the first slices, then file the slice issues from #688.
