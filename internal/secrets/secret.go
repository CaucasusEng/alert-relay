// Package secrets holds the Secret type and the AES-GCM envelope.
package secrets

import (
	"log/slog"
)

// Secret is a string that never prints itself. Use Reveal at the single call
// site that needs the plaintext (HTTP header, comparison, decryption input).
type Secret string

const redacted = "[REDACTED]"

// String returns the redaction marker, so fmt never prints the value.
func (Secret) String() string { return redacted }

// GoString returns the redaction marker, so %#v never prints the value.
func (Secret) GoString() string { return redacted }

// LogValue returns the redaction marker, so slog never logs the value.
func (Secret) LogValue() slog.Value { return slog.StringValue(redacted) }

// MarshalText returns the redaction marker, so text encoders never write the value.
func (Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// MarshalJSON returns the redaction marker as a JSON string, so JSON never carries the value.
func (Secret) MarshalJSON() ([]byte, error) { return []byte(`"` + redacted + `"`), nil }

// UnmarshalText lets koanf/mapstructure decode plain text into a Secret.
func (s *Secret) UnmarshalText(b []byte) error { *s = Secret(b); return nil }

// Reveal returns the plaintext.
func (s Secret) Reveal() string { return string(s) }
