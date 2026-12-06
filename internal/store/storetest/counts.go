package storetest

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

func countCases() []testCase {
	return []testCase{
		{"DeliveryCountByStatus", deliveryCounts},
		{"CountsIgnorePaging", countsIgnorePaging},
		{"RequestCountByOutcome", requestCounts},
		{"RequestAlertCount", requestAlertCount},
	}
}

// tally counts items per status the slow way, to compare with CountByStatus.
func tally(items []domain.Delivery) map[domain.DeliveryStatus]int64 {
	out := map[domain.DeliveryStatus]int64{}
	for _, d := range items {
		out[d.Status]++
	}
	return out
}

func deliveryCounts(t *testing.T, e *env) {
	a, b := e.endpoint(), e.endpoint()
	h := func(n float64) time.Time { return base.Add(time.Duration(n * float64(time.Hour))) }
	mk := func(ep domain.Endpoint, at time.Time, mut ...func(*domain.Delivery)) {
		e.enqueueAt(at, ep.ID, newDelivery(ep.ID, at, mut...))
	}
	status := func(s domain.DeliveryStatus) func(*domain.Delivery) {
		return func(d *domain.Delivery) { d.Status = s }
	}
	test := func(d *domain.Delivery) { d.IsTest = true }
	mk(a, h(0))
	mk(a, h(1), status(domain.DeliveryMuted))
	mk(a, h(2), status(domain.DeliverySuppressed), test)
	mk(a, h(3), test)
	mk(a, h(3.5), status(domain.DeliveryMuted))
	mk(b, h(1.5))
	mk(b, h(4), status(domain.DeliveryMuted), test)

	yes, no := true, false
	tests := []struct {
		name string
		f    store.DeliveryFilter
		want map[domain.DeliveryStatus]int64
	}{
		{"no filter", store.DeliveryFilter{}, map[domain.DeliveryStatus]int64{domain.DeliveryPending: 3, domain.DeliveryMuted: 3, domain.DeliverySuppressed: 1}},
		{"endpoint", store.DeliveryFilter{EndpointID: a.ID}, map[domain.DeliveryStatus]int64{domain.DeliveryPending: 2, domain.DeliveryMuted: 2, domain.DeliverySuppressed: 1}},
		{"other endpoint", store.DeliveryFilter{EndpointID: b.ID}, map[domain.DeliveryStatus]int64{domain.DeliveryPending: 1, domain.DeliveryMuted: 1}},
		{"status set", store.DeliveryFilter{Status: []domain.DeliveryStatus{domain.DeliveryMuted, domain.DeliverySuppressed}}, map[domain.DeliveryStatus]int64{domain.DeliveryMuted: 3, domain.DeliverySuppressed: 1}},
		{"one status", store.DeliveryFilter{EndpointID: a.ID, Status: []domain.DeliveryStatus{domain.DeliveryPending}}, map[domain.DeliveryStatus]int64{domain.DeliveryPending: 2}},
		{"since", store.DeliveryFilter{Since: h(3)}, map[domain.DeliveryStatus]int64{domain.DeliveryPending: 1, domain.DeliveryMuted: 2}},
		{"since is inclusive", store.DeliveryFilter{Since: h(4)}, map[domain.DeliveryStatus]int64{domain.DeliveryMuted: 1}},
		{"until is exclusive", store.DeliveryFilter{Until: h(1)}, map[domain.DeliveryStatus]int64{domain.DeliveryPending: 1}},
		{"since and until", store.DeliveryFilter{Since: h(1), Until: h(3)}, map[domain.DeliveryStatus]int64{domain.DeliveryPending: 1, domain.DeliveryMuted: 1, domain.DeliverySuppressed: 1}},
		{"is_test true", store.DeliveryFilter{IsTest: &yes}, map[domain.DeliveryStatus]int64{domain.DeliveryPending: 1, domain.DeliverySuppressed: 1, domain.DeliveryMuted: 1}},
		{"is_test false", store.DeliveryFilter{IsTest: &no}, map[domain.DeliveryStatus]int64{domain.DeliveryPending: 2, domain.DeliveryMuted: 2}},
		{"combined", store.DeliveryFilter{EndpointID: a.ID, IsTest: &no, Status: []domain.DeliveryStatus{domain.DeliveryMuted}, Since: h(0.5)}, map[domain.DeliveryStatus]int64{domain.DeliveryMuted: 2}},
		{"nothing matches", store.DeliveryFilter{EndpointID: "no-such-endpoint"}, map[domain.DeliveryStatus]int64{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := e.s.Outbox().CountByStatus(e.ctx, tc.f)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			// The counts always agree with what List returns for the same filter.
			assert.Equal(t, tally(listDeliveries(t, e, tc.f, store.Page{Limit: 100}).Items), got)
		})
	}
}

// Counts describe every matching row: they do not depend on limit or cursor.
func countsIgnorePaging(t *testing.T, e *env) {
	ep := e.endpoint()
	const total = 30
	for i := range total {
		at := base.Add(time.Duration(i) * time.Second)
		e.enqueueAt(at, ep.ID, newDelivery(ep.ID, at))
	}
	first := listDeliveries(t, e, store.DeliveryFilter{EndpointID: ep.ID}, store.Page{Limit: 10})
	require.NotEmpty(t, first.NextCursor)
	got, err := e.s.Outbox().CountByStatus(e.ctx, store.DeliveryFilter{EndpointID: ep.ID})
	require.NoError(t, err)
	assert.Equal(t, map[domain.DeliveryStatus]int64{domain.DeliveryPending: total}, got)
}

func requestCounts(t *testing.T, e *env) {
	a, b := e.endpoint(), e.endpoint()
	h := func(n float64) time.Time { return base.Add(time.Duration(n * float64(time.Hour))) }
	mk := func(ep domain.Endpoint, at time.Time, o domain.RequestOutcome) {
		r := newRequest(ep.ID, at, func(r *domain.RequestLog) { r.Outcome = o })
		require.NoError(t, e.s.Requests().Insert(e.ctx, r))
	}
	mk(a, h(0), domain.RequestAccepted)
	mk(a, h(1), domain.RequestDuplicate)
	mk(a, h(2), domain.RequestInvalid)
	mk(a, h(3), domain.RequestAccepted)
	mk(b, h(1.5), domain.RequestAccepted)
	mk(b, h(5), domain.RequestError)

	type counts = map[domain.RequestOutcome]int64
	tests := []struct {
		name string
		f    store.RequestFilter
		want counts
	}{
		{"no filter", store.RequestFilter{}, counts{domain.RequestAccepted: 3, domain.RequestDuplicate: 1, domain.RequestInvalid: 1, domain.RequestError: 1}},
		{"endpoint", store.RequestFilter{EndpointID: a.ID}, counts{domain.RequestAccepted: 2, domain.RequestDuplicate: 1, domain.RequestInvalid: 1}},
		{"outcome set", store.RequestFilter{Outcome: []domain.RequestOutcome{domain.RequestDuplicate, domain.RequestInvalid}}, counts{domain.RequestDuplicate: 1, domain.RequestInvalid: 1}},
		{"since", store.RequestFilter{Since: h(3)}, counts{domain.RequestAccepted: 1, domain.RequestError: 1}},
		{"until", store.RequestFilter{Until: h(1.5)}, counts{domain.RequestAccepted: 1, domain.RequestDuplicate: 1}},
		{"since and until", store.RequestFilter{EndpointID: a.ID, Since: h(0.5), Until: h(2.5)}, counts{domain.RequestDuplicate: 1, domain.RequestInvalid: 1}},
		{"nothing matches", store.RequestFilter{EndpointID: "no-such-endpoint"}, counts{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := e.s.Requests().CountByOutcome(e.ctx, tc.f)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			var n int64
			for _, c := range got {
				n += c
			}
			assert.Len(t, listRequests(t, e, tc.f, store.Page{Limit: 100}).Items, int(n))
		})
	}
}

func requestAlertCount(t *testing.T, e *env) {
	ep := e.endpoint()
	other := e.endpoint()
	h := func(n int) time.Time { return base.Add(time.Duration(n) * time.Hour) }
	mk := func(id string, at time.Time, alerts int) {
		r := newRequest(id, at, func(r *domain.RequestLog) { r.AlertCount = alerts })
		require.NoError(t, e.s.Requests().Insert(e.ctx, r))
	}
	mk(ep.ID, h(0), 3)
	mk(ep.ID, h(1), 0)
	mk(ep.ID, h(2), 5)
	mk(other.ID, h(2), 7)

	sum := func(f store.RequestFilter) int64 {
		n, err := e.s.Requests().AlertCount(e.ctx, f)
		require.NoError(t, err)
		return n
	}
	assert.EqualValues(t, 15, sum(store.RequestFilter{}))
	assert.EqualValues(t, 8, sum(store.RequestFilter{EndpointID: ep.ID}))
	assert.EqualValues(t, 12, sum(store.RequestFilter{Since: h(2)}))
	assert.EqualValues(t, 3, sum(store.RequestFilter{Until: h(1)}))
	assert.EqualValues(t, 0, sum(store.RequestFilter{EndpointID: "no-such-endpoint"}), "no rows sum to zero, not NULL")
}
