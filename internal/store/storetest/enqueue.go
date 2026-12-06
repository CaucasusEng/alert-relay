package storetest

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

func enqueueCases() []testCase {
	return []testCase{
		{"RoundTripsRequestAndDelivery", enqueueRoundTrip},
		{"MutedAndSuppressedRowsAreStoredAndNotClaimable", enqueueTerminalRows},
		{"AtomicOnFailure", enqueueAtomic},
		{"DuplicateKeySkipped", enqueueDuplicate},
		{"PartialDuplicateKeepsRequestOutcome", enqueuePartialDuplicate},
		{"EmptyDedupeKeyIsNotUnique", enqueueEmptyKey},
		{"WindowReleaseIsExact", enqueueWindowExact},
		{"ConcurrentSameKeyInsertsExactlyOnce", enqueueConcurrentSameKey},
		{"ConcurrentDistinctKeysAllInserted", enqueueConcurrentDistinct},
		{"RepeatMarksOnlyForInsertedRows", enqueueMarksOnlyInserted},
		{"RepeatMarksUpsertAndExpiry", enqueueMarksExpiry},
		{"RetryOfMutedRequestIsIdempotent", enqueueMutedRetry},
		{"RequestInsertWithoutDeliveries", requestInsertOnly},
	}
}

func enqueueRoundTrip(t *testing.T, e *env) {
	conn := e.connection()
	ep := e.endpoint(func(ep *domain.Endpoint) { ep.ConnectionID = conn.ID })
	rule := newRule(ep.ID)
	require.NoError(t, e.s.Rules().Create(e.ctx, rule))

	at := odd
	d := newDelivery(ep.ID, at, func(d *domain.Delivery) {
		d.RuleID = rule.ID
		d.RuleName = rule.Name
		d.ConnectionID = conn.ID
		d.Destination = json.RawMessage(`{"chat_id":"-1001","message_thread_id":"7","t":"日本語"}`)
		d.Message = "🔥 [FIRING:1] Ünï\r\n<b>x</b> & \"q\" \\ end "
		d.Dialect = domain.DialectTelegramHTML
		d.Source = domain.SourceGrafana
		d.GroupKey = `{}:{alertname="X"}`
		d.AlertCount = 3
		d.MaxAttempts = 8
		d.NextAttemptAt = at.Add(time.Minute)
		d.IsTest = true
		d.ExpiresAt = at.Add(36 * time.Hour)
	})
	b := batch(ep.ID, at, d)
	b.Request = newRequest(ep.ID, at, func(r *domain.RequestLog) {
		r.UserAgent = "Grafana"
		r.Payload = `{"status":"firing","u":"日本語 😀"}`
		r.Error = "none ü"
		r.TruncatedAlerts = 4
		r.SourceRequested = domain.SourceAuto
	})
	b.Items[0].Delivery.RequestID = b.Request.ID
	d.RequestID = b.Request.ID

	res, err := e.s.Outbox().Enqueue(e.ctx, b)
	require.NoError(t, err)
	assert.Equal(t, []string{d.ID}, res.Inserted)
	assert.Zero(t, res.Duplicates)

	gotReq, err := e.s.Requests().Get(e.ctx, b.Request.ID)
	require.NoError(t, err)
	requireRequestEqual(t, b.Request, gotReq)

	got, attempts := e.get(d.ID)
	requireDeliveryEqual(t, d, got)
	assert.Empty(t, attempts)
}

func enqueueTerminalRows(t *testing.T, e *env) {
	ep := e.endpoint()
	muted := newDelivery(ep.ID, base, func(d *domain.Delivery) { d.Status = domain.DeliveryMuted })
	supp := newDelivery(ep.ID, base, func(d *domain.Delivery) { d.Status = domain.DeliverySuppressed })
	live := newDelivery(ep.ID, base)
	res, _ := e.enqueueAt(base, ep.ID, muted, supp, live)
	assert.ElementsMatch(t, []string{muted.ID, supp.ID, live.ID}, res.Inserted)

	gm, _ := e.get(muted.ID)
	assert.Equal(t, domain.DeliveryMuted, gm.Status)
	gs, _ := e.get(supp.ID)
	assert.Equal(t, domain.DeliverySuppressed, gs.Status)

	claimed := e.claim("w", base.Add(time.Hour), time.Minute, 10)
	assert.Equal(t, []string{live.ID}, ids(claimed), "muted and suppressed rows are never claimed")
	st, err := e.s.Outbox().Stats(e.ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(0), st.Pending)
	assert.Equal(t, int64(1), st.Leased)
}

func enqueueAtomic(t *testing.T, e *env) {
	ep := e.endpoint()
	good := newDelivery(ep.ID, base)
	bad := newDelivery("no-such-endpoint", base)
	b := batch(ep.ID, base, good, bad)
	b.Items[0].RepeatMarks = []store.RepeatMark{{EndpointID: ep.ID, StateHash: "atomic", ExpiresAt: base.Add(time.Hour)}}

	_, err := e.s.Outbox().Enqueue(e.ctx, b)
	require.Error(t, err, "a failing row fails the whole batch")

	_, err = e.s.Requests().Get(e.ctx, b.Request.ID)
	require.ErrorIs(t, err, store.ErrNotFound, "the request row is rolled back")
	_, _, err = e.s.Outbox().Get(e.ctx, good.ID)
	require.ErrorIs(t, err, store.ErrNotFound, "the earlier delivery row is rolled back")
	seen, err := e.s.Repeat().Seen(e.ctx, ep.ID, []string{"atomic"}, base)
	require.NoError(t, err)
	assert.False(t, seen["atomic"], "the repeat mark is rolled back")

	// The dedupe key of the rolled-back row is free again.
	res, _ := e.enqueueAt(base, ep.ID, good)
	assert.Equal(t, []string{good.ID}, res.Inserted)
}

func enqueueDuplicate(t *testing.T, e *env) {
	ep := e.endpoint()
	first := newDelivery(ep.ID, base, func(d *domain.Delivery) { d.DedupeKey = "same-key" })
	res1, b1 := e.enqueueAt(base, ep.ID, first)
	require.Equal(t, []string{first.ID}, res1.Inserted)

	retry := newDelivery(ep.ID, base.Add(time.Second), func(d *domain.Delivery) { d.DedupeKey = "same-key" })
	res2, b2 := e.enqueueAt(base.Add(time.Second), ep.ID, retry)
	assert.Empty(t, res2.Inserted)
	assert.Equal(t, 1, res2.Duplicates)

	_, _, err := e.s.Outbox().Get(e.ctx, retry.ID)
	require.ErrorIs(t, err, store.ErrNotFound, "the duplicate row is not inserted")

	r1, err := e.s.Requests().Get(e.ctx, b1.Request.ID)
	require.NoError(t, err)
	assert.Equal(t, domain.RequestAccepted, r1.Outcome, "the first request keeps its outcome")
	r2, err := e.s.Requests().Get(e.ctx, b2.Request.ID)
	require.NoError(t, err, "the duplicate request is still logged")
	assert.Equal(t, domain.RequestDuplicate, r2.Outcome, "the request outcome is rewritten to duplicate")
	assert.Equal(t, 200, r2.HTTPStatus, "and the status to 200")

	stats, err := e.s.Outbox().Stats(e.ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(1), stats.Pending)
}

func enqueuePartialDuplicate(t *testing.T, e *env) {
	ep := e.endpoint()
	a := newDelivery(ep.ID, base, func(d *domain.Delivery) { d.DedupeKey = "ka" })
	e.enqueueAt(base, ep.ID, a)

	dupA := newDelivery(ep.ID, base, func(d *domain.Delivery) { d.DedupeKey = "ka" })
	newB := newDelivery(ep.ID, base, func(d *domain.Delivery) { d.DedupeKey = "kb" })
	res, b := e.enqueueAt(base, ep.ID, dupA, newB)
	assert.Equal(t, []string{newB.ID}, res.Inserted)
	assert.Equal(t, 1, res.Duplicates)

	r, err := e.s.Requests().Get(e.ctx, b.Request.ID)
	require.NoError(t, err)
	assert.Equal(t, domain.RequestAccepted, r.Outcome, "only a batch that inserted nothing is rewritten to duplicate")
	assert.Equal(t, 202, r.HTTPStatus)
}

func enqueueEmptyKey(t *testing.T, e *env) {
	ep := e.endpoint()
	a := newDelivery(ep.ID, base, func(d *domain.Delivery) { d.DedupeKey = "" })
	b := newDelivery(ep.ID, base, func(d *domain.Delivery) { d.DedupeKey = "" })
	res, _ := e.enqueueAt(base, ep.ID, a, b)
	assert.ElementsMatch(t, []string{a.ID, b.ID}, res.Inserted, "an empty dedupe key means no key: rows never collide")
	assert.Zero(t, res.Duplicates)
	got, _ := e.get(a.ID)
	assert.Empty(t, got.DedupeKey)
}

func enqueueWindowExact(t *testing.T, e *env) {
	ep := e.endpoint()
	t0 := base
	first := newDelivery(ep.ID, t0, func(d *domain.Delivery) { d.DedupeKey = "windowed" })
	e.enqueueAt(t0, ep.ID, first)

	tryAt := func(now time.Time) store.EnqueueResult {
		d := newDelivery(ep.ID, now, func(d *domain.Delivery) { d.DedupeKey = "windowed" })
		res, _ := e.enqueueAt(now, ep.ID, d)
		return res
	}
	assert.Equal(t, 1, tryAt(t0.Add(window-time.Millisecond)).Duplicates, "inside the window: duplicate")
	assert.Equal(t, 1, tryAt(t0.Add(window)).Duplicates, "exactly one window old is not older than the window: duplicate")

	res := tryAt(t0.Add(window + time.Millisecond))
	assert.Len(t, res.Inserted, 1, "older than the window: the key is released and the row is accepted again")
	assert.Zero(t, res.Duplicates)

	// The new row owns the key now.
	assert.Equal(t, 1, tryAt(t0.Add(window+2*time.Millisecond)).Duplicates)

	old, _ := e.get(first.ID)
	assert.Empty(t, old.DedupeKey, "the released row no longer holds the key")
	assert.Equal(t, domain.DeliveryPending, old.Status, "release only clears the key")
}

func enqueueConcurrentSameKey(t *testing.T, e *env) {
	ep := e.endpoint()
	const n = 16
	type outcome struct {
		res store.EnqueueResult
		b   store.EnqueueBatch
		err error
	}
	out := make([]outcome, n)
	var start sync.WaitGroup
	start.Add(1)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			d := newDelivery(ep.ID, base, func(d *domain.Delivery) { d.DedupeKey = "race-key" })
			b := batch(ep.ID, base, d)
			start.Wait()
			res, err := e.s.Outbox().Enqueue(e.ctx, b)
			out[i] = outcome{res, b, err}
		})
	}
	start.Done()
	wg.Wait()

	inserted, dups := 0, 0
	accepted, duplicate := 0, 0
	for _, o := range out {
		require.NoError(t, o.err)
		inserted += len(o.res.Inserted)
		dups += o.res.Duplicates
		r, err := e.s.Requests().Get(e.ctx, o.b.Request.ID)
		require.NoError(t, err)
		switch r.Outcome {
		case domain.RequestAccepted:
			accepted++
		case domain.RequestDuplicate:
			duplicate++
		}
	}
	assert.Equal(t, 1, inserted, "exactly one goroutine inserts the row")
	assert.Equal(t, n-1, dups)
	assert.Equal(t, 1, accepted)
	assert.Equal(t, n-1, duplicate, "every losing request is rewritten to duplicate")

	page, err := e.s.Outbox().List(e.ctx, store.DeliveryFilter{EndpointID: ep.ID}, store.Page{Limit: 200})
	require.NoError(t, err)
	assert.Len(t, page.Items, 1)
}

func enqueueConcurrentDistinct(t *testing.T, e *env) {
	ep := e.endpoint()
	const workers, each = 8, 5
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Go(func() {
			for range each {
				d := newDelivery(ep.ID, base)
				if _, err := e.s.Outbox().Enqueue(e.ctx, batch(ep.ID, base, d)); err != nil {
					errs <- err
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	st, err := e.s.Outbox().Stats(e.ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(workers*each), st.Pending)
}

func enqueueMarksOnlyInserted(t *testing.T, e *env) {
	ep := e.endpoint()
	exp := base.Add(time.Hour)
	first := newDelivery(ep.ID, base, func(d *domain.Delivery) { d.DedupeKey = "k1" })
	b1 := batch(ep.ID, base, first)
	b1.Items[0].RepeatMarks = []store.RepeatMark{{EndpointID: ep.ID, StateHash: "hashA", ExpiresAt: exp}}
	_, err := e.s.Outbox().Enqueue(e.ctx, b1)
	require.NoError(t, err)

	dup := newDelivery(ep.ID, base, func(d *domain.Delivery) { d.DedupeKey = "k1" })
	fresh := newDelivery(ep.ID, base, func(d *domain.Delivery) { d.DedupeKey = "k2" })
	b2 := batch(ep.ID, base, dup, fresh)
	b2.Items[0].RepeatMarks = []store.RepeatMark{{EndpointID: ep.ID, StateHash: "hashB", ExpiresAt: exp}}
	b2.Items[1].RepeatMarks = []store.RepeatMark{{EndpointID: ep.ID, StateHash: "hashC", ExpiresAt: exp}}
	res, err := e.s.Outbox().Enqueue(e.ctx, b2)
	require.NoError(t, err)
	require.Equal(t, 1, res.Duplicates)

	seen, err := e.s.Repeat().Seen(e.ctx, ep.ID, []string{"hashA", "hashB", "hashC", "hashD"}, base)
	require.NoError(t, err)
	assert.True(t, seen["hashA"])
	assert.False(t, seen["hashB"], "no mark for a skipped (duplicate) row")
	assert.True(t, seen["hashC"])
	assert.False(t, seen["hashD"])
}

func enqueueMarksExpiry(t *testing.T, e *env) {
	ep := e.endpoint()
	other := e.endpoint()
	exp1 := base.Add(10 * time.Minute)
	d1 := newDelivery(ep.ID, base)
	b1 := batch(ep.ID, base, d1)
	b1.Items[0].RepeatMarks = []store.RepeatMark{{EndpointID: ep.ID, StateHash: "h", ExpiresAt: exp1}}
	_, err := e.s.Outbox().Enqueue(e.ctx, b1)
	require.NoError(t, err)

	seen := func(ep string, at time.Time, hashes ...string) map[string]bool {
		m, err := e.s.Repeat().Seen(e.ctx, ep, hashes, at)
		require.NoError(t, err)
		return m
	}
	assert.True(t, seen(ep.ID, base.Add(5*time.Minute), "h")["h"])
	assert.False(t, seen(ep.ID, base.Add(11*time.Minute), "h")["h"], "an expired mark is not seen")
	assert.False(t, seen(other.ID, base.Add(5*time.Minute), "h")["h"], "marks are scoped to the endpoint")
	assert.Empty(t, seen(ep.ID, base), "no hashes, nothing seen")

	// Marking the same state again extends the expiry (upsert).
	exp2 := base.Add(2 * time.Hour)
	d2 := newDelivery(ep.ID, base.Add(20*time.Minute))
	b2 := batch(ep.ID, base.Add(20*time.Minute), d2)
	b2.Items[0].RepeatMarks = []store.RepeatMark{{EndpointID: ep.ID, StateHash: "h", ExpiresAt: exp2}}
	_, err = e.s.Outbox().Enqueue(e.ctx, b2)
	require.NoError(t, err)
	assert.True(t, seen(ep.ID, base.Add(time.Hour), "h")["h"], "the second mark extended the expiry")
	assert.False(t, seen(ep.ID, base.Add(3*time.Hour), "h")["h"])
}

func enqueueMutedRetry(t *testing.T, e *env) {
	ep := e.endpoint()
	mk := func(at time.Time) (domain.Delivery, store.EnqueueBatch) {
		d := newDelivery(ep.ID, at, func(d *domain.Delivery) { d.Status = domain.DeliveryMuted; d.DedupeKey = "muted-key" })
		return d, batch(ep.ID, at, d)
	}
	_, b1 := mk(base)
	res1, err := e.s.Outbox().Enqueue(e.ctx, b1)
	require.NoError(t, err)
	require.Len(t, res1.Inserted, 1)
	_, b2 := mk(base.Add(time.Second))
	res2, err := e.s.Outbox().Enqueue(e.ctx, b2)
	require.NoError(t, err)
	assert.Empty(t, res2.Inserted)
	assert.Equal(t, 1, res2.Duplicates, "muted rows are idempotent too")
}

func requestInsertOnly(t *testing.T, e *env) {
	ep := e.endpoint()
	want := newRequest(ep.ID, odd, func(r *domain.RequestLog) {
		r.Outcome = domain.RequestUnrecognized
		r.HTTPStatus = 422
		r.Error = "no source matched"
		r.Payload = "{}"
	})
	require.NoError(t, e.s.Requests().Insert(e.ctx, want))
	got, err := e.s.Requests().Get(e.ctx, want.ID)
	require.NoError(t, err)
	requireRequestEqual(t, want, got)
	_, err = e.s.Requests().Get(e.ctx, "does-not-exist")
	require.ErrorIs(t, err, store.ErrNotFound)
}
