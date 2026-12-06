package storetest

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

func settleCases() []testCase {
	return []testCase{
		{"Delivered", settleDelivered},
		{"RetryCountsAttemptAndReschedules", settleRetry},
		{"DeferDoesNotCountAttempt", settleDefer},
		{"DeadRecordsReason", settleDead},
		{"ReleaseReturnsRowNow", settleRelease},
		{"NoAttemptRowWhenOutcomeEmpty", settleNoAttemptRow},
		{"AttemptRowRoundTrip", settleAttemptRoundTrip},
		{"RejectedSettleChangesNothing", settleRejected},
		{"AttemptInsertFailureRollsBackDeliveryUpdate", settleAtomic},
		{"RequeueRules", requeueRules},
		{"CancelRules", cancelRules},
	}
}

// leasedRow enqueues one delivery due at base and leases it for owner "w" at base.
func leasedRow(t *testing.T, e *env, mut ...func(*domain.Delivery)) domain.Delivery {
	t.Helper()
	ep := e.endpoint()
	d := newDelivery(ep.ID, base, mut...)
	e.enqueueAt(base, ep.ID, d)
	got := e.claim("w", base, 5*time.Minute, 1)
	require.Len(t, got, 1)
	return got[0]
}

func attemptFor(d domain.Delivery, no int, outcome domain.AttemptOutcome) domain.Attempt {
	return domain.Attempt{
		DeliveryID: d.ID, AttemptNo: no, StartedAt: base.Add(time.Second), Duration: 250 * time.Millisecond,
		Outcome: outcome, ErrorKind: "retryable", Error: "boom ü", ProviderCode: "telegram_502", HTTPStatus: 502,
	}
}

func settleDelivered(t *testing.T, e *env) {
	d := leasedRow(t, e)
	now := base.Add(2 * time.Second)
	require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{
		DeliveryID: d.ID, LeaseOwner: "w", Kind: store.SettleDelivered, Now: now, ProviderMessageID: "tg-42",
		Attempt: domain.Attempt{DeliveryID: d.ID, AttemptNo: 1, StartedAt: base, Duration: time.Second, Outcome: domain.AttemptOK},
	}))
	got, attempts := e.get(d.ID)
	assert.Equal(t, domain.DeliveryDelivered, got.Status)
	assert.Equal(t, "tg-42", got.ProviderMessageID)
	timeEq(t, now, got.DeliveredAt, "delivered_at")
	timeEq(t, now, got.UpdatedAt, "updated_at")
	assert.Zero(t, got.Attempts, "a success is not a counted failure")
	require.Len(t, attempts, 1)
	assert.Equal(t, domain.AttemptOK, attempts[0].Outcome)
	assert.Empty(t, e.claim("w2", base.Add(24*time.Hour), time.Minute, 10), "a delivered row is never claimed again")
}

func settleRetry(t *testing.T, e *env) {
	d := leasedRow(t, e)
	now := base.Add(2 * time.Second)
	next := base.Add(30 * time.Second)
	require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{
		DeliveryID: d.ID, LeaseOwner: "w", Kind: store.SettleRetry, Now: now, NextAttemptAt: next,
		LastError: "upstream 502", LastErrorKind: "retryable", Attempt: attemptFor(d, 1, domain.AttemptRetry),
	}))
	got, attempts := e.get(d.ID)
	assert.Equal(t, domain.DeliveryPending, got.Status)
	assert.Equal(t, 1, got.Attempts, "a retry is a counted failure")
	timeEq(t, next, got.NextAttemptAt, "next_attempt_at")
	assert.Equal(t, "upstream 502", got.LastError)
	assert.Equal(t, "retryable", got.LastErrorKind)
	timeEq(t, now, got.UpdatedAt, "updated_at")
	assert.True(t, got.DeliveredAt.IsZero())
	require.Len(t, attempts, 1)
	assert.Equal(t, domain.AttemptRetry, attempts[0].Outcome)

	assert.Empty(t, e.claim("w", next.Add(-time.Millisecond), time.Minute, 1), "not due before next_attempt_at")
	again := e.claim("w", next, time.Minute, 1)
	require.Len(t, again, 1, "due at next_attempt_at")
	assert.Equal(t, 1, again[0].Attempts)
}

func settleDefer(t *testing.T, e *env) {
	d := leasedRow(t, e)
	next := base.Add(time.Minute)
	require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{
		DeliveryID: d.ID, LeaseOwner: "w", Kind: store.SettleDefer, Now: base.Add(time.Second), NextAttemptAt: next,
		LastError: "provider not connected", LastErrorKind: "not_connected",
		Attempt: attemptFor(d, 1, domain.AttemptDeferred),
	}))
	got, attempts := e.get(d.ID)
	assert.Equal(t, domain.DeliveryPending, got.Status)
	assert.Zero(t, got.Attempts, "a deferral is not counted")
	timeEq(t, next, got.NextAttemptAt, "next_attempt_at")
	assert.Equal(t, "provider not connected", got.LastError)
	assert.Equal(t, "not_connected", got.LastErrorKind)
	require.Len(t, attempts, 1, "a deferral with an outcome is still logged")
	assert.Equal(t, domain.AttemptDeferred, attempts[0].Outcome)
}

func settleDead(t *testing.T, e *env) {
	for _, reason := range []string{"permanent", "exhausted", "expired"} {
		t.Run(reason, func(t *testing.T) {
			d := leasedRow(t, e)
			require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{
				DeliveryID: d.ID, LeaseOwner: "w", Kind: store.SettleDead, Now: base.Add(time.Second), DeadReason: reason,
				LastError: "chat not found", LastErrorKind: "permanent", Attempt: attemptFor(d, 1, domain.AttemptPermanent),
			}))
			got, attempts := e.get(d.ID)
			assert.Equal(t, domain.DeliveryDead, got.Status)
			assert.Equal(t, reason, got.DeadReason)
			assert.Equal(t, "chat not found", got.LastError)
			assert.Len(t, attempts, 1)
			st, err := e.s.Outbox().Stats(e.ctx)
			require.NoError(t, err)
			assert.Positive(t, st.Dead)
			for _, c := range e.claim("x", base.Add(24*time.Hour), time.Minute, 50) {
				assert.NotEqual(t, d.ID, c.ID, "a dead row is never claimed")
			}
		})
	}
}

func settleRelease(t *testing.T, e *env) {
	d := leasedRow(t, e)
	now := base.Add(3 * time.Second)
	require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{
		DeliveryID: d.ID, LeaseOwner: "w", Kind: store.SettleRelease, Now: now,
	}))
	got, attempts := e.get(d.ID)
	assert.Equal(t, domain.DeliveryPending, got.Status)
	assert.Zero(t, got.Attempts, "a release (shutdown) is not counted")
	timeEq(t, now, got.NextAttemptAt, "a released row is due right away")
	assert.Empty(t, attempts, "no attempt row without an outcome")
	again := e.claim("w2", now, time.Minute, 1)
	require.Len(t, again, 1)
	assert.Equal(t, d.ID, again[0].ID)
	assert.Zero(t, again[0].Attempts)
}

func settleNoAttemptRow(t *testing.T, e *env) {
	d := leasedRow(t, e)
	require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{
		DeliveryID: d.ID, LeaseOwner: "w", Kind: store.SettleDefer, Now: base.Add(time.Second),
		NextAttemptAt: base.Add(10 * time.Second), LastError: "limiter", LastErrorKind: "rate_limited",
		Attempt: domain.Attempt{}, // empty Outcome: the limiter deferral is not logged
	}))
	got, attempts := e.get(d.ID)
	assert.Equal(t, domain.DeliveryPending, got.Status, "the transition is applied")
	assert.Equal(t, "limiter", got.LastError)
	assert.Empty(t, attempts, "but no attempt row is written when Outcome is empty")
	assert.Zero(t, e.rawCount("delivery_attempts"))
}

func settleAttemptRoundTrip(t *testing.T, e *env) {
	d := leasedRow(t, e)
	a1 := attemptFor(d, 1, domain.AttemptRetry)
	a1.StartedAt = odd
	require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{
		DeliveryID: d.ID, LeaseOwner: "w", Kind: store.SettleRetry, Now: base.Add(time.Second),
		NextAttemptAt: base.Add(time.Second), LastError: "x", LastErrorKind: "retryable", Attempt: a1,
	}))
	again := e.claim("w", base.Add(time.Second), time.Minute, 1)
	require.Len(t, again, 1)
	a2 := attemptFor(d, 2, domain.AttemptOK)
	a2.ErrorKind, a2.Error, a2.ProviderCode, a2.HTTPStatus = "", "", "", 200
	require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{
		DeliveryID: d.ID, LeaseOwner: "w", Kind: store.SettleDelivered, Now: base.Add(2 * time.Second),
		ProviderMessageID: "m", Attempt: a2,
	}))

	_, attempts := e.get(d.ID)
	require.Len(t, attempts, 2)
	assert.Equal(t, 1, attempts[0].AttemptNo, "attempts are ordered by attempt number")
	assert.Equal(t, 2, attempts[1].AttemptNo)
	for i, want := range []domain.Attempt{a1, a2} {
		got := attempts[i]
		assert.NotEmpty(t, got.ID, "an empty Attempt.ID is assigned by the store")
		assert.Equal(t, d.ID, got.DeliveryID)
		assert.Equal(t, want.AttemptNo, got.AttemptNo)
		timeEq(t, want.StartedAt, got.StartedAt, "started_at")
		assert.Equal(t, want.Duration, got.Duration)
		assert.Equal(t, want.Outcome, got.Outcome)
		assert.Equal(t, want.ErrorKind, got.ErrorKind)
		assert.Equal(t, want.Error, got.Error)
		assert.Equal(t, want.ProviderCode, got.ProviderCode)
		assert.Equal(t, want.HTTPStatus, got.HTTPStatus)
	}
}

func settleRejected(t *testing.T, e *env) {
	d := leasedRow(t, e)
	attempt := attemptFor(d, 1, domain.AttemptOK)
	try := func(name string, s store.Settlement, accept ...error) {
		t.Run(name, func(t *testing.T) {
			err := e.s.Outbox().Settle(e.ctx, s)
			require.Error(t, err)
			ok := errors.Is(err, store.ErrLeaseLost)
			for _, a := range accept {
				ok = ok || errors.Is(err, a)
			}
			assert.True(t, ok, "unexpected error: %v", err)
		})
	}
	try("wrong owner", store.Settlement{DeliveryID: d.ID, LeaseOwner: "someone-else", Kind: store.SettleDelivered, Now: base, Attempt: attempt})
	try("unknown delivery", store.Settlement{DeliveryID: "no-such-delivery", LeaseOwner: "w", Kind: store.SettleDelivered, Now: base, Attempt: attempt}, store.ErrNotFound)

	got, attempts := e.get(d.ID)
	assert.Equal(t, domain.DeliveryLeased, got.Status, "a rejected settle changes nothing")
	assert.Equal(t, "w", got.LeaseOwner)
	assert.Empty(t, attempts)

	// A row that is no longer leased cannot be settled again.
	require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{DeliveryID: d.ID, LeaseOwner: "w", Kind: store.SettleDelivered, Now: base, Attempt: attempt}))
	try("settle twice", store.Settlement{DeliveryID: d.ID, LeaseOwner: "w", Kind: store.SettleDead, Now: base, DeadReason: "permanent", Attempt: attemptFor(d, 2, domain.AttemptPermanent)})
	got, attempts = e.get(d.ID)
	assert.Equal(t, domain.DeliveryDelivered, got.Status)
	assert.Len(t, attempts, 1)

	// A pending (never leased) row cannot be settled either.
	ep := e.endpoint()
	p := newDelivery(ep.ID, base)
	e.enqueueAt(base, ep.ID, p)
	try("pending row", store.Settlement{DeliveryID: p.ID, LeaseOwner: "w", Kind: store.SettleDelivered, Now: base, Attempt: attemptFor(p, 1, domain.AttemptOK)})
}

func settleAtomic(t *testing.T, e *env) {
	first := leasedRow(t, e)
	dup := attemptFor(first, 1, domain.AttemptOK)
	dup.ID = "fixed-attempt-id"
	require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{
		DeliveryID: first.ID, LeaseOwner: "w", Kind: store.SettleDelivered, Now: base, ProviderMessageID: "a", Attempt: dup,
	}))

	ep := e.endpoint()
	second := newDelivery(ep.ID, base)
	e.enqueueAt(base, ep.ID, second)
	require.Len(t, e.claim("w", base, time.Minute, 1), 1)
	clash := attemptFor(second, 1, domain.AttemptOK)
	clash.ID = "fixed-attempt-id" // primary key collision: the attempt insert fails
	err := e.s.Outbox().Settle(e.ctx, store.Settlement{
		DeliveryID: second.ID, LeaseOwner: "w", Kind: store.SettleDelivered, Now: base, ProviderMessageID: "b", Attempt: clash,
	})
	require.Error(t, err)

	got, attempts := e.get(second.ID)
	assert.Equal(t, domain.DeliveryLeased, got.Status, "the delivery update is rolled back with the failed attempt insert")
	assert.Empty(t, got.ProviderMessageID)
	assert.Empty(t, attempts)
}

func requeueRules(t *testing.T, e *env) {
	// dead -> pending, attempts reset, due now.
	d := leasedRow(t, e, func(d *domain.Delivery) { d.MaxAttempts = 3 })
	require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{
		DeliveryID: d.ID, LeaseOwner: "w", Kind: store.SettleRetry, Now: base, NextAttemptAt: base, LastError: "x", LastErrorKind: "retryable",
		Attempt: attemptFor(d, 1, domain.AttemptRetry),
	}))
	require.Len(t, e.claim("w", base, time.Minute, 1), 1)
	require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{
		DeliveryID: d.ID, LeaseOwner: "w", Kind: store.SettleDead, Now: base, DeadReason: "exhausted", Attempt: attemptFor(d, 2, domain.AttemptExhausted),
	}))

	before := time.Now()
	require.NoError(t, e.s.Outbox().Requeue(e.ctx, d.ID))
	got, _ := e.get(d.ID)
	assert.Equal(t, domain.DeliveryPending, got.Status)
	assert.Zero(t, got.Attempts, "requeue resets attempts")
	assert.False(t, got.NextAttemptAt.Before(before.Add(-time.Minute)), "next_attempt_at is now")
	assert.False(t, got.NextAttemptAt.After(time.Now().Add(time.Minute)), "next_attempt_at is now")
	claimed := e.claim("w", time.Now().Add(time.Hour), time.Minute, 1)
	require.Len(t, claimed, 1, "a requeued row is claimable again")
	assert.Equal(t, d.ID, claimed[0].ID)

	// cancelled -> pending.
	ep := e.endpoint()
	c := newDelivery(ep.ID, base)
	e.enqueueAt(base, ep.ID, c)
	require.NoError(t, e.s.Outbox().Cancel(e.ctx, c.ID))
	require.NoError(t, e.s.Outbox().Requeue(e.ctx, c.ID))
	got, _ = e.get(c.ID)
	assert.Equal(t, domain.DeliveryPending, got.Status)

	// Only dead and cancelled rows can be requeued.
	pend := newDelivery(ep.ID, base)
	e.enqueueAt(base, ep.ID, pend)
	require.Error(t, e.s.Outbox().Requeue(e.ctx, pend.ID), "pending")
	muted := newDelivery(ep.ID, base, func(d *domain.Delivery) { d.Status = domain.DeliveryMuted })
	e.enqueueAt(base, ep.ID, muted)
	require.Error(t, e.s.Outbox().Requeue(e.ctx, muted.ID), "muted")
	gm, _ := e.get(muted.ID)
	assert.Equal(t, domain.DeliveryMuted, gm.Status)

	require.ErrorIs(t, e.s.Outbox().Requeue(e.ctx, "no-such-delivery"), store.ErrNotFound)
}

func cancelRules(t *testing.T, e *env) {
	ep := e.endpoint()
	p := newDelivery(ep.ID, base)
	e.enqueueAt(base, ep.ID, p)
	require.NoError(t, e.s.Outbox().Cancel(e.ctx, p.ID))
	got, _ := e.get(p.ID)
	assert.Equal(t, domain.DeliveryCancelled, got.Status)
	assert.Empty(t, e.claim("w", base.Add(time.Hour), time.Minute, 5), "a cancelled row is never claimed")

	// Only pending rows can be cancelled.
	done := leasedRow(t, e)
	require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{DeliveryID: done.ID, LeaseOwner: "w", Kind: store.SettleDelivered, Now: base}))
	require.Error(t, e.s.Outbox().Cancel(e.ctx, done.ID), "delivered")
	g, _ := e.get(done.ID)
	assert.Equal(t, domain.DeliveryDelivered, g.Status)

	dead := leasedRow(t, e)
	require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{DeliveryID: dead.ID, LeaseOwner: "w", Kind: store.SettleDead, Now: base, DeadReason: "permanent"}))
	require.Error(t, e.s.Outbox().Cancel(e.ctx, dead.ID), "dead")

	require.ErrorIs(t, e.s.Outbox().Cancel(e.ctx, "no-such-delivery"), store.ErrNotFound)
}
