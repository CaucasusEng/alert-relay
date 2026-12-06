package config

import (
	"time"

	"github.com/NoobforAl/alert-relay/internal/secrets"
)

// Config is the complete service configuration. The koanf tags are
// the dotted keys used in the file, the environment and the flags; the validate
// tags carry the ranges and enums of the reference table. Fields of type
// secrets.Secret (and maps of them) are secret-bearing: they get no flag, are
// redacted in dumps and are registered with the log redactor at startup.
type Config struct {
	Server     ServerConfig     `koanf:"server"`
	Database   DatabaseConfig   `koanf:"database"`
	Log        LogConfig        `koanf:"log"`
	Metrics    MetricsConfig    `koanf:"metrics"`
	Admin      AdminConfig      `koanf:"admin"`
	Crypto     CryptoConfig     `koanf:"crypto"`
	Ingest     IngestConfig     `koanf:"ingest"`
	Render     RenderConfig     `koanf:"render"`
	Queue      QueueConfig      `koanf:"queue"`
	Dedupe     DedupeConfig     `koanf:"dedupe"`
	Retention  RetentionConfig  `koanf:"retention"`
	RateLimits RateLimitsConfig `koanf:"ratelimits"`
	Telegram   TelegramConfig   `koanf:"telegram"`
	WhatsApp   WhatsAppConfig   `koanf:"whatsapp"`
}

// ServerConfig configures the main HTTP listener.
type ServerConfig struct {
	Listen            string        `koanf:"listen"`
	PublicURL         string        `koanf:"public_url"`
	ReadHeaderTimeout time.Duration `koanf:"read_header_timeout" validate:"min=1s,max=5m"`
	ReadTimeout       time.Duration `koanf:"read_timeout" validate:"min=1s,max=10m"`
	WriteTimeout      time.Duration `koanf:"write_timeout" validate:"min=1s,max=10m"`
	IdleTimeout       time.Duration `koanf:"idle_timeout" validate:"min=1s,max=1h"`
	ShutdownTimeout   time.Duration `koanf:"shutdown_timeout" validate:"min=5s,max=5m"`
	TrustedProxies    []string      `koanf:"trusted_proxies"`
	TLS               TLSConfig     `koanf:"tls"`
	HSTS              bool          `koanf:"hsts"`
}

// TLSConfig configures optional built-in TLS termination.
type TLSConfig struct {
	CertFile string `koanf:"cert_file"`
	KeyFile  string `koanf:"key_file"`
}

// DatabaseConfig selects and tunes the storage backend.
type DatabaseConfig struct {
	Driver          string         `koanf:"driver" validate:"oneof=postgres sqlite"`
	DSN             secrets.Secret `koanf:"dsn"`
	Path            string         `koanf:"path"`
	Migrate         bool           `koanf:"migrate"`
	ConnectTimeout  time.Duration  `koanf:"connect_timeout" validate:"min=1s,max=2m"`
	MaxConns        int            `koanf:"max_conns" validate:"min=1,max=200"`
	MinConns        int            `koanf:"min_conns" validate:"min=0"`
	ConnMaxLifetime time.Duration  `koanf:"conn_max_lifetime" validate:"min=1m,max=24h"`
	SQLite          SQLiteConfig   `koanf:"sqlite"`
}

// SQLiteConfig holds SQLite-only tuning.
type SQLiteConfig struct {
	BusyTimeout time.Duration `koanf:"busy_timeout" validate:"min=100ms,max=1m"`
	ReadConns   int           `koanf:"read_conns" validate:"min=1,max=32"`
}

// LogConfig configures the slog logger.
type LogConfig struct {
	Format    string `koanf:"format" validate:"oneof=text json"`
	Level     string `koanf:"level" validate:"oneof=debug info warn error"`
	Output    string `koanf:"output" validate:"required"`
	AddSource bool   `koanf:"add_source"`
}

// MetricsConfig configures the Prometheus endpoint.
type MetricsConfig struct {
	Enabled bool           `koanf:"enabled"`
	Path    string         `koanf:"path"`
	Listen  string         `koanf:"listen"`
	Token   secrets.Secret `koanf:"token"`
}

// AdminConfig configures the admin API and web UI.
type AdminConfig struct {
	Enabled bool `koanf:"enabled"`
	// Listen is an optional host:port for a separate admin listener. Empty keeps the admin on server.listen.
	Listen string `koanf:"listen"`
	// PublicURL is the address people type in the browser for the admin when it has its own listener.
	PublicURL           string         `koanf:"public_url"`
	Username            string         `koanf:"username"`
	PasswordHash        secrets.Secret `koanf:"password_hash"`
	SessionTTL          time.Duration  `koanf:"session_ttl" validate:"min=5m,max=720h"`
	IdleTimeout         time.Duration  `koanf:"idle_timeout" validate:"min=1m"`
	CookieSecure        bool           `koanf:"cookie_secure"`
	LoginAttemptsPerMin int            `koanf:"login_attempts_per_min" validate:"min=1,max=1000"`
	AllowedOrigins      []string       `koanf:"allowed_origins"`
}

// CryptoConfig holds the AES-256-GCM keys by id.
type CryptoConfig struct {
	ActiveKeyID string                    `koanf:"active_key_id"`
	Keys        map[string]secrets.Secret `koanf:"keys"`
}

// IngestConfig configures webhook intake.
type IngestConfig struct {
	MaxBodyBytes       int  `koanf:"max_body_bytes" validate:"min=1024,max=33554432"`
	MaxAlerts          int  `koanf:"max_alerts" validate:"min=1,max=5000"`
	RequireContentType bool `koanf:"require_content_type"`
	// The three limits below throttle only unauthenticated or invalid traffic,
	// per (endpoint, client). A valid authenticated alert is never limited.
	AuthFailureLimitPerMin     int           `koanf:"auth_failure_limit_per_min" validate:"min=1,max=10000"`
	InvalidPayloadLimitPerMin  int           `koanf:"invalid_payload_limit_per_min" validate:"min=0,max=100000"`
	UnknownEndpointLimitPerMin int           `koanf:"unknown_endpoint_limit_per_min" validate:"min=1,max=10000"`
	ReplayWindow               time.Duration `koanf:"replay_window" validate:"min=10s,max=1h"`
	EndpointCacheTTL           time.Duration `koanf:"endpoint_cache_ttl" validate:"min=0s,max=5m"`
	StorePayloads              bool          `koanf:"store_payloads"`
}

// RenderConfig bounds the template engine.
type RenderConfig struct {
	Timeout          time.Duration `koanf:"timeout" validate:"min=10ms,max=10s"`
	MaxTemplateBytes int           `koanf:"max_template_bytes" validate:"min=256,max=262144"`
	MaxOutputBytes   int           `koanf:"max_output_bytes" validate:"min=1024,max=1048576"`
	MaxSteps         int           `koanf:"max_steps" validate:"min=1000,max=10000000"`
	MaxConcurrency   int           `koanf:"max_concurrency" validate:"min=1,max=256"`
	Timezone         string        `koanf:"timezone" validate:"required"`
	Emoji            bool          `koanf:"emoji"`
}

// QueueConfig configures the delivery queue.
type QueueConfig struct {
	Driver        string        `koanf:"driver" validate:"oneof=local redis"`
	Workers       int           `koanf:"workers" validate:"min=1,max=64"`
	PollInterval  time.Duration `koanf:"poll_interval" validate:"min=50ms,max=1m"`
	ClaimBatch    int           `koanf:"claim_batch" validate:"min=1,max=200"`
	LeaseDuration time.Duration `koanf:"lease_duration" validate:"min=10s,max=1h"`
	SendTimeout   time.Duration `koanf:"send_timeout" validate:"min=1s,max=10m"`
	MaxAttempts   int           `koanf:"max_attempts" validate:"min=1,max=50"`
	Backoff       BackoffConfig `koanf:"backoff"`
	MaxAge        time.Duration `koanf:"max_age" validate:"min=1m,max=720h"`
	MaxDepth      int           `koanf:"max_depth" validate:"min=10,max=10000000"`
	RetryAfter    time.Duration `koanf:"retry_after" validate:"min=1s,max=1h"`
	MaxInlineWait time.Duration `koanf:"max_inline_wait" validate:"min=0s,max=30s"`
	Redis         RedisConfig   `koanf:"redis"`
}

// RedisConfig configures the Redis dispatch transport (queue.driver=redis).
// Redis only carries "which delivery id is due when"; the SQL database stays
// the source of truth. Every key applies to queue.driver=redis only and must be
// left at its default with queue.driver=local.
type RedisConfig struct {
	Addr              string         `koanf:"addr"`
	Username          string         `koanf:"username"`
	Password          secrets.Secret `koanf:"password"`
	DB                int            `koanf:"db" validate:"min=0,max=255"`
	TLS               RedisTLSConfig `koanf:"tls"`
	KeyPrefix         string         `koanf:"key_prefix"`
	DialTimeout       time.Duration  `koanf:"dial_timeout" validate:"min=100ms,max=1m"`
	ReadTimeout       time.Duration  `koanf:"read_timeout" validate:"min=100ms,max=1m"`
	WriteTimeout      time.Duration  `koanf:"write_timeout" validate:"min=100ms,max=1m"`
	ReconcileInterval time.Duration  `koanf:"reconcile_interval" validate:"min=1s,max=5m"`
	LeaseTimeout      time.Duration  `koanf:"lease_timeout" validate:"min=10s,max=1h"`
}

// RedisTLSConfig configures TLS towards Redis.
type RedisTLSConfig struct {
	Enabled    bool   `koanf:"enabled"`
	CAFile     string `koanf:"ca_file"`
	ServerName string `koanf:"server_name"`
}

// BackoffConfig is the retry backoff curve.
type BackoffConfig struct {
	Initial    time.Duration `koanf:"initial" validate:"min=100ms,max=1h"`
	Max        time.Duration `koanf:"max" validate:"max=24h"`
	Multiplier float64       `koanf:"multiplier" validate:"min=1.1,max=10"`
	Jitter     float64       `koanf:"jitter" validate:"min=0,max=1"`
}

// DedupeConfig configures the dedupe windows.
type DedupeConfig struct {
	IdempotencyWindow   time.Duration `koanf:"idempotency_window" validate:"min=10s,max=1h"`
	DefaultRepeatWindow time.Duration `koanf:"default_repeat_window" validate:"min=1m,max=720h"`
}

// RetentionConfig configures data retention.
type RetentionConfig struct {
	Deliveries      time.Duration `koanf:"deliveries" validate:"min=1h,max=8760h"`
	Requests        time.Duration `koanf:"requests" validate:"min=1h,max=8760h"`
	Payloads        time.Duration `koanf:"payloads" validate:"min=1h"`
	CleanupInterval time.Duration `koanf:"cleanup_interval" validate:"min=1m,max=24h"`
	BatchSize       int           `koanf:"batch_size" validate:"min=100,max=10000"`
}

// RateLimitsConfig holds per-provider send limits.
type RateLimitsConfig struct {
	Telegram TelegramLimits `koanf:"telegram"`
	WhatsApp WhatsAppLimits `koanf:"whatsapp"`
}

// TelegramLimits are the Telegram send rates.
type TelegramLimits struct {
	BotPerSec   float64 `koanf:"bot_per_sec" validate:"min=1,max=30"`
	ChatPerSec  float64 `koanf:"chat_per_sec" validate:"min=0.1,max=5"`
	ChatBurst   int     `koanf:"chat_burst" validate:"min=1,max=10"`
	GroupPerMin int     `koanf:"group_per_min" validate:"min=1,max=60"`
	GroupBurst  int     `koanf:"group_burst" validate:"min=1,max=20"`
}

// WhatsAppLimits are the (unverified, conservative) WhatsApp send limits.
type WhatsAppLimits struct {
	MinInterval time.Duration `koanf:"min_interval" validate:"min=1s,max=5m"`
	Jitter      time.Duration `koanf:"jitter" validate:"min=0s,max=1m"`
	PerMinute   int           `koanf:"per_minute" validate:"min=1,max=120"`
	DailyCap    int           `koanf:"daily_cap" validate:"min=10,max=100000"`
}

// TelegramConfig configures the Telegram provider.
type TelegramConfig struct {
	Enabled          bool          `koanf:"enabled"`
	APIBaseURL       string        `koanf:"api_base_url"`
	HTTPTimeout      time.Duration `koanf:"http_timeout" validate:"min=1s,max=2m"`
	MaxMessageLength int           `koanf:"max_message_length" validate:"min=100,max=4096"`
}

// WhatsAppConfig configures the WhatsApp provider.
type WhatsAppConfig struct {
	Enabled            bool            `koanf:"enabled"`
	DeviceName         string          `koanf:"device_name" validate:"min=1,max=32"`
	Pairing            PairingConfig   `koanf:"pairing"`
	MaxMessageLength   int             `koanf:"max_message_length" validate:"min=100,max=65536"`
	SendTimeout        time.Duration   `koanf:"send_timeout" validate:"min=1s,max=75s"`
	Reconnect          ReconnectConfig `koanf:"reconnect"`
	SingleInstanceLock bool            `koanf:"single_instance_lock"`
	LogLevel           string          `koanf:"log_level" validate:"oneof=debug info warn error"`
}

// PairingConfig configures WhatsApp pairing.
type PairingConfig struct {
	Terminal bool          `koanf:"terminal"`
	Timeout  time.Duration `koanf:"timeout" validate:"min=30s,max=10m"`
}

// ReconnectConfig is the WhatsApp supervisor backoff.
type ReconnectConfig struct {
	Initial time.Duration `koanf:"initial" validate:"min=1s,max=5m"`
	Max     time.Duration `koanf:"max" validate:"max=1h"`
}

// DefaultConfig returns the configuration with every default.
// It is the single source of truth for defaults, flags and the reference table.
func DefaultConfig() *Config {
	return &Config{
		Server: ServerConfig{
			Listen:            ":8080",
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteTimeout:      30 * time.Second,
			IdleTimeout:       120 * time.Second,
			ShutdownTimeout:   30 * time.Second,
			TrustedProxies:    []string{},
		},
		Database: DatabaseConfig{
			Driver:          "sqlite",
			Path:            "./data/alert-relay.db",
			Migrate:         true,
			ConnectTimeout:  10 * time.Second,
			MaxConns:        20,
			MinConns:        2,
			ConnMaxLifetime: 30 * time.Minute,
			SQLite:          SQLiteConfig{BusyTimeout: 5 * time.Second, ReadConns: 4},
		},
		Log: LogConfig{Format: "text", Level: "info", Output: "stdout"},
		Metrics: MetricsConfig{
			Path: "/metrics",
		},
		Admin: AdminConfig{
			Enabled:             true,
			SessionTTL:          12 * time.Hour,
			IdleTimeout:         2 * time.Hour,
			CookieSecure:        true,
			LoginAttemptsPerMin: 5,
			AllowedOrigins:      []string{},
		},
		Crypto: CryptoConfig{Keys: map[string]secrets.Secret{}},
		Ingest: IngestConfig{
			MaxBodyBytes:               1048576,
			MaxAlerts:                  500,
			RequireContentType:         true,
			AuthFailureLimitPerMin:     30,
			InvalidPayloadLimitPerMin:  60,
			UnknownEndpointLimitPerMin: 60,
			ReplayWindow:               5 * time.Minute,
			EndpointCacheTTL:           15 * time.Second,
			StorePayloads:              true,
		},
		Render: RenderConfig{
			Timeout:          500 * time.Millisecond,
			MaxTemplateBytes: 16384,
			MaxOutputBytes:   65536,
			MaxSteps:         200000,
			MaxConcurrency:   8,
			Timezone:         "UTC",
			Emoji:            true,
		},
		Queue: QueueConfig{
			Driver:        "local",
			Workers:       4,
			PollInterval:  500 * time.Millisecond,
			ClaimBatch:    10,
			LeaseDuration: 2 * time.Minute,
			SendTimeout:   60 * time.Second,
			MaxAttempts:   12,
			Backoff: BackoffConfig{
				Initial:    10 * time.Second,
				Max:        15 * time.Minute,
				Multiplier: 2.0,
				Jitter:     0.2,
			},
			MaxAge:        6 * time.Hour,
			MaxDepth:      5000,
			RetryAfter:    30 * time.Second,
			MaxInlineWait: 2 * time.Second,
			Redis: RedisConfig{
				KeyPrefix:         "alert-relay:",
				DialTimeout:       2 * time.Second,
				ReadTimeout:       2 * time.Second,
				WriteTimeout:      2 * time.Second,
				ReconcileInterval: 5 * time.Second,
				LeaseTimeout:      3 * time.Minute,
			},
		},
		Dedupe: DedupeConfig{
			IdempotencyWindow:   2 * time.Minute,
			DefaultRepeatWindow: 4 * time.Hour,
		},
		Retention: RetentionConfig{
			Deliveries:      336 * time.Hour,
			Requests:        336 * time.Hour,
			Payloads:        72 * time.Hour,
			CleanupInterval: 15 * time.Minute,
			BatchSize:       1000,
		},
		RateLimits: RateLimitsConfig{
			Telegram: TelegramLimits{BotPerSec: 25, ChatPerSec: 1, ChatBurst: 3, GroupPerMin: 20, GroupBurst: 5},
			WhatsApp: WhatsAppLimits{MinInterval: 4 * time.Second, Jitter: 2 * time.Second, PerMinute: 10, DailyCap: 500},
		},
		Telegram: TelegramConfig{
			Enabled:          true,
			APIBaseURL:       "https://api.telegram.org",
			HTTPTimeout:      15 * time.Second,
			MaxMessageLength: 4000,
		},
		WhatsApp: WhatsAppConfig{
			DeviceName:         "Alert Relay",
			Pairing:            PairingConfig{Timeout: 3 * time.Minute},
			MaxMessageLength:   4096,
			SendTimeout:        30 * time.Second,
			Reconnect:          ReconnectConfig{Initial: 5 * time.Second, Max: 5 * time.Minute},
			SingleInstanceLock: true,
			LogLevel:           "warn",
		},
	}
}
