# Docs: hosted boxes run on moose's own hosts, not Hetzner Cloud

- **Status:** done
- **Date:** 2026-12-28
- **Specs touched:** `ENVIRONMENT.md`, `BUILD.md`, `UPDATES.md`, `SERVICE_PROVISIONING.md`, `NEXT.md`

Hosted boxes left Hetzner Cloud on 2026-11-24 and now run as VMs on hosts moose runs. Several current docs still described Hetzner as the host. This change corrects them. Hetzner is still the AI provider behind Antler; only the hosting changed.

## What was done

- **The seed's channel.** `AGENTS.md`, `ENVIRONMENT.md`, `UPDATES.md` and `hosted-boot-proof.md` said a real box gets its seed as metadata user-data, and that an SMBIOS credential reaches no real box. A box now gets `moose.seed` as an SMBIOS credential. The metadata channel stays in the image as a fallback. The rule is the same: the seed is the only per-box channel, and it is written once.
- **Ports.** `SERVICE_PROVISIONING.md` said hosted blocks outbound 465. The current hosts block only 25. `ENVIRONMENT.md` now says which inbound ports a host passes on.
- **Firmware, watchdog and disk.** The text no longer names Hetzner servers as today's boxes, and says which measurements were made there.

Dated history (`DECISIONS.md`, older progress entries) is unchanged.

## What's next

- Measure a send over port 465 from a hosted box, then correct the two hints that say it is blocked (`internal/api/mail.go`, `web-ui/src/mailProviderForm.ts`).

## Known gaps

- The hardware watchdog reset was measured on Hetzner Cloud VMs only, not on the current hosts.
