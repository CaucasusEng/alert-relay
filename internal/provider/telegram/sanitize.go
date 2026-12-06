package telegram

import (
	"context"
	"errors"
	"net"
	"net/url"
	"regexp"
	"strings"

	"github.com/NoobforAl/alert-relay/internal/secrets"
)

const redacted = "[REDACTED]"

var (
	// tokenRE matches a Telegram bot token anywhere in a string.
	tokenRE = regexp.MustCompile(`[0-9]{5,}:[A-Za-z0-9_-]{30,}`)
	// botPathRE matches the "/bot<id>:<secret>" request path segment, including
	// truncated or oddly shaped tokens.
	botPathRE = regexp.MustCompile(`/bot[0-9]+:[^/\s"']*`)
)

// redactText removes the known token (raw and URL-escaped) and any token-shaped
// substring from s.
//
// This package-local scrubber runs before secrets.SanitizeError (see
// sanitizeError) because it knows the exact token of the call in flight and
// drops the *url.Error from the error chain, which secrets.SanitizeError keeps.
func redactText(s, token string) string {
	if token != "" {
		s = strings.ReplaceAll(s, token, redacted)
		if esc := url.QueryEscape(token); esc != token {
			s = strings.ReplaceAll(s, esc, redacted)
		}
		if esc := url.PathEscape(token); esc != token {
			s = strings.ReplaceAll(s, esc, redacted)
		}
	}
	s = botPathRE.ReplaceAllString(s, "/bot"+redacted)
	return tokenRE.ReplaceAllString(s, redacted)
}

// scrubbedError is an error whose message is already redacted. It keeps the
// cause only when the cause itself is safe, so errors.Is/As keep working for
// context errors and net errors without exposing a *url.Error.
type scrubbedError struct {
	msg   string
	cause error
}

func (e *scrubbedError) Error() string { return e.msg }
func (e *scrubbedError) Unwrap() error { return e.cause }

// sanitizeError returns an error equivalent to err (same message modulo
// redaction, errors.Is for context.Canceled/DeadlineExceeded preserved) that
// contains no request URL and no token. A *url.Error carries the full request
// URL, hence the bot token in its path, so it is replaced by its inner error.
func sanitizeError(err error, token string) error {
	if err == nil {
		return nil
	}
	inner := err
	if ue, ok := errors.AsType[*url.Error](err); ok {
		inner = ue.Err
	}
	msg := redactText(inner.Error(), token)
	cause := inner
	if msg != inner.Error() || hasURLError(inner) {
		// The chain itself may hold the secret: keep only the sentinels.
		cause = nil
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			cause = context.DeadlineExceeded
		case errors.Is(err, context.Canceled):
			cause = context.Canceled
		}
	}
	return secrets.SanitizeError(&scrubbedError{msg: msg, cause: cause})
}

func hasURLError(err error) bool {
	_, ok := errors.AsType[*url.Error](err)
	return ok
}

// isTimeout reports whether err is a deadline or network timeout.
func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if ne, ok := errors.AsType[net.Error](err); ok {
		return ne.Timeout()
	}
	return false
}
