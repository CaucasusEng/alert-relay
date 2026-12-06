package whatsapp

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"go.mau.fi/whatsmeow/types"
)

// MessageTypeText is the only message type of v1.
const MessageTypeText = "text"

// ConfigError is a destination-config validation failure. Field is the JSON
// key ("to", "message_type"); callers may map it into a field-error envelope.
type ConfigError struct {
	Field string
	Msg   string
}

// Error implements error.
func (e *ConfigError) Error() string {
	if e.Field == "" {
		return "whatsapp config: " + e.Msg
	}
	return "whatsapp config: " + e.Field + ": " + e.Msg
}

// Config is the typed WhatsApp destination schema.
type Config struct {
	// To is a phone number (E.164 digits, formatting characters tolerated) or a
	// group JID (<digits>[-<digits>]@g.us).
	To string `json:"to"`
	// MessageType is "text" (default and only value in v1).
	MessageType string `json:"message_type,omitempty"`
}

// ParseConfig decodes and validates a destination config. Unknown fields and
// trailing data are rejected with a *ConfigError.
func ParseConfig(raw json.RawMessage) (Config, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return Config{}, &ConfigError{Field: "to", Msg: "is required"}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var c Config
	if err := dec.Decode(&c); err != nil {
		return Config{}, decodeConfigError(err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Config{}, &ConfigError{Msg: "unexpected data after the JSON object"}
	}
	if err := c.validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

func decodeConfigError(err error) error {
	if ute, ok := errors.AsType[*json.UnmarshalTypeError](err); ok && ute.Field != "" {
		return &ConfigError{Field: ute.Field, Msg: "has the wrong type"}
	}
	if name, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		return &ConfigError{Field: strings.Trim(name, `"`), Msg: "unknown field"}
	}
	if errors.Is(err, io.EOF) {
		return &ConfigError{Field: "to", Msg: "is required"}
	}
	return &ConfigError{Msg: "invalid JSON object"}
}

func (c Config) validate() error {
	if strings.TrimSpace(c.To) == "" {
		return &ConfigError{Field: "to", Msg: "is required"}
	}
	if _, err := ParseRecipient(c.To); err != nil {
		msg := "is not a valid phone number or group JID"
		if re, ok := errors.AsType[*recipientError](err); ok {
			msg = re.msg
		}
		return &ConfigError{Field: "to", Msg: msg}
	}
	switch c.MessageType {
	case "", MessageTypeText:
	default:
		return &ConfigError{Field: "message_type", Msg: "must be \"text\""}
	}
	return nil
}

// JID returns the normalised recipient of a validated config.
func (c Config) JID() (types.JID, error) { return ParseRecipient(c.To) }
