package queuetest

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/queue"
	"github.com/NoobforAl/alert-relay/internal/queue/redisq"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// memRig is a rig whose transport is one visible in-process Memory client.
func memRig(t *testing.T, opts ...rigOption) (*rig, *redisq.Memory) {
	t.Helper()
	m := redisq.NewMemory()
	b := Backend{Name: "mem", Setup: func(*testing.T) *Transport {
		return &Transport{New: func(t testing.TB) queue.Dispatcher { return newDispatcher(t, noClose{m}) }, Flush: m.Flush}
	}}
	return newRig(t, b, opts...), m
}

func TestWithDispatcher_NilDispatcherReturnsTheStoreUnchanged(t *testing.T) {
	t.Parallel()
	r := newRig(t, LocalBackend())
	assert.Same(t, r.st, queue.WithDispatcher(r.st, nil, nil))
}

func TestWithDispatcher_EnqueueAnnouncesPendingRowsAfterCommit(t *testing.T) {
	t.Parallel()
	r, mem := memRig(t)
	in := r.idle()
	soon := time.Now().UTC().Add(30 * time.Second).Truncate(time.Millisecond)

	id := r.enqueueOne(in, func(d *domain.Delivery) { d.NextAttemptAt = soon })
	score, ok := mem.Score(id)
	require.True(t, ok, "the committed pending row is announced")
	assert.Equal(t, soon.UnixMilli(), score, "scored by next_attempt_at in unix milliseconds")

	// Rows that are never sent are not announced.
	for _, st := range []domain.DeliveryStatus{domain.DeliveryMuted, domain.DeliverySuppressed} {
		id := r.enqueueOne(in, func(d *domain.Delivery) { d.Status = st })
		_, ok := mem.Score(id)
		assert.False(t, ok, "%s rows stay out of the transport", st)
	}
	assert.Equal(t, 1, mem.Len())
}

func TestWithDispatcher_DuplicateRowsAreNotAnnounced(t *testing.T) {
	t.Parallel()
	r, mem := memRig(t)
	in := r.idle()
	first := r.enqueueOne(in, func(d *domain.Delivery) { d.DedupeKey = "same" })
	mem.Flush()

	now := time.Now().UTC()
	dup := domain.Delivery{
		ID: domain.NewID(), EndpointID: r.ep.ID, RuleName: "default", Provider: "fake", Destination: r.ep.Destination,
		Message: "again", Dialect: domain.DialectPlain, Source: domain.SourceAlertmanager, GroupKey: "g", AlertCount: 1,
		Status: domain.DeliveryPending, MaxAttempts: 5, NextAttemptAt: now, DedupeKey: "same", CreatedAt: now, UpdatedAt: now,
		ExpiresAt: now.Add(time.Hour),
	}
	req := domain.RequestLog{
		ID: domain.NewID(), EndpointID: r.ep.ID, ReceivedAt: now, RemoteIP: "203.0.113.7", Method: "POST", ContentLength: 1,
		UserAgent: "t", SourceRequested: domain.SourceAuto, SourceDetected: domain.SourceAlertmanager, DetectOutcome: "alertmanager",
		Format: "alertmanager-v4", Outcome: domain.RequestAccepted, HTTPStatus: 202, AlertCount: 1, GroupKey: "g",
	}
	dup.RequestID = req.ID
	res, err := in.ost.Outbox().Enqueue(t.Context(), store.EnqueueBatch{Request: req, Items: []store.EnqueueItem{{Delivery: dup}}, Now: now, IdempotencyWindow: time.Minute})
	require.NoError(t, err)
	require.Equal(t, 1, res.Duplicates)
	assert.Zero(t, mem.Len(), "a skipped duplicate has no row to announce (and %s is not re-announced)", first)
}

func TestWithDispatcher_AFailedPushNeverFailsTheEnqueue(t *testing.T) {
	t.Parallel()
	r, mem := memRig(t)
	in := r.idle()
	mem.SetDown(true)
	id := r.enqueueOne(in, nil) // require.NoError inside
	d, _ := r.row(id)
	assert.Equal(t, domain.DeliveryPending, d.Status, "the row is safe in the database")
	assert.Zero(t, mem.Len())

	// A running engine finds it by itself: the reconciler announces it after Redis is back.
	mem.SetDown(false)
	r.start()
	r.waitStatus(domain.DeliveryDelivered, id)
}

func TestWithDispatcher_EnqueueBatchIsOneRoundTrip(t *testing.T) {
	t.Parallel()
	r, mem := memRig(t)
	in := r.idle()
	now := time.Now().UTC()
	req := domain.RequestLog{
		ID: domain.NewID(), EndpointID: r.ep.ID, ReceivedAt: now, RemoteIP: "203.0.113.7", Method: "POST", ContentLength: 1,
		UserAgent: "t", SourceRequested: domain.SourceAuto, SourceDetected: domain.SourceAlertmanager, DetectOutcome: "alertmanager",
		Format: "alertmanager-v4", Outcome: domain.RequestAccepted, HTTPStatus: 202, AlertCount: 50, GroupKey: "g",
	}
	var items []store.EnqueueItem
	for range 50 {
		id := domain.NewID()
		items = append(items, store.EnqueueItem{Delivery: domain.Delivery{
			ID: id, RequestID: req.ID, EndpointID: r.ep.ID, RuleName: "default", Provider: "fake", Destination: r.ep.Destination,
			Message: "m", Dialect: domain.DialectPlain, Source: domain.SourceAlertmanager, GroupKey: "g", AlertCount: 1,
			Status: domain.DeliveryPending, MaxAttempts: 5, NextAttemptAt: now, DedupeKey: "k-" + id, CreatedAt: now, UpdatedAt: now,
			ExpiresAt: now.Add(time.Hour),
		}})
	}
	res, err := in.ost.Outbox().Enqueue(t.Context(), store.EnqueueBatch{Request: req, Items: items, Now: now, IdempotencyWindow: time.Minute})
	require.NoError(t, err)
	require.Len(t, res.Inserted, 50)
	assert.Equal(t, 50, mem.Len())
	assert.Equal(t, 1, mem.Calls("lower")+mem.Calls("set"), "the fan-out of one webhook is announced in one call")
}

func TestWithDispatcher_RequeueAnnouncesTheRow(t *testing.T) {
	t.Parallel()
	r, mem := memRig(t, withBehaviour(func(context.Context, string, int) (provider.Result, error) {
		return provider.Result{}, provider.Permanent(errBoom, "http_400")
	}))
	in := r.start()
	id := r.enqueue(in, 1)[0]
	r.waitStatus(domain.DeliveryDead, id)
	require.Eventually(t, func() bool { _, ok := mem.Score(id); return !ok }, 5*time.Second, 5*time.Millisecond, "a dead row leaves the transport")
	require.NoError(t, r.stop(in, 5*time.Second))

	idle := r.idle()
	require.NoError(t, idle.ost.Outbox().Requeue(t.Context(), id))
	_, ok := mem.Score(id)
	assert.True(t, ok, "an admin Requeue is announced")
}

func TestEngine_RequiresADispatchCapableStoreWithADispatcher(t *testing.T) {
	t.Parallel()
	r := newRig(t, LocalBackend())
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(r.prov, provider.Meta{DisplayName: "Fake"}))
	_, err := queue.New(r.cfg, queue.Deps{Store: noDispatchStore{r.st}, Providers: reg, Dispatcher: newDispatcher(t, redisq.NewMemory())})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "DispatchRepo")
}

// noDispatchStore hides the optional DispatchRepo of the outbox.
type noDispatchStore struct{ store.Store }

func (s noDispatchStore) Outbox() store.OutboxRepo { return plainOutbox{s.Store.Outbox()} }

type plainOutbox struct{ store.OutboxRepo }

func TestEngine_DropsIDsThatAreNoLongerClaimable(t *testing.T) {
	t.Parallel()
	r, mem := memRig(t)
	idle := r.idle()
	delivered := r.enqueue(idle, 1)[0]
	r.start()
	r.waitStatus(domain.DeliveryDelivered, delivered)

	// Stale and unknown ids (a replayed push, a deleted row, a row of a purged
	// database) must leave Redis without a send.
	require.NoError(t, mem.Set(t.Context(), []redisq.Member{
		{ID: delivered, Score: time.Now().Add(-time.Second).UnixMilli()},
		{ID: "no-such-delivery", Score: time.Now().Add(-time.Second).UnixMilli()},
	}))
	require.Eventually(t, func() bool { return mem.Len() == 0 }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, 1, r.prov.total(), "nothing was sent for them")
}

func TestEngine_FallsBackToTheDatabaseOnBackendErrors(t *testing.T) {
	t.Parallel()
	r, mem := memRig(t)
	in := r.start()
	mem.SetDown(true)
	require.Eventually(t, func() bool { return !in.q.BackendStatus().Up }, 5*time.Second, 10*time.Millisecond)
	ids := r.enqueue(in, 10)
	r.waitStatus(domain.DeliveryDelivered, ids...)
	r.requireExactlyOnce(ids)
}

func TestEngine_ReconcilerRepopulatesAFlushedTransport(t *testing.T) {
	t.Parallel()
	r, mem := memRig(t)
	idle := r.idle()
	// Future rows within the reconcile horizon: they are in Redis, Redis is flushed.
	soon := time.Now().UTC().Add(600 * time.Millisecond)
	ids := r.enqueue(idle, 5, func(_ int, d *domain.Delivery) { d.NextAttemptAt = soon })
	require.Equal(t, 5, mem.Len())
	mem.Flush()
	require.Zero(t, mem.Len())

	in := r.start()
	require.Eventually(t, func() bool { return mem.Len() > 0 || r.prov.total() > 0 }, 5*time.Second, 10*time.Millisecond, "the reconciler announces the rows again")
	r.waitStatus(domain.DeliveryDelivered, ids...)
	r.requireExactlyOnce(ids)
	assert.True(t, in.q.BackendStatus().Up)
}

func TestEngine_LocalReportsItsDriverAndNeverAnythingElse(t *testing.T) {
	t.Parallel()
	r := newRig(t, LocalBackend())
	in := r.start()
	st := in.q.BackendStatus()
	assert.Equal(t, queue.DriverLocal, st.Driver)
	assert.True(t, st.Up)
	assert.Empty(t, st.Detail)
}
