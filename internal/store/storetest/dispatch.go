package storetest

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// dispatchCases is the contract of store.DispatchRepo (id-addressed claiming
// for the Redis queue backend); both drivers must pass it.
func dispatchCases() []testCase {
	return []testCase{
		{"ClaimIDsLeasesTheListedDueRowsOnly", dispatchClaimIDs},
		{"ClaimIDsIsFencedLikeClaim", dispatchClaimIDsFencing},
		{"ClaimIDsReclaimsAnExpiredLeaseAndCountsIt", dispatchClaimIDsExpired},
		{"ClaimIDsIgnoresUnknownAndSettledIDs", dispatchClaimIDsIgnores},
		{"ClaimIDsConcurrentlyLeasesEveryRowOnce", dispatchClaimIDsConcurrent},
		{"DueRefsListsPendingAndExpiredLeasesInOrder", dispatchDueRefs},
		{"DueRefsPagesWithAKeysetCursor", dispatchDueRefsPaging},
	}
}

func (e *env) dispatch() store.DispatchRepo {
	e.t.Helper()
	d, ok := e.s.Outbox().(store.DispatchRepo)
	require.True(e.t, ok, "the outbox repository must implement store.DispatchRepo")
	return d
}

func (e *env) claimIDs(owner string, now time.Time, lease time.Duration, idList ...string) []domain.Delivery {
	e.t.Helper()
	rows, err := e.dispatch().ClaimIDs(e.ctx, store.ClaimIDsParams{Owner: owner, Now: now, Lease: lease, IDs: idList})
	require.NoError(e.t, err)
	return rows
}

func dispatchClaimIDs(t *testing.T, e *env) {
	ep := e.endpoint()
	due := e.pending(ep.ID, base, 3)
	future := e.pending(ep.ID, base.Add(time.Hour), 1)[0]
	other := e.pending(ep.ID, base, 1)[0]

	now := base.Add(time.Minute)
	got := e.claimIDs("w1", now, 5*time.Minute, due[0].ID, due[1].ID, future.ID)
	require.ElementsMatch(t, []string{due[0].ID, due[1].ID}, ids(got), "only listed, due rows are leased")
	for _, c := range got {
		assert.Equal(t, domain.DeliveryLeased, c.Status)
		assert.Equal(t, "w1", c.LeaseOwner)
		timeEq(t, now.Add(5*time.Minute), c.LeaseUntil, "lease_until")
		assert.Zero(t, c.Attempts, "claiming a pending row is not a counted attempt")
		stored, _ := e.get(c.ID)
		requireDeliveryEqual(t, c, stored)
		assert.Equal(t, "hello", c.Message, "claimed rows carry the full payload")
	}
	for _, d := range []domain.Delivery{due[2], future, other} {
		stored, _ := e.get(d.ID)
		assert.Equal(t, domain.DeliveryPending, stored.Status, "unlisted or not-yet-due rows stay pending")
		assert.Empty(t, stored.LeaseOwner)
	}
	// The plain Claim still sees what ClaimIDs left.
	rest := e.claim("w2", now, time.Minute, 10)
	assert.ElementsMatch(t, []string{due[2].ID, other.ID}, ids(rest))
}

func dispatchClaimIDsFencing(t *testing.T, e *env) {
	ep := e.endpoint()
	d := e.pending(ep.ID, base, 1)[0]
	require.Len(t, e.claimIDs("a", base, 5*time.Minute, d.ID), 1)
	assert.Empty(t, e.claimIDs("b", base.Add(time.Minute), time.Minute, d.ID), "an unexpired lease cannot be taken by id")
	require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{
		DeliveryID: d.ID, LeaseOwner: "a", Kind: store.SettleDelivered, Now: base.Add(time.Minute), ProviderMessageID: "p1",
	}))
	assert.Empty(t, e.claimIDs("b", base.Add(time.Hour), time.Minute, d.ID), "a delivered row is never claimed")
	_, err := e.s.Outbox().Claim(e.ctx, store.ClaimParams{Owner: "", Now: base, Lease: time.Minute, Limit: 1})
	require.Error(t, err)
	_, err = e.dispatch().ClaimIDs(e.ctx, store.ClaimIDsParams{Now: base, Lease: time.Minute, IDs: []string{d.ID}})
	require.Error(t, err, "a lease owner is required")
}

func dispatchClaimIDsExpired(t *testing.T, e *env) {
	ep := e.endpoint()
	d := e.pending(ep.ID, base, 1)[0]
	require.Len(t, e.claimIDs("a", base, 5*time.Minute, d.ID), 1)
	at := base.Add(5 * time.Minute)
	got := e.claimIDs("b", at, 2*time.Minute, d.ID)
	require.Len(t, got, 1)
	assert.Equal(t, "b", got[0].LeaseOwner)
	assert.Equal(t, 1, got[0].Attempts, "reclaiming an expired lease counts an attempt")
	timeEq(t, at.Add(2*time.Minute), got[0].LeaseUntil, "lease_until")
}

func dispatchClaimIDsIgnores(t *testing.T, e *env) {
	ep := e.endpoint()
	d := e.pending(ep.ID, base, 1)[0]
	assert.Empty(t, e.claimIDs("w", base, time.Minute))
	got := e.claimIDs("w", base, time.Minute, "no-such-id", d.ID, d.ID)
	assert.Len(t, got, 1, "unknown ids are skipped; a repeated id is claimed once")
}

func dispatchClaimIDsConcurrent(t *testing.T, e *env) {
	ep := e.endpoint()
	rows := e.pending(ep.ID, base, 20)
	all := ids(rows)
	var (
		mu      sync.Mutex
		claimed = map[string]string{}
		wg      sync.WaitGroup
	)
	for w := range 4 {
		wg.Go(func() {
			owner := string(rune('a' + w)) // #nosec G115 -- w is 0 to 3
			got, err := e.dispatch().ClaimIDs(e.ctx, store.ClaimIDsParams{Owner: owner, Now: base, Lease: time.Minute, IDs: all})
			if !assert.NoError(t, err) {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for _, d := range got {
				prev, dup := claimed[d.ID]
				assert.False(t, dup, "row %s claimed by %s and %s", d.ID, prev, owner)
				claimed[d.ID] = owner
			}
		})
	}
	wg.Wait()
	assert.Len(t, claimed, len(all), "every row is leased by exactly one claimer")
}

func dispatchDueRefs(t *testing.T, e *env) {
	ep := e.endpoint()
	p1 := e.pending(ep.ID, base.Add(2*time.Second), 1)[0]
	p0 := e.pending(ep.ID, base, 1)[0]
	soon := e.pending(ep.ID, base.Add(10*time.Second), 1)[0]
	e.pending(ep.ID, base.Add(time.Hour), 1)
	leased := e.pending(ep.ID, base.Add(time.Second), 1)[0]
	require.Len(t, e.claimIDs("w", base.Add(time.Second), time.Second, leased.ID), 1) // lease_until = base+2s

	refs, err := e.dispatch().DueRefs(e.ctx, store.DueParams{Until: base.Add(10 * time.Second), Limit: 100})
	require.NoError(t, err)
	var got []string
	for _, r := range refs {
		got = append(got, r.ID)
	}
	// p0 at +0, then p1 and the expired lease at +2s (ordered by id), then soon.
	require.Len(t, got, 4)
	assert.Equal(t, p0.ID, got[0])
	assert.ElementsMatch(t, []string{p1.ID, leased.ID}, got[1:3])
	assert.Equal(t, soon.ID, got[3])
	timeEq(t, base, refs[0].At, "pending At is next_attempt_at")
	for _, r := range refs {
		if r.ID == leased.ID {
			timeEq(t, base.Add(2*time.Second), r.At, "leased At is lease_until")
		}
	}

	none, err := e.dispatch().DueRefs(e.ctx, store.DueParams{Until: base.Add(-time.Second), Limit: 10})
	require.NoError(t, err)
	assert.Empty(t, none)
	zero, err := e.dispatch().DueRefs(e.ctx, store.DueParams{Until: base.Add(time.Hour), Limit: 0})
	require.NoError(t, err)
	assert.Empty(t, zero)
}

func dispatchDueRefsPaging(t *testing.T, e *env) {
	ep := e.endpoint()
	e.pending(ep.ID, base, 7, func(i int, d *domain.Delivery) { d.NextAttemptAt = base.Add(time.Duration(i/3) * time.Second) })
	var all []store.DueRef
	after := store.DueRef{}
	for range 10 {
		page, err := e.dispatch().DueRefs(e.ctx, store.DueParams{Until: base.Add(time.Minute), After: after, Limit: 3})
		require.NoError(t, err)
		if len(page) == 0 {
			break
		}
		all = append(all, page...)
		after = page[len(page)-1]
	}
	require.Len(t, all, 7, "paging visits every row exactly once")
	seen := map[string]bool{}
	for i, r := range all {
		assert.False(t, seen[r.ID], "duplicate %s", r.ID)
		seen[r.ID] = true
		if i > 0 {
			assert.False(t, r.At.Before(all[i-1].At), "ordered by due time")
		}
	}
}
