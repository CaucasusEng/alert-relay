package queuetest

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/queue"
	"github.com/NoobforAl/alert-relay/internal/queue/redisq"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/store"
	"github.com/NoobforAl/alert-relay/internal/store/sqlite"
)

// Transport is the dispatch transport under test: nil New means the local
// backend (the engine polls the database).
type Transport struct {
	// New returns a fresh dispatcher over the shared transport state. Several
	// engines (restart, two instances) call it; closing one dispatcher must not
	// affect the others.
	New func(t testing.TB) queue.Dispatcher
	// Flush drops everything the transport holds (nil: not supported).
	Flush func()
	// Down and Up make the transport unreachable and reachable again (chaos
	// tests; nil: not supported). Up may restart it empty.
	Down func()
	Up   func()
}

// Backend names a transport factory; Setup runs once per test.
type Backend struct {
	Name  string
	Setup func(t *testing.T) *Transport
}

// LocalBackend is queue.driver=local.
func LocalBackend() Backend {
	return Backend{Name: "local", Setup: func(*testing.T) *Transport { return &Transport{} }}
}

// MemoryBackend is queue.driver=redis over the in-process fake client.
func MemoryBackend() Backend {
	return Backend{Name: "redis-memory", Setup: func(*testing.T) *Transport {
		m := redisq.NewMemory()
		return &Transport{
			New:   func(t testing.TB) queue.Dispatcher { return newDispatcher(t, noClose{m}) },
			Flush: m.Flush,
			Down:  func() { m.SetDown(true) },
			Up:    func() { m.SetDown(false) },
		}
	}}
}

// RedisBackend is queue.driver=redis over a real Redis (the shared container, a
// unique key prefix per test).
func RedisBackend() Backend {
	return Backend{Name: "redis", Setup: func(t *testing.T) *Transport {
		addr := RedisAddr(t)
		prefix := UniquePrefix(t)
		t.Cleanup(func() { Flush(t, addr, prefix) })
		return &Transport{
			New: func(t testing.TB) queue.Dispatcher {
				return newDispatcher(t, mustGoRedis(t, addr, prefix))
			},
			Flush: func() { Flush(t, addr, prefix) },
		}
	}}
}

// ServerBackend is queue.driver=redis over a dedicated container the test may
// stop and start (the chaos suite).
func ServerBackend() Backend {
	return Backend{Name: "redis-container", Setup: func(t *testing.T) *Transport {
		srv := StartServer(t)
		prefix := UniquePrefix(t)
		return &Transport{
			New: func(t testing.TB) queue.Dispatcher {
				return newDispatcher(t, mustGoRedis(t, srv.Addr, prefix))
			},
			Flush: func() { Flush(t, srv.Addr, prefix) },
			Down:  srv.Stop,
			Up:    srv.Start,
		}
	}}
}

// noClose keeps a shared in-process client alive when one dispatcher closes.
type noClose struct{ redisq.Client }

func (noClose) Close() error { return nil }

func mustGoRedis(t testing.TB, addr, prefix string) redisq.Client {
	t.Helper()
	c, err := redisq.NewGoRedis(redisq.Options{
		Addr: addr, KeyPrefix: prefix,
		DialTimeout: 500 * time.Millisecond, ReadTimeout: time.Second, WriteTimeout: time.Second,
	})
	require.NoError(t, err)
	return c
}

func newDispatcher(t testing.TB, c redisq.Client) queue.Dispatcher {
	t.Helper()
	d, err := redisq.NewDispatcher(t.Context(), redisq.DispatcherOptions{
		Client:        c,
		LeaseTimeout:  10 * time.Second,
		ProbeInterval: 100 * time.Millisecond,
		Logger:        slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	return d
}

// behaviour decides the outcome of the n-th (1-based) send of a delivery.
type behaviour func(ctx context.Context, id string, n int) (provider.Result, error)

// script is a provider that records every send and delegates to a behaviour.
type script struct {
	mu    sync.Mutex
	sends map[string]int
	by    behaviour
	// limits, when set, makes the provider rate limited.
	limits []provider.LimitSpec
}

func (p *script) Name() string                             { return "fake" }
func (p *script) ValidateConfig(json.RawMessage) error     { return nil }
func (p *script) DefaultTemplate(domain.SourceKind) string { return "x" }
func (p *script) MaxMessageLength() int                    { return 4096 }
func (p *script) Escape(s string) string                   { return s }

func (p *script) RateLimits(provider.Destination) []provider.LimitSpec { return p.limits }

func (p *script) Send(ctx context.Context, _ provider.Destination, msg provider.Message) (provider.Result, error) {
	p.mu.Lock()
	p.sends[msg.DeliveryID]++
	n := p.sends[msg.DeliveryID]
	p.mu.Unlock()
	if p.by == nil {
		return provider.Result{ProviderMessageID: "m-" + msg.DeliveryID}, nil
	}
	return p.by(ctx, msg.DeliveryID, n)
}

func (p *script) count(id string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sends[id]
}

func (p *script) total() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, c := range p.sends {
		n += c
	}
	return n
}

// snapshot returns a copy of the per-id send counts.
func (p *script) snapshot() map[string]int {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[string]int, len(p.sends))
	maps.Copy(out, p.sends)
	return out
}

// instance is one running engine with its dispatcher and decorated store.
type instance struct {
	q    *queue.Engine
	disp queue.Dispatcher
	ost  store.Store
}

// rig is a real SQLite store, a scripted provider and any number of engines
// over one Transport.
type rig struct {
	t    *testing.T
	st   store.Store
	tr   *Transport
	prov *script
	ep   domain.Endpoint
	cfg  queue.Config
	lim  queue.Limiter

	mu   sync.Mutex
	runs []*instance
}

type rigOption func(*rig)

func withBehaviour(b behaviour) rigOption { return func(r *rig) { r.prov.by = b } }
func withLimiter(l queue.Limiter, specs []provider.LimitSpec) rigOption {
	return func(r *rig) { r.lim, r.prov.limits = l, specs }
}
func withConfig(f func(*queue.Config)) rigOption { return func(r *rig) { f(&r.cfg) } }

func testConfig() queue.Config {
	cfg := queue.DefaultConfig()
	cfg.Workers = 4
	cfg.ClaimBatch = 10
	cfg.PollInterval = 40 * time.Millisecond
	cfg.ReconcileInterval = 100 * time.Millisecond
	cfg.LeaseDuration = 3 * time.Second
	cfg.SendTimeout = time.Second
	cfg.MaxAttempts = 5
	cfg.MaxInlineWait = 100 * time.Millisecond
	cfg.StatsInterval = 200 * time.Millisecond
	cfg.HeartbeatTimeout = 5 * time.Second
	return cfg
}

func newRig(t *testing.T, b Backend, opts ...rigOption) *rig {
	t.Helper()
	ctx := t.Context()
	st, err := sqlite.Open(ctx, sqlite.Options{Path: filepath.Join(patientTempDir(t), "relay.db")})
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	require.NoError(t, st.Migrate(ctx))

	r := &rig{t: t, st: st, tr: b.Setup(t), prov: &script{sends: map[string]int{}}, cfg: testConfig()}
	for _, o := range opts {
		o(r)
	}
	now := time.Now().UTC()
	r.ep = domain.Endpoint{
		ID: domain.NewID(), OwnerID: domain.DefaultOwnerID, Name: "ep-" + domain.NewID(),
		Source: domain.SourceAlertmanager, Service: "fake", Destination: json.RawMessage(`{"chat_id":"1"}`),
		Enabled: true, Auth: domain.EndpointAuth{Mode: domain.AuthBearer}, CreatedAt: now, UpdatedAt: now,
	}
	require.NoError(t, st.Endpoints().Create(ctx, r.ep))
	return r
}

// start boots one more engine (instance) and registers its shutdown.
func (r *rig) start() *instance {
	r.t.Helper()
	var disp queue.Dispatcher
	if r.tr.New != nil {
		disp = r.tr.New(r.t)
	}
	reg := provider.NewRegistry()
	require.NoError(r.t, reg.Register(r.prov, provider.Meta{DisplayName: "Fake"}))
	deps := queue.Deps{
		Store: r.st, Dispatcher: disp, Providers: reg,
		Backoff:    queue.NewBackoff(queue.BackoffConfig{Initial: 50 * time.Millisecond, Max: 200 * time.Millisecond, Multiplier: 2}),
		Sanitize:   func(err error) error { return err },
		Rand:       func() float64 { return 1 },
		OpenSecret: func(c domain.Connection) (secrets.Secret, error) { return secrets.Secret("tok-" + c.ID), nil },
		Logger:     slog.New(slog.DiscardHandler),
	}
	if r.lim != nil {
		deps.Limiter = r.lim
	}
	q, err := queue.New(r.cfg, deps)
	require.NoError(r.t, err)
	require.NoError(r.t, q.Start(context.Background()))
	in := &instance{q: q, disp: disp, ost: queue.WithDispatcher(r.st, disp, slog.New(slog.DiscardHandler))}
	r.mu.Lock()
	r.runs = append(r.runs, in)
	r.mu.Unlock()
	r.t.Cleanup(func() { _ = r.stop(in, 10*time.Second) })
	return in
}

// idle returns an instance that has a decorated store but no running engine
// (a process that announces rows and does not work them).
func (r *rig) idle() *instance {
	r.t.Helper()
	var disp queue.Dispatcher
	if r.tr.New != nil {
		disp = r.tr.New(r.t)
		r.t.Cleanup(func() { _ = disp.Close() })
	}
	return &instance{disp: disp, ost: queue.WithDispatcher(r.st, disp, slog.New(slog.DiscardHandler))}
}

// stop shuts one instance down (idempotent) and closes its dispatcher.
func (r *rig) stop(in *instance, budget time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	err := in.q.Shutdown(ctx)
	if in.disp != nil {
		_ = in.disp.Close()
	}
	return err
}

// enqueue stores n pending deliveries through the instance's decorated store
// (so the transport is told after commit) and returns their ids.
func (r *rig) enqueue(in *instance, n int, mut ...func(i int, d *domain.Delivery)) []string {
	r.t.Helper()
	ids := make([]string, 0, n)
	for i := range n {
		ids = append(ids, r.enqueueOne(in, func(d *domain.Delivery) {
			for _, m := range mut {
				m(i, d)
			}
		}))
	}
	return ids
}

func (r *rig) enqueueOne(in *instance, mut func(d *domain.Delivery)) string {
	r.t.Helper()
	now := time.Now().UTC()
	id := domain.NewID()
	d := domain.Delivery{
		ID: id, EndpointID: r.ep.ID, RuleName: "default", Provider: "fake",
		Destination: json.RawMessage(`{"chat_id":"1"}`), Message: "hello " + id, Dialect: domain.DialectPlain,
		Source: domain.SourceAlertmanager, GroupKey: "g", AlertCount: 1, Status: domain.DeliveryPending,
		MaxAttempts: r.cfg.MaxAttempts, NextAttemptAt: now, DedupeKey: "key-" + id,
		CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(24 * time.Hour),
	}
	if mut != nil {
		mut(&d)
	}
	req := domain.RequestLog{
		ID: domain.NewID(), EndpointID: r.ep.ID, ReceivedAt: now, RemoteIP: "203.0.113.7", Method: "POST",
		ContentLength: 10, UserAgent: "test", SourceRequested: domain.SourceAuto, SourceDetected: domain.SourceAlertmanager,
		DetectOutcome: "alertmanager", DetectScore: 90, Format: "alertmanager-v4", Outcome: domain.RequestAccepted,
		HTTPStatus: 202, AlertCount: 1, FiringCount: 1, GroupKey: "g", DurationMS: 1,
	}
	d.RequestID = req.ID
	res, err := in.ost.Outbox().Enqueue(r.t.Context(), store.EnqueueBatch{
		Request: req, Items: []store.EnqueueItem{{Delivery: d}}, Now: now, IdempotencyWindow: time.Minute,
	})
	require.NoError(r.t, err)
	require.Equal(r.t, []string{id}, res.Inserted)
	return id
}

func (r *rig) row(id string) (domain.Delivery, []domain.Attempt) {
	r.t.Helper()
	d, at, err := r.st.Outbox().Get(r.t.Context(), id)
	require.NoError(r.t, err)
	return d, at
}

// waitStatus waits until every id has the status.
func (r *rig) waitStatus(want domain.DeliveryStatus, ids ...string) {
	r.t.Helper()
	require.Eventuallyf(r.t, func() bool {
		for _, id := range ids {
			d, _, err := r.st.Outbox().Get(r.t.Context(), id)
			if err != nil || d.Status != want {
				return false
			}
		}
		return true
	}, 20*time.Second, 10*time.Millisecond, "not every delivery reached %s", want)
}

// requireExactlyOnce asserts every id was sent exactly once and is delivered.
func (r *rig) requireExactlyOnce(ids []string) {
	r.t.Helper()
	snap := r.prov.snapshot()
	require.Len(r.t, snap, len(ids), "sends for unknown ids")
	for _, id := range ids {
		require.Equal(r.t, 1, snap[id], "delivery %s sent %d times", id, snap[id])
		d, at := r.row(id)
		require.Equal(r.t, domain.DeliveryDelivered, d.Status)
		require.Len(r.t, at, 1)
	}
}

// requireNoLeaks fails if an engine, dispatcher or go-redis goroutine is still
// running (goleak is not a dependency: scan the stacks for our frames).
func requireNoLeaks(t *testing.T) {
	t.Helper()
	markers := []string{"internal/queue.(*Engine)", "internal/queue/redisq.", "redis/go-redis"}
	var stacks string
	ok := func() bool {
		buf := make([]byte, 1<<20)
		buf = buf[:runtime.Stack(buf, true)]
		var bad []string
		for g := range strings.SplitSeq(string(buf), "\n\n") {
			// The test goroutine itself calls into the queue package.
			if strings.Contains(g, "queuetest.requireNoLeaks") {
				continue
			}
			for _, m := range markers {
				if strings.Contains(g, m) {
					bad = append(bad, g)
					break
				}
			}
		}
		stacks = strings.Join(bad, "\n\n")
		return len(bad) == 0
	}
	deadline := time.Now().Add(5 * time.Second)
	for !ok() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !ok() {
		t.Fatalf("goroutines leaked:\n%s", stacks)
	}
}

// patientTempDir returns a temp dir removed patiently: Windows may hold the
// SQLite WAL files for a moment after Close.
func patientTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "alert-relay-queuetest-")
	require.NoError(t, err)
	t.Cleanup(func() {
		for range 50 {
			if os.RemoveAll(dir) == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	return dir
}
