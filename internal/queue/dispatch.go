package queue

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// ErrBackendUnavailable is returned by a Dispatcher that is down and not yet
// due for a new probe: callers fall back to the database at once instead of
// waiting for a network timeout.
var ErrBackendUnavailable = errors.New("queue backend unavailable")

// Driver names (queue.driver).
const (
	DriverLocal = "local"
	DriverRedis = "redis"
)

// BackendStatus describes the dispatch transport for the admin status page and
// the metrics. The local backend is always Up.
type BackendStatus struct {
	Driver string    // DriverLocal or DriverRedis
	Up     bool      // false while the transport is unreachable (the database is polled instead)
	Detail string    // sanitised last error while down, "" otherwise
	Since  time.Time // when Up last changed
}

// Dispatcher is the optional dispatch transport of queue.driver=redis. It only
// carries "which delivery id is due when": the SQL store stays the source of
// truth for rows, leases, attempts and status, and every id taken from the
// transport is still claimed through the store's fenced claim. Losing the
// transport therefore loses nothing; the reconciler repopulates it.
//
// Implementations must be safe for concurrent use. Every method may return
// ErrBackendUnavailable (or a transport error); the engine then falls back to
// polling the database.
type Dispatcher interface {
	// Take reserves up to n ids that are due at now. A taken id stays in the
	// transport with a visibility timeout and reappears after it unless it is
	// acknowledged or rescheduled.
	Take(ctx context.Context, n int, now time.Time) ([]string, error)
	// Schedule inserts id or overwrites its due time.
	Schedule(ctx context.Context, id string, at time.Time) error
	// Ack removes ids (settled, or dropped because the store did not hand them out).
	Ack(ctx context.Context, ids ...string) error
	// Fill inserts the refs the transport does not know yet and lowers the due
	// time of known ones; it never raises a score. The reconciler uses it.
	Fill(ctx context.Context, refs []store.DueRef) error
	// Status reports the health of the transport.
	Status() BackendStatus
	// Close releases the connection. The engine does not call it; the owner does,
	// after the engine has shut down.
	Close() error
}

// BackendMetrics is the optional metrics surface of a Dispatcher. The Recorder
// of internal/metrics satisfies it; implementations that do not are ignored.
type BackendMetrics interface {
	// QueueBackendUp sets the gauge: 1 while the transport is reachable.
	QueueBackendUp(driver string, up bool)
	// QueueBackendError counts a failed transport operation by kind
	// (take, schedule, ack, fill, ping).
	QueueBackendError(op string)
}

// dispatchStore decorates a store so that every row that becomes pending
// through Enqueue or Requeue is announced to the Dispatcher after the database
// transaction committed. A failed announcement is not an error: the row is
// safe in the database and the reconciler announces it.
type dispatchStore struct {
	store.Store
	out dispatchOutbox
}

// WithDispatcher wraps st so that new pending deliveries are pushed to d after
// commit. Use the returned store for the ingest pipeline and the admin service;
// the engine itself takes the unwrapped store.
func WithDispatcher(st store.Store, d Dispatcher, log *slog.Logger) store.Store {
	if d == nil {
		return st
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &dispatchStore{Store: st, out: dispatchOutbox{OutboxRepo: st.Outbox(), d: d, log: log.With("component", "queue")}}
}

// Outbox returns the decorated outbox repository.
func (s *dispatchStore) Outbox() store.OutboxRepo { return s.out }

type dispatchOutbox struct {
	store.OutboxRepo
	d   Dispatcher
	log *slog.Logger
}

// pushTimeout bounds one post-commit announcement.
const pushTimeout = 3 * time.Second

// Enqueue stores the batch and then announces its pending rows.
func (o dispatchOutbox) Enqueue(ctx context.Context, b store.EnqueueBatch) (store.EnqueueResult, error) {
	res, err := o.OutboxRepo.Enqueue(ctx, b)
	if err != nil || len(res.Inserted) == 0 {
		return res, err
	}
	inserted := make(map[string]bool, len(res.Inserted))
	for _, id := range res.Inserted {
		inserted[id] = true
	}
	var refs []store.DueRef
	for _, it := range b.Items {
		if it.Delivery.Status == domain.DeliveryPending && inserted[it.Delivery.ID] {
			refs = append(refs, store.DueRef{ID: it.Delivery.ID, At: it.Delivery.NextAttemptAt})
		}
	}
	o.announce(ctx, refs)
	return res, nil
}

// Requeue returns a dead or cancelled row to pending and announces it.
func (o dispatchOutbox) Requeue(ctx context.Context, id string) error {
	if err := o.OutboxRepo.Requeue(ctx, id); err != nil {
		return err
	}
	o.announce(ctx, []store.DueRef{{ID: id, At: time.Now()}})
	return nil
}

func (o dispatchOutbox) announce(ctx context.Context, refs []store.DueRef) {
	if len(refs) == 0 {
		return
	}
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pushTimeout)
	defer cancel()
	// One round trip for the whole batch. New ids are inserted by Fill exactly
	// like by Schedule (a lower-only add inserts a missing member).
	var err error
	if len(refs) == 1 {
		err = o.d.Schedule(pctx, refs[0].ID, refs[0].At)
	} else {
		err = o.d.Fill(pctx, refs)
	}
	if err != nil && !errors.Is(err, ErrBackendUnavailable) {
		o.log.Debug("dispatch push failed; the reconciler will announce the deliveries", "deliveries", len(refs))
	}
}
