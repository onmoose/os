package profile

// NetworkApex is the moose-owned public apex every hosted box lives under
// (MOOSE_NETWORK.md; ENVIRONMENT.md # Networking & discovery). A hosted box
// serves the dashboard at "<box-id>.onmoose.io" and every app at
// "<slug>.<box-id>.onmoose.io", all under the box's "*.<box-id>.onmoose.io"
// wildcard cert. The box-id is one DNS label, used as given: "andrei" gives
// "andrei.onmoose.io", and an older dashed id such as "cindy-fox" works the
// same way.
const NetworkApex = "onmoose.io"

// HostedAppHost returns the public host an app is served at on a hosted box:
// "<slug>.<box-id>.onmoose.io". This is the Caddy route's Host match and the
// host portion of the user-facing URL. It is the appliance secure-URL shape
// (MOOSE_NETWORK.md) made the sole scheme — there is no ".local" fallback on
// hosted (no LAN to multicast on). Callers gate on profile == Hosted and a
// non-empty box-id; on appliance the existing ".local"/mDNS path is unchanged.
func HostedAppHost(boxID, slug string) string {
	return slug + "." + boxID + "." + NetworkApex
}

// HostedAppURL returns the user-facing app URL on a hosted box — HTTPS at
// HostedAppHost, since the box always holds a real Let's Encrypt wildcard cert
// (always-on, no toggle: ENVIRONMENT.md # Networking & discovery).
func HostedAppURL(boxID, slug string) string {
	return AppURL(HostedAppHost(boxID, slug))
}

// AppURL is the user-facing URL of an app's public host.
func AppURL(host string) string { return hostedScheme + "://" + host }

// AppDomain is the domain of the apps users build themselves (#727,
// APP_HOSTING.md # The app domain setting), apart from the domain of the box.
// It is empty until the domain is bought, and while it is empty app hosting is
// off on every box.
const AppDomain = ""

// BuiltAppHost is the public host of an app the box built from its owner's
// files, on the app domain: "<slug>.<box-id>.<domain>".
func BuiltAppHost(domain, boxID, slug string) string {
	return slug + "." + boxID + "." + domain
}

// hostedScheme is the scheme of every hosted URL the box hands out. It is
// "https" on every real box. UseHTTPForDev changes it, for make dev HOSTED=1.
var hostedScheme = "https"

// UseHTTPForDev makes the hosted URLs plain "http". The dev stack runs the
// hosted profile behind a dev Caddy that listens on :80 only and holds no
// cert, so an https link there is refused. cmd/brain calls it once at startup
// when MOOSE_DEV_PLAIN_HTTP is set; nothing on a box sets it.
func UseHTTPForDev() { hostedScheme = "http" }

// HostedDashboardHost returns the host the dashboard is served at on a hosted
// box: "<box-id>.onmoose.io" — the apex of the box's wildcard, the bare
// box-id with no app-slug label.
func HostedDashboardHost(boxID string) string {
	return boxID + "." + NetworkApex
}

// HostedLoginURL returns the box login URL on a hosted box: the dashboard root.
// The forward-auth gate redirects a request with no valid session here, so the
// route builder and the app health probe (which must tell that redirect apart
// from the app's own answer) share this one string.
func HostedLoginURL(boxID string) string {
	return hostedScheme + "://" + HostedDashboardHost(boxID) + "/"
}

// CertSubjects returns the names the box's Let's Encrypt certs must cover: the
// apex "<box-id>.onmoose.io" (the dashboard host) and the wildcard
// "*.<box-id>.onmoose.io" (every per-app host). The apex is deliberately
// listed separately — a "*.<box-id>" wildcard covers "<slug>.<box-id>" but not
// the bare "<box-id>" parent, so the dashboard would be uncovered without it.
// These are two certs, obtained by different paths: caddy.EnsureWildcardTLS
// drives the wildcard through acme-dns DNS-01 (the only challenge a wildcard can
// use), while the apex — a real, publicly-reachable host on :443 — is obtained by
// Caddy's default issuer over tls-alpn-01/http-01 as soon as the dashboard route
// names it, so only the wildcard ever touches acme-dns (ENVIRONMENT.md
// # Networking & discovery).
func CertSubjects(boxID string) []string {
	return []string{
		HostedDashboardHost(boxID),
		"*." + boxID + "." + NetworkApex,
	}
}

// ForwardAuthVerifyPath is the brain's internal endpoint the box Caddy's per-app
// forward_auth handler calls on every request to a restricted app: #305 serves it
// (internal/api), #306 wires Caddy to it (internal/lifecycle builds the route).
// One canonical string so the API route registration and the lifecycle route
// builder — which live in packages that can't import each other — can't drift.
const ForwardAuthVerifyPath = "/_moose/forward-auth/verify"
