// Package queue runs the DB-backed outbox: claimer, workers, backoff, limiter,
// dead-lettering and the retention job.
package queue

import (
	"context"
	"time"

	"github.com/NoobforAl/alert-relay/internal/provider"
)

// Backoff computes the delay before the next counted retry. The production
// implementation wraps cenkalti/backoff/v7 ExponentialBackOff (schedule math only).
type Backoff interface {
	// Delay returns the wait after the attempt-th counted failure (attempt >= 1),
	// randomized, never above the configured maximum.
	Delay(attempt int) time.Duration
}

// Limiter enforces the provider's LimitSpec buckets (x/time/rate underneath).
type Limiter interface {
	// Reserve takes one token from every bucket and returns the longest wait.
	// cancel returns all tokens (used when the worker defers instead of waiting).
	Reserve(specs []provider.LimitSpec, now time.Time) (wait time.Duration, cancel func())
	// Block makes every later Reserve on key wait until at least `until`
	// (honouring a provider retry_after for the whole bucket).
	Block(key string, until time.Time)
}

// Queue is the running outbox engine.
type Queue interface {
	Start(ctx context.Context) error // claimer + workers + maintenance
	Wake()                           // an enqueue happened: poll now
	// Shutdown stops claiming, waits for in-flight sends until ctx expires, then
	// cancels them and releases their leases (SettleRelease).
	Shutdown(ctx context.Context) error
	Healthy() bool // claimer heartbeat is recent (readyz)
	Depth() int64  // cached pending+leased (backpressure)
}
