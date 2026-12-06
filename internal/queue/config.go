package queue

import "time"

// Config holds the queue.* and retention.* settings the engine needs. The
// composition root maps the application config onto it; zero values are
// replaced by the documented defaults (see DefaultConfig).
type Config struct {
	// Workers is the number of delivery goroutines (queue.workers).
	Workers int
	// ClaimBatch is the maximum rows claimed per poll (queue.claim_batch).
	ClaimBatch int
	// PollInterval is the claim loop period (queue.poll_interval).
	PollInterval time.Duration
	// LeaseDuration is the lease length of a claimed row (queue.lease_duration).
	LeaseDuration time.Duration
	// SendTimeout bounds one Provider.Send call (queue.send_timeout).
	SendTimeout time.Duration
	// MaxAttempts is the number of counted failures before dead-lettering
	// (queue.max_attempts). A row's own MaxAttempts wins when it is set.
	MaxAttempts int
	// MaxInlineWait is the longest a worker sleeps for a rate-limit token;
	// beyond it the row is deferred (queue.max_inline_wait).
	MaxInlineWait time.Duration

	// MaxDepth is queue.max_depth. It is optional and only used to refresh the
	// cached depth precisely when it comes within 5% of the limit.
	MaxDepth int64
	// StatsInterval is how often the claimer refreshes Depth and the queue
	// gauges from Outbox.Stats (default 5s).
	StatsInterval time.Duration
	// HeartbeatTimeout is how stale the claimer heartbeat may be before Healthy
	// reports false (default 15s).
	HeartbeatTimeout time.Duration

	// ReconcileInterval is how often the dispatch transport is repopulated from
	// the store (queue.redis.reconcile_interval; default 5s). It only matters
	// with a Dispatcher.
	ReconcileInterval time.Duration

	// Retention configures the maintenance job.
	Retention RetentionConfig
}

// RetentionConfig holds the retention.* settings and the idempotency window.
type RetentionConfig struct {
	// Deliveries: terminal deliveries older than this are deleted (retention.deliveries).
	Deliveries time.Duration
	// Requests: request-log rows older than this are deleted (retention.requests).
	Requests time.Duration
	// Payloads: raw payloads older than this are NULLed (retention.payloads).
	Payloads time.Duration
	// IdempotencyWindow: dedupe keys older than this are released (dedupe.idempotency_window).
	IdempotencyWindow time.Duration
	// CleanupInterval is the job period (retention.cleanup_interval).
	CleanupInterval time.Duration
	// BatchSize is the rows per purge statement (retention.batch_size).
	BatchSize int
	// BatchPause separates two batches of one run so the SQLite write lock is
	// never held back to back (default 50ms).
	BatchPause time.Duration
}

// BackoffConfig is the retry schedule (queue.backoff.*).
type BackoffConfig struct {
	Initial    time.Duration
	Max        time.Duration
	Multiplier float64
	// Jitter is the randomization factor: each delay is the nominal value
	// times a uniform factor in [1-Jitter, 1+Jitter], then capped at Max.
	Jitter float64
}

// DefaultConfig returns the defaults.
func DefaultConfig() Config {
	return Config{
		Workers:           4,
		ClaimBatch:        10,
		PollInterval:      500 * time.Millisecond,
		LeaseDuration:     2 * time.Minute,
		SendTimeout:       60 * time.Second,
		MaxAttempts:       12,
		MaxInlineWait:     2 * time.Second,
		StatsInterval:     5 * time.Second,
		HeartbeatTimeout:  15 * time.Second,
		ReconcileInterval: 5 * time.Second,
		Retention: RetentionConfig{
			Deliveries:        336 * time.Hour,
			Requests:          336 * time.Hour,
			Payloads:          72 * time.Hour,
			IdempotencyWindow: 2 * time.Minute,
			CleanupInterval:   15 * time.Minute,
			BatchSize:         1000,
			BatchPause:        50 * time.Millisecond,
		},
	}
}

// DefaultBackoffConfig returns the defaults.
func DefaultBackoffConfig() BackoffConfig {
	return BackoffConfig{Initial: 10 * time.Second, Max: 15 * time.Minute, Multiplier: 2, Jitter: 0.2}
}

// withDefaults fills every zero field from DefaultConfig.
func (c Config) withDefaults() Config {
	d := DefaultConfig()
	if c.Workers <= 0 {
		c.Workers = d.Workers
	}
	if c.ClaimBatch <= 0 {
		c.ClaimBatch = d.ClaimBatch
	}
	if c.PollInterval <= 0 {
		c.PollInterval = d.PollInterval
	}
	if c.LeaseDuration <= 0 {
		c.LeaseDuration = d.LeaseDuration
	}
	if c.SendTimeout <= 0 {
		c.SendTimeout = d.SendTimeout
	}
	if c.MaxAttempts <= 0 {
		c.MaxAttempts = d.MaxAttempts
	}
	if c.MaxInlineWait < 0 {
		c.MaxInlineWait = d.MaxInlineWait
	}
	if c.StatsInterval <= 0 {
		c.StatsInterval = d.StatsInterval
	}
	if c.HeartbeatTimeout <= 0 {
		c.HeartbeatTimeout = d.HeartbeatTimeout
	}
	if c.ReconcileInterval <= 0 {
		c.ReconcileInterval = d.ReconcileInterval
	}
	r := &c.Retention
	if r.Deliveries <= 0 {
		r.Deliveries = d.Retention.Deliveries
	}
	if r.Requests <= 0 {
		r.Requests = d.Retention.Requests
	}
	if r.Payloads <= 0 {
		r.Payloads = d.Retention.Payloads
	}
	if r.IdempotencyWindow <= 0 {
		r.IdempotencyWindow = d.Retention.IdempotencyWindow
	}
	if r.CleanupInterval <= 0 {
		r.CleanupInterval = d.Retention.CleanupInterval
	}
	if r.BatchSize <= 0 {
		r.BatchSize = d.Retention.BatchSize
	}
	if r.BatchPause < 0 {
		r.BatchPause = d.Retention.BatchPause
	}
	return c
}

// withDefaults fills invalid fields of the backoff schedule.
func (c BackoffConfig) withDefaults() BackoffConfig {
	d := DefaultBackoffConfig()
	if c.Initial <= 0 {
		c.Initial = d.Initial
	}
	if c.Max <= 0 {
		c.Max = d.Max
	}
	if c.Max < c.Initial {
		c.Max = c.Initial
	}
	if c.Multiplier <= 1 {
		c.Multiplier = d.Multiplier
	}
	c.Jitter = min(max(c.Jitter, 0), 1)
	return c
}
