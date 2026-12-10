# Hosted: a shared IPv4 ingress in front of the box

- **Status:** done
- **Date:** 2026-12-10
- **Specs touched:** `ENVIRONMENT.md`, `BRAIN_HOST_PROTOCOL.md`, `CONTROL_PLANE.md`, `DECISIONS.md`, `NEXT.md`

Closes #685. `ENVIRONMENT.md` # Deferred listed "a central shared ingress with no per-VM public IP". The host side now runs: several hosted boxes share one host's IPv4, and a proxy on the host sends web traffic to each box with a PROXY protocol header from the box's default gateway. This is the box side. It has to ship before boxes' public names move to the shared address; until then nothing reaches a box through the proxy.

## What was done

- **Caddy takes a PROXY header from the gateway only** (`caddy.Client.EnsureProxyProtocol`). It writes a `proxy_protocol` listener wrapper on the moose server, before `tls`, with `allow: ["<gateway>/32"]` and `fallback_policy: "skip"`. The wrapper covers `:80` and `:443`. It replaces the wrappers in place: `PATCH`, or `PUT` when Caddy has none. A `POST` would append to the array, and that was seen against a real Caddy.
- **host-agent reports the gateway** over a new read, `GET /v1/network/gateway` (`protocol.NetworkGatewayPath`). The new package `internal/hostagent/defaultgw` reads the IPv4 default route from `/proc/net/route`, the lowest metric one. Only the hosted build wires it. It answers 200 always, with an empty address when it does not know.
- **The brain keeps Caddy in step** (`cmd/brain/ingressgw.go`, hosted only). It asks host-agent at startup, on every health tick and when it writes Caddy's config again after a recreate (#613). It writes the wrapper when the gateway differs from what Caddy holds. An unknown gateway changes nothing and never holds back the restore's mark. A failed write is tried again on the next tick.
- **The IPv6 settings are pinned** in the hosted image's `20-dhcp.network`: `IPv6AcceptRA=yes`, `IPv6PrivacyExtensions=no` and `[IPv6AcceptRA] Token=eui64`.
- **Boot proof** (`dev/cloud/cloud-assertions.sh` # 8a, # 8b, every hosted boot): the lane's QEMU network (`restrict=on`) offers no router, so the box first has no default route, and host-agent then reports no gateway and Caddy has no wrapper; the check adds the default route a real lease would give (via QEMU's `10.0.2.2`, still air-gapped) and the brain must pick it up on its next health tick; host-agent reports it; Caddy holds the wrapper with that address, the header optional and `proxy_protocol` before `tls`; a PROXY header from the box's own NIC address (not the gateway) gets `400` and a plain request is served; the NIC has a global EUI-64 IPv6 address and no temporary or other global address, with Docker running. The harness now gives QEMU's user network a global prefix (`2001:db8:685::/64`) so SLAAC yields a global address.
- **The ACME account question** from the issue is answered in `ENVIRONMENT.md` # Shared ingress: one account per box, registered once and kept in `moose-caddy-data`, shared by both issuers, and registered over IPv4 from the host's shared address. That puts the boxes on one host under Let's Encrypt's limit of 10 new accounts per IPv4 per 3 hours.
- **Tests.** `defaultgw`: the parser on hosted-shaped tables (Docker bridges beside the default route, no default route, metrics, down routes, a bad address) and on this machine's real table. host-agent: the route with and without a reader, and on a read error. hostclient: the call. caddy: the first write (PATCH then PUT), a change (PATCH only), the exact wrapper list, a bad gateway writes nothing, a refused write is an error. brain: writes only on change, an unknown gateway or an old host-agent changes nothing, the restore write is forced, a failed write is retried, nil is the appliance.

## How it was checked

Against `caddy:2.10.0-alpine` at the hosted build's pinned digest, on a Docker network, with the wrapper the brain writes and a host matcher so `:443` serves TLS: from the allowed address, no header, a v1 header (curl `--haproxy-protocol`), a v2 header with an IPv4 address and a v2 header with an IPv6 address were all served on both `:80` and `:443`, and the request saw the header's address. From a neighbour container, no header was served at its own address, and a v2 header got `400` on `:80` and a failed handshake on `:443`. The admin API answered a `PATCH` on missing wrappers with `404`, a `PUT` on existing ones with `409`, and a `POST` appended. The boot-proof checks run in `CI / Cloud image`.

## Known gaps & deviations

- **The gateway comes from the kernel's default route, not the lease file.** The issue says to read it from the DHCP lease. networkd installs the lease's router as the default route and replaces it when the lease changes, so this is the same address, read from a stable kernel interface. networkd marks its lease file as private data.
- **The gateway's half of the contract is not in the boot proof.** Nothing inside the box can connect from the gateway, so the boot proof checks the refusal from another address and the config, and the "header used from the gateway" half was checked against the same Caddy by hand (above), and by the issue's author against a box behind the real host proxy.
- **Up to one health tick after a Caddy recreate** Caddy runs without the wrapper. The host still sends the header in that time, and Caddy answers `400`. The same tick that brings back the routes (#613) brings back the wrapper.
- **The first seconds of each boot** every visitor appears as the gateway, until the host's probe gets an answer. That is the host's design.

## What's next

Nothing on the box until the raw-port and Docker Hub mirror items in `NEXT.md` (# Hosted profile, open OS-level questions) are designed.
