// Package inference is the box side of the hosted box's AI service: the box
// registers a signing key once, asks for one key per app that uses moose's AI,
// revokes it when the app goes, and tells the user in plain words when the
// service says no.
//
// Everything on the wire here is a CONTRACT WITH THE INFERENCE SERVICE: the
// paths, the header names, the signed string, the JSON names and the error
// codes. encoding/json drops a field the box does not model, and a changed
// header or signed line makes every request fail as bad_signature, so a change
// to any of them is a change on both sides, never a refactor. The signed string
// has a test vector (inference_test.go) so a drift shows up here first.
package inference

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// The paths, on the box's cloud origin (the origin of its update target).
const (
	RegisterPath = "/api/box/register"
	KeysPath     = "/api/inference/keys"
	// SubscriptionPath is the signed read of what the box is paying for
	// (subscription.go).
	SubscriptionPath = "/api/box/subscription"
)

// The headers of a signed request.
const (
	HeaderBox       = "X-Moose-Box"
	HeaderTimestamp = "X-Moose-Timestamp"
	HeaderNonce     = "X-Moose-Nonce"
	HeaderSignature = "X-Moose-Signature"
)

// signedVersion is the first line of the signed string. A change to how a
// request is signed is a new version, never an edit of this one.
const signedVersion = "moose-box-v1"

// SignedString is what the box signs: seven lines joined by "\n", with no
// trailing newline. They are the version, the method, the path with its query
// exactly as sent, the SHA-256 of the body in lowercase hex (of the empty
// string for no body), the timestamp and the nonce as they appear in the
// headers, and the box id.
func SignedString(method, pathAndQuery string, body []byte, timestamp, nonce, boxID string) []byte {
	sum := sha256.Sum256(body)
	return []byte(strings.Join([]string{signedVersion, method, pathAndQuery, hex.EncodeToString(sum[:]), timestamp, nonce, boxID}, "\n"))
}

// registerRequest is the body of POST /api/box/register. The public key is the
// standard base64 of the 32-byte Ed25519 public key.
type registerRequest struct {
	BoxID     string      `json:"box_id"`
	PublicKey string      `json:"public_key"`
	AcmeDNS   credentials `json:"acme_dns"`
}

// credentials are the box's acme-dns username and password from its seed. They
// prove the box at registration only and are never logged.
type credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// mintRequest is the body of POST /api/inference/keys.
type mintRequest struct {
	InstanceID string `json:"instance_id"`
}

// mintResponse is the 201 answer of POST /api/inference/keys. The key is in this
// answer only. BaseURL and Models come from the service, so the box hardcodes
// neither: Models maps a job ("chat") to the tier the box asks for.
type mintResponse struct {
	KeyID   string            `json:"key_id"`
	Key     string            `json:"key"`
	BaseURL string            `json:"base_url"`
	Models  map[string]string `json:"models"`
}

// errorBody is the body of every error the service answers: words for a person
// and a stable code the box acts on.
type errorBody struct {
	Error string `json:"error"`
	Code  string `json:"code"`
}
