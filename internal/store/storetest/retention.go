package storetest

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// farFuture is a cut-off later than every timestamp the suite writes,
// including the ones taken from the wall clock (Cancel, Requeue).
var farFuture = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

func retentionCases() []testCase {
	return []testCase{
		{"PurgeDeletesOnlyTerminalDeliveries", purgeTerminalOnly},
		{"PurgeCutoffIsExclusive", purgeCutoffExclusive},
		{"PurgeRunsInBatches", purgeBatches},
		{"PurgeRequestsAndSetNullOnDeliveries", purgeRequests},
		{"PurgeNullsPayloads", purgePayloads},
		{"PurgeReleasesDedupeKeys", purgeDedupeKeys},
		{"PurgeExpiredAdminSessions", purgeSessions},
		{"PurgeExpiredRepeatState", purgeRepeatState},
		{"PurgeExpiredEndpointSecrets", purgeEndpointSecrets},
	}
}

func purge(t *testing.T, e *env, p store.PurgeParams) store.PurgeResult {
	t.Helper()
	if p.BatchSize == 0 {
		p.BatchSize = 1000
	}
	res, err := e.s.Maintenance().Purge(e.ctx, p)
	require.NoError(t, err)
	return res
}

func purgeTerminalOnly(t *testing.T, e *env) {
	ep := e.endpoint()
	// Five terminal rows: delivered, dead, muted, suppressed, cancelled.
	rows := e.pending(ep.ID, base, 3)
	leased := e.claim("w", base, time.Minute, 3)
	require.ElementsMatch(t, ids(rows), ids(leased))
	require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{
		DeliveryID: leased[0].ID, LeaseOwner: "w", Kind: store.SettleDelivered, Now: base,
		Attempt: domain.Attempt{DeliveryID: leased[0].ID, AttemptNo: 1, StartedAt: base, Outcome: domain.AttemptOK},
	}))
	require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{
		DeliveryID: leased[1].ID, LeaseOwner: "w", Kind: store.SettleDead, Now: base, DeadReason: "permanent",
		Attempt: domain.Attempt{DeliveryID: leased[1].ID, AttemptNo: 1, StartedAt: base, Outcome: domain.AttemptPermanent},
	}))
	require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{DeliveryID: leased[2].ID, LeaseOwner: "w", Kind: store.SettleRelease, Now: base}))
	require.NoError(t, e.s.Outbox().Cancel(e.ctx, leased[2].ID))

	muted := newDelivery(ep.ID, base, func(d *domain.Delivery) { d.Status = domain.DeliveryMuted })
	supp := newDelivery(ep.ID, base, func(d *domain.Delivery) { d.Status = domain.DeliverySuppressed })
	// Two live rows with an old updated_at: pending (not due) and leased.
	pend := newDelivery(ep.ID, base, func(d *domain.Delivery) { d.NextAttemptAt = base.Add(1000 * time.Hour) })
	lease := newDelivery(ep.ID, base, func(d *domain.Delivery) { d.NextAttemptAt = base.Add(time.Minute) })
	e.enqueueAt(base, ep.ID, muted, supp, pend, lease)
	got := e.claim("w2", base.Add(time.Minute), time.Hour, 5)
	require.Equal(t, []string{lease.ID}, ids(got))
	require.Positive(t, e.rawCount("delivery_attempts"))

	res := purge(t, e, store.PurgeParams{Now: farFuture, DeliveriesBefore: farFuture})
	assert.Equal(t, store.PurgeResult{Deliveries: 5}, res)

	for _, d := range leased {
		_, _, err := e.s.Outbox().Get(e.ctx, d.ID)
		require.ErrorIs(t, err, store.ErrNotFound, "terminal row %s is purged", d.ID)
	}
	for _, id := range []string{muted.ID, supp.ID} {
		_, _, err := e.s.Outbox().Get(e.ctx, id)
		require.ErrorIs(t, err, store.ErrNotFound)
	}
	p, _ := e.get(pend.ID)
	assert.Equal(t, domain.DeliveryPending, p.Status, "pending rows are never purged")
	l, _ := e.get(lease.ID)
	assert.Equal(t, domain.DeliveryLeased, l.Status, "leased rows are never purged")
	assert.Zero(t, e.rawCount("delivery_attempts"), "attempts cascade with their delivery")
}

func purgeCutoffExclusive(t *testing.T, e *env) {
	ep := e.endpoint()
	cut := base.Add(24 * time.Hour)
	mk := func(updated time.Time) domain.Delivery {
		return newDelivery(ep.ID, base, func(d *domain.Delivery) { d.Status = domain.DeliveryMuted; d.UpdatedAt = updated })
	}
	old, edge, fresh := mk(cut.Add(-time.Hour)), mk(cut), mk(cut.Add(time.Hour))
	e.enqueueAt(base, ep.ID, old, edge, fresh)

	res := purge(t, e, store.PurgeParams{Now: cut, DeliveriesBefore: cut})
	assert.Equal(t, int64(1), res.Deliveries, "updated_at < cutoff is deleted; equal or newer is kept")
	_, _, err := e.s.Outbox().Get(e.ctx, old.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	for _, d := range []domain.Delivery{edge, fresh} {
		_, _, err := e.s.Outbox().Get(e.ctx, d.ID)
		require.NoError(t, err)
	}
}

func purgeBatches(t *testing.T, e *env) {
	ep := e.endpoint()
	var items []domain.Delivery
	for range 7 {
		items = append(items, newDelivery(ep.ID, base, func(d *domain.Delivery) { d.Status = domain.DeliverySuppressed }))
	}
	e.enqueueAt(base, ep.ID, items...)

	var counts []int64
	for range 6 {
		res := purge(t, e, store.PurgeParams{Now: farFuture, DeliveriesBefore: farFuture, BatchSize: 3})
		counts = append(counts, res.Deliveries)
		if res.Deliveries == 0 {
			break
		}
	}
	assert.Equal(t, []int64{3, 3, 1, 0}, counts, "each Purge call is bounded by BatchSize")
	st, err := e.s.Outbox().Stats(e.ctx)
	require.NoError(t, err)
	assert.Zero(t, st.Pending)
	page, err := e.s.Outbox().List(e.ctx, store.DeliveryFilter{EndpointID: ep.ID}, store.Page{Limit: 100})
	require.NoError(t, err)
	assert.Empty(t, page.Items)
}

func purgeRequests(t *testing.T, e *env) {
	ep := e.endpoint()
	cut := base.Add(24 * time.Hour)
	old := newRequest(ep.ID, cut.Add(-time.Hour))
	edge := newRequest(ep.ID, cut)
	fresh := newRequest(ep.ID, cut.Add(time.Hour))
	for _, r := range []domain.RequestLog{old, edge, fresh} {
		require.NoError(t, e.s.Requests().Insert(e.ctx, r))
	}
	// A request that owns a (fresh) delivery: purging the request must keep the
	// delivery and clear its request_id.
	owner := newRequest(ep.ID, cut.Add(-2*time.Hour))
	d := newDelivery(ep.ID, cut.Add(time.Hour), func(d *domain.Delivery) { d.RequestID = owner.ID })
	_, err := e.s.Outbox().Enqueue(e.ctx, store.EnqueueBatch{
		Request: owner, Items: []store.EnqueueItem{{Delivery: d}}, Now: cut.Add(time.Hour), IdempotencyWindow: window,
	})
	require.NoError(t, err)

	res := purge(t, e, store.PurgeParams{Now: cut, RequestsBefore: cut})
	assert.Equal(t, store.PurgeResult{Requests: 2}, res, "only requests older than the cutoff go")
	for _, id := range []string{old.ID, owner.ID} {
		_, err := e.s.Requests().Get(e.ctx, id)
		require.ErrorIs(t, err, store.ErrNotFound)
	}
	for _, id := range []string{edge.ID, fresh.ID} {
		_, err := e.s.Requests().Get(e.ctx, id)
		require.NoError(t, err)
	}
	got, _ := e.get(d.ID)
	assert.Empty(t, got.RequestID, "deleting the request sets deliveries.request_id to null")
	assert.Equal(t, domain.DeliveryPending, got.Status)
}

func purgePayloads(t *testing.T, e *env) {
	ep := e.endpoint()
	cut := base.Add(24 * time.Hour)
	old := newRequest(ep.ID, cut.Add(-time.Hour), func(r *domain.RequestLog) { r.Payload = `{"old":true}` })
	fresh := newRequest(ep.ID, cut.Add(time.Hour), func(r *domain.RequestLog) { r.Payload = `{"fresh":true}` })
	bare := newRequest(ep.ID, cut.Add(-time.Hour), func(r *domain.RequestLog) { r.Payload = "" })
	for _, r := range []domain.RequestLog{old, fresh, bare} {
		require.NoError(t, e.s.Requests().Insert(e.ctx, r))
	}

	res := purge(t, e, store.PurgeParams{Now: cut, PayloadsBefore: cut})
	assert.Equal(t, store.PurgeResult{Payloads: 1}, res, "only rows that still hold a payload count")

	got, err := e.s.Requests().Get(e.ctx, old.ID)
	require.NoError(t, err, "the request row itself stays")
	assert.Empty(t, got.Payload, "the payload is nulled")
	assert.Equal(t, old.Outcome, got.Outcome)
	assert.Equal(t, old.GroupKey, got.GroupKey)
	got, err = e.s.Requests().Get(e.ctx, fresh.ID)
	require.NoError(t, err)
	assert.Equal(t, `{"fresh":true}`, got.Payload)

	assert.Equal(t, store.PurgeResult{}, purge(t, e, store.PurgeParams{Now: cut, PayloadsBefore: cut}), "idempotent")
}

func purgeDedupeKeys(t *testing.T, e *env) {
	ep := e.endpoint()
	cut := base.Add(24 * time.Hour)
	old := newDelivery(ep.ID, cut.Add(-time.Hour), func(d *domain.Delivery) { d.DedupeKey = "old-key"; d.NextAttemptAt = farFuture })
	fresh := newDelivery(ep.ID, cut.Add(time.Hour), func(d *domain.Delivery) { d.DedupeKey = "fresh-key"; d.NextAttemptAt = farFuture })
	e.enqueueAt(cut.Add(time.Hour), ep.ID, old, fresh)

	res := purge(t, e, store.PurgeParams{Now: cut, DedupeBefore: cut})
	assert.Equal(t, store.PurgeResult{DedupeKeys: 1}, res)

	gotOld, _ := e.get(old.ID)
	assert.Empty(t, gotOld.DedupeKey, "the key is released")
	assert.Equal(t, domain.DeliveryPending, gotOld.Status, "the row itself stays, pending rows included")
	gotFresh, _ := e.get(fresh.ID)
	assert.Equal(t, "fresh-key", gotFresh.DedupeKey)

	// The released key is accepted again; the held key is still a duplicate.
	// 1 s after "fresh" was created, well inside the idempotency window.
	at := cut.Add(time.Hour + time.Second)
	again := newDelivery(ep.ID, at, func(d *domain.Delivery) { d.DedupeKey = "old-key" })
	held := newDelivery(ep.ID, at, func(d *domain.Delivery) { d.DedupeKey = "fresh-key" })
	r1, _ := e.enqueueAt(at, ep.ID, again)
	assert.Len(t, r1.Inserted, 1)
	r2, _ := e.enqueueAt(at, ep.ID, held)
	assert.Equal(t, 1, r2.Duplicates)
}

func purgeSessions(t *testing.T, e *env) {
	_, err := e.s.Users().EnsureDefault(e.ctx, "admin")
	require.NoError(t, err)
	cut := base.Add(24 * time.Hour)
	mk := func(hash string, expires time.Time) {
		require.NoError(t, e.s.AdminSessions().Create(e.ctx, domain.AdminSession{
			IDHash: hash, UserID: domain.DefaultOwnerID, CSRFToken: "c", CreatedAt: base, LastSeenAt: base, ExpiresAt: expires,
		}))
	}
	mk("expired", cut.Add(-time.Hour))
	mk("valid", cut.Add(time.Hour))

	res := purge(t, e, store.PurgeParams{Now: cut})
	assert.Equal(t, store.PurgeResult{AdminSessions: 1}, res)
	_, err = e.s.AdminSessions().Get(e.ctx, "valid", cut)
	require.NoError(t, err)
	assert.Equal(t, int64(1), e.rawCount("admin_sessions"))
}

func purgeRepeatState(t *testing.T, e *env) {
	ep := e.endpoint()
	cut := base.Add(24 * time.Hour)
	d1 := newDelivery(ep.ID, base)
	b1 := batch(ep.ID, base, d1)
	b1.Items[0].RepeatMarks = []store.RepeatMark{
		{EndpointID: ep.ID, StateHash: "expired", ExpiresAt: cut.Add(-time.Hour)},
		{EndpointID: ep.ID, StateHash: "live", ExpiresAt: cut.Add(time.Hour)},
	}
	_, err := e.s.Outbox().Enqueue(e.ctx, b1)
	require.NoError(t, err)
	require.Equal(t, int64(2), e.rawCount("repeat_state"))

	res := purge(t, e, store.PurgeParams{Now: cut})
	assert.Equal(t, store.PurgeResult{RepeatState: 1}, res)
	assert.Equal(t, int64(1), e.rawCount("repeat_state"))
	seen, err := e.s.Repeat().Seen(e.ctx, ep.ID, []string{"expired", "live"}, cut)
	require.NoError(t, err)
	assert.True(t, seen["live"])
	assert.False(t, seen["expired"])
}

func purgeEndpointSecrets(t *testing.T, e *env) {
	cut := base.Add(24 * time.Hour)
	ep := e.endpoint()
	keep := e.endpoint()
	for _, target := range []struct {
		ep  domain.Endpoint
		exp time.Time
	}{{ep, cut.Add(-time.Hour)}, {keep, cut.Add(time.Hour)}} {
		require.NoError(t, e.s.Secrets().Rotate(e.ctx, newSecret(target.ep.ID, "primary", 1, "k1"), target.exp))
		require.NoError(t, e.s.Secrets().Rotate(e.ctx, newSecret(target.ep.ID, "primary", 2, "k1"), target.exp))
	}
	require.Equal(t, int64(4), e.rawCount("endpoint_secrets"))

	res := purge(t, e, store.PurgeParams{Now: cut})
	assert.Equal(t, store.PurgeResult{EndpointSecrets: 1}, res, "only the expired previous secret is purged")
	assert.Equal(t, int64(3), e.rawCount("endpoint_secrets"))

	act, err := e.s.Secrets().Active(e.ctx, ep.ID, base)
	require.NoError(t, err)
	m := byLabel(t, act)
	assert.Len(t, m, 1, "the primary stays, the expired previous is gone even for an earlier clock")
	assert.Contains(t, m, "primary")
	act, err = e.s.Secrets().Active(e.ctx, keep.ID, base)
	require.NoError(t, err)
	assert.Len(t, act, 2)
}
