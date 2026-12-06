package whatsapp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/store"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/render"
	"github.com/NoobforAl/alert-relay/internal/render/defaults"
	appstore "github.com/NoobforAl/alert-relay/internal/store"
)

// Name is the service name of this provider.
const Name = "whatsapp"

const (
	// DefaultMaxMessageLength is the visible-length budget. The limit is
	// UNVERIFIED: only the Cloud API's 4096 is documented.
	DefaultMaxMessageLength = 4096
	// MaxMessageLengthCap is the hard upper bound for the configured value.
	MaxMessageLengthCap = 65536
)

// Compile-time interface checks.
var (
	_ provider.Provider        = (*Provider)(nil)
	_ provider.DialectResolver = (*Provider)(nil)
	_ provider.Lifecycle       = (*Provider)(nil)
	_ provider.Pairing         = (*Provider)(nil)
	_ provider.RateLimited     = (*Provider)(nil)
)

// LimitOptions are the send buckets (ratelimits.whatsapp.*). The defaults are
// UNVERIFIED conservative community practice: no official numbers exist.
type LimitOptions struct {
	MinInterval time.Duration // one send per interval (default 4s)
	Jitter      time.Duration // random extra wait in [0, Jitter) (default 2s)
	PerMinute   int           // sends per minute (default 10)
	DailyCap    int           // sends per rolling day (default 500)
}

func (l LimitOptions) withDefaults() LimitOptions {
	if l.MinInterval <= 0 {
		l.MinInterval = 4 * time.Second
	}
	if l.Jitter < 0 {
		l.Jitter = 0
	} else if l.Jitter == 0 {
		l.Jitter = 2 * time.Second
	}
	if l.PerMinute <= 0 {
		l.PerMinute = 10
	}
	if l.DailyCap <= 0 {
		l.DailyCap = 500
	}
	return l
}

// Options configures New. Field names mirror the whatsapp.* config keys; this
// package does not import the config package.
type Options struct {
	// DB and Dialect are the application's dedicated whatsmeow handle
	// (store.WhatsmeowDB()): "sqlite" with the modernc pool (foreign_keys on for
	// every pooled connection) or "pgx" with the pgx stdlib pool.
	DB      *sql.DB
	Dialect string
	// Sessions persists the display state (store.WhatsApp()). Required.
	Sessions appstore.WhatsAppRepo
	// Locker, when non-nil, enables the single-instance guard: Start takes
	// Locker.TryLock("whatsapp") and an instance that does not get it stays
	// disconnected(owned_by_other_instance) and retries every 30 s. Pass nil
	// for SQLite (single instance by definition) or when
	// whatsapp.single_instance_lock is false.
	Locker appstore.Locker
	// Logger receives manager logs (never QR codes, tokens or device keys).
	Logger *slog.Logger
	// LogLevel is the level of the whatsmeow log adapter (nil: warn).
	LogLevel slog.Leveler
	// Metrics receives state and event counters; nil discards.
	Metrics Recorder
	// DeviceName is the name WhatsApp lists under "Linked devices" on the phone.
	// It is read when a phone is paired, so a change shows only after the next
	// pairing. Empty keeps the library default.
	DeviceName string

	MaxMessageLength int           // default 4096, at most 65536
	SendTimeout      time.Duration // whatsmeow SendRequestExtra.Timeout (default 30s)
	PairingTimeout   time.Duration // one pairing session (default 3m)
	ReconnectInitial time.Duration // supervisor backoff start (default 5s)
	ReconnectMax     time.Duration // supervisor backoff cap (default 5m)
	Limits           LimitOptions
	Terminal         TerminalOptions
	Now              func() time.Time

	// Test seams (unexported on purpose).
	factory clientFactory
	wrap    func(*store.Device) waClient // replaces the real whatsmeow client over the real sqlstore
	sleep   func(ctx context.Context, d time.Duration) error
}

// Provider is the WhatsApp adapter: provider.Provider, DialectResolver,
// Lifecycle (Start/Stop/Status via the embedded Manager), Pairing and
// RateLimited.
type Provider struct {
	*Manager
	maxLen int
	limits LimitOptions
}

// New builds the provider. It does not touch the database or the network:
// Start does.
func New(o Options) (*Provider, error) {
	if o.Sessions == nil {
		return nil, errors.New("whatsapp: Options.Sessions is required")
	}
	logger := o.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	level := slog.LevelWarn
	if o.LogLevel != nil {
		level = o.LogLevel.Level()
	}
	if o.DeviceName != "" {
		name := o.DeviceName
		store.DeviceProps.Os = &name
	}
	factory := o.factory
	if factory == nil {
		f, err := newSQLFactory(o.DB, o.Dialect, newLogAdapter(logger, level), o.wrap)
		if err != nil {
			return nil, err
		}
		factory = f
	}
	maxLen := o.MaxMessageLength
	switch {
	case maxLen <= 0:
		maxLen = DefaultMaxMessageLength
	case maxLen > MaxMessageLengthCap:
		maxLen = MaxMessageLengthCap
	}
	m := &Manager{
		log:            logger.With("component", "whatsapp"),
		now:            o.Now,
		sleep:          o.sleep,
		factory:        factory,
		sessions:       o.Sessions,
		locker:         o.Locker,
		metrics:        o.Metrics,
		term:           o.Terminal,
		sendTimeout:    durOr(o.SendTimeout, defaultSendTimeout),
		pairingTimeout: durOr(o.PairingTimeout, defaultPairingTimeout),
		watchdogAfter:  defaultWatchdog,
		lockRetry:      defaultLockRetry,
		logoutTimeout:  defaultLogoutTimeout,
		reconnectInit:  durOr(o.ReconnectInitial, 5*time.Second),
		reconnectMax:   durOr(o.ReconnectMax, 5*time.Minute),
	}
	if m.now == nil {
		m.now = time.Now
	}
	if m.sleep == nil {
		m.sleep = sleepCtx
	}
	if m.metrics == nil {
		m.metrics = noopRecorder{}
	}
	m.init()
	return &Provider{Manager: m, maxLen: maxLen, limits: o.Limits.withDefaults()}, nil
}

func durOr(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Name implements provider.Provider.
func (*Provider) Name() string { return Name }

// ValidateConfig implements provider.Provider: "to" (phone number or group
// JID) and "message_type" ("text"). Unknown fields are rejected.
func (*Provider) ValidateConfig(cfg json.RawMessage) error {
	_, err := ParseConfig(cfg)
	return err
}

// DefaultTemplate implements provider.Provider through render/defaults.
func (*Provider) DefaultTemplate(source domain.SourceKind) string {
	return defaults.Get(Name, string(source))
}

// MaxMessageLength implements provider.Provider.
func (p *Provider) MaxMessageLength() int { return p.maxLen }

// Dialect implements provider.DialectResolver: WhatsApp markup does not depend
// on the destination config.
func (*Provider) Dialect(json.RawMessage) domain.Dialect { return domain.DialectWhatsApp }

// Escape implements provider.Provider. WhatsApp has no escape syntax; the
// render package owns the rules (zero-width space after unbalanced markers, URLs
// left intact), and this delegates so the two can never drift apart.
func (*Provider) Escape(s string) string { return waFormatter.Escape(s) }

var waFormatter = render.FormatterFor(domain.DialectWhatsApp, nil)

// RateLimits implements provider.RateLimited: three session-wide buckets with
// UNVERIFIED conservative defaults, shared by every destination.
func (p *Provider) RateLimits(provider.Destination) []provider.LimitSpec {
	return []provider.LimitSpec{
		{Key: "wa:session", Every: p.limits.MinInterval, Burst: 1, Jitter: p.limits.Jitter},
		{Key: "wa:session:minute", Every: time.Minute / time.Duration(p.limits.PerMinute), Burst: 3},
		{Key: "wa:session:day", Every: 24 * time.Hour / time.Duration(p.limits.DailyCap), Burst: 20},
	}
}

// Send implements provider.Provider. It fails fast with the typed, retryable
// NotConnected error while the session is not connected, so the queue defers
// the delivery without counting an attempt.
func (p *Provider) Send(ctx context.Context, dest provider.Destination, msg provider.Message) (provider.Result, error) {
	cfg, err := ParseConfig(dest.Config)
	if err != nil {
		return provider.Result{}, provider.Permanent(err, "whatsapp_config")
	}
	jid, err := cfg.JID()
	if err != nil {
		return provider.Result{}, provider.Permanent(err, "whatsapp_recipient")
	}
	if strings.TrimSpace(msg.Text) == "" {
		return provider.Result{}, provider.Permanent(errors.New("whatsapp: message text is empty"), "whatsapp_empty")
	}

	p.mu.Lock()
	c, state, reason, started := p.client, p.state, p.reason, p.started
	p.mu.Unlock()
	if !started || c == nil || state != domain.WAConnected {
		return provider.Result{}, provider.NotConnected(notConnectedText(state, reason))
	}
	if !c.IsConnected() {
		return provider.Result{}, provider.NotConnected("socket closed")
	}
	id, err := c.SendMessage(ctx, jid, msg.Text, p.sendTimeout)
	if err != nil {
		return provider.Result{}, p.sendError(err)
	}
	return provider.Result{ProviderMessageID: id}, nil
}

func notConnectedText(state domain.WhatsAppState, reason string) string {
	if reason == "" {
		return string(state)
	}
	return string(state) + " (" + reason + ")"
}

// Meta returns the registry metadata: no connection needed, destination fields.
func Meta() provider.Meta {
	return provider.Meta{
		DisplayName:     "WhatsApp",
		NeedsConnection: false,
		Fields: []provider.FieldSpec{
			{Key: "to", Label: "Recipient", Type: "string", Required: true,
				Help: "Phone number with country code (digits, spaces and + are fine) or a group JID like 123456789-1234567890@g.us."},
			{Key: "message_type", Label: "Message type", Type: "enum", Enum: []string{MessageTypeText}, Default: MessageTypeText,
				Help: "Only plain text is supported."},
		},
	}
}
