package telegram

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// Parse modes accepted in the destination config. Legacy "Markdown" is not
// offered.
const (
	// ParseModeHTML is the default mode.
	ParseModeHTML = "HTML"
	// ParseModeMarkdownV2 selects Telegram MarkdownV2.
	ParseModeMarkdownV2 = "MarkdownV2"
	// ParseModeNone sends plain text without a parse_mode.
	ParseModeNone = "none"
)

// maxThreadID bounds message_thread_id (Telegram message ids are 32-bit).
const maxThreadID = 1<<31 - 1

var (
	numericChatRE  = regexp.MustCompile(`^-?[0-9]{1,18}$`)
	usernameChatRE = regexp.MustCompile(`^@[A-Za-z][A-Za-z0-9_]{4,31}$`)
	integerRE      = regexp.MustCompile(`^-?[0-9]+$`)
)

// ConfigError is a destination-config validation failure. Field is the JSON
// key (for example "chat_id"); callers may map it into a field-error envelope.
type ConfigError struct {
	Field string
	Msg   string
}

// Error implements error.
func (e *ConfigError) Error() string {
	if e.Field == "" {
		return "telegram config: " + e.Msg
	}
	return "telegram config: " + e.Field + ": " + e.Msg
}

// Config is the typed Telegram destination schema.
type Config struct {
	// ChatID is a numeric chat id ("-1001234567890") or a public "@username".
	// JSON numbers are accepted on input and normalised to their decimal text.
	ChatID string `json:"chat_id"`
	// ParseMode is "HTML" (default when empty), "MarkdownV2" or "none".
	ParseMode string `json:"parse_mode,omitempty"`
	// ThreadID is the forum topic id (message_thread_id); 0 means none.
	ThreadID int64 `json:"thread_id,omitempty"`
	// DisableWebPagePreview keeps the familiar key; the adapter sends it as
	// link_preview_options.is_disabled (the old parameter is gone since Bot API 7.0).
	DisableWebPagePreview bool `json:"disable_web_page_preview,omitempty"`
}

// chatIDValue lets chat_id be a JSON string or an integer.
type chatIDValue string

func (c *chatIDValue) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	switch {
	case bytes.Equal(b, []byte("null")):
		*c = ""
	case len(b) > 0 && b[0] == '"':
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return &ConfigError{Field: "chat_id", Msg: "must be a string or an integer"}
		}
		*c = chatIDValue(s)
	default:
		if !integerRE.Match(b) {
			return &ConfigError{Field: "chat_id", Msg: "must be a string or an integer"}
		}
		*c = chatIDValue(b)
	}
	return nil
}

// wireConfig mirrors Config with a lenient chat_id for decoding.
type wireConfig struct {
	ChatID                chatIDValue `json:"chat_id"`
	ParseMode             string      `json:"parse_mode"`
	ThreadID              int64       `json:"thread_id"`
	DisableWebPagePreview bool        `json:"disable_web_page_preview"`
}

// ParseConfig decodes and validates a destination config. Unknown fields,
// trailing data and out-of-range values are rejected with a *ConfigError.
func ParseConfig(raw json.RawMessage) (Config, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return Config{}, &ConfigError{Field: "chat_id", Msg: "is required"}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var w wireConfig
	if err := dec.Decode(&w); err != nil {
		return Config{}, decodeError(err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Config{}, &ConfigError{Msg: "unexpected data after the JSON object"}
	}

	cfg := Config{
		ChatID:                string(w.ChatID),
		ParseMode:             w.ParseMode,
		ThreadID:              w.ThreadID,
		DisableWebPagePreview: w.DisableWebPagePreview,
	}
	if err := cfg.validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// decodeError maps encoding/json errors to a ConfigError without echoing
// values (a config never holds secrets, but keep messages short and stable).
func decodeError(err error) error {
	if ce, ok := errors.AsType[*ConfigError](err); ok {
		return ce
	}
	if ute, ok := errors.AsType[*json.UnmarshalTypeError](err); ok && ute.Field != "" {
		return &ConfigError{Field: ute.Field, Msg: "has the wrong type"}
	}
	if after, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		name := strings.Trim(after, `"`)
		return &ConfigError{Field: name, Msg: "unknown field"}
	}
	if errors.Is(err, io.EOF) {
		return &ConfigError{Field: "chat_id", Msg: "is required"}
	}
	return &ConfigError{Msg: "invalid JSON object"}
}

func (c Config) validate() error {
	if c.ChatID == "" {
		return &ConfigError{Field: "chat_id", Msg: "is required"}
	}
	switch {
	case numericChatRE.MatchString(c.ChatID):
		if n, err := strconv.ParseInt(c.ChatID, 10, 64); err != nil || n == 0 {
			return &ConfigError{Field: "chat_id", Msg: "must be a non-zero chat id or an @username"}
		}
	case usernameChatRE.MatchString(c.ChatID):
	default:
		return &ConfigError{Field: "chat_id", Msg: "must be a numeric chat id or an @username"}
	}
	switch c.ParseMode {
	case "", ParseModeHTML, ParseModeMarkdownV2, ParseModeNone:
	default:
		return &ConfigError{Field: "parse_mode", Msg: "must be one of HTML, MarkdownV2, none"}
	}
	if c.ThreadID < 0 || c.ThreadID > maxThreadID {
		return &ConfigError{Field: "thread_id", Msg: "must be between 0 and 2147483647"}
	}
	return nil
}

// isGroupLike reports whether the chat is a group, supergroup or channel: a
// negative numeric id or a public @username (which is always a channel or
// supergroup). Telegram applies the 20 messages/minute group limit to these.
func (c Config) isGroupLike() bool {
	return strings.HasPrefix(c.ChatID, "-") || strings.HasPrefix(c.ChatID, "@")
}

// wireChatID is the JSON value sent as chat_id: an integer for numeric ids, a
// string for @usernames.
func (c Config) wireChatID() any {
	if n, err := strconv.ParseInt(c.ChatID, 10, 64); err == nil {
		return n
	}
	return c.ChatID
}

// effectiveParseMode returns the wire parse_mode for a message. The message
// dialect is authoritative about how the text is marked up (the engine chose it
// through DialectResolver); when it is unset the destination config decides.
// An empty result means "send without parse_mode".
func effectiveParseMode(d domain.Dialect, cfg Config) string {
	switch d {
	case domain.DialectTelegramHTML:
		return ParseModeHTML
	case domain.DialectTelegramMDV2:
		return ParseModeMarkdownV2
	case "":
		return wireParseModeOf(cfg.ParseMode)
	default:
		return ""
	}
}

func wireParseModeOf(mode string) string {
	switch mode {
	case "", ParseModeHTML:
		return ParseModeHTML
	case ParseModeMarkdownV2:
		return ParseModeMarkdownV2
	default:
		return ""
	}
}

// dialectOf maps a validated parse_mode to the render dialect.
func dialectOf(mode string) domain.Dialect {
	switch mode {
	case ParseModeMarkdownV2:
		return domain.DialectTelegramMDV2
	case ParseModeNone:
		return domain.DialectPlain
	default:
		return domain.DialectTelegramHTML
	}
}

// patchChatID builds the RFC 7386 merge patch for a migrated chat.
func patchChatID(id int64) json.RawMessage {
	b, err := json.Marshal(map[string]string{"chat_id": strconv.FormatInt(id, 10)})
	if err != nil {
		panic(fmt.Sprintf("telegram: marshal patch: %v", err)) // a map of strings cannot fail
	}
	return b
}
