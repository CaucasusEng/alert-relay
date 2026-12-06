package queue

import (
	"math/rand/v2"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/NoobforAl/alert-relay/internal/provider"
)

const (
	// limiterIdleTTL is how long an unused bucket is kept.
	limiterIdleTTL = time.Hour
	// limiterPruneEvery is the minimum time between two lazy eviction sweeps.
	limiterPruneEvery = 5 * time.Minute
)

// KeyedLimiter is the production Limiter: one golang.org/x/time/rate token
// bucket per LimitSpec.Key, created on first use with the spec's refill
// interval and burst, plus per-key "blocked until" deadlines for provider
// retry_after. It is safe for concurrent use. Idle buckets are evicted lazily
// during Reserve (no goroutine).
type KeyedLimiter struct {
	mu        sync.Mutex
	buckets   map[string]*bucket
	blocked   map[string]time.Time
	lastPrune time.Time
	jitter    func(max time.Duration) time.Duration
}

type bucket struct {
	lim     *rate.Limiter
	every   time.Duration
	burst   int
	lastUse time.Time
}

// LimiterOption configures a KeyedLimiter.
type LimiterOption func(*KeyedLimiter)

// WithJitter replaces the jitter source. fn returns a delay in [0, max); tests
// use it to make waits deterministic.
func WithJitter(fn func(max time.Duration) time.Duration) LimiterOption {
	return func(l *KeyedLimiter) { l.jitter = fn }
}

var _ Limiter = (*KeyedLimiter)(nil)

// NewLimiter returns an empty KeyedLimiter.
func NewLimiter(opts ...LimiterOption) *KeyedLimiter {
	l := &KeyedLimiter{
		buckets: make(map[string]*bucket),
		blocked: make(map[string]time.Time),
		jitter:  randomJitter,
	}
	for _, o := range opts {
		o(l)
	}
	return l
}

// randomJitter returns a uniform random duration in [0, max). Jitter only
// spreads load; it is not a security control, so math/rand/v2 is intended.
func randomJitter(maxJitter time.Duration) time.Duration {
	if maxJitter <= 0 {
		return 0
	}
	return rand.N(maxJitter) // #nosec G404 -- load spreading, not security
}

// Reserve takes one token from every bucket named by specs and returns the
// longest wait (including each spec's random jitter and any Block deadline of
// its key). cancel gives every token back; it is idempotent. A spec with an
// empty key or a non-positive Every is ignored (no limit).
func (l *KeyedLimiter) Reserve(specs []provider.LimitSpec, now time.Time) (time.Duration, func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(now)

	var wait time.Duration
	held := make([]*rate.Reservation, 0, len(specs))
	for _, spec := range specs {
		if spec.Key == "" || spec.Every <= 0 {
			continue
		}
		b := l.bucketFor(spec, now)
		r := b.lim.ReserveN(now, 1)
		if !r.OK() {
			continue
		}
		held = append(held, r)

		d := r.DelayFrom(now)
		if spec.Jitter > 0 {
			d += l.jitter(spec.Jitter)
		}
		if until, ok := l.blocked[spec.Key]; ok {
			if until.After(now) {
				d = max(d, until.Sub(now))
			} else {
				delete(l.blocked, spec.Key)
			}
		}
		wait = max(wait, d)
	}

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			for _, r := range held {
				r.CancelAt(now)
			}
		})
	}
	return wait, cancel
}

// Block makes every later Reserve naming key wait until at least until.
func (l *KeyedLimiter) Block(key string, until time.Time) {
	if key == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if cur, ok := l.blocked[key]; !ok || until.After(cur) {
		l.blocked[key] = until
	}
}

// bucketFor returns the bucket of spec, creating it or retuning its rate when
// the provider changed the spec. The caller holds l.mu.
func (l *KeyedLimiter) bucketFor(spec provider.LimitSpec, now time.Time) *bucket {
	burst := max(spec.Burst, 1)
	b, ok := l.buckets[spec.Key]
	switch {
	case !ok:
		b = &bucket{lim: rate.NewLimiter(rate.Every(spec.Every), burst), every: spec.Every, burst: burst}
		l.buckets[spec.Key] = b
	case b.every != spec.Every || b.burst != burst:
		b.lim.SetLimitAt(now, rate.Every(spec.Every))
		b.lim.SetBurstAt(now, burst)
		b.every, b.burst = spec.Every, burst
	}
	b.lastUse = now
	return b
}

// prune evicts buckets idle for more than limiterIdleTTL and expired Block
// entries. The caller holds l.mu.
func (l *KeyedLimiter) prune(now time.Time) {
	if now.Sub(l.lastPrune) < limiterPruneEvery {
		return
	}
	l.lastPrune = now
	for k, b := range l.buckets {
		if now.Sub(b.lastUse) > limiterIdleTTL {
			delete(l.buckets, k)
		}
	}
	for k, until := range l.blocked {
		if !until.After(now) {
			delete(l.blocked, k)
		}
	}
}

// size reports the number of live buckets (tests).
func (l *KeyedLimiter) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}
