package inference

import (
	"errors"
	"fmt"
	"net/http"
)

// The error codes the box reads. The first group is the service's own answers to
// the box's requests, the second is what the gateway answers an app's key.
const (
	CodeBadRequest         = "bad_request"
	CodeUnavailable        = "unavailable"
	CodeRateLimited        = "rate_limited"
	CodeRegistrationDenied = "registration_refused"
	CodeAlreadyRegistered  = "already_registered"
	CodeNotRegistered      = "not_registered"
	CodeStaleTimestamp     = "stale_timestamp"
	CodeBadSignature       = "bad_signature"
	CodeReplayedNonce      = "replayed_nonce"
	CodeInferenceOff       = "inference_off"
	CodeTooManyKeys        = "too_many_keys"
	CodeKeyNotFound        = "key_not_found"
	CodeInternal           = "internal"

	CodeBillingInactive   = "billing_inactive"
	CodeKeyRevoked        = "key_revoked"
	CodeInvalidAPIKey     = "invalid_api_key"
	CodeInsufficientQuota = "insufficient_quota"
	CodeRateLimitExceeded = "rate_limit_exceeded"
	CodeModelNotFound     = "model_not_found"
	CodeUpstream          = "upstream_unavailable"

	// CodeAntlerRequired is the answer to a key request, or to an app's call,
	// from a box that has no moose AI plan. CodeUsageWindowReached is an app's
	// call refused until a window of use opens again (Refusal carries when).
	CodeAntlerRequired     = "antler_required"
	CodeUsageWindowReached = "usage_window_reached"
)

// Error is a refusal or a failure of one call to the inference service.
type Error struct {
	// Status is the HTTP status, or 0 when the call never got an answer.
	Status int
	// Code is the service's code, empty when the answer had none.
	Code string
	// Cause is the transport error when Status is 0.
	Cause error
}

func (e *Error) Error() string {
	switch {
	case e.Cause != nil:
		return fmt.Sprintf("inference service unreachable: %v", e.Cause)
	case e.Code != "":
		return fmt.Sprintf("inference service answered %d %s", e.Status, e.Code)
	default:
		return fmt.Sprintf("inference service answered %d", e.Status)
	}
}

func (e *Error) Unwrap() error { return e.Cause }

// Retryable is whether asking again later can work without the user doing
// anything: no answer, a server fault, or a rate limit. A refusal that names the
// box or the request is not.
func (e *Error) Retryable() bool {
	return e.Status == 0 || e.Status >= 500 || e.Status == http.StatusTooManyRequests
}

// ErrNotRegistered is returned by a call that needs the box's key to be
// registered when it is not yet. It is not the service's answer.
var ErrNotRegistered = errors.New("the box's key is not registered with the inference service")

// CodeOf is the service's code in err, or "".
func CodeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// Message is the sentence a user reads for a code, in plain words. The wording
// is a placeholder: the owner settles it, and only the codes are the contract.
func Message(code string) string {
	switch code {
	case CodeBillingInactive:
		return "[placeholder] AI is paused because the last payment did not go through. It works again once the payment is made."
	case CodeInsufficientQuota:
		return "[placeholder] The AI allowance for this billing period is used up. It starts again when the plan renews."
	case CodeRateLimitExceeded:
		return "[placeholder] This box sent too many AI requests at once. Wait a moment and try again."
	case CodeAntlerRequired:
		return "[placeholder] This box has no moose AI plan, so moose's AI is not available. The owner can add one on this box's page in the account."
	case CodeUsageWindowReached:
		return "[placeholder] This box has used all the AI it may for now. It opens again later."
	case CodeKeyRevoked, CodeInvalidAPIKey:
		return "[placeholder] This app's AI key stopped working. Pick moose's AI again in the app's settings."
	case CodeModelNotFound:
		return "[placeholder] This app asks for an AI model that moose does not offer."
	case CodeUpstream:
		return "[placeholder] The AI service is not available right now. Try again shortly."
	case CodeInferenceOff:
		return "[placeholder] AI is not available right now."
	case CodeTooManyKeys:
		return "[placeholder] This box already has the most AI keys it may hold. Remove an app that uses moose's AI first."
	case CodeStaleTimestamp:
		return "[placeholder] The clock on this box is wrong, so it cannot ask for an AI key. Fix the time and try again."
	case CodeNotRegistered, CodeRegistrationDenied, CodeBadSignature, CodeReplayedNonce:
		return "[placeholder] This box could not prove who it is to the AI service. Try again in a few minutes."
	case CodeRateLimited, CodeUnavailable, CodeInternal:
		return "[placeholder] The AI service could not answer right now. Try again in a few minutes."
	default:
		return "[placeholder] Something went wrong with the AI service. Try again in a few minutes."
	}
}

// PlainMessage is the sentence for an error from a call: the service's code when
// it gave one, and an unreachable service, or the box not being registered,
// otherwise.
func PlainMessage(err error) string {
	switch {
	case errors.Is(err, ErrCancelled):
		return "[placeholder] moose AI is turned off on this box. An admin can turn it on in Settings."
	case errors.Is(err, ErrNotRegistered):
		return "[placeholder] AI is not ready on this box yet. Try again in a few minutes."
	case CodeOf(err) != "":
		return Message(CodeOf(err))
	default:
		return "[placeholder] The AI service could not be reached. Try again in a few minutes."
	}
}

// plainError is an error whose text is the plain sentence for a user and whose
// cause is still the service's error, so a caller that wants the code reads it
// with CodeOf.
type plainError struct {
	msg string
	err error
}

func (e *plainError) Error() string { return e.msg }
func (e *plainError) Unwrap() error { return e.err }

// Plain wraps err so that its text is PlainMessage(err). It is for an error that
// ends up in a job's message or an API answer, where a user reads it.
func Plain(err error) error {
	if err == nil {
		return nil
	}
	return &plainError{msg: PlainMessage(err), err: err}
}
