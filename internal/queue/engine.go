package queue

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	mathrand "math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/store"
)

const (
	// claimTimeout bounds one Claim call. Claim runs on a context detached from
	// the shutdown signal so a lease that was committed is never orphaned.
	claimTimeout = 10 * time.Second
	// settleTimeout bounds one Settle call. It always runs on a fresh context so
	// a result survives cancellation of the worker context (: 5 s).
	settleTimeout = 5 * time.Second
	// releaseGrace is how long Shutdown waits for workers to release their rows
	// after it cancelled their contexts.
	releaseGrace = 10 * time.Second
	// connCacheTTL is how long a connection (and its ciphertext) is cached.
	connCacheTTL = 30 * time.Second
	// maxErrorBytes is the cap of stored error text (: <= 1 KiB).
	maxErrorBytes = 1024
)

// Store is the part of store.Store the engine uses.
type Store interface {
	Outbox() store.OutboxRepo
	Connections() store.ConnectionRepo
	Endpoints() store.EndpointRepo
	Maintenance() store.MaintenanceRepo
}

// Metrics is the part of metrics.Recorder the engine reports to. The Recorder
// of internal/metrics satisfies it structurally.
type Metrics interface {
	DeliveryResult(provider, result string)
	DeliveryRetry(provider string)
	DeadLetter(provider, reason string)
	DeliveryDuration(provider, result string, d time.Duration)
	QueueDepth(pending, leased, dead int64)
	RetentionDeleted(table string, n int64)
}

type noopMetrics struct{}

func (noopMetrics) DeliveryResult(string, string)                  {}
func (noopMetrics) DeliveryRetry(string)                           {}
func (noopMetrics) DeadLetter(string, string)                      {}
func (noopMetrics) DeliveryDuration(string, string, time.Duration) {}
func (noopMetrics) QueueDepth(int64, int64, int64)                 {}
func (noopMetrics) RetentionDeleted(string, int64)                 {}

// Deps are the collaborators of an Engine. Store and Providers are required.
type Deps struct {
	Store     Store
	Providers provider.Registry
	// Box opens connection secrets. Required only when a delivery references a
	// connection and OpenSecret is nil.
	Box secrets.Box
	// Backoff defaults to NewBackoff(DefaultBackoffConfig()).
	Backoff Backoff
	// Limiter defaults to NewLimiter().
	Limiter Limiter
	// Metrics defaults to a no-op recorder.
	Metrics Metrics
	// Logger defaults to a discarding logger; the engine adds component=queue.
	Logger *slog.Logger
	// Now is the clock (default time.Now).
	Now func() time.Time

	// Sanitize strips credentials from a provider error before it is stored or
	// logged (default secrets.SanitizeError). Providers already sanitize; this
	// is the second line of defence.
	Sanitize func(error) error
	// OpenSecret decrypts the secret of a connection. The default opens
	// conn.Secret with Box and AAD ("connections", "secret_blob", conn.ID).
	OpenSecret func(conn domain.Connection) (secrets.Secret, error)
	// Rand returns a uniform float in [0,1) and drives the jitter of the
	// not-connected deferral schedule (default math/rand/v2).
	Rand func() float64

	// Dispatcher is the optional dispatch transport (queue.driver=redis). With it
	// the claimer takes due delivery ids from the transport and claims them in
	// the store by id; without it (queue.driver=local) it polls the store. When
	// set, Store.Outbox() must implement store.DispatchRepo.
	Dispatcher Dispatcher
}

// Engine is the running outbox engine and implements Queue.
//
// Shared mutable state (all guarded): the work channel (single producer, N
// consumers), atomics for the claimer heartbeat, cached depth and stopping
// flag, mu for the lifecycle fields, connMu for the connection cache. Every
// other field is immutable after New. The claimer owns lastStats.
type Engine struct {
	cfg Config
	d   Deps
	log *slog.Logger

	owner string
	work  chan domain.Delivery
	wake  chan struct{}

	disp      Dispatcher         // nil for queue.driver=local
	dispRepo  store.DispatchRepo // id-addressed claims; set with disp
	dispDown  atomic.Bool        // the claimer last saw the transport down
	reconcile chan struct{}      // kick: run the reconciler now (transport came back)

	heartbeat atomic.Int64 // unix nanoseconds of the last successful poll
	depth     atomic.Int64 // cached pending+leased
	stopping  atomic.Bool  // no new row is started; queued rows are released

	lastStats time.Time // claimer goroutine only

	mu         sync.Mutex
	started    bool
	loopCancel context.CancelFunc // stops claimer and maintenance
	workCancel context.CancelFunc // cancels in-flight sends
	workCtx    context.Context    //nolint:containedctx // worker root context, owned by the engine lifecycle
	done       chan struct{}      // closed when claimer, maintenance and workers exited

	connMu sync.Mutex
	conns  map[string]cachedConn
}

type cachedConn struct {
	conn    domain.Connection
	fetched time.Time
}

var _ Queue = (*Engine)(nil)

// New validates the dependencies and returns an Engine that is not running.
func New(cfg Config, d Deps) (*Engine, error) {
	if d.Store == nil {
		return nil, errors.New("queue: Deps.Store is required")
	}
	if d.Providers == nil {
		return nil, errors.New("queue: Deps.Providers is required")
	}
	cfg = cfg.withDefaults()
	if d.Backoff == nil {
		d.Backoff = NewBackoff(DefaultBackoffConfig())
	}
	if d.Limiter == nil {
		d.Limiter = NewLimiter()
	}
	if d.Metrics == nil {
		d.Metrics = noopMetrics{}
	}
	if d.Logger == nil {
		d.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Sanitize == nil {
		d.Sanitize = secrets.SanitizeError
	}
	if d.Rand == nil {
		d.Rand = mathrand.Float64
	}
	var dispRepo store.DispatchRepo
	if d.Dispatcher != nil {
		var ok bool
		if dispRepo, ok = d.Store.Outbox().(store.DispatchRepo); !ok {
			return nil, errors.New("queue: Deps.Dispatcher needs an outbox that implements store.DispatchRepo")
		}
	}
	var id [6]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, fmt.Errorf("queue: instance id: %w", err)
	}
	return &Engine{
		cfg:       cfg,
		d:         d,
		log:       d.Logger.With("component", "queue"),
		owner:     "q-" + hex.EncodeToString(id[:]),
		work:      make(chan domain.Delivery, cfg.Workers),
		wake:      make(chan struct{}, 1),
		disp:      d.Dispatcher,
		dispRepo:  dispRepo,
		reconcile: make(chan struct{}, 1),
		conns:     make(map[string]cachedConn),
	}, nil
}

// Start launches the claimer, the workers and the maintenance job. The
// claimer and the maintenance job stop when ctx is done or Shutdown is called;
// workers are not tied to ctx (they outlive it so a signal does not abort
// in-flight sends) and stop through Shutdown. Start can be called once.
func (e *Engine) Start(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.started {
		return errors.New("queue: already started")
	}
	e.started = true

	loopCtx, loopCancel := context.WithCancel(ctx)
	workCtx, workCancel := context.WithCancel(context.WithoutCancel(ctx))
	e.loopCancel, e.workCancel, e.workCtx = loopCancel, workCancel, workCtx
	e.done = make(chan struct{})

	var workers, background sync.WaitGroup
	for range e.cfg.Workers {
		workers.Go(func() { //nolint:contextcheck // workers settle on detached contexts by design
			e.worker()
		})
	}
	background.Add(2)
	if e.disp != nil {
		background.Go(func() { e.reconcileLoop(loopCtx) })
	}
	go func() {
		defer background.Done()
		e.claimLoop(loopCtx)
	}()
	go func() {
		defer background.Done()
		e.maintenanceLoop(loopCtx)
	}()
	go func() {
		background.Wait()
		workers.Wait()
		close(e.done)
	}()
	return nil
}

// Wake asks the claimer to poll now. It never blocks.
func (e *Engine) Wake() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// AddDepth adds n to the cached depth. The ingest path calls it after an
// enqueue so a burst is visible to backpressure before the next Stats refresh.
func (e *Engine) AddDepth(n int64) { e.depth.Add(n) }

// Depth returns the cached number of pending and leased rows.
func (e *Engine) Depth() int64 { return max(e.depth.Load(), 0) }

// Healthy reports whether the claimer completed a poll recently. It is false
// before Start, after Shutdown began, and while claims keep failing.
func (e *Engine) Healthy() bool {
	e.mu.Lock()
	started := e.started
	e.mu.Unlock()
	if !started || e.stopping.Load() {
		return false
	}
	hb := e.heartbeat.Load()
	if hb == 0 {
		return false
	}
	return e.d.Now().Sub(time.Unix(0, hb)) <= e.cfg.HeartbeatTimeout
}

// Shutdown stops claiming, lets in-flight sends finish until ctx expires, then
// cancels them; each cancelled worker releases its row (SettleRelease, not
// counted). Rows that were claimed but not started are released immediately.
// It returns nil once every goroutine exited, or an error if they did not exit
// within a grace period after the forced cancellation. Calling it again, or
// before Start, is harmless.
func (e *Engine) Shutdown(ctx context.Context) error {
	e.mu.Lock()
	started, done := e.started, e.done
	loopCancel, workCancel := e.loopCancel, e.workCancel
	e.mu.Unlock()
	if !started {
		return nil
	}

	e.stopping.Store(true)
	loopCancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
	}

	workCancel()
	grace := time.NewTimer(releaseGrace)
	defer grace.Stop()
	select {
	case <-done:
		return nil
	case <-grace.C:
		return errors.New("queue: workers did not stop after cancellation")
	}
}

// claimLoop is the single claimer goroutine. It closes the work channel when
// it exits, which ends the workers after they drained it.
func (e *Engine) claimLoop(ctx context.Context) {
	defer func() {
		e.stopping.Store(true)
		close(e.work)
	}()
	ticker := time.NewTicker(e.cfg.PollInterval)
	defer ticker.Stop()
	for {
		e.poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-e.wake:
		}
	}
}

// poll claims as many rows as there is free worker capacity for, refreshes the
// cached statistics and stamps the heartbeat.
func (e *Engine) poll(ctx context.Context) {
	healthy := true
	for ctx.Err() == nil {
		free := cap(e.work) - len(e.work)
		if free <= 0 {
			break
		}
		limit := min(e.cfg.ClaimBatch, free)
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), claimTimeout)
		rows, more, err := e.claim(cctx, limit)
		cancel()
		if err != nil {
			e.log.Error("claim failed", "err", e.d.Sanitize(err))
			healthy = false
			break
		}
		for _, row := range rows {
			e.work <- row
		}
		if !more {
			break
		}
	}
	if healthy {
		e.heartbeat.Store(e.d.Now().UnixNano())
	}
	e.refreshStats(ctx)
}

// refreshStats updates Depth and the queue gauges at most every StatsInterval,
// or on every poll once the cached depth is within 5% of MaxDepth.
func (e *Engine) refreshStats(ctx context.Context) {
	now := e.d.Now()
	near := e.cfg.MaxDepth > 0 && e.depth.Load() >= e.cfg.MaxDepth*95/100
	if !near && !e.lastStats.IsZero() && now.Sub(e.lastStats) < e.cfg.StatsInterval {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, settleTimeout)
	defer cancel()
	st, err := e.d.Store.Outbox().Stats(sctx)
	if err != nil {
		if ctx.Err() == nil {
			e.log.Warn("queue stats failed", "err", e.d.Sanitize(err))
		}
		return
	}
	e.lastStats = now
	e.depth.Store(st.Pending + st.Leased)
	e.d.Metrics.QueueDepth(st.Pending, st.Leased, st.Dead)
}

// sleepCtx waits d or until ctx is done and reports whether the full wait
// elapsed.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// truncateError caps s at maxErrorBytes without cutting a UTF-8 sequence.
func truncateError(s string) string {
	if len(s) <= maxErrorBytes {
		return s
	}
	cut := maxErrorBytes
	for cut > 0 && !isRuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// BackendStatus reports the dispatch transport: the local backend is always up,
// the Redis backend is up while Redis answers.
func (e *Engine) BackendStatus() BackendStatus {
	if e.disp == nil {
		return BackendStatus{Driver: DriverLocal, Up: true}
	}
	return e.disp.Status()
}
