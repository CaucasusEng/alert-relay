// Package provider defines the output-side extension point.
package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/secrets"
)

// Destination is everything Send needs about where to deliver.
type Destination struct {
	EndpointID   string
	ConnectionID string          // "" for providers without connections
	Config       json.RawMessage // merged, already validated by ValidateConfig
	// Secret is the decrypted connection secret (Telegram bot token), filled by
	// the worker right before Send and never persisted or logged.
	Secret secrets.Secret
}

// Message is the final, fitted text for one delivery.
type Message struct {
	Text       string
	Dialect    domain.Dialect
	DeliveryID string
	Attempt    int // 1-based counted attempt number
	IsTest     bool
}

// Result describes a successful send.
type Result struct {
	ProviderMessageID string
	Detail            string // short note, e.g. "fallback_plain"; no secrets
	// DestinationPatch, when non-empty, is an RFC 7386 merge patch the queue
	// applies to the endpoint destination (Telegram migrate_to_chat_id).
	DestinationPatch json.RawMessage
}

// Provider is one output destination type. It must be safe for concurrent use.
type Provider interface {
	// Name is the stable service name used in /webhook/{service}/... and in DB rows.
	Name() string
	// ValidateConfig checks a destination config (typed schema, unknown fields
	// rejected). It is called on endpoint save, rule save and before Send.
	ValidateConfig(cfg json.RawMessage) error
	// DefaultTemplate returns the built-in template for a source; it must
	// return a usable generic template for unknown sources.
	DefaultTemplate(source domain.SourceKind) string
	// MaxMessageLength is the maximum visible length of one message, in UTF-16
	// code units (the render package measures the same way).
	MaxMessageLength() int
	// Escape escapes plain text for the provider's default markup dialect.
	// It must equal render.FormatterFor(<default dialect>).Escape.
	Escape(text string) string
	// Send delivers one message. It must honour ctx, fail fast, and return a
	// *SendError (or an error classifiable by Classify) on failure.
	Send(ctx context.Context, dest Destination, msg Message) (Result, error)
}

// DialectResolver is implemented by providers whose markup depends on the
// destination config (Telegram parse_mode). Without it the engine uses
// domain.DialectCustom with Provider.Escape.
type DialectResolver interface {
	Dialect(cfg json.RawMessage) domain.Dialect
}

// ProviderStatus is the coarse health of a Lifecycle provider.
type ProviderStatus struct {
	State  string // provider-defined; WhatsApp: the domain.WhatsAppState values
	Detail string // human readable, no secrets
	Since  time.Time
	Info   map[string]string // small, low-cardinality extras (e.g. "paired": "true")
}

// Lifecycle is implemented by providers with background state (WhatsApp).
type Lifecycle interface {
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	Status() ProviderStatus
}

// PairingEventType enumerates PairingEvent kinds.
type PairingEventType string

// The pairing event kinds.
const (
	PairingQR      PairingEventType = "qr"
	PairingSuccess PairingEventType = "success"
	PairingTimeout PairingEventType = "timeout"
	PairingError   PairingEventType = "error"
)

// PairingEvent is one step of a pairing session. Code is a secret: it is
// rendered into a PNG or a terminal QR and never logged or stored.
type PairingEvent struct {
	Type      PairingEventType
	Code      secrets.Secret // only for PairingQR
	ExpiresIn time.Duration  // only for PairingQR: time until the next code
	Err       string         // only for PairingError; sanitized
}

// Pairing is implemented by providers that link a device by QR code.
type Pairing interface {
	// StartPairing starts (or attaches to) the single active pairing session
	// and returns a channel of events, closed after a terminal event
	// (success, timeout, error) or when ctx is done.
	StartPairing(ctx context.Context) (<-chan PairingEvent, error)
	// Logout unlinks the device and moves the provider to logged_out.
	Logout(ctx context.Context) error
}

// LimitSpec is one token bucket the queue enforces before Send.
type LimitSpec struct {
	Key    string        // bucket id, unique per destination scope, e.g. "tg:chat:<conn>:<chat>"
	Every  time.Duration // refill interval for one token
	Burst  int
	Jitter time.Duration // extra random delay in [0, Jitter) added to the wait
}

// RateLimited is implemented by providers that need per-destination pacing.
// All returned buckets must grant a token (the worker waits for the longest).
type RateLimited interface {
	RateLimits(dest Destination) []LimitSpec
}

// ConnectionVerifier lets the admin API check a credential ("test connection").
type ConnectionVerifier interface {
	VerifyConnection(ctx context.Context, secret secrets.Secret) (info string, err error)
}

// FieldSpec describes one destination-config field for the admin UI form.
type FieldSpec struct {
	Key      string
	Label    string
	Type     string // "string" | "int" | "bool" | "enum"
	Required bool
	Enum     []string
	Default  string
	Help     string
}

// Meta is registered next to a Provider and drives the UI and endpoint validation.
type Meta struct {
	DisplayName     string
	NeedsConnection bool // endpoint must reference a connection (Telegram: yes)
	Fields          []FieldSpec
}

// Registry resolves providers by service name.
type Registry interface {
	Register(p Provider, m Meta) error
	Get(name string) (Provider, bool)
	Meta(name string) (Meta, bool)
	Names() []string
}

// ErrorKind classifies a Send failure.
type ErrorKind int

// The error kinds, each with how the queue treats it.
const (
	KindRetryable    ErrorKind = iota // counted failure, exponential backoff
	KindPermanent                     // dead-letter now
	KindRateLimited                   // provider 429: wait RetryAfter, not counted
	KindNotConnected                  // provider offline: defer, not counted
)

// ErrNotConnected is the sentinel wrapped by NotConnected errors.
var ErrNotConnected = errors.New("provider not connected")

// SendError is the typed failure returned by Send.
type SendError struct {
	Kind       ErrorKind
	Err        error
	RetryAfter time.Duration // KindRateLimited, and optional hint for KindRetryable
	Code       string        // provider code for the attempt log, e.g. "telegram_403"
	HTTPStatus int
}

func (e *SendError) Error() string { return e.Err.Error() }
func (e *SendError) Unwrap() error { return e.Err }

// Retryable wraps err as a counted, retryable failure.
func Retryable(err error, code string) error {
	return &SendError{Kind: KindRetryable, Err: err, Code: code}
}

// Permanent wraps err as a failure that must not be retried.
func Permanent(err error, code string) error {
	return &SendError{Kind: KindPermanent, Err: err, Code: code}
}

// RateLimitedErr wraps err as a provider throttle with a mandatory wait.
func RateLimitedErr(after time.Duration, err error, code string) error {
	return &SendError{Kind: KindRateLimited, Err: err, RetryAfter: after, Code: code}
}

// NotConnected returns the typed error Send must return while the provider is
// not connected. errors.Is(err, ErrNotConnected) is true.
func NotConnected(reason string) error {
	return &SendError{Kind: KindNotConnected, Err: fmt.Errorf("%w: %s", ErrNotConnected, reason), Code: "not_connected"}
}

// Classify maps any error to its kind. Unclassified errors are KindRetryable;
// context.Canceled / DeadlineExceeded caused by shutdown are handled by the
// worker before classification.
func Classify(err error) (kind ErrorKind, retryAfter time.Duration) {
	if se, ok := errors.AsType[*SendError](err); ok {
		return se.Kind, se.RetryAfter
	}
	if errors.Is(err, ErrNotConnected) {
		return KindNotConnected, 0
	}
	return KindRetryable, 0
}
