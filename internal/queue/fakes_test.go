package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// fakeOutbox is an in-memory OutboxRepo that mimics the claim, settle and
// lease semantics (the real store is tested in storetest).
type fakeOutbox struct {
	store.OutboxRepo // unimplemented methods panic

	mu       sync.Mutex
	now      func() time.Time
	rows     map[string]*domain.Delivery
	attempts map[string][]domain.Attempt
	settles  []store.Settlement

	claimErr    error
	claimCalls  int
	statsErr    error
	statsCalls  int
	settleErr   func(store.Settlement) error
	lastClaimed []string
}

func newFakeOutbox(now func() time.Time) *fakeOutbox {
	return &fakeOutbox{now: now, rows: map[string]*domain.Delivery{}, attempts: map[string][]domain.Attempt{}}
}

func (o *fakeOutbox) add(d domain.Delivery) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if d.Status == "" {
		d.Status = domain.DeliveryPending
	}
	o.rows[d.ID] = &d
}

func (o *fakeOutbox) row(id string) domain.Delivery {
	o.mu.Lock()
	defer o.mu.Unlock()
	return *o.rows[id]
}

func (o *fakeOutbox) attemptLog(id string) []domain.Attempt {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.attempts[id])
}

func (o *fakeOutbox) setClaimErr(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.claimErr = err
}

func (o *fakeOutbox) Claim(_ context.Context, p store.ClaimParams) ([]domain.Delivery, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.claimCalls++
	if o.claimErr != nil {
		return nil, o.claimErr
	}
	var due []*domain.Delivery
	for _, r := range o.rows {
		switch {
		case r.Status == domain.DeliveryPending && !r.NextAttemptAt.After(p.Now):
			due = append(due, r)
		case r.Status == domain.DeliveryLeased && !r.LeaseUntil.After(p.Now):
			due = append(due, r)
		}
	}
	slices.SortFunc(due, func(a, b *domain.Delivery) int {
		if c := a.NextAttemptAt.Compare(b.NextAttemptAt); c != 0 {
			return c
		}
		return compareStrings(a.ID, b.ID)
	})
	if len(due) > p.Limit {
		due = due[:p.Limit]
	}
	out := make([]domain.Delivery, 0, len(due))
	for _, r := range due {
		if r.Status == domain.DeliveryLeased {
			r.Attempts++
		}
		r.Status = domain.DeliveryLeased
		r.LeaseOwner = p.Owner
		r.LeaseUntil = p.Now.Add(p.Lease)
		r.UpdatedAt = p.Now
		out = append(out, *r)
		o.lastClaimed = append(o.lastClaimed, r.ID)
	}
	return out, nil
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func (o *fakeOutbox) Settle(_ context.Context, s store.Settlement) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.settles = append(o.settles, s)
	if o.settleErr != nil {
		if err := o.settleErr(s); err != nil {
			return err
		}
	}
	r, ok := o.rows[s.DeliveryID]
	if !ok || r.Status != domain.DeliveryLeased || r.LeaseOwner != s.LeaseOwner {
		return store.ErrLeaseLost
	}
	switch s.Kind {
	case store.SettleDelivered:
		r.Status = domain.DeliveryDelivered
		r.DeliveredAt = s.Now
		r.ProviderMessageID = s.ProviderMessageID
	case store.SettleRetry:
		r.Status = domain.DeliveryPending
		r.Attempts++
		r.NextAttemptAt = s.NextAttemptAt
	case store.SettleDefer:
		r.Status = domain.DeliveryPending
		r.NextAttemptAt = s.NextAttemptAt
	case store.SettleDead:
		r.Status = domain.DeliveryDead
		r.DeadReason = s.DeadReason
		if s.DeadReason != "expired" {
			r.Attempts++
		}
	case store.SettleRelease:
		r.Status = domain.DeliveryPending
		r.NextAttemptAt = s.Now
	}
	r.LeaseOwner, r.LeaseUntil = "", time.Time{}
	r.LastError, r.LastErrorKind = s.LastError, s.LastErrorKind
	r.UpdatedAt = s.Now
	if s.Attempt.Outcome != "" {
		o.attempts[s.DeliveryID] = append(o.attempts[s.DeliveryID], s.Attempt)
	}
	return nil
}

func (o *fakeOutbox) Get(_ context.Context, id string) (domain.Delivery, []domain.Attempt, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	r, ok := o.rows[id]
	if !ok {
		return domain.Delivery{}, nil, store.ErrNotFound
	}
	return *r, slices.Clone(o.attempts[id]), nil
}

func (o *fakeOutbox) Stats(context.Context) (store.QueueStats, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.statsCalls++
	if o.statsErr != nil {
		return store.QueueStats{}, o.statsErr
	}
	var st store.QueueStats
	for _, r := range o.rows {
		switch r.Status {
		case domain.DeliveryPending:
			st.Pending++
		case domain.DeliveryLeased:
			st.Leased++
		case domain.DeliveryDead:
			st.Dead++
		}
	}
	return st, nil
}

type fakeConns struct {
	store.ConnectionRepo
	mu    sync.Mutex
	conns map[string]domain.Connection
	gets  int
	err   error
}

func (c *fakeConns) Get(_ context.Context, id string) (domain.Connection, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gets++
	if c.err != nil {
		return domain.Connection{}, c.err
	}
	conn, ok := c.conns[id]
	if !ok {
		return domain.Connection{}, store.ErrNotFound
	}
	return conn, nil
}

type fakeEndpoints struct {
	store.EndpointRepo
	mu      sync.Mutex
	patches map[string][]json.RawMessage
}

func (e *fakeEndpoints) PatchDestination(_ context.Context, id string, patch json.RawMessage) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.patches[id] = append(e.patches[id], patch)
	return nil
}

type fakeMaint struct {
	store.MaintenanceRepo
	mu      sync.Mutex
	calls   []store.PurgeParams
	times   []time.Time
	results []store.PurgeResult // consumed in order; the last repeats
	err     error
}

func (m *fakeMaint) Purge(_ context.Context, p store.PurgeParams) (store.PurgeResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, p)
	m.times = append(m.times, time.Now())
	if m.err != nil {
		return store.PurgeResult{}, m.err
	}
	if len(m.results) == 0 {
		return store.PurgeResult{}, nil
	}
	i := min(len(m.calls)-1, len(m.results)-1)
	return m.results[i], nil
}

// callCount returns how many times Purge was called.
func (m *fakeMaint) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.calls)
}

// snapshot returns copies of the recorded Purge parameters and call times.
func (m *fakeMaint) snapshot() ([]store.PurgeParams, []time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]store.PurgeParams(nil), m.calls...), append([]time.Time(nil), m.times...)
}

// setResults sets the scripted Purge results.
func (m *fakeMaint) setResults(r []store.PurgeResult) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.results = r
}

type fakeStore struct {
	outbox *fakeOutbox
	conns  *fakeConns
	eps    *fakeEndpoints
	maint  *fakeMaint
}

func (s *fakeStore) Outbox() store.OutboxRepo           { return s.outbox }
func (s *fakeStore) Connections() store.ConnectionRepo  { return s.conns }
func (s *fakeStore) Endpoints() store.EndpointRepo      { return s.eps }
func (s *fakeStore) Maintenance() store.MaintenanceRepo { return s.maint }

// fakeMetrics records every call as "name:label:label".
type fakeMetrics struct {
	mu     sync.Mutex
	events []string
	depth  [3]int64
}

func (m *fakeMetrics) rec(format string, args ...any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, fmt.Sprintf(format, args...))
}

func (m *fakeMetrics) count(event string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, e := range m.events {
		if e == event {
			n++
		}
	}
	return n
}

func (m *fakeMetrics) DeliveryResult(p, r string) { m.rec("result:%s:%s", p, r) }
func (m *fakeMetrics) DeliveryRetry(p string)     { m.rec("retry:%s", p) }
func (m *fakeMetrics) DeadLetter(p, r string)     { m.rec("dead:%s:%s", p, r) }
func (m *fakeMetrics) DeliveryDuration(p, r string, _ time.Duration) {
	m.rec("duration:%s:%s", p, r)
}
func (m *fakeMetrics) QueueDepth(p, l, d int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.depth = [3]int64{p, l, d}
}

// queueDepth returns the last values reported to QueueDepth.
func (m *fakeMetrics) queueDepth() [3]int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.depth
}

func (m *fakeMetrics) RetentionDeleted(t string, n int64) { m.rec("retention:%s:%d", t, n) }

// step is one scripted provider response.
type step func(ctx context.Context, dest provider.Destination, msg provider.Message) (provider.Result, error)

func okStep(id string) step {
	return func(context.Context, provider.Destination, provider.Message) (provider.Result, error) {
		return provider.Result{ProviderMessageID: id}, nil
	}
}

func failStep(err error) step {
	return func(context.Context, provider.Destination, provider.Message) (provider.Result, error) {
		return provider.Result{}, err
	}
}

func blockUntilCancelled() step {
	return func(ctx context.Context, _ provider.Destination, _ provider.Message) (provider.Result, error) {
		<-ctx.Done()
		return provider.Result{}, ctx.Err()
	}
}

type sendCall struct {
	at   time.Time
	dest provider.Destination
	msg  provider.Message
}

// fakeProvider replays a script: call i runs script[min(i, len-1)].
type fakeProvider struct {
	name   string
	mu     sync.Mutex
	script []step
	calls  []sendCall
	cfgErr error
}

func (p *fakeProvider) Name() string                             { return p.name }
func (p *fakeProvider) ValidateConfig(json.RawMessage) error     { return p.cfgErr }
func (p *fakeProvider) DefaultTemplate(domain.SourceKind) string { return "x" }
func (p *fakeProvider) MaxMessageLength() int                    { return 4096 }
func (p *fakeProvider) Escape(s string) string                   { return s }

func (p *fakeProvider) Send(ctx context.Context, dest provider.Destination, msg provider.Message) (provider.Result, error) {
	p.mu.Lock()
	p.calls = append(p.calls, sendCall{at: time.Now(), dest: dest, msg: msg})
	i := len(p.calls) - 1
	s := step(okStep("m"))
	if len(p.script) > 0 {
		s = p.script[min(i, len(p.script)-1)]
	}
	p.mu.Unlock()
	return s(ctx, dest, msg)
}

func (p *fakeProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

func (p *fakeProvider) callsCopy() []sendCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.calls)
}

// limitedProvider adds RateLimited to fakeProvider.
type limitedProvider struct {
	*fakeProvider
	specs []provider.LimitSpec
}

func (p *limitedProvider) RateLimits(provider.Destination) []provider.LimitSpec { return p.specs }

// fakeLimiter returns a fixed wait.
type fakeLimiter struct {
	mu        sync.Mutex
	wait      time.Duration
	reserved  int
	cancelled int
	blocked   map[string]time.Time
}

func (l *fakeLimiter) Reserve(_ []provider.LimitSpec, _ time.Time) (time.Duration, func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reserved++
	return l.wait, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.cancelled++
	}
}

func (l *fakeLimiter) Block(key string, until time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.blocked == nil {
		l.blocked = map[string]time.Time{}
	}
	l.blocked[key] = until
}

// harness wires an Engine to the fakes. Its clock is time.Now, which inside a
// synctest bubble is the fake clock.
type harness struct {
	ob   *fakeOutbox
	st   *fakeStore
	prov *fakeProvider
	reg  provider.Registry
	met  *fakeMetrics
	q    *Engine
}

func testConfig() Config {
	return Config{
		Workers:          2,
		ClaimBatch:       10,
		PollInterval:     500 * time.Millisecond,
		LeaseDuration:    2 * time.Minute,
		SendTimeout:      60 * time.Second,
		MaxAttempts:      3,
		MaxInlineWait:    2 * time.Second,
		StatsInterval:    5 * time.Second,
		HeartbeatTimeout: 15 * time.Second,
		Retention: RetentionConfig{
			Deliveries: 24 * time.Hour, Requests: 24 * time.Hour, Payloads: 6 * time.Hour,
			IdempotencyWindow: 2 * time.Minute, CleanupInterval: time.Minute,
			BatchSize: 100, BatchPause: 50 * time.Millisecond,
		},
	}
}

// newHarness builds the engine; mod may replace dependencies or the provider.
func newHarness(t *testing.T, cfg Config, script []step, mod func(h *harness, d *Deps)) *harness {
	t.Helper()
	h := &harness{met: &fakeMetrics{}}
	h.ob = newFakeOutbox(time.Now)
	h.st = &fakeStore{
		outbox: h.ob,
		conns:  &fakeConns{conns: map[string]domain.Connection{}},
		eps:    &fakeEndpoints{patches: map[string][]json.RawMessage{}},
		maint:  &fakeMaint{},
	}
	h.prov = &fakeProvider{name: "fake", script: script}
	h.reg = provider.NewRegistry()
	require.NoError(t, h.reg.Register(h.prov, provider.Meta{DisplayName: "Fake"}))

	deps := Deps{
		Store:     h.st,
		Providers: h.reg,
		Backoff:   NewBackoff(BackoffConfig{Initial: 10 * time.Second, Max: 15 * time.Minute, Multiplier: 2, Jitter: 0}),
		Metrics:   h.met,
		Sanitize:  func(err error) error { return err },
		Rand:      func() float64 { return 1 },
		OpenSecret: func(c domain.Connection) (secrets.Secret, error) {
			return secrets.Secret("tok-" + c.ID), nil
		},
	}
	if mod != nil {
		mod(h, &deps)
	}
	q, err := New(cfg, deps)
	require.NoError(t, err)
	h.q = q
	return h
}

// delivery returns a pending row due now.
func delivery(id string) domain.Delivery {
	now := time.Now()
	return domain.Delivery{
		ID:            id,
		EndpointID:    "ep1",
		Provider:      "fake",
		Destination:   json.RawMessage(`{"chat_id":"1"}`),
		Message:       "hello",
		Dialect:       domain.DialectPlain,
		Status:        domain.DeliveryPending,
		MaxAttempts:   3,
		NextAttemptAt: now,
		CreatedAt:     now,
		ExpiresAt:     now.Add(6 * time.Hour),
	}
}

// stop shuts the engine down within a generous budget and fails on error.
func (h *harness) stop(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	require.NoError(t, h.q.Shutdown(ctx))
}

var errBoom = errors.New("boom")
