package storetest

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

func queryCases() []testCase {
	return []testCase{
		{"DeliveryPaginationStableUnderInserts", paginationDeliveries},
		{"DeliveryPaginationWithEqualTimestamps", paginationTies},
		{"RequestPaginationStableUnderInserts", paginationRequests},
		{"PageLimitDefaultAndClamp", pageLimits},
		{"DeliveryFilters", deliveryFilters},
		{"RequestFilters", requestFilters},
		{"StatsCounts", statsCounts},
		{"TimestampsKeepMillisecondPrecision", timestampPrecision},
		{"JSONRoundTrip", jsonRoundTrip},
		{"LargeAndUnicodeValues", largeAndUnicode},
	}
}

func listDeliveries(t *testing.T, e *env, f store.DeliveryFilter, p store.Page) store.PageResult[domain.Delivery] {
	t.Helper()
	res, err := e.s.Outbox().List(e.ctx, f, p)
	require.NoError(t, err)
	return res
}

func listRequests(t *testing.T, e *env, f store.RequestFilter, p store.Page) store.PageResult[domain.RequestLog] {
	t.Helper()
	res, err := e.s.Requests().List(e.ctx, f, p)
	require.NoError(t, err)
	return res
}

func paginationDeliveries(t *testing.T, e *env) {
	ep := e.endpoint()
	const total = 25
	original := make([]string, 0, total)
	for i := range total {
		d := newDelivery(ep.ID, base.Add(time.Duration(i)*time.Second))
		e.enqueueAt(d.CreatedAt, ep.ID, d)
		original = append(original, d.ID)
	}
	// Newest first.
	want := make([]string, total)
	for i, id := range original {
		want[total-1-i] = id
	}

	var got, injected []string
	cursor := ""
	for page := 0; ; page++ {
		res := listDeliveries(t, e, store.DeliveryFilter{EndpointID: ep.ID}, store.Page{Limit: 10, Cursor: cursor})
		for _, d := range res.Items {
			got = append(got, d.ID)
		}
		if page == 0 {
			require.Len(t, res.Items, 10)
			require.NotEmpty(t, res.NextCursor)
			// New rows arrive between page fetches: they sort before the cursor.
			for i := range 3 {
				d := newDelivery(ep.ID, base.Add(time.Hour+time.Duration(i)*time.Second))
				e.enqueueAt(d.CreatedAt, ep.ID, d)
				injected = append(injected, d.ID)
			}
		}
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
		require.Less(t, page, 10, "pagination must terminate")
	}
	assert.Equal(t, want, got, "each original row appears exactly once, newest first, despite inserts mid-walk")
	for _, id := range injected {
		assert.NotContains(t, got, id)
	}
}

func paginationTies(t *testing.T, e *env) {
	ep := e.endpoint()
	const total = 23
	want := map[string]bool{}
	for range total {
		d := newDelivery(ep.ID, base) // identical created_at for every row
		e.enqueueAt(base, ep.ID, d)
		want[d.ID] = true
	}
	seen := map[string]bool{}
	cursor := ""
	for page := 0; ; page++ {
		res := listDeliveries(t, e, store.DeliveryFilter{EndpointID: ep.ID}, store.Page{Limit: 5, Cursor: cursor})
		for _, d := range res.Items {
			require.False(t, seen[d.ID], "row %s returned twice", d.ID)
			seen[d.ID] = true
		}
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
		require.Less(t, page, 20, "pagination must terminate")
	}
	assert.Equal(t, want, seen, "ties are broken by id, so no row is skipped or repeated")
}

func paginationRequests(t *testing.T, e *env) {
	ep := e.endpoint()
	const total = 12
	var original []string
	for i := range total {
		r := newRequest(ep.ID, base.Add(time.Duration(i)*time.Second))
		require.NoError(t, e.s.Requests().Insert(e.ctx, r))
		original = append(original, r.ID)
	}
	want := make([]string, total)
	for i, id := range original {
		want[total-1-i] = id
	}
	var got []string
	cursor := ""
	for page := 0; ; page++ {
		res := listRequests(t, e, store.RequestFilter{EndpointID: ep.ID}, store.Page{Limit: 5, Cursor: cursor})
		for _, r := range res.Items {
			got = append(got, r.ID)
		}
		if page == 0 {
			require.NoError(t, e.s.Requests().Insert(e.ctx, newRequest(ep.ID, base.Add(time.Hour))))
		}
		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
		require.Less(t, page, 10)
	}
	assert.Equal(t, want, got)
}

func pageLimits(t *testing.T, e *env) {
	ep := e.endpoint()
	items := make([]domain.Delivery, 0, 205)
	for i := range 205 {
		items = append(items, newDelivery(ep.ID, base.Add(time.Duration(i)*time.Millisecond)))
	}
	e.enqueueAt(base.Add(time.Second), ep.ID, items...)
	f := store.DeliveryFilter{EndpointID: ep.ID}

	assert.Len(t, listDeliveries(t, e, f, store.Page{}).Items, 50, "the default page size is 50")
	assert.Len(t, listDeliveries(t, e, f, store.Page{Limit: 1}).Items, 1)
	big := listDeliveries(t, e, f, store.Page{Limit: 500})
	assert.Len(t, big.Items, 200, "the limit is clamped to 200")
	assert.NotEmpty(t, big.NextCursor)
	rest := listDeliveries(t, e, f, store.Page{Limit: 500, Cursor: big.NextCursor})
	assert.Len(t, rest.Items, 5)
	assert.Empty(t, rest.NextCursor, "NextCursor is empty on the last page")

	// A last page that is exactly full still reports no further page.
	ep2 := e.endpoint()
	for i := range 10 {
		d := newDelivery(ep2.ID, base.Add(time.Duration(i)*time.Second))
		e.enqueueAt(d.CreatedAt, ep2.ID, d)
	}
	p1 := listDeliveries(t, e, store.DeliveryFilter{EndpointID: ep2.ID}, store.Page{Limit: 5})
	require.NotEmpty(t, p1.NextCursor)
	p2 := listDeliveries(t, e, store.DeliveryFilter{EndpointID: ep2.ID}, store.Page{Limit: 5, Cursor: p1.NextCursor})
	assert.Len(t, p2.Items, 5)
	assert.Empty(t, p2.NextCursor, "an exactly full last page has no next cursor")
}

func deliveryFilters(t *testing.T, e *env) {
	a, b := e.endpoint(), e.endpoint()
	h := func(n float64) time.Time { return base.Add(time.Duration(n * float64(time.Hour))) }
	mk := func(ep domain.Endpoint, at time.Time, mut ...func(*domain.Delivery)) domain.Delivery {
		d := newDelivery(ep.ID, at, mut...)
		e.enqueueAt(at, ep.ID, d)
		return d
	}
	a0 := mk(a, h(0))
	a1 := mk(a, h(1), func(d *domain.Delivery) { d.Status = domain.DeliveryMuted })
	a2 := mk(a, h(2), func(d *domain.Delivery) { d.Status = domain.DeliverySuppressed; d.IsTest = true })
	a3 := mk(a, h(3), func(d *domain.Delivery) { d.IsTest = true; d.NextAttemptAt = h(1000) })
	b0 := mk(b, h(1.5))

	yes, no := true, false
	tests := []struct {
		name string
		f    store.DeliveryFilter
		want []domain.Delivery
	}{
		{"no filter", store.DeliveryFilter{}, []domain.Delivery{a0, a1, a2, a3, b0}},
		{"endpoint", store.DeliveryFilter{EndpointID: a.ID}, []domain.Delivery{a0, a1, a2, a3}},
		{"other endpoint", store.DeliveryFilter{EndpointID: b.ID}, []domain.Delivery{b0}},
		{"one status", store.DeliveryFilter{Status: []domain.DeliveryStatus{domain.DeliveryMuted}}, []domain.Delivery{a1}},
		{"two statuses", store.DeliveryFilter{EndpointID: a.ID, Status: []domain.DeliveryStatus{domain.DeliveryMuted, domain.DeliverySuppressed}}, []domain.Delivery{a1, a2}},
		{"pending only", store.DeliveryFilter{Status: []domain.DeliveryStatus{domain.DeliveryPending}}, []domain.Delivery{a0, a3, b0}},
		{"since", store.DeliveryFilter{EndpointID: a.ID, Since: h(1.5)}, []domain.Delivery{a2, a3}},
		{"until", store.DeliveryFilter{EndpointID: a.ID, Until: h(1.5)}, []domain.Delivery{a0, a1}},
		{"since and until", store.DeliveryFilter{EndpointID: a.ID, Since: h(0.5), Until: h(2.5)}, []domain.Delivery{a1, a2}},
		{"is_test true", store.DeliveryFilter{EndpointID: a.ID, IsTest: &yes}, []domain.Delivery{a2, a3}},
		{"is_test false", store.DeliveryFilter{EndpointID: a.ID, IsTest: &no}, []domain.Delivery{a0, a1}},
		{"combined", store.DeliveryFilter{EndpointID: a.ID, IsTest: &yes, Status: []domain.DeliveryStatus{domain.DeliverySuppressed}, Since: h(1.5)}, []domain.Delivery{a2}},
		{"nothing matches", store.DeliveryFilter{EndpointID: "no-such-endpoint"}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := listDeliveries(t, e, tc.f, store.Page{Limit: 100})
			assert.ElementsMatch(t, ids(tc.want), ids(res.Items))
			assert.Empty(t, res.NextCursor)
		})
	}
}

func requestFilters(t *testing.T, e *env) {
	a, b := e.endpoint(), e.endpoint()
	h := func(n float64) time.Time { return base.Add(time.Duration(n * float64(time.Hour))) }
	mk := func(ep domain.Endpoint, at time.Time, o domain.RequestOutcome) domain.RequestLog {
		r := newRequest(ep.ID, at, func(r *domain.RequestLog) { r.Outcome = o })
		require.NoError(t, e.s.Requests().Insert(e.ctx, r))
		return r
	}
	a0 := mk(a, h(0), domain.RequestAccepted)
	a1 := mk(a, h(1), domain.RequestDuplicate)
	a2 := mk(a, h(2), domain.RequestInvalid)
	a3 := mk(a, h(3), domain.RequestAccepted)
	b0 := mk(b, h(1.5), domain.RequestAccepted)

	rids := func(rs ...domain.RequestLog) []string {
		out := make([]string, len(rs))
		for i, r := range rs {
			out[i] = r.ID
		}
		return out
	}
	tests := []struct {
		name string
		f    store.RequestFilter
		want []string
	}{
		{"no filter", store.RequestFilter{}, rids(a0, a1, a2, a3, b0)},
		{"endpoint", store.RequestFilter{EndpointID: a.ID}, rids(a0, a1, a2, a3)},
		{"outcome", store.RequestFilter{EndpointID: a.ID, Outcome: []domain.RequestOutcome{domain.RequestAccepted}}, rids(a0, a3)},
		{"two outcomes", store.RequestFilter{EndpointID: a.ID, Outcome: []domain.RequestOutcome{domain.RequestDuplicate, domain.RequestInvalid}}, rids(a1, a2)},
		{"outcome across endpoints", store.RequestFilter{Outcome: []domain.RequestOutcome{domain.RequestAccepted}}, rids(a0, a3, b0)},
		{"since", store.RequestFilter{EndpointID: a.ID, Since: h(1.5)}, rids(a2, a3)},
		{"until", store.RequestFilter{EndpointID: a.ID, Until: h(1.5)}, rids(a0, a1)},
		{"since and until", store.RequestFilter{EndpointID: a.ID, Since: h(0.5), Until: h(2.5)}, rids(a1, a2)},
		{"nothing matches", store.RequestFilter{EndpointID: a.ID, Outcome: []domain.RequestOutcome{domain.RequestError}}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := listRequests(t, e, tc.f, store.Page{Limit: 100})
			got := make([]string, len(res.Items))
			for i, r := range res.Items {
				got[i] = r.ID
			}
			assert.ElementsMatch(t, tc.want, got)
		})
	}
}

func statsCounts(t *testing.T, e *env) {
	empty, err := e.s.Outbox().Stats(e.ctx)
	require.NoError(t, err)
	assert.Equal(t, store.QueueStats{}, empty)
	assert.True(t, empty.OldestPendingAt.IsZero(), "OldestPendingAt is zero when nothing is pending")

	ep := e.endpoint()
	var rows []domain.Delivery
	for i := range 5 {
		d := newDelivery(ep.ID, base.Add(time.Duration(i)*time.Hour))
		e.enqueueAt(d.CreatedAt, ep.ID, d)
		rows = append(rows, d)
	}
	muted := newDelivery(ep.ID, base, func(d *domain.Delivery) { d.Status = domain.DeliveryMuted })
	e.enqueueAt(base, ep.ID, muted)

	st, err := e.s.Outbox().Stats(e.ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(5), st.Pending, "muted rows are not pending")
	assert.Zero(t, st.Leased)
	assert.Zero(t, st.Dead)
	timeEq(t, rows[0].CreatedAt, st.OldestPendingAt, "oldest pending")

	// Lease the two earliest rows, kill one of them.
	leased := e.claim("w", base.Add(90*time.Minute), time.Hour, 2)
	require.Len(t, leased, 2)
	require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{
		DeliveryID: leased[0].ID, LeaseOwner: "w", Kind: store.SettleDead, Now: base.Add(31 * time.Minute), DeadReason: "permanent",
	}))
	st, err = e.s.Outbox().Stats(e.ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(3), st.Pending)
	assert.Equal(t, int64(1), st.Leased)
	assert.Equal(t, int64(1), st.Dead)
	timeEq(t, rows[2].CreatedAt, st.OldestPendingAt, "oldest pending ignores leased and dead rows")
}

func timestampPrecision(t *testing.T, e *env) {
	ep := e.endpoint(func(ep *domain.Endpoint) { ep.CreatedAt = odd; ep.UpdatedAt = odd })
	got, err := e.s.Endpoints().Get(e.ctx, ep.ID)
	require.NoError(t, err)
	timeEq(t, odd, got.CreatedAt, "endpoint created_at")
	assert.Equal(t, int64(123), got.CreatedAt.UnixMilli()%1000, "the sub-millisecond part is dropped, not rounded up")
	assert.Zero(t, got.CreatedAt.Nanosecond()%int(time.Millisecond), "stored precision is one millisecond")

	far := time.Date(2100, 6, 7, 8, 9, 10, 999_000_000, time.UTC)
	d := newDelivery(ep.ID, odd, func(d *domain.Delivery) { d.NextAttemptAt = far; d.ExpiresAt = far })
	e.enqueueAt(odd, ep.ID, d)
	gd, _ := e.get(d.ID)
	timeEq(t, odd, gd.CreatedAt, "delivery created_at")
	timeEq(t, far, gd.NextAttemptAt, "far future")
	timeEq(t, far, gd.ExpiresAt, "far future")

	req := newRequest(ep.ID, odd)
	require.NoError(t, e.s.Requests().Insert(e.ctx, req))
	gr, err := e.s.Requests().Get(e.ctx, req.ID)
	require.NoError(t, err)
	timeEq(t, odd, gr.ReceivedAt, "request received_at")

	due := e.claim("w", far.Add(time.Hour), time.Hour, 1)
	require.Len(t, due, 1)
	require.NoError(t, e.s.Outbox().Settle(e.ctx, store.Settlement{
		DeliveryID: d.ID, LeaseOwner: "w", Kind: store.SettleDelivered, Now: odd, ProviderMessageID: "m",
		Attempt: domain.Attempt{DeliveryID: d.ID, AttemptNo: 1, StartedAt: odd, Duration: 1500 * time.Millisecond, Outcome: domain.AttemptOK},
	}))
	gd, attempts := e.get(d.ID)
	timeEq(t, odd, gd.DeliveredAt, "delivered_at")
	require.Len(t, attempts, 1)
	timeEq(t, odd, attempts[0].StartedAt, "attempt started_at")
	assert.Equal(t, 1500*time.Millisecond, attempts[0].Duration)
}

func jsonRoundTrip(t *testing.T, e *env) {
	docs := []string{
		`{}`,
		`{"b":1,"a":{"z":[3,2,1],"y":null},"s":"line\nbreak \"q\" \\ é 日本語 😀","f":1.5,"t":true}`,
		`{"deep":{"a":{"b":{"c":{"d":[{"e":"f"}]}}}}}`,
		`  {  "spaced" :  [ 1 , 2 ]  }  `,
	}
	for i, doc := range docs {
		t.Run(fmt.Sprintf("doc%d", i), func(t *testing.T) {
			ep := e.endpoint(func(ep *domain.Endpoint) { ep.Destination = json.RawMessage(doc) })
			got, err := e.s.Endpoints().Get(e.ctx, ep.ID)
			require.NoError(t, err)
			assert.JSONEq(t, doc, string(got.Destination), "document %d", i)

			d := newDelivery(ep.ID, base, func(d *domain.Delivery) { d.Destination = json.RawMessage(doc) })
			e.enqueueAt(base, ep.ID, d)
			gd, _ := e.get(d.ID)
			assert.JSONEq(t, doc, string(gd.Destination))

			r := newRule(ep.ID, func(r *domain.Rule) { r.DestinationOverride = json.RawMessage(doc) })
			require.NoError(t, e.s.Rules().Create(e.ctx, r))
			gr, err := e.s.Rules().Get(e.ctx, r.ID)
			require.NoError(t, err)
			assert.JSONEq(t, doc, string(gr.DestinationOverride))

			key := "k" + shortID()
			require.NoError(t, e.s.Settings().Set(e.ctx, key, json.RawMessage(doc)))
			gs, err := e.s.Settings().Get(e.ctx, key)
			require.NoError(t, err)
			assert.JSONEq(t, doc, string(gs))
		})
	}
}

// bigText returns exactly n bytes of valid UTF-8 mixing ASCII, 2-, 3- and 4-byte
// runes, CRLF, quotes, backslashes and SQL metacharacters.
func bigText(n int) string {
	const unit = "ab é 日本 😀\r\n\t'\"\\%_;-- DROP TABLE x; "
	var b strings.Builder
	for b.Len() < n {
		b.WriteString(unit)
	}
	s := b.String()[:n]
	for len(s) > 0 && !validUTF8(s) {
		s = s[:len(s)-1] + " "
	}
	return s
}

func validUTF8(s string) bool { return strings.ToValidUTF8(s, "") == s }

func largeAndUnicode(t *testing.T, e *env) {
	const size = 64 * 1024
	msg := bigText(size)
	require.Len(t, msg, size)
	hundred := bigText(1024)

	ep := e.endpoint(func(ep *domain.Endpoint) {
		ep.Name = "'; DROP TABLE endpoints; -- Ünï 😀 " + shortID()
		ep.Template = bigText(size)
	})
	got, err := e.s.Endpoints().Get(e.ctx, ep.ID)
	require.NoError(t, err)
	assert.Equal(t, ep.Name, got.Name)
	assert.Equal(t, ep.Template, got.Template, "a 64 KiB template round-trips")

	d := newDelivery(ep.ID, base, func(d *domain.Delivery) {
		d.Message = msg
		d.GroupKey = hundred
		d.LastError = hundred
	})
	b := batch(ep.ID, base, d)
	b.Request = newRequest(ep.ID, base, func(r *domain.RequestLog) { r.Payload = msg; r.Error = hundred })
	b.Items[0].Delivery.RequestID = b.Request.ID
	_, err = e.s.Outbox().Enqueue(e.ctx, b)
	require.NoError(t, err)

	gd, _ := e.get(d.ID)
	assert.Len(t, gd.Message, size)
	assert.Equal(t, msg, gd.Message, "a 64 KiB message round-trips exactly")
	assert.Equal(t, hundred, gd.GroupKey)
	assert.Equal(t, hundred, gd.LastError)
	gr, err := e.s.Requests().Get(e.ctx, b.Request.ID)
	require.NoError(t, err)
	assert.Equal(t, msg, gr.Payload)
	assert.Equal(t, hundred, gr.Error)

	uni := "سلام دنیا 😀 Ünïcödé 日本語 e0301 200f RTL 202e end"
	rule := newRule(ep.ID, func(r *domain.Rule) { r.Name = uni; r.Template = uni })
	require.NoError(t, e.s.Rules().Create(e.ctx, rule))
	gru, err := e.s.Rules().Get(e.ctx, rule.ID)
	require.NoError(t, err)
	assert.Equal(t, uni, gru.Name)
	assert.Equal(t, uni, gru.Template)
}
