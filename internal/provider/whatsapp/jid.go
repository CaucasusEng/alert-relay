package whatsapp

import (
	"errors"
	"strings"

	"go.mau.fi/whatsmeow/types"
)

const (
	// minPhoneDigits and maxPhoneDigits bound an E.164 number without the "+".
	minPhoneDigits = 7
	maxPhoneDigits = 15
	// maxGroupJIDLen bounds a group JID string before any parsing.
	maxGroupJIDLen = 64
)

// ErrInvalidRecipient is wrapped by every ParseRecipient failure.
var ErrInvalidRecipient = errors.New("invalid whatsapp recipient")

// ParseRecipient converts the destination "to" value into a JID.
//
// A phone number is normalised to digits only (a leading "+", spaces, "-" and
// parentheses are tolerated and removed; 7 to 15 digits, no leading zero) and
// becomes <digits>@s.whatsapp.net. A group JID must look like
// <digits>[-<digits>]@g.us. Anything else is rejected: in particular a bare
// string is never handed to types.ParseJID, which would silently turn it into a
// server-only JID.
func ParseRecipient(raw string) (types.JID, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return types.JID{}, invalidRecipient("is required")
	}
	if strings.Contains(s, "@") {
		return parseGroupJID(s)
	}
	return parsePhone(s)
}

func parseGroupJID(s string) (types.JID, error) {
	if len(s) > maxGroupJIDLen || !validGroupJID(s) {
		return types.JID{}, invalidRecipient("must be a phone number or a group JID like 123456789-1234567890@g.us")
	}
	jid, err := types.ParseJID(s)
	if err != nil || jid.Server != types.GroupServer || jid.User == "" || jid.Device != 0 {
		return types.JID{}, invalidRecipient("is not a valid group JID")
	}
	return jid, nil
}

// validGroupJID implements ^[0-9]+(-[0-9]+)?@g\.us$ without a regexp.
func validGroupJID(s string) bool {
	user, server, ok := strings.Cut(s, "@")
	if !ok || server != types.GroupServer {
		return false
	}
	first, second, hasDash := strings.Cut(user, "-")
	if !allDigits(first) {
		return false
	}
	return !hasDash || allDigits(second)
}

func parsePhone(s string) (types.JID, error) {
	s = strings.TrimPrefix(s, "+")
	var digits strings.Builder
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digits.WriteRune(r)
		case r == ' ' || r == '-' || r == '(' || r == ')':
		default:
			return types.JID{}, invalidRecipient("contains characters other than digits, spaces, '-', '(' and ')'")
		}
	}
	d := digits.String()
	switch {
	case len(d) < minPhoneDigits || len(d) > maxPhoneDigits:
		return types.JID{}, invalidRecipient("phone number must have 7 to 15 digits (E.164, with country code)")
	case d[0] == '0':
		return types.JID{}, invalidRecipient("phone number must start with the country code, not 0")
	}
	return types.NewJID(d, types.DefaultUserServer), nil
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func invalidRecipient(msg string) error {
	return &recipientError{msg: msg}
}

// recipientError wraps ErrInvalidRecipient with a field-level message.
type recipientError struct{ msg string }

func (e *recipientError) Error() string { return "whatsapp recipient " + e.msg }
func (e *recipientError) Unwrap() error { return ErrInvalidRecipient }
