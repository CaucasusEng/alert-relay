package ratelimit

import (
	"time"

	"golang.org/x/time/rate"
)

// perMinute converts a per-minute budget to a rate.
func perMinute(n int) rate.Limit { return rate.Limit(float64(n) / 60.0) }

// FailureThrottle is the per-client-IP authentication-failure throttle of the
// ingest handler: Blocked is checked before any secret work, Fail is called for
// every authentication failure and consumes one token.
type FailureThrottle struct {
	k *Keyed
}

// NewFailureThrottle builds a throttle allowing perMin failures per minute per
// key (burst equal to perMin). now may be nil (time.Now).
func NewFailureThrottle(perMin int, now func() time.Time) *FailureThrottle {
	if perMin < 1 {
		perMin = 1
	}
	return &FailureThrottle{k: NewKeyed(Config{Limit: perMinute(perMin), Burst: perMin, Now: now})}
}

// Blocked reports whether key has used up its failure budget. It consumes nothing.
func (t *FailureThrottle) Blocked(key string) bool { return !t.k.Peek(key) }

// Fail records one authentication failure for key.
func (t *FailureThrottle) Fail(key string) { t.k.Allow(key) }

// Keyed exposes the underlying limiter (for the janitor and tests).
func (t *FailureThrottle) Keyed() *Keyed { return t.k }

// NewPerMinute builds a keyed limiter whose every key gets perMin tokens per
// minute with a burst equal to perMin (the login limiter shape). now may be nil.
func NewPerMinute(perMin int, now func() time.Time) *Keyed {
	if perMin < 1 {
		perMin = 1
	}
	return NewKeyed(Config{Limit: perMinute(perMin), Burst: perMin, Now: now})
}
