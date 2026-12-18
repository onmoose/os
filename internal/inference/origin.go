package inference

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// DefaultOrigin is the cloud origin of a box whose seed and environment name
// none. It is the origin of host-agent's default update-target URL
// (internal/hostagent/updatetarget.DefaultURL), and a test keeps the two equal.
// The brain does not import host-agent code, so it holds its own copy.
const DefaultOrigin = "https://api.onmoose.io"

// ResolveOrigin is the origin the box asks for its AI keys: the origin of its
// update target, so a box built for one deployment never asks another. The
// target is chosen the way host-agent chooses it: the seed's update_target_url,
// then MOOSE_UPDATE_TARGET_URL, then the default. Each is a full URL; only its
// scheme, host and port are kept. A target that is not an http or https URL with
// a host is an error, never a fallback: a box pointed somewhere on purpose must
// not quietly ask the default.
func ResolveOrigin(seedTarget, envTarget string) (string, error) {
	raw := strings.TrimSpace(seedTarget)
	if raw == "" {
		raw = strings.TrimSpace(envTarget)
	}
	if raw == "" {
		return DefaultOrigin, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("the update target is not a URL")
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("the update target must be an http or https URL with a host")
	}
	return u.Scheme + "://" + u.Host, nil
}
