package queue

import (
	"time"

	"github.com/cenkalti/backoff/v7"
)

// maxBackoffSteps bounds the NextBackOff calls of one Delay. The schedule has
// reached its cap long before this (the default needs 7 steps), so larger
// attempt numbers are answered with the same value as this one.
const maxBackoffSteps = 64

// backOffSource is the part of backoff.BackOff the schedule uses. It is an
// interface so a test can inject a source that reports backoff.Stop.
type backOffSource interface {
	NextBackOff() time.Duration
}

// exponential implements Backoff on cenkalti/backoff/v7. Only the schedule
// math is used: the queue persists next_attempt_at itself and never retries
// in-process, so the library's retry and timer machinery is not involved.
type exponential struct {
	cfg BackoffConfig
	// newSource builds a fresh source per Delay call (ExponentialBackOff is
	// not safe for concurrent use and carries state between calls).
	newSource func(BackoffConfig) backOffSource
}

// NewBackoff returns the production Backoff for cfg. Invalid fields fall back
// to the defaults. The result is safe for concurrent use.
func NewBackoff(cfg BackoffConfig) Backoff {
	return &exponential{cfg: cfg.withDefaults(), newSource: newExponentialSource}
}

func newExponentialSource(cfg BackoffConfig) backOffSource {
	b := &backoff.ExponentialBackOff{
		InitialInterval:     cfg.Initial,
		RandomizationFactor: cfg.Jitter,
		Multiplier:          cfg.Multiplier,
		MaxInterval:         cfg.Max,
	}
	b.Reset()
	return b
}

// Delay returns the wait after the attempt-th counted failure. It builds an
// ExponentialBackOff, calls NextBackOff attempt times and returns the last
// value. The result never exceeds the configured maximum (the library caps the
// nominal interval, not the randomized one) and is never a "stop" value: if
// the library reports backoff.Stop or a non-positive value, Delay answers with
// the maximum.
func (b *exponential) Delay(attempt int) time.Duration {
	attempt = min(max(attempt, 1), maxBackoffSteps)
	src := b.newSource(b.cfg)
	var d time.Duration
	for range attempt {
		d = src.NextBackOff()
		if d == backoff.Stop || d <= 0 {
			return b.cfg.Max
		}
	}
	return min(d, b.cfg.Max)
}
