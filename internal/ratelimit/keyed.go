// Package ratelimit provides one keyed, evicting rate limiter used by ingest, login and the queue.
//
// Keys live in a map plus an intrusive recency list (most recent first), so
// inserting, touching and evicting are O(1): at the cap an insert evicts the
// least recently used key and at most evictPerInsert idle keys, never walking
// the whole table under the lock.
//
// Concurrency: a Keyed limiter guards its map and every per-key state with one
// mutex; it is safe for concurrent use. The wrappers (FailureThrottle and
// NewPerMinute) hold no state of their own.
package ratelimit

import (
	"container/list"
	"context"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

const (
	// DefaultIdleTTL is how long an unused key is kept before eviction.
	DefaultIdleTTL = time.Hour
	// DefaultJanitorInterval is how often Janitor evicts idle keys.
	DefaultJanitorInterval = 5 * time.Minute
	// DefaultMaxKeys bounds memory when keys are attacker-controlled (client IPs).
	DefaultMaxKeys = 100_000
)

// Config configures a Keyed limiter.
type Config struct {
	// Limit and Burst are the default bucket of every key.
	Limit rate.Limit
	Burst int
	// IdleTTL is the idle time after which a key is evicted (default DefaultIdleTTL).
	IdleTTL time.Duration
	// MaxKeys caps the number of live keys (default DefaultMaxKeys). When the cap
	// is hit the least recently used key is evicted (O(1)).
	MaxKeys int
	// Now is the clock (default time.Now).
	Now func() time.Time
}

// evictPerInsert bounds the idle keys dropped by one insert.
const evictPerInsert = 4

type entry struct {
	key          string
	elem         *list.Element
	lim          *rate.Limiter
	limit        rate.Limit
	burst        int
	lastUsed     time.Time
	blockedUntil time.Time
}

// Keyed is a collection of token buckets addressed by string key with idle eviction.
type Keyed struct {
	cfg Config

	mu      sync.Mutex
	entries map[string]*entry
	lru     *list.List // *entry, front = most recently used
}

// NewKeyed builds a Keyed limiter. Zero-valued optional fields get defaults.
func NewKeyed(cfg Config) *Keyed {
	if cfg.IdleTTL <= 0 {
		cfg.IdleTTL = DefaultIdleTTL
	}
	if cfg.MaxKeys <= 0 {
		cfg.MaxKeys = DefaultMaxKeys
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Keyed{cfg: cfg, entries: make(map[string]*entry), lru: list.New()}
}

// get returns the entry for key, creating it with (limit, burst) and updating
// the bucket parameters when they changed. Callers hold k.mu.
func (k *Keyed) get(key string, limit rate.Limit, burst int, now time.Time) *entry {
	e, ok := k.entries[key]
	if !ok {
		k.makeRoom(now)
		e = &entry{key: key, lim: rate.NewLimiter(limit, burst), limit: limit, burst: burst}
		e.elem = k.lru.PushFront(e)
		k.entries[key] = e
	} else {
		if e.limit != limit || e.burst != burst {
			e.lim.SetLimitAt(now, limit)
			e.lim.SetBurstAt(now, burst)
			e.limit, e.burst = limit, burst
		}
		k.lru.MoveToFront(e.elem)
	}
	e.lastUsed = now
	return e
}

func (k *Keyed) remove(e *entry) {
	k.lru.Remove(e.elem)
	delete(k.entries, e.key)
}

// makeRoom drops a bounded number of idle keys from the cold end of the list
// and, when the table is still full, the least recently used key. Callers hold
// k.mu. The work is O(1) whatever the table size.
func (k *Keyed) makeRoom(now time.Time) {
	k.evictIdleLocked(now, evictPerInsert)
	if len(k.entries) >= k.cfg.MaxKeys {
		if back := k.lru.Back(); back != nil {
			k.remove(back.Value.(*entry))
		}
	}
}

// evictIdleLocked removes up to limit idle keys (limit < 0: no bound) from the
// cold end; it stops at the first key that is in use or still blocked, because
// the list is ordered by last use.
func (k *Keyed) evictIdleLocked(now time.Time, limit int) int {
	n := 0
	for limit < 0 || n < limit {
		back := k.lru.Back()
		if back == nil {
			break
		}
		e := back.Value.(*entry)
		if now.Sub(e.lastUsed) <= k.cfg.IdleTTL || now.Before(e.blockedUntil) {
			break
		}
		k.remove(e)
		n++
	}
	return n
}

// Allow takes one token from key's default bucket and reports whether one was available.
func (k *Keyed) Allow(key string) bool {
	ok, _ := k.Take(key, k.cfg.Limit, k.cfg.Burst)
	return ok
}

// Take takes one token from key's bucket with the given parameters (changing
// them on the fly when they differ from the previous call). When no token is
// available it returns false and how long until one will be.
func (k *Keyed) Take(key string, limit rate.Limit, burst int) (ok bool, retryAfter time.Duration) {
	now := k.cfg.Now()
	k.mu.Lock()
	defer k.mu.Unlock()
	e := k.get(key, limit, burst, now)
	if wait := e.blockedUntil.Sub(now); wait > 0 {
		return false, wait
	}
	r := e.lim.ReserveN(now, 1)
	if !r.OK() {
		return false, 0
	}
	if d := r.DelayFrom(now); d > 0 {
		r.CancelAt(now)
		return false, d
	}
	return true, 0
}

// Peek reports whether key's default bucket currently holds at least one token,
// without consuming it and without creating state for unknown keys.
func (k *Keyed) Peek(key string) bool {
	now := k.cfg.Now()
	k.mu.Lock()
	defer k.mu.Unlock()
	e, ok := k.entries[key]
	if !ok {
		return k.cfg.Burst >= 1 && k.cfg.Limit > 0
	}
	if now.Before(e.blockedUntil) {
		return false
	}
	return e.lim.TokensAt(now) >= 1
}

// Reserve takes one token and returns how long the caller must wait before
// using it (zero when a token was free). cancel gives the token back; calling it
// after the wait elapsed is harmless. It is the primitive of the queue's
// per-destination limiter.
func (k *Keyed) Reserve(key string, limit rate.Limit, burst int) (wait time.Duration, cancel func()) {
	now := k.cfg.Now()
	k.mu.Lock()
	defer k.mu.Unlock()
	e := k.get(key, limit, burst, now)
	r := e.lim.ReserveN(now, 1)
	if !r.OK() {
		return time.Duration(1<<63 - 1), func() {}
	}
	wait = r.DelayFrom(now)
	if b := e.blockedUntil.Sub(now); b > wait {
		wait = b
	}
	return wait, func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		r.CancelAt(k.cfg.Now())
	}
}

// Block makes every later Take and Reserve on key wait (or fail) until at
// least until. It never shortens an existing block.
func (k *Keyed) Block(key string, until time.Time) {
	now := k.cfg.Now()
	k.mu.Lock()
	defer k.mu.Unlock()
	e := k.get(key, k.cfg.Limit, k.cfg.Burst, now)
	if until.After(e.blockedUntil) {
		e.blockedUntil = until
	}
}

// Len returns the number of live keys.
func (k *Keyed) Len() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.entries)
}

// Evict removes keys idle for longer than IdleTTL and returns how many were removed.
func (k *Keyed) Evict() int {
	now := k.cfg.Now()
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.evictIdleLocked(now, -1)
}

// Janitor evicts idle keys every interval (DefaultJanitorInterval when <= 0)
// until ctx is done. The caller owns the goroutine: run it as `go k.Janitor(...)`
// under a WaitGroup, or call it synchronously in a runner.
func (k *Keyed) Janitor(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = DefaultJanitorInterval
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			k.Evict()
		}
	}
}

// TakeDefault is Take with the limiter's default bucket parameters.
func (k *Keyed) TakeDefault(key string) (ok bool, retryAfter time.Duration) {
	return k.Take(key, k.cfg.Limit, k.cfg.Burst)
}
