package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// addDelivery stores one delivery created at "at" and then sets its status directly (the queue
// only inserts pending, muted and suppressed rows; the other states come from sending).
func addDelivery(t *testing.T, e *env, ep EndpointView, at time.Time, status domain.DeliveryStatus, isTest bool) {
	t.Helper()
	id := domain.NewID()
	req := domain.RequestLog{
		ID: domain.NewID(), EndpointID: ep.ID, ReceivedAt: at, Method: "POST", Outcome: domain.RequestAccepted,
		HTTPStatus: 202, AlertCount: 1, SourceRequested: domain.SourceAuto, SourceDetected: domain.SourceAlertmanager,
	}
	d := domain.Delivery{
		ID: id, EndpointID: ep.ID, RuleName: "default", Provider: "telegram", Destination: raw(`{"chat_id":"-1"}`),
		Message: "m", Dialect: domain.DialectPlain, Source: domain.SourceAlertmanager, AlertCount: 1,
		Status: domain.DeliveryPending, MaxAttempts: 5, NextAttemptAt: at, DedupeKey: "k-" + id, IsTest: isTest,
		CreatedAt: at, UpdatedAt: at, ExpiresAt: at.Add(24 * time.Hour),
	}
	d.RequestID = req.ID
	_, err := e.st.Outbox().Enqueue(t.Context(), store.EnqueueBatch{
		Request: req, Items: []store.EnqueueItem{{Delivery: d}}, Now: at, IdempotencyWindow: time.Hour,
	})
	require.NoError(t, err)
	db, _ := e.st.WhatsmeowDB()
	_, err = db.ExecContext(t.Context(), `UPDATE deliveries SET status = ? WHERE id = ?`, string(status), id)
	require.NoError(t, err)
}

func addRequest(t *testing.T, e *env, ep EndpointView, at time.Time, outcome domain.RequestOutcome, alerts int) {
	t.Helper()
	require.NoError(t, e.st.Requests().Insert(t.Context(), domain.RequestLog{
		ID: domain.NewID(), EndpointID: ep.ID, ReceivedAt: at, Method: "POST", Outcome: outcome, HTTPStatus: 202,
		AlertCount: alerts, SourceRequested: domain.SourceAuto, SourceDetected: domain.SourceAlertmanager,
	}))
}

func TestDashboard_CountsTheWindowAndLeavesTestMessagesOut(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ep, _ := e.newEndpoint(t, "dash")
	off, _ := e.newEndpoint(t, "dash-off")
	disabled := false
	_, err := e.svc.PatchEndpoint(t.Context(), off.ID, EndpointPatch{Enabled: &disabled}, "https://relay.example.com")
	require.NoError(t, err)

	now := e.clock.Now()
	recent := now.Add(-time.Hour)
	older := now.Add(-3 * 24 * time.Hour) // inside 7d, outside 24h
	ancient := now.Add(-40 * 24 * time.Hour)
	for _, st := range []domain.DeliveryStatus{
		domain.DeliveryDelivered, domain.DeliveryDelivered, domain.DeliveryDelivered,
		domain.DeliveryPending, domain.DeliveryLeased, domain.DeliveryDead,
		domain.DeliveryMuted, domain.DeliverySuppressed, domain.DeliveryCancelled,
	} {
		addDelivery(t, e, ep, recent, st, false)
	}
	addDelivery(t, e, ep, recent, domain.DeliveryDead, true) // a test message: never counted
	addDelivery(t, e, ep, older, domain.DeliveryDelivered, false)
	addDelivery(t, e, ep, ancient, domain.DeliveryDead, false)

	addRequest(t, e, ep, recent, domain.RequestAccepted, 2)
	addRequest(t, e, ep, recent, domain.RequestDuplicate, 1)
	addRequest(t, e, ep, recent, domain.RequestMuted, 1)
	addRequest(t, e, ep, recent, domain.RequestInvalid, 0)
	addRequest(t, e, ep, recent, domain.RequestRateLimited, 0)
	addRequest(t, e, ep, older, domain.RequestAccepted, 4)

	got, err := e.svc.Dashboard(t.Context(), "")
	require.NoError(t, err)
	assert.Equal(t, "24h", got.Window)
	assert.Equal(t, now.Add(-24*time.Hour).Format(time.RFC3339), got.Since)
	assert.Equal(t, now.Format(time.RFC3339), got.GeneratedAt)
	assert.Equal(t, DashboardMessages{Total: 9, Delivered: 3, Waiting: 2, Failed: 1, Skipped: 3}, got.Messages)
	// Every delivery was enqueued with its own accepted request row, so those count too.
	assert.EqualValues(t, 10+5, got.Requests.Total)
	assert.EqualValues(t, 10+1, got.Requests.Accepted)
	assert.EqualValues(t, 2, got.Requests.Ignored)
	assert.EqualValues(t, 2, got.Requests.Rejected)
	assert.Equal(t, DashboardEndpoints{Total: 2, Enabled: 1}, got.Endpoints)
	assert.EqualValues(t, 10+2+1+1, got.Alerts.Received)

	week, err := e.svc.Dashboard(t.Context(), "7d")
	require.NoError(t, err)
	assert.Equal(t, int64(10), week.Messages.Total)
	assert.EqualValues(t, 4, week.Messages.Delivered)
	assert.EqualValues(t, 1, week.Messages.Failed, "the 40-day-old dead message is outside 7d")

	month, err := e.svc.Dashboard(t.Context(), "30d")
	require.NoError(t, err)
	assert.EqualValues(t, 10, month.Messages.Total)
	assert.Equal(t, "30d", month.Window)
}

func TestDashboard_EmptyAndBadWindow(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	got, err := e.svc.Dashboard(t.Context(), "24h")
	require.NoError(t, err)
	assert.Equal(t, DashboardMessages{}, got.Messages)
	assert.Equal(t, DashboardRequests{}, got.Requests)
	assert.Equal(t, DashboardEndpoints{}, got.Endpoints)
	assert.Zero(t, got.Alerts.Received)

	for _, w := range []string{"1h", "24H", "week", "-7d", "7d "} {
		_, err := e.svc.Dashboard(t.Context(), w)
		se := requireCode(t, err, CodeValidation)
		assert.Contains(t, se.Fields, "window", w)
	}
}

func TestListTotals_IgnoreLimitAndCursor(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ep, _ := e.newEndpoint(t, "tot")
	for range 5 {
		addDelivery(t, e, ep, e.clock.Now().Add(-time.Minute), domain.DeliveryDelivered, false)
	}
	addDelivery(t, e, ep, e.clock.Now().Add(-time.Minute), domain.DeliveryDead, false)

	p1, err := e.svc.ListDeliveries(t.Context(), ListParams{Limit: "2"})
	require.NoError(t, err)
	assert.Len(t, p1.Items, 2)
	assert.EqualValues(t, 6, p1.Total)
	p2, err := e.svc.ListDeliveries(t.Context(), ListParams{Limit: "2", Cursor: p1.NextCursor})
	require.NoError(t, err)
	assert.EqualValues(t, 6, p2.Total, "the total does not shrink on later pages")
	dead, err := e.svc.ListDeliveries(t.Context(), ListParams{Status: "dead"})
	require.NoError(t, err)
	assert.EqualValues(t, 1, dead.Total)
	none, err := e.svc.ListDeliveries(t.Context(), ListParams{EndpointID: "nope"})
	require.NoError(t, err)
	assert.Zero(t, none.Total)
	assert.NotNil(t, none.Items, "an empty page is [], not null")

	rq, err := e.svc.ListRequests(t.Context(), ListParams{Limit: "1"})
	require.NoError(t, err)
	assert.Len(t, rq.Items, 1)
	assert.EqualValues(t, 6, rq.Total)
	acc, err := e.svc.ListRequests(t.Context(), ListParams{Outcome: "invalid"})
	require.NoError(t, err)
	assert.Zero(t, acc.Total)
}
