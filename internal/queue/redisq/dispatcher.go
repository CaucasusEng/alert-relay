package redisq

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/NoobforAl/alert-relay/internal/queue"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/store"
)

const (
	// defaultProbeInterval is the shortest wait before the next attempt after a failure.
	defaultProbeInterval = 2 * time.Second
	// warnEvery rate-limits the repeated "still down" warning.
	warnEvery = 30 * time.Second
	// maxDetail caps the error text shown in the admin status.
	maxDetail = 200
)

// Operation names used for the error metric.
const (
	opTake     = "take"
	opSchedule = "schedule"
	opAck      = "ack"
	opFill     = "fill"
	opPing     = "ping"
)

// DispatcherOptions configures NewDispatcher. Client is required.
type DispatcherOptions struct {
	Client Client
	// LeaseTimeout is the visibility timeout of a taken id (queue.redis.lease_timeout):
	// if the taker neither acknowledges nor reschedules it, it reappears then.
	LeaseTimeout time.Duration
	// ProbeInterval is how long after a failure the next attempt may happen; in
	// between every call answers queue.ErrBackendUnavailable at once (default 2s).
	ProbeInterval time.Duration
	// Metrics receives the up gauge and the error counter (optional).
	Metrics queue.BackendMetrics
	Logger  *slog.Logger
	// Now is the clock (default time.Now).
	Now func() time.Time
	// Redact lists secrets to remove from every error text (the Redis password).
	Redact []string
}

// Dispatcher implements queue.Dispatcher on a Client and tracks its health.
type Dispatcher struct {
	c      Client
	lease  time.Duration
	probe  time.Duration
	m      queue.BackendMetrics
	log    *slog.Logger
	now    func() time.Time
	redact []string

	mu        sync.Mutex
	up        bool
	since     time.Time
	detail    string
	nextProbe time.Time
	lastWarn  time.Time
}

var _ queue.Dispatcher = (*Dispatcher)(nil)

// NewDispatcher wraps the client and pings it once to learn the initial state.
// An unreachable Redis is not an error: the dispatcher starts "down" and the
// engine polls the database until it answers.
func NewDispatcher(ctx context.Context, o DispatcherOptions) (*Dispatcher, error) {
	if o.Client == nil {
		return nil, errors.New("redisq: DispatcherOptions.Client is required")
	}
	if o.LeaseTimeout <= 0 {
		return nil, errors.New("redisq: DispatcherOptions.LeaseTimeout must be positive")
	}
	if o.ProbeInterval <= 0 {
		o.ProbeInterval = defaultProbeInterval
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	d := &Dispatcher{
		c: o.Client, lease: o.LeaseTimeout, probe: o.ProbeInterval, m: o.Metrics,
		log: o.Logger.With("component", "queue", "backend", queue.DriverRedis), now: o.Now, redact: o.Redact,
		up: true, since: o.Now(),
	}
	if err := o.Client.Ping(ctx); err != nil {
		d.up = false
		d.setGauge(false)
		_ = d.fail(opPing, err)
	} else {
		d.setGauge(true)
	}
	return d, nil
}

// gate answers queue.ErrBackendUnavailable while the transport is down and not
// due for a probe. When it is due, exactly one caller per interval gets through.
func (d *Dispatcher) gate() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.up {
		return nil
	}
	now := d.now()
	if now.Before(d.nextProbe) {
		return queue.ErrBackendUnavailable
	}
	d.nextProbe = now.Add(d.probe)
	return nil
}

// Take implements queue.Dispatcher.
func (d *Dispatcher) Take(ctx context.Context, n int, now time.Time) ([]string, error) {
	if n <= 0 {
		return nil, nil
	}
	if err := d.gate(); err != nil {
		return nil, err
	}
	ids, err := d.c.Take(ctx, now.UnixMilli(), now.Add(d.lease).UnixMilli(), n)
	if err != nil {
		return nil, d.fail(opTake, err)
	}
	d.succeed()
	return ids, nil
}

// Schedule implements queue.Dispatcher.
func (d *Dispatcher) Schedule(ctx context.Context, id string, at time.Time) error {
	if err := d.gate(); err != nil {
		return err
	}
	if err := d.c.Set(ctx, []Member{{ID: id, Score: at.UnixMilli()}}); err != nil {
		return d.fail(opSchedule, err)
	}
	d.succeed()
	return nil
}

// Ack implements queue.Dispatcher.
func (d *Dispatcher) Ack(ctx context.Context, ids ...string) error {
	if len(ids) == 0 {
		return nil
	}
	if err := d.gate(); err != nil {
		return err
	}
	if err := d.c.Remove(ctx, ids...); err != nil {
		return d.fail(opAck, err)
	}
	d.succeed()
	return nil
}

// Fill implements queue.Dispatcher.
func (d *Dispatcher) Fill(ctx context.Context, refs []store.DueRef) error {
	if len(refs) == 0 {
		return nil
	}
	if err := d.gate(); err != nil {
		return err
	}
	ms := make([]Member, len(refs))
	for i, r := range refs {
		ms[i] = Member{ID: r.ID, Score: r.At.UnixMilli()}
	}
	if err := d.c.Lower(ctx, ms); err != nil {
		return d.fail(opFill, err)
	}
	d.succeed()
	return nil
}

// Status implements queue.Dispatcher.
func (d *Dispatcher) Status() queue.BackendStatus {
	d.mu.Lock()
	defer d.mu.Unlock()
	return queue.BackendStatus{Driver: queue.DriverRedis, Up: d.up, Detail: d.detail, Since: d.since}
}

// Close implements queue.Dispatcher.
func (d *Dispatcher) Close() error { return d.c.Close() }

// succeed records a working call; the first one after an outage logs recovery.
func (d *Dispatcher) succeed() {
	d.mu.Lock()
	if d.up {
		d.mu.Unlock()
		return
	}
	d.up, d.detail, d.since = true, "", d.now()
	d.mu.Unlock()
	d.log.Info("queue backend recovered; resuming Redis dispatch")
	d.setGauge(true)
}

// fail records a failed call and returns the sanitised error. A cancelled
// context (shutdown) is not a backend failure.
func (d *Dispatcher) fail(op string, err error) error {
	clean := d.sanitize(err)
	if errors.Is(err, context.Canceled) {
		return clean
	}
	if d.m != nil {
		d.m.QueueBackendError(op)
	}
	msg := clean.Error()
	if len(msg) > maxDetail {
		msg = msg[:maxDetail]
	}
	now := d.now()
	d.mu.Lock()
	wasUp := d.up
	if wasUp {
		d.since = now
	}
	d.up, d.detail = false, msg
	d.nextProbe = now.Add(d.probe)
	warn := wasUp || now.Sub(d.lastWarn) >= warnEvery
	if warn {
		d.lastWarn = now
	}
	d.mu.Unlock()
	if wasUp {
		d.setGauge(false)
	}
	if warn {
		d.log.Warn("queue backend unreachable; polling the database instead", "op", op, "err", clean)
	}
	return clean
}

func (d *Dispatcher) setGauge(up bool) {
	if d.m != nil {
		d.m.QueueBackendUp(queue.DriverRedis, up)
	}
}

// sanitize removes credentials from err: registered secrets and URLs through
// secrets.SanitizeError, plus the explicitly configured ones.
func (d *Dispatcher) sanitize(err error) error {
	clean := secrets.SanitizeError(err)
	msg := clean.Error()
	for _, s := range d.redact {
		msg = redactString(msg, s)
	}
	if msg == clean.Error() {
		return clean
	}
	return &redacted{msg: msg, err: err}
}

type redacted struct {
	msg string
	err error
}

func (r *redacted) Error() string { return r.msg }
func (r *redacted) Unwrap() error { return r.err }
