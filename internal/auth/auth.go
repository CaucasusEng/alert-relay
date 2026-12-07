// Package auth verifies ingest credentials. It is pure: no I/O, no logging of secrets.
package auth

import (
	"net/http"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/secrets"
)

// Reason is a low-cardinality failure label (also a metric label value).
type Reason string

// The authentication failure reasons.
const (
	ReasonMissing          Reason = "missing"           // credential header absent
	ReasonMalformed        Reason = "malformed"         // header present but unparsable
	ReasonInvalid          Reason = "invalid"           // wrong secret or username
	ReasonBadSignature     Reason = "bad_signature"     // HMAC mismatch
	ReasonExpiredTimestamp Reason = "expired_timestamp" // HMAC timestamp outside the replay window
)

// Error is returned by Verify. Its message is generic by design; Reason is
// for metrics and the (secret-free) server log only, never for the response.
type Error struct{ Reason Reason }

func (e *Error) Error() string { return "unauthorized" }

// NeedsBody reports whether Verify must be given the raw body (HMAC mode).
// The ingest handler verifies header-credential modes before reading the body.
func NeedsBody(a domain.EndpointAuth) bool {
	return a.Mode == domain.AuthHMAC
}

// Verify checks the request against every valid secret (primary and, during
// rotation, previous) in constant time. It evaluates all secrets (no early
// exit) so timing does not reveal which one matched. For HMAC with a timestamp
// header it enforces |now - ts| <= a.ReplayWindow. body must be the exact raw
// bytes received (nil for non-HMAC modes).
func Verify(a domain.EndpointAuth, h http.Header, body []byte, valid []secrets.Secret, now time.Time) error {
	var reason Reason
	switch a.Mode {
	case domain.AuthBasic:
		reason = verifyBasic(a, h, valid)
	case domain.AuthBearer:
		reason = verifyBearer(h, valid)
	case domain.AuthHeader:
		reason = verifyHeader(a, h, valid)
	case domain.AuthHMAC:
		reason = verifyHMAC(a, h, body, valid, now)
	default:
		// An endpoint with an unknown or empty mode never authenticates anyone.
		reason = ReasonInvalid
	}
	if reason != "" {
		return &Error{Reason: reason}
	}
	return nil
}
