// Package ingest is the webhook ingest handler.
//
// Concurrency: Handler is safe for concurrent use. Its only mutable state is
// the endpoint cache, guarded by one mutex (see cache.go); every collaborator
// is injected and must itself be safe for concurrent use.
package ingest

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/NoobforAl/alert-relay/internal/auth"
	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/logging"
	"github.com/NoobforAl/alert-relay/internal/pipeline"
	"github.com/NoobforAl/alert-relay/internal/ratelimit"
	"github.com/NoobforAl/alert-relay/internal/secrets"
)

// Defaults applied by New to zero-valued Config fields (they equal the
// defaults of the corresponding config keys).
const (
	DefaultMaxBodyBytes = 1 << 20
	DefaultRetryAfter   = 30 * time.Second
	DefaultReplayWindow = 5 * time.Minute
	// DefaultProbesPerMin is the per-client budget of requests naming an unknown
	// (well-formed) endpoint when Config.ProbeThrottle is not set.
	DefaultProbesPerMin = 60
	// DefaultInvalidPayloadPerMin is the per-(endpoint, client) budget of invalid
	// payloads when Config.InvalidThrottle is not set.
	DefaultInvalidPayloadPerMin = 60
)

// EndpointStore loads endpoints. store.EndpointRepo satisfies it; a missing row
// must be reported as store.ErrNotFound.
type EndpointStore interface {
	Get(ctx context.Context, id string) (domain.Endpoint, error)
}

// SecretStore lists the valid ingest secrets of an endpoint (primary plus an
// unexpired previous). store.SecretRepo satisfies it.
type SecretStore interface {
	Active(ctx context.Context, endpointID string, now time.Time) ([]domain.EndpointSecret, error)
}

// AuthThrottle is a failure budget per key. ratelimit.FailureThrottle satisfies
// it. Blocked consumes nothing; Fail consumes one token.
//
// The handler uses three of them, all for traffic that is not a valid
// authenticated alert: failed authentication and other pre-authentication
// rejections (Throttle, keyed by endpoint and client), authenticated requests
// with an invalid payload (InvalidThrottle, keyed likewise) and probes of
// unknown endpoint ids (ProbeThrottle, keyed by client). A valid authenticated
// alert is never limited by any of them.
type AuthThrottle interface {
	Blocked(key string) bool
	Fail(key string)
}

// NoThrottle is an AuthThrottle that never blocks (for a budget configured as
// unlimited).
var NoThrottle AuthThrottle = noThrottle{}

type noThrottle struct{}

func (noThrottle) Blocked(string) bool { return false }
func (noThrottle) Fail(string)         {}

// QueueState is the part of queue.Queue the handler needs: the cached depth for
// backpressure and the claimer wake-up after an accepted request.
type QueueState interface {
	Depth() int64
	Wake()
}

// Metrics is the subset of metrics.Recorder the handler records.
// metrics.Recorder satisfies it. Parse error counters are the pipeline's job.
type Metrics interface {
	WebhookRequest(service, source string, httpStatus int)
	AuthFailure(service, reason string)
	RateLimitRejection(scope string)
}

// Config wires the handler. Endpoints, Secrets, Box, Pipeline, ProviderRegistered,
// and Throttle are required; the rest has defaults.
type Config struct {
	Endpoints EndpointStore
	Secrets   SecretStore
	Box       secrets.Box
	Pipeline  pipeline.Pipeline
	// ProviderRegistered reports whether a provider is registered (and enabled)
	// for a service name; an endpoint whose provider is not registered is a 404.
	ProviderRegistered func(service string) bool
	// Throttle is the failure budget per (endpoint, client) for requests that
	// fail authentication or are rejected before authentication succeeded.
	Throttle AuthThrottle
	// InvalidThrottle is the budget per (endpoint, client) for authenticated
	// requests whose payload is invalid (400, 413, 415, 422). Once spent, further
	// invalid outcomes of that client answer 429; valid requests are unaffected.
	// Default: ratelimit.FailureThrottle with DefaultInvalidPayloadPerMin.
	InvalidThrottle AuthThrottle

	// ProbeThrottle budgets, per client address, the requests that name a
	// well-formed but unknown (or disabled, or mismatching) endpoint. When it is
	// spent, such a request that would need a database lookup answers 429.
	// Default: ratelimit.FailureThrottle with DefaultProbesPerMin.
	ProbeThrottle AuthThrottle
	// Replay remembers the signatures of HMAC endpoints without a timestamp
	// header for the replay window (default: a bounded auth.ReplayCache). A hit
	// is logged as a possible replay but the request is still processed: an
	// identical valid alert is indistinguishable from a replay and must not be
	// refused (the pipeline's own deduplication collapses true duplicates).
	Replay *auth.ReplayCache

	// Queue provides backpressure and the claimer wake-up; nil disables both.
	Queue QueueState
	// Metrics may be nil (no-op).
	Metrics Metrics
	// Logger is the base logger (slog.Default when nil).
	Logger *slog.Logger
	// ClientIP resolves the client address (middleware.ClientIPResolver.ClientIP);
	// the peer address when nil.
	ClientIP func(*http.Request) string
	// OnSecretLoaded is called with every decrypted endpoint secret when it is
	// loaded, so the app can register it with the log redactor
	// (default logging.RegisterSecret).
	OnSecretLoaded func(secret string)
	// SecretAAD builds the AAD of an encrypted column (default secrets.SecretAAD).
	SecretAAD func(table, column, rowID string) string
	// Now is the clock (default time.Now).
	Now func() time.Time

	// MaxBodyBytes is ingest.max_body_bytes.
	MaxBodyBytes int64
	// RequireContentType is ingest.require_content_type.
	RequireContentType bool
	// ReplayWindow is ingest.replay_window, the default for HMAC endpoints that
	// have a timestamp header but no window of their own.
	ReplayWindow time.Duration
	// CacheTTL is ingest.endpoint_cache_ttl; 0 disables the cache.
	CacheTTL time.Duration
	// MaxQueueDepth is queue.max_depth; <= 0 disables the backpressure check.
	MaxQueueDepth int64
	// RetryAfter is queue.retry_after, sent with backpressure and transient 503s.
	RetryAfter time.Duration
}

func (c *Config) applyDefaults() error {
	switch {
	case c.Endpoints == nil:
		return errors.New("ingest: Endpoints is required")
	case c.Secrets == nil:
		return errors.New("ingest: Secrets is required")
	case c.Box == nil:
		return errors.New("ingest: Box is required")
	case c.Pipeline == nil:
		return errors.New("ingest: Pipeline is required")
	case c.ProviderRegistered == nil:
		return errors.New("ingest: ProviderRegistered is required")
	case c.Throttle == nil:
		return errors.New("ingest: Throttle is required")
	}
	if c.Metrics == nil {
		c.Metrics = nopMetrics{}
	}
	if c.Logger == nil {
		c.Logger = slog.Default()
	}
	if c.ClientIP == nil {
		c.ClientIP = peerIP
	}
	if c.OnSecretLoaded == nil {
		c.OnSecretLoaded = logging.RegisterSecret
	}
	if c.SecretAAD == nil {
		c.SecretAAD = secrets.SecretAAD
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.ProbeThrottle == nil {
		c.ProbeThrottle = ratelimit.NewFailureThrottle(DefaultProbesPerMin, c.Now)
	}
	if c.InvalidThrottle == nil {
		c.InvalidThrottle = ratelimit.NewFailureThrottle(DefaultInvalidPayloadPerMin, c.Now)
	}
	if c.Replay == nil {
		c.Replay = auth.NewReplayCache(0)
	}
	if c.MaxBodyBytes <= 0 {
		c.MaxBodyBytes = DefaultMaxBodyBytes
	}
	if c.ReplayWindow <= 0 {
		c.ReplayWindow = DefaultReplayWindow
	}
	if c.RetryAfter <= 0 {
		c.RetryAfter = DefaultRetryAfter
	}
	return nil
}

type nopMetrics struct{}

func (nopMetrics) WebhookRequest(string, string, int) {}
func (nopMetrics) AuthFailure(string, string)         {}
func (nopMetrics) RateLimitRejection(string)          {}

func peerIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}
