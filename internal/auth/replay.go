package auth

import (
	"container/list"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// DefaultReplayCacheSize bounds the seen-signature cache.
const DefaultReplayCacheSize = 20_000

// NeedsReplayCache reports whether a verified request of a must be checked
// against the seen-signature cache: an HMAC endpoint without a timestamp header
// has no freshness in its signature (Grafana's default), so an identical signed
// request could otherwise be replayed at any later time.
func NeedsReplayCache(a domain.EndpointAuth) bool {
	return a.Mode == domain.AuthHMAC && a.TimestampHeader == ""
}

// ReplayKey returns the cache key of a signed request: the endpoint id and the
// signature header value, or "" when the header is absent (the request failed
// verification and never reaches the cache).
func ReplayKey(endpointID string, a domain.EndpointAuth, h http.Header) string {
	name := a.SignatureHeader
	if name == "" {
		name = DefaultSignatureHeader
	}
	v, found, ambiguous := single(h, name)
	if !found || ambiguous {
		return ""
	}
	return endpointID + "|" + strings.ToLower(v)
}

// ReplayCache remembers signatures for a replay window. It is bounded: when
// full the oldest entry is dropped, in O(1).
//
// Concurrency: safe for concurrent use.
type ReplayCache struct {
	max int

	mu sync.Mutex
	m  map[string]*list.Element // guarded by mu
	l  *list.List               // guarded by mu; *replayEntry, front = newest
}

type replayEntry struct {
	key     string
	expires time.Time
}

// NewReplayCache returns a cache holding at most limit signatures
// (DefaultReplayCacheSize when limit <= 0).
func NewReplayCache(limit int) *ReplayCache {
	if limit <= 0 {
		limit = DefaultReplayCacheSize
	}
	return &ReplayCache{max: limit, m: make(map[string]*list.Element), l: list.New()}
}

// Seen reports whether key was remembered and has not expired at now.
func (c *ReplayCache) Seen(key string, now time.Time) bool {
	if key == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.m[key]
	if !ok {
		return false
	}
	if !now.Before(el.Value.(*replayEntry).expires) {
		c.l.Remove(el)
		delete(c.m, key)
		return false
	}
	return true
}

// Remember records key until now+window. Remembering an existing key extends it.
func (c *ReplayCache) Remember(key string, window time.Duration, now time.Time) {
	if key == "" || window <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.m[key]; ok {
		el.Value.(*replayEntry).expires = now.Add(window)
		c.l.MoveToFront(el)
		return
	}
	// Drop expired entries from the cold end (bounded), then the oldest if full.
	for range 4 {
		back := c.l.Back()
		if back == nil || now.Before(back.Value.(*replayEntry).expires) {
			break
		}
		c.drop(back)
	}
	if len(c.m) >= c.max {
		c.drop(c.l.Back())
	}
	c.m[key] = c.l.PushFront(&replayEntry{key: key, expires: now.Add(window)})
}

func (c *ReplayCache) drop(el *list.Element) {
	delete(c.m, el.Value.(*replayEntry).key)
	c.l.Remove(el)
}

// Len returns the number of remembered signatures (expired ones included until swept).
func (c *ReplayCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.m)
}
