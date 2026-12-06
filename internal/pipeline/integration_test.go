package pipeline

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/dedupe"
	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/routing"
	"github.com/NoobforAl/alert-relay/internal/store"
	"github.com/NoobforAl/alert-relay/internal/store/sqlite"
)

type amAlertSpec struct {
	fp       string
	severity string
	resolved bool
}

func (a amAlertSpec) domainAlert(starts time.Time) domain.Alert {
	st := domain.StatusFiring
	if a.resolved {
		st = domain.StatusResolved
	}
	return domain.Alert{Fingerprint: a.fp, Status: st, StartsAt: starts}
}

// amPayload builds an Alertmanager v4 webhook body.
func amPayload(t *testing.T, starts time.Time, specs ...amAlertSpec) []byte {
	t.Helper()
	var alerts []map[string]any
	status := "resolved"
	for _, s := range specs {
		st, ends := "firing", "0001-01-01T00:00:00Z"
		if s.resolved {
			st, ends = "resolved", starts.Add(5*time.Minute).Format(time.RFC3339)
		} else {
			status = "firing"
		}
		alerts = append(alerts, map[string]any{
			"status": st, "labels": map[string]string{"alertname": "A" + s.fp, "severity": s.severity},
			"annotations": map[string]string{}, "startsAt": starts.Format(time.RFC3339), "endsAt": ends,
			"generatorURL": "", "fingerprint": s.fp,
		})
	}
	body, err := json.Marshal(map[string]any{
		"receiver": "hook", "status": status, "alerts": alerts,
		"groupLabels": map[string]string{}, "commonLabels": map[string]string{}, "commonAnnotations": map[string]string{},
		"externalURL": "http://am.example.com", "version": "4", "groupKey": "{}:{}", "truncatedAlerts": 0,
	})
	require.NoError(t, err)
	return body
}

func openSQLite(t *testing.T) *sqlite.Store {
	t.Helper()
	dir, err := os.MkdirTemp("", "alert-relay-pipeline-*")
	require.NoError(t, err)
	s, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(dir, "p.db"), Migrate: true})
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = s.Close()
		// Windows can hold the closed file for a moment; a leftover temp dir is harmless.
		_ = os.RemoveAll(dir)
	})
	return s
}

// TestIntegration_RoutingAndRepeatSuppressionOnSQLite drives the real parser,
// router, suppressor and renderer against the real SQLite store and checks the
// stored rows, the repeat marks and the idempotency behaviour end to end.
func TestIntegration_RoutingAndRepeatSuppressionOnSQLite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openSQLite(t)
	window := time.Hour

	ep := testEndpoint()
	ep.ConnectionID = ""
	ep.Auth = domain.EndpointAuth{Mode: domain.AuthBearer}
	ep.RepeatSuppress = window
	require.NoError(t, st.Endpoints().Create(ctx, ep))

	require.NoError(t, st.Rules().Create(ctx, domain.Rule{
		ID: "r-quiet", EndpointID: ep.ID, Position: 0, Name: "quiet info", Enabled: true, Action: domain.ActionMute,
		Match: domain.Match{Conditions: []domain.Condition{{Field: "label.severity", Op: domain.OpEq, Value: "info"}}},
	}))
	require.NoError(t, st.Rules().Create(ctx, domain.Rule{
		ID: "r-crit", EndpointID: ep.ID, Position: 1, Name: "critical", Enabled: true, Action: domain.ActionDeliver,
		Match:               domain.Match{Conditions: []domain.Condition{{Field: "label.severity", Op: domain.OpEq, Value: "critical"}}},
		DestinationOverride: json.RawMessage(`{"chat_id":"-100"}`),
	}))

	clock := testNow
	pipe, err := New(Deps{
		Parser:            NewParser(amRegistry(t)),
		Router:            routing.New(),
		Suppressor:        NewSuppressor(st.Repeat()),
		Renderer:          NewRenderer(RendererConfig{Engine: &fakeEngine{}, Providers: registry(t, dialectProvider{fakeProvider{"telegram"}})}),
		Store:             st,
		Now:               func() time.Time { return clock },
		MaxAttempts:       5,
		MaxAge:            24 * time.Hour,
		IdempotencyWindow: 5 * time.Minute,
	})
	require.NoError(t, err)

	starts := testNow.Add(-30 * time.Minute)
	crit := amAlertSpec{fp: "c1", severity: "critical"}
	warn := amAlertSpec{fp: "w1", severity: "warning"}
	info := amAlertSpec{fp: "i1", severity: "info"}

	n := 0
	handle := func(t *testing.T, at time.Duration, isTest bool, body []byte) Outcome {
		t.Helper()
		clock = testNow.Add(at)
		n++
		req := testRequest(body)
		req.Endpoint = ep
		req.RequestID = "req-" + string(rune('a'+n))
		req.ReceivedAt = clock
		req.Test = isTest
		out, err := pipe.Handle(ctx, req)
		require.NoError(t, err)
		return out
	}
	count := func(t *testing.T, status domain.DeliveryStatus) int {
		t.Helper()
		res, err := st.Outbox().List(ctx, store.DeliveryFilter{EndpointID: ep.ID, Status: []domain.DeliveryStatus{status}}, store.Page{Limit: 100})
		require.NoError(t, err)
		return len(res.Items)
	}
	hash := func(a amAlertSpec) string {
		return dedupe.StateHash(ep.ID, domain.SourceAlertmanager, a.domainAlert(starts))
	}
	seen := func(t *testing.T, at time.Duration, specs ...amAlertSpec) map[string]bool {
		t.Helper()
		var hs []string
		for _, s := range specs {
			hs = append(hs, hash(s))
		}
		m, err := st.Repeat().Seen(ctx, ep.ID, hs, testNow.Add(at))
		require.NoError(t, err)
		return m
	}
	body := amPayload(t, starts, crit, warn, info)

	// 1. First delivery: critical (rule + override) and warning (default) are
	// pending, the info alert is muted; only delivered alerts are marked.
	out := handle(t, 0, false, body)
	assert.Equal(t, OutcomeAccepted, out.Kind)
	assert.Equal(t, 2, count(t, domain.DeliveryPending))
	assert.Equal(t, 1, count(t, domain.DeliveryMuted))
	marks := seen(t, time.Minute, crit, warn, info)
	assert.True(t, marks[hash(crit)])
	assert.True(t, marks[hash(warn)])
	assert.False(t, marks[hash(info)], "muted alerts are never marked")

	pending, err := st.Outbox().List(ctx, store.DeliveryFilter{EndpointID: ep.ID, Status: []domain.DeliveryStatus{domain.DeliveryPending}}, store.Page{Limit: 10})
	require.NoError(t, err)
	byRule := map[string]domain.Delivery{}
	for _, d := range pending.Items {
		byRule[d.RuleID] = d
	}
	require.Contains(t, byRule, "r-crit")
	require.Contains(t, byRule, "")
	assert.JSONEq(t, `{"chat_id":"-100"}`, string(byRule["r-crit"].Destination))
	assert.JSONEq(t, `{"chat_id":"42"}`, string(byRule[""].Destination))
	assert.Equal(t, 1, byRule["r-crit"].AlertCount)

	// 2. The same request again inside the idempotency window is a duplicate and
	// does not extend the marks (they still expire window after the first one).
	out = handle(t, time.Minute, false, body)
	assert.Equal(t, OutcomeDuplicate, out.Kind)
	assert.Equal(t, 2, count(t, domain.DeliveryPending))
	assert.Equal(t, 1, count(t, domain.DeliveryMuted))
	assert.Empty(t, seen(t, window+30*time.Second, crit, warn), "a retried request must not extend marks")

	// 3. After the idempotency window the keys are released, but the repeat marks
	// are still live: both deliver plans are suppressed, nothing new is pending.
	out = handle(t, 10*time.Minute, false, body)
	assert.NotEqual(t, OutcomeAccepted, out.Kind)
	assert.Equal(t, 2, count(t, domain.DeliveryPending))
	assert.Equal(t, 2, count(t, domain.DeliverySuppressed))
	assert.Equal(t, 2, count(t, domain.DeliveryMuted))

	// 4. A resolved notification is a new state: it is delivered while the
	// still-firing warning stays suppressed.
	critResolved := amAlertSpec{fp: "c1", severity: "critical", resolved: true}
	out = handle(t, 20*time.Minute, false, amPayload(t, starts, critResolved, warn))
	assert.Equal(t, OutcomeAccepted, out.Kind)
	assert.Equal(t, 3, count(t, domain.DeliveryPending))
	assert.Equal(t, 3, count(t, domain.DeliverySuppressed))

	// 5. Test sends bypass suppression (and never dedupe).
	out = handle(t, 21*time.Minute, true, body)
	assert.Equal(t, OutcomeAccepted, out.Kind)
	isTest := true
	res, err := st.Outbox().List(ctx, store.DeliveryFilter{EndpointID: ep.ID, IsTest: &isTest, Status: []domain.DeliveryStatus{domain.DeliveryPending}}, store.Page{Limit: 100})
	require.NoError(t, err)
	assert.Len(t, res.Items, 2, "test send delivers both plans despite live marks")

	// 6. Once the marks expired the firing alerts are delivered again.
	out = handle(t, 3*time.Hour, false, body)
	assert.Equal(t, OutcomeAccepted, out.Kind)
	assert.Equal(t, 7, count(t, domain.DeliveryPending)) // 3 + 2 test + 2 renotified
}
