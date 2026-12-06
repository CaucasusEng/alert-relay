package storetest

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

func claimCases() []testCase {
	return []testCase{
		{"LeasesDueRowsOnly", claimDueOnly},
		{"EmptyQueueReturnsNothing", claimEmpty},
		{"OrdersByNextAttemptAt", claimOrdering},
		{"HonoursLimit", claimLimit},
		{"IgnoresNonLiveStatuses", claimNonLive},
		{"UnexpiredLeaseIsNotClaimable", claimUnexpiredLease},
		{"ExpiredLeaseReclaimedWithAttemptIncrement", claimExpiredLease},
		{"StaleOwnerIsFenced", claimFencing},
		{"ConcurrentClaimersLeaseEveryRowExactlyOnce", claimConcurrent},
	}
}

func claimDueOnly(t *testing.T, e *env) {
	ep := e.endpoint()
	due := e.pending(ep.ID, base, 3)
	future := e.pending(ep.ID, base.Add(time.Hour), 1)[0]

	now := base.Add(time.Minute)
	got := e.claim("worker-1", now, 5*time.Minute, 10)
	require.ElementsMatch(t, ids(due), ids(got), "only rows with next_attempt_at <= now are leased")

	for _, c := range got {
		assert.Equal(t, domain.DeliveryLeased, c.Status)
		assert.Equal(t, "worker-1", c.LeaseOwner)
		timeEq(t, now.Add(5*time.Minute), c.LeaseUntil, "lease_until")
		assert.Zero(t, c.Attempts, "claiming a pending row is not a counted attempt")
		timeEq(t, now, c.UpdatedAt, "updated_at")
		stored, _ := e.get(c.ID)
		requireDeliveryEqual(t, c, stored)
	}
	// The claimed rows carry the full payload, untouched.
	for _, c := range got {
		assert.Equal(t, "hello", c.Message)
		assert.Equal(t, ep.ID, c.EndpointID)
		assert.JSONEq(t, `{"chat_id":"-1001"}`, string(c.Destination))
	}

	untouched, _ := e.get(future.ID)
	assert.Equal(t, domain.DeliveryPending, untouched.Status)
	assert.Empty(t, untouched.LeaseOwner)

	st, err := e.s.Outbox().Stats(e.ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(1), st.Pending)
	assert.Equal(t, int64(3), st.Leased)

	assert.Empty(t, e.claim("worker-2", now, time.Minute, 10), "leased rows are not handed out twice")
}

func claimEmpty(t *testing.T, e *env) {
	assert.Empty(t, e.claim("w", base, time.Minute, 10))
}

func claimOrdering(t *testing.T, e *env) {
	ep := e.endpoint()
	offsets := []time.Duration{3 * time.Minute, 0, 2 * time.Minute, time.Minute, 4 * time.Minute}
	byOffset := map[time.Duration]string{}
	for _, off := range offsets {
		d := e.pending(ep.ID, base.Add(off), 1)[0]
		byOffset[off] = d.ID
	}
	now := base.Add(time.Hour)

	// Limit 1 repeatedly: strictly ascending next_attempt_at.
	for _, off := range []time.Duration{0, time.Minute} {
		got := e.claim("w", now, time.Hour, 1)
		require.Len(t, got, 1)
		assert.Equal(t, byOffset[off], got[0].ID, "earliest next_attempt_at first (offset %s)", off)
	}
	// Limit 2 takes the next two earliest.
	got := e.claim("w", now, time.Hour, 2)
	assert.ElementsMatch(t, []string{byOffset[2*time.Minute], byOffset[3*time.Minute]}, ids(got))
	got = e.claim("w", now, time.Hour, 5)
	assert.Equal(t, []string{byOffset[4*time.Minute]}, ids(got))
}

func claimLimit(t *testing.T, e *env) {
	ep := e.endpoint()
	e.pending(ep.ID, base, 10)
	got := e.claim("w", base, time.Minute, 4)
	assert.Len(t, got, 4, "Limit is honoured")
	st, err := e.s.Outbox().Stats(e.ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(6), st.Pending)
	assert.Equal(t, int64(4), st.Leased)
	rest := e.claim("w", base, time.Minute, 100)
	assert.Len(t, rest, 6)
}

func claimNonLive(t *testing.T, e *env) {
	ep := e.endpoint()
	three := e.pending(ep.ID, base, 3)
	leased := e.claim("w", base, time.Minute, 10)
	require.ElementsMatch(t, ids(three), ids(leased))

	// Walk the three rows into delivered, dead and cancelled through the public API.
	settle := func(id string, kind store.SettleKind, reason string) {
		require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{
			DeliveryID: id, LeaseOwner: "w", Kind: kind, Now: base, DeadReason: reason,
		}))
	}
	settle(leased[0].ID, store.SettleDelivered, "")
	settle(leased[1].ID, store.SettleDead, "permanent")
	settle(leased[2].ID, store.SettleRelease, "")
	require.NoError(t, e.s.Outbox().Cancel(e.ctx, leased[2].ID))

	muted := newDelivery(ep.ID, base, func(d *domain.Delivery) { d.Status = domain.DeliveryMuted })
	live := newDelivery(ep.ID, base)
	e.enqueueAt(base, ep.ID, muted, live)

	got := e.claim("w2", base.Add(24*time.Hour), time.Minute, 10)
	require.Len(t, got, 1, "delivered, dead, cancelled and muted rows are never claimed")
	assert.Equal(t, live.ID, got[0].ID)
}

func claimUnexpiredLease(t *testing.T, e *env) {
	ep := e.endpoint()
	d := e.pending(ep.ID, base, 1)[0]
	require.Len(t, e.claim("a", base, 5*time.Minute, 1), 1)

	assert.Empty(t, e.claim("b", base.Add(5*time.Minute-time.Millisecond), time.Minute, 1), "lease still valid 1 ms before expiry")
	got, _ := e.get(d.ID)
	assert.Equal(t, "a", got.LeaseOwner)
	assert.Zero(t, got.Attempts)
}

func claimExpiredLease(t *testing.T, e *env) {
	ep := e.endpoint()
	d := e.pending(ep.ID, base, 1)[0]
	require.Len(t, e.claim("a", base, 5*time.Minute, 1), 1)

	reclaimAt := base.Add(5 * time.Minute) // lease_until <= now: expired exactly at its end
	got := e.claim("b", reclaimAt, 2*time.Minute, 1)
	require.Len(t, got, 1)
	assert.Equal(t, d.ID, got[0].ID)
	assert.Equal(t, "b", got[0].LeaseOwner, "the new owner holds the lease")
	assert.Equal(t, 1, got[0].Attempts, "reclaiming an expired lease counts an attempt")
	timeEq(t, reclaimAt.Add(2*time.Minute), got[0].LeaseUntil, "lease_until")
	assert.Equal(t, domain.DeliveryLeased, got[0].Status)

	// Reclaimed again after another expiry: the count keeps growing.
	got = e.claim("c", reclaimAt.Add(3*time.Minute), time.Minute, 1)
	require.Len(t, got, 1)
	assert.Equal(t, 2, got[0].Attempts)
	assert.Equal(t, "c", got[0].LeaseOwner)
}

func claimFencing(t *testing.T, e *env) {
	ep := e.endpoint()
	d := e.pending(ep.ID, base, 1)[0]
	require.Len(t, e.claim("stale", base, time.Minute, 1), 1)
	reclaimed := e.claim("fresh", base.Add(2*time.Minute), time.Minute, 1)
	require.Len(t, reclaimed, 1)

	err := e.s.Outbox().Settle(e.ctx, store.Settlement{
		DeliveryID: d.ID, LeaseOwner: "stale", Kind: store.SettleDelivered, Now: base.Add(3 * time.Minute),
		ProviderMessageID: "late",
		Attempt:           domain.Attempt{DeliveryID: d.ID, AttemptNo: 1, StartedAt: base, Outcome: domain.AttemptOK},
	})
	require.ErrorIs(t, err, store.ErrLeaseLost, "the previous owner is fenced out")

	got, attempts := e.get(d.ID)
	assert.Equal(t, domain.DeliveryLeased, got.Status, "a fenced settle changes nothing")
	assert.Equal(t, "fresh", got.LeaseOwner)
	assert.Empty(t, got.ProviderMessageID)
	assert.Empty(t, attempts, "and writes no attempt row")

	require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{
		DeliveryID: d.ID, LeaseOwner: "fresh", Kind: store.SettleDelivered, Now: base.Add(3 * time.Minute),
		ProviderMessageID: "ok-1",
		Attempt:           domain.Attempt{DeliveryID: d.ID, AttemptNo: 2, StartedAt: base, Outcome: domain.AttemptOK},
	}))
	got, attempts = e.get(d.ID)
	assert.Equal(t, domain.DeliveryDelivered, got.Status)
	assert.Len(t, attempts, 1)
}

func claimConcurrent(t *testing.T, e *env) {
	ep := e.endpoint()
	const rows, claimers = 60, 8
	want := map[string]bool{}
	for _, d := range e.pending(ep.ID, base, rows) {
		want[d.ID] = true
	}

	var mu sync.Mutex
	owners := map[string]string{}
	var dup []string
	var wg sync.WaitGroup
	errs := make(chan error, claimers)
	for c := range claimers {
		wg.Go(func() {
			owner := fmt.Sprintf("claimer-%d", c)
			// Bounded: a broken Claim that keeps re-leasing rows must fail the
			// test, not hang it.
			for range rows {
				got, err := e.s.Outbox().Claim(e.ctx, store.ClaimParams{Owner: owner, Now: base, Lease: time.Hour, Limit: 5})
				if err != nil {
					errs <- err
					return
				}
				if len(got) == 0 {
					return
				}
				mu.Lock()
				for _, d := range got {
					if prev, ok := owners[d.ID]; ok {
						dup = append(dup, fmt.Sprintf("%s claimed by %s and %s", d.ID, prev, owner))
					}
					owners[d.ID] = owner
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	assert.Empty(t, dup, "no row may be leased twice")
	assert.Len(t, owners, rows, "every row is leased")
	for id := range want {
		assert.Contains(t, owners, id)
	}
	st, err := e.s.Outbox().Stats(e.ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(rows), st.Leased)
	assert.Zero(t, st.Pending)

	// The stored owner is the one that received the row.
	for id, owner := range owners {
		got, _ := e.get(id)
		require.Equal(t, owner, got.LeaseOwner)
	}
}
