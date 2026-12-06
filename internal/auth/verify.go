package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/secrets"
)

const (
	// DefaultSignatureHeader is the header Grafana puts the HMAC signature in.
	DefaultSignatureHeader = "X-Grafana-Alerting-Signature"
	// DefaultReplayWindow is used when an HMAC endpoint with a timestamp header
	// carries no replay window of its own (the handler normally fills it from
	// ingest.replay_window).
	DefaultReplayWindow = 5 * time.Minute

	maxTimestampDigits = 18
)

// single returns the only value of a header. found is false when the header is
// absent (or empty); ambiguous is true when it was sent more than once.
func single(h http.Header, name string) (value string, found, ambiguous bool) {
	vals := h.Values(name)
	switch len(vals) {
	case 0:
		return "", false, false
	case 1:
		return vals[0], vals[0] != "", false
	default:
		return "", true, true
	}
}

// matchAny reports whether presented equals at least one valid secret. Every
// secret is evaluated: both sides are hashed first (equal length inputs, no
// length leak) and the per-secret results are OR-ed without early exit. Empty
// secrets never match.
func matchAny(presented string, valid []secrets.Secret) bool {
	p := sha256.Sum256([]byte(presented))
	ok := 0
	for _, s := range valid {
		v := s.Reveal()
		d := sha256.Sum256([]byte(v))
		eq := subtle.ConstantTimeCompare(p[:], d[:])
		ok |= eq & nonEmpty(len(v))
	}
	return ok == 1
}

// equalString compares two strings in constant time (after hashing). Empty
// expected values never match.
func equalString(presented, expected string) int {
	p := sha256.Sum256([]byte(presented))
	e := sha256.Sum256([]byte(expected))
	return subtle.ConstantTimeCompare(p[:], e[:]) & nonEmpty(len(expected))
}

// nonEmpty returns 1 when n > 0, else 0, without branching on n.
func nonEmpty(n int) int {
	return subtle.ConstantTimeLessOrEq(1, n)
}

// authorization returns the scheme and credential of the Authorization header.
func authorization(h http.Header) (scheme, cred string, reason Reason) {
	v, found, ambiguous := single(h, "Authorization")
	if ambiguous {
		return "", "", ReasonMalformed
	}
	if !found {
		return "", "", ReasonMissing
	}
	scheme, cred, ok := strings.Cut(v, " ")
	cred = strings.TrimLeft(cred, " ")
	if !ok || scheme == "" || cred == "" {
		return "", "", ReasonMalformed
	}
	return scheme, cred, ""
}

func verifyBasic(a domain.EndpointAuth, h http.Header, valid []secrets.Secret) Reason {
	scheme, cred, reason := authorization(h)
	if reason != "" {
		return reason
	}
	if !strings.EqualFold(scheme, "Basic") {
		return ReasonMalformed
	}
	raw, err := base64.StdEncoding.DecodeString(cred)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(cred)
		if err != nil {
			return ReasonMalformed
		}
	}
	user, pass, ok := strings.Cut(string(raw), ":")
	if !ok {
		return ReasonMalformed
	}
	// Both comparisons always run, so a wrong username takes as long as a wrong password.
	userOK := equalString(user, a.Username)
	passOK := 0
	if matchAny(pass, valid) {
		passOK = 1
	}
	if userOK&passOK != 1 {
		return ReasonInvalid
	}
	return ""
}

func verifyBearer(h http.Header, valid []secrets.Secret) Reason {
	scheme, cred, reason := authorization(h)
	if reason != "" {
		return reason
	}
	if !strings.EqualFold(scheme, "Bearer") {
		return ReasonMalformed
	}
	if !matchAny(cred, valid) {
		return ReasonInvalid
	}
	return ""
}

func verifyHeader(a domain.EndpointAuth, h http.Header, valid []secrets.Secret) Reason {
	if a.HeaderName == "" {
		return ReasonInvalid
	}
	v, found, ambiguous := single(h, a.HeaderName)
	if ambiguous {
		return ReasonMalformed
	}
	if !found {
		return ReasonMissing
	}
	if !matchAny(v, valid) {
		return ReasonInvalid
	}
	return ""
}

func verifyHMAC(a domain.EndpointAuth, h http.Header, body []byte, valid []secrets.Secret, now time.Time) Reason {
	sigName := a.SignatureHeader
	if sigName == "" {
		sigName = DefaultSignatureHeader
	}
	sigHex, found, ambiguous := single(h, sigName)
	if ambiguous {
		return ReasonMalformed
	}
	if !found {
		return ReasonMissing
	}
	sig, err := hex.DecodeString(sigHex)
	if err != nil || len(sig) != sha256.Size {
		return ReasonMalformed
	}

	var ts string
	var tsTime time.Time
	if a.TimestampHeader != "" {
		v, tsFound, tsAmbiguous := single(h, a.TimestampHeader)
		if tsAmbiguous {
			return ReasonMalformed
		}
		if !tsFound {
			return ReasonMissing
		}
		secs, ok := parseUnixSeconds(v)
		if !ok {
			return ReasonMalformed
		}
		ts = v
		tsTime = time.Unix(secs, 0)
	}

	match := 0
	for _, s := range valid {
		key := s.Reveal()
		mac := hmac.New(sha256.New, []byte(key))
		if ts != "" {
			mac.Write([]byte(ts))
			mac.Write([]byte{':'})
		}
		mac.Write(body)
		eq := subtle.ConstantTimeCompare(mac.Sum(nil), sig)
		match |= eq & nonEmpty(len(key))
	}
	if match != 1 {
		return ReasonBadSignature
	}

	if ts != "" {
		window := a.ReplayWindow
		if window <= 0 {
			window = DefaultReplayWindow
		}
		skew := now.Sub(tsTime)
		if skew < 0 {
			skew = -skew
			if skew < 0 { // math.MinInt64 negates to itself
				skew = time.Duration(1<<63 - 1)
			}
		}
		if skew > window {
			return ReasonExpiredTimestamp
		}
	}
	return ""
}

// parseUnixSeconds accepts only a plain decimal number of Unix seconds.
func parseUnixSeconds(s string) (int64, bool) {
	if s == "" || len(s) > maxTimestampDigits {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}
