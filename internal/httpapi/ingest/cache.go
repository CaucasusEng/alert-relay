package ingest

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/store"
)

const (
	// maxCacheEntries bounds the positive entries (known endpoints).
	maxCacheEntries = 10_000
	// maxNegativeEntries bounds the negative entries (unknown ids) separately, so
	// a flood of random ids can never evict a live endpoint.
	maxNegativeEntries = 512
	// maxRealEntries bounds the set of ids recently seen as live endpoints.
	maxRealEntries = 10_000
	loadTimeout    = 5 * time.Second
	// staleWindow bounds how long a positive entry may be served after its TTL
	// while a client is over its probe budget, and how long an id counts as
	// "seen as a live endpoint".
	staleWindow = 10 * time.Minute
	// refreshInterval is the least time between two background refreshes of one
	// stale entry, whatever the clients' budgets.
	refreshInterval = 5 * time.Second
)

// errLoadRefused is returned by get when the id is not cached and the caller's
// gate refused a database load.
var errLoadRefused = errors.New("ingest: endpoint load refused")

type cachedSecret struct {
	value     secrets.Secret
	expiresAt time.Time // zero = never
}

// entry is one endpoint with its decrypted valid secrets. found=false is a
// negative entry (unknown id), cached for the same TTL so id probing does not
// reach the database.
type entry struct {
	found    bool
	ep       domain.Endpoint
	secrets  []cachedSecret
	loadedAt time.Time
	lastTry  time.Time // last background refresh attempt of a stale entry; guarded by endpointCache.mu
}

// validSecrets returns the secrets still valid at now (a previous secret
// expires even while the entry stays cached).
func (e *entry) validSecrets(now time.Time) []secrets.Secret {
	out := make([]secrets.Secret, 0, len(e.secrets))
	for _, s := range e.secrets {
		if s.expiresAt.IsZero() || now.Before(s.expiresAt) {
			out = append(out, s.value)
		}
	}
	return out
}

type call struct {
	done chan struct{}
	e    *entry
	err  error
}

// lru is a bounded map with a recency list: add, touch and evict are O(1).
// It is not safe for concurrent use; endpointCache.mu guards it.
type lru struct {
	max int
	m   map[string]*list.Element // *lruItem
	l   *list.List               // front = most recently stored
}

type lruItem struct {
	id string
	e  *entry
}

func newLRU(limit int) *lru {
	return &lru{max: limit, m: make(map[string]*list.Element), l: list.New()}
}

func (c *lru) get(id string) (*entry, bool) {
	el, ok := c.m[id]
	if !ok {
		return nil, false
	}
	c.l.MoveToFront(el)
	return el.Value.(*lruItem).e, true
}

func (c *lru) put(id string, e *entry) {
	if el, ok := c.m[id]; ok {
		el.Value.(*lruItem).e = e
		c.l.MoveToFront(el)
		return
	}
	if len(c.m) >= c.max {
		if back := c.l.Back(); back != nil {
			delete(c.m, back.Value.(*lruItem).id)
			c.l.Remove(back)
		}
	}
	c.m[id] = c.l.PushFront(&lruItem{id: id, e: e})
}

func (c *lru) delete(id string) {
	if el, ok := c.m[id]; ok {
		c.l.Remove(el)
		delete(c.m, id)
	}
}

func (c *lru) clear() {
	clear(c.m)
	c.l.Init()
}

// endpointCache is a TTL cache of endpoint + decrypted secrets with
// single-flight loading. Known endpoints and unknown ids live in two separate
// bounded LRUs. All fields are guarded by mu.
type endpointCache struct {
	ttl       time.Duration
	now       func() time.Time
	endpoints EndpointStore
	secrets   SecretStore
	box       secrets.Box
	aad       func(table, column, rowID string) string
	onSecret  func(string)

	mu       sync.Mutex
	gen      uint64 // bumped by every invalidation so in-flight loads are not stored
	entries  *lru   // positive entries
	negative *lru   // unknown ids
	real     *lru   // ids seen as live endpoints (loaded or invalidated), for the probe gate
	inflight map[string]*call
}

func newEndpointCache(c Config) *endpointCache {
	return &endpointCache{
		ttl:       c.CacheTTL,
		now:       c.Now,
		endpoints: c.Endpoints,
		secrets:   c.Secrets,
		box:       c.Box,
		aad:       c.SecretAAD,
		onSecret:  c.OnSecretLoaded,
		entries:   newLRU(maxCacheEntries),
		negative:  newLRU(maxNegativeEntries),
		real:      newLRU(maxRealEntries),
		inflight:  make(map[string]*call),
	}
}

// lookup classifies the cached state of id at now: fresh is a usable entry
// (positive or negative); stale is a positive entry older than the TTL but
// still inside staleWindow. A negative entry past its TTL is dropped.
func (c *endpointCache) lookupLocked(id string, now time.Time) (fresh, stale *entry) {
	if c.ttl <= 0 {
		return nil, nil
	}
	if e, ok := c.negative.get(id); ok {
		if now.Sub(e.loadedAt) < c.ttl {
			return e, nil
		}
		c.negative.delete(id)
	}
	if e, ok := c.entries.get(id); ok {
		age := now.Sub(e.loadedAt)
		switch {
		case age < c.ttl:
			return e, nil
		case age < staleWindow:
			return nil, e
		}
		c.entries.delete(id)
	}
	return nil, nil
}

// seenRealLocked reports whether id was a live endpoint within staleWindow: it
// was loaded as one, or it was invalidated by the admin API (created or edited).
func (c *endpointCache) seenRealLocked(id string, now time.Time) bool {
	e, ok := c.real.get(id)
	return ok && e != nil && now.Sub(e.loadedAt) < staleWindow
}

func (c *endpointCache) markRealLocked(id string, now time.Time) {
	c.real.put(id, &entry{loadedAt: now})
}

// get returns the entry for id.
//
// A fresh cache hit is returned as is. For a miss, allowLoad (nil = always)
// says whether the caller's client may still probe unknown ids:
//   - a stale positive entry is served when the client is over budget (and a
//     single-flight refresh is started at most once per refreshInterval),
//     otherwise it is reloaded synchronously;
//   - an id that was a live endpoint within staleWindow is loaded whatever the
//     budget says, so a client that spent its probe budget can still deliver to
//     a real endpoint, including one created seconds ago;
//   - any other id is refused with errLoadRefused, without touching the
//     database, when the client is over budget.
func (c *endpointCache) get(ctx context.Context, id string, allowLoad func() bool) (*entry, error) {
	now := c.now()
	c.mu.Lock()
	fresh, stale := c.lookupLocked(id, now)
	if fresh != nil {
		c.mu.Unlock()
		return fresh, nil
	}
	if stale != nil && allowLoad != nil && !allowLoad() {
		if now.Sub(stale.lastTry) >= refreshInterval {
			stale.lastTry = now
			c.startRefreshLocked(ctx, id)
		}
		c.mu.Unlock()
		return stale, nil
	}
	if cl, ok := c.inflight[id]; ok {
		c.mu.Unlock()
		select {
		case <-cl.done:
			return cl.e, cl.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if stale == nil && allowLoad != nil && !c.seenRealLocked(id, now) && !allowLoad() {
		c.mu.Unlock()
		return nil, errLoadRefused
	}
	cl := &call{done: make(chan struct{})}
	c.inflight[id] = cl
	startGen := c.gen
	c.mu.Unlock()

	// The load is shared by every waiting request, so it must not die with the
	// first client that disconnects.
	c.runLoad(context.WithoutCancel(ctx), id, cl, startGen)
	return cl.e, cl.err
}

// startRefreshLocked starts a background single-flight reload of id (a no-op
// when one is already running). The caller holds mu.
func (c *endpointCache) startRefreshLocked(ctx context.Context, id string) {
	if _, running := c.inflight[id]; running {
		return
	}
	cl := &call{done: make(chan struct{})}
	c.inflight[id] = cl
	startGen := c.gen
	go c.runLoad(context.WithoutCancel(ctx), id, cl, startGen)
}

// runLoad performs the load of id under loadTimeout, publishes the result to
// the waiters of cl and stores it unless an invalidation happened meanwhile.
func (c *endpointCache) runLoad(ctx context.Context, id string, cl *call, startGen uint64) {
	lctx, cancel := context.WithTimeout(ctx, loadTimeout)
	cl.e, cl.err = c.load(lctx, id)
	cancel()

	now := c.now()
	c.mu.Lock()
	delete(c.inflight, id)
	if cl.err == nil {
		if cl.e.found {
			c.markRealLocked(id, now)
		}
		if c.ttl > 0 && c.gen == startGen {
			c.storeLocked(id, cl.e)
		}
	}
	c.mu.Unlock()
	close(cl.done)
}

func (c *endpointCache) storeLocked(id string, e *entry) {
	if e.found {
		c.negative.delete(id)
		c.entries.put(id, e)
		return
	}
	c.entries.delete(id)
	c.negative.put(id, e)
}

func (c *endpointCache) load(ctx context.Context, id string) (*entry, error) {
	now := c.now()
	ep, err := c.endpoints.Get(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return &entry{loadedAt: now}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load endpoint: %w", err)
	}
	e := &entry{found: true, ep: ep, loadedAt: now}
	if !ep.Enabled {
		return e, nil // never answers beyond 404, no need for its secrets
	}
	rows, err := c.secrets.Active(ctx, ep.ID, now)
	if err != nil {
		return nil, fmt.Errorf("load endpoint secrets: %w", err)
	}
	for _, row := range rows {
		plain, err := c.box.Open(row.Enc.KeyID, row.Enc.Blob, c.aad("endpoint_secrets", "secret_blob", row.ID))
		if err != nil {
			return nil, fmt.Errorf("open endpoint secret: %w", err)
		}
		s := secrets.Secret(plain)
		if c.onSecret != nil {
			c.onSecret(s.Reveal())
		}
		e.secrets = append(e.secrets, cachedSecret{value: s, expiresAt: row.ExpiresAt})
	}
	return e, nil
}

func (c *endpointCache) invalidate(id string) {
	c.mu.Lock()
	c.entries.delete(id)
	c.negative.delete(id)
	// An invalidated id was just created or edited by the admin API: it counts
	// as a live endpoint for the probe gate, so a client that spent its probe
	// budget can still reach it.
	c.markRealLocked(id, c.now())
	c.gen++
	c.mu.Unlock()
}

func (c *endpointCache) invalidateAll() {
	c.mu.Lock()
	c.entries.clear()
	c.negative.clear()
	c.gen++
	c.mu.Unlock()
}
