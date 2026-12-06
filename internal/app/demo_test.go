package app

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/config"
	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// demoNow is the fixed end of the history in these tests.
var demoNow = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

func demoConfig(t *testing.T, whatsapp bool) *config.Config {
	t.Helper()
	cfg := testConfig()
	cfg.Database.Path = filepath.Join(patientTempDir(t), "relay.db")
	cfg.WhatsApp.Enabled = whatsapp
	return cfg
}

func runDemo(t *testing.T, cfg *config.Config, reset bool) DemoResult {
	t.Helper()
	res, err := DevDemo(context.Background(), cfg, DemoOptions{Reset: reset, Now: func() time.Time { return demoNow }})
	require.NoError(t, err)
	return res
}

// demoRows loads every delivery (with its attempts) and request of the database.
type demoRows struct {
	deliveries []domain.Delivery
	attempts   map[string][]domain.Attempt
	requests   []domain.RequestLog
}

func loadDemoRows(t *testing.T, cfg *config.Config) demoRows {
	t.Helper()
	ctx := context.Background()
	st, err := openStore(ctx, cfg)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()
	rows := demoRows{attempts: map[string][]domain.Attempt{}}
	cursor := ""
	for {
		page, err := st.Outbox().List(ctx, store.DeliveryFilter{}, store.Page{Limit: 200, Cursor: cursor})
		require.NoError(t, err)
		for _, d := range page.Items {
			_, at, err := st.Outbox().Get(ctx, d.ID)
			require.NoError(t, err)
			rows.deliveries = append(rows.deliveries, d)
			rows.attempts[d.ID] = at
		}
		if cursor = page.NextCursor; cursor == "" {
			break
		}
	}
	for {
		page, err := st.Requests().List(ctx, store.RequestFilter{}, store.Page{Limit: 200, Cursor: cursor})
		require.NoError(t, err)
		rows.requests = append(rows.requests, page.Items...)
		if cursor = page.NextCursor; cursor == "" {
			break
		}
	}
	return rows
}

func TestDevDemo_SeedsEveryState(t *testing.T) {
	t.Parallel()
	cfg := demoConfig(t, true)
	res := runDemo(t, cfg, false)
	require.False(t, res.AlreadySeeded)
	require.Len(t, res.Endpoints, 6)
	assert.Equal(t, DemoPrefix+"Ops bot", res.Connection)
	assert.Empty(t, res.Skipped)

	byName := map[string]DemoEndpoint{}
	for _, e := range res.Endpoints {
		byName[e.Name] = e
		assert.True(t, strings.HasPrefix(e.Name, DemoPrefix))
		assert.NotEmpty(t, e.Secret, e.Name)
		assert.Equal(t, "/webhook/"+e.Service+"/"+e.ID, e.Path)
		assert.Positive(t, e.Deliveries, e.Name)
	}
	require.Contains(t, byName, DemoPrefix+"On-call WhatsApp")
	assert.False(t, byName[DemoPrefix+"Old test endpoint"].Enabled)
	assert.Equal(t, domain.SourceAuto, byName[DemoPrefix+"Staging (auto-detect)"].Source)

	rows := loadDemoRows(t, cfg)
	assert.InDelta(t, 60, len(rows.deliveries), 12, "about 60 deliveries")
	assert.Positive(t, res.Attempts)

	// Every delivery status and request outcome of the brief is present.
	for _, s := range []domain.DeliveryStatus{domain.DeliveryDelivered, domain.DeliveryPending, domain.DeliveryDead,
		domain.DeliveryCancelled, domain.DeliveryMuted, domain.DeliverySuppressed} {
		assert.Positive(t, res.DeliveriesByStatus[s], "status %s", s)
	}
	for _, o := range []domain.RequestOutcome{domain.RequestAccepted, domain.RequestDuplicate, domain.RequestInvalid,
		domain.RequestUnrecognized, domain.RequestMuted, domain.RequestSuppressed} {
		assert.Positive(t, res.RequestsByOutcome[o], "outcome %s", o)
	}
	assert.Greater(t, res.DeliveriesByStatus[domain.DeliveryDelivered], len(rows.deliveries)/2, "most are delivered")

	// Requests: documented HTTP statuses, payloads from the fixtures, a spread over 7 days.
	var oldest, newest time.Time
	payloads := 0
	for _, r := range rows.requests {
		switch r.Outcome {
		case domain.RequestInvalid:
			assert.Equal(t, 400, r.HTTPStatus)
		case domain.RequestUnrecognized:
			assert.Equal(t, 422, r.HTTPStatus)
		case domain.RequestAccepted:
			assert.Equal(t, 202, r.HTTPStatus)
		}
		if r.Payload != "" {
			payloads++
		}
		if oldest.IsZero() || r.ReceivedAt.Before(oldest) {
			oldest = r.ReceivedAt
		}
		if r.ReceivedAt.After(newest) {
			newest = r.ReceivedAt
		}
		assert.False(t, r.ReceivedAt.After(demoNow), "no request from the future")
	}
	assert.Equal(t, len(rows.requests), payloads, "store_payloads is on by default")
	assert.Greater(t, demoNow.Sub(oldest), 6*24*time.Hour)
	assert.Less(t, demoNow.Sub(newest), time.Hour)

	deadReasons := map[string]int{}
	outcomes := map[domain.AttemptOutcome]int{}
	secretsToHide := []string{DemoBotToken}
	for _, e := range res.Endpoints {
		secretsToHide = append(secretsToHide, e.Secret)
	}
	for _, d := range rows.deliveries {
		at := rows.attempts[d.ID]
		assert.False(t, d.CreatedAt.After(demoNow), "created in the past")
		assert.Greater(t, d.CreatedAt, demoNow.Add(-7*24*time.Hour))
		assert.NotEmpty(t, d.Message)
		for i, a := range at {
			outcomes[a.Outcome]++
			assert.Equal(t, i+1, a.AttemptNo, "attempts are numbered 1..n")
			if i > 0 {
				assert.False(t, a.StartedAt.Before(at[i-1].StartedAt), "attempts in time order")
			}
			assert.GreaterOrEqual(t, a.StartedAt.UnixMilli(), d.CreatedAt.UnixMilli())
		}
		for _, hide := range secretsToHide {
			assert.NotContains(t, d.Message+d.LastError, hide)
			for _, a := range at {
				assert.NotContains(t, a.Error, hide)
			}
		}
		switch d.Status {
		case domain.DeliveryDelivered:
			require.NotEmpty(t, at, d.ID)
			assert.Equal(t, domain.AttemptOK, at[len(at)-1].Outcome)
			assert.NotEmpty(t, d.ProviderMessageID)
			assert.False(t, d.DeliveredAt.IsZero())
		case domain.DeliveryDead:
			deadReasons[d.DeadReason]++
			assert.NotEmpty(t, d.LastError)
			require.NotEmpty(t, at)
			assert.Equal(t, d.Attempts, countCounted(at), "attempts counts the failures")
		case domain.DeliveryPending:
			assert.GreaterOrEqual(t, d.NextAttemptAt.Sub(demoNow), 6*time.Hour, "parked: the dev workers never send it")
			assert.NotEmpty(t, at)
		case domain.DeliveryMuted, domain.DeliverySuppressed:
			assert.Empty(t, at)
		}
	}
	assert.Positive(t, deadReasons["permanent"])
	assert.Positive(t, deadReasons["exhausted"])
	for _, o := range []domain.AttemptOutcome{domain.AttemptOK, domain.AttemptRetry, domain.AttemptRateLimited,
		domain.AttemptPermanent, domain.AttemptExhausted, domain.AttemptDeferred} {
		assert.Positive(t, outcomes[o], "attempt outcome %s", o)
	}
}

func countCounted(at []domain.Attempt) int {
	n := 0
	for _, a := range at {
		switch a.Outcome {
		case domain.AttemptRetry, domain.AttemptPermanent, domain.AttemptExhausted:
			n++
		}
	}
	return n
}

func TestDevDemo_RealPipelineOutput(t *testing.T) {
	t.Parallel()
	cfg := demoConfig(t, true)
	res := runDemo(t, cfg, false)
	rows := loadDemoRows(t, cfg)
	ids := map[string]string{}
	for _, e := range res.Endpoints {
		ids[e.ID] = e.Name
	}
	var customEndpoint, customRule, override, rules, whatsapp, grafanaTitles int
	for _, d := range rows.deliveries {
		switch ids[d.EndpointID] {
		case DemoPrefix + "Infrastructure Alertmanager":
			switch d.RuleName {
			case "Mute the Watchdog heartbeat":
				assert.Equal(t, domain.DeliveryMuted, d.Status)
				rules++
			case "Disk alerts with a compact template":
				assert.True(t, strings.HasPrefix(d.Message, "Disk alert:"), d.Message)
				customRule++
			case "Critical alerts to the on-call chat":
				assert.Contains(t, string(d.Destination), "-1009876543210")
				override++
			default:
				if d.Status == domain.DeliveryDelivered || d.Status == domain.DeliveryPending {
					assert.Contains(t, d.Message, "<b>"+DemoPrefix+"Infrastructure Alertmanager</b>", "custom endpoint template")
					customEndpoint++
				}
			}
		case DemoPrefix + "On-call WhatsApp":
			assert.Equal(t, domain.DeliveryPending, d.Status)
			assert.Equal(t, "whatsapp", d.Provider)
			assert.Contains(t, string(d.Destination), "+15555550123")
			assert.Equal(t, "provider not connected: disconnected", d.LastError)
			assert.Equal(t, "not_connected", d.LastErrorKind)
			whatsapp++
		case DemoPrefix + "Production Grafana":
			assert.Equal(t, domain.SourceGrafana, d.Source)
			grafanaTitles++
		case DemoPrefix + "Billing":
			assert.Equal(t, domain.DialectTelegramMDV2, d.Dialect)
		}
	}
	assert.Positive(t, rules)
	assert.Positive(t, customRule)
	assert.Positive(t, override)
	assert.Positive(t, customEndpoint)
	assert.Equal(t, 4, whatsapp)
	assert.Positive(t, grafanaTitles)

	// The messages look like production output: alert names from the variants.
	names := map[string]bool{}
	for _, d := range rows.deliveries {
		for _, n := range []string{"HighCPU", "ErrorRateHigh", "NodeDown", "DiskSpaceLow", "HighMemory", "BillingJobFailed", "PodCrashLooping"} {
			if strings.Contains(d.Message, n) {
				names[n] = true
			}
		}
	}
	assert.GreaterOrEqual(t, len(names), 5, "distinct alert variants, not copies of one message: %v", names)
}

func TestDevDemo_IdempotentAndReset(t *testing.T) {
	t.Parallel()
	cfg := demoConfig(t, true)

	// Objects that are not part of the demo must survive everything below.
	keep, err := DevSeed(context.Background(), cfg, DevSeedOptions{Name: "keepme", ChatID: "123", BotToken: secrets.Secret("0:keep-me-fake-token")})
	require.NoError(t, err)

	first := runDemo(t, cfg, false)
	rowsFirst := loadDemoRows(t, cfg)
	assert.Len(t, rowsFirst.deliveries, sum(first.DeliveriesByStatus)+0)

	second := runDemo(t, cfg, false)
	assert.True(t, second.AlreadySeeded, "a second run changes nothing")
	rowsSecond := loadDemoRows(t, cfg)
	assert.Len(t, rowsSecond.deliveries, len(rowsFirst.deliveries))
	assert.Len(t, rowsSecond.requests, len(rowsFirst.requests))
	assert.Equal(t, first.DeliveriesByStatus, second.DeliveriesByStatus)
	assert.Equal(t, first.RequestsByOutcome, second.RequestsByOutcome)
	require.Len(t, second.Endpoints, len(first.Endpoints))
	for i, e := range second.Endpoints {
		assert.Equal(t, first.Endpoints[i].ID, e.ID)
		assert.Equal(t, first.Endpoints[i].Secret, e.Secret, "the secrets are shown again on a repeated run")
	}

	third := runDemo(t, cfg, true)
	assert.True(t, third.Reset)
	assert.Equal(t, 6, third.RemovedEndpoints)
	assert.Equal(t, 1, third.RemovedConnections)
	assert.Equal(t, first.DeliveriesByStatus, third.DeliveriesByStatus, "the same shape after a reset")
	assert.Equal(t, first.RequestsByOutcome, third.RequestsByOutcome)
	assert.Len(t, loadDemoRows(t, cfg).deliveries, len(rowsFirst.deliveries), "no duplicates")
	assert.NotEqual(t, first.Endpoints[0].ID, third.Endpoints[0].ID)

	// Exactly the demo objects were replaced: the dev seed rows are untouched.
	ctx := context.Background()
	st, err := openStore(ctx, cfg)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()
	ep, err := st.Endpoints().Get(ctx, keep.EndpointID)
	require.NoError(t, err)
	assert.Equal(t, "keepme-alertmanager", ep.Name)
	_, err = st.Connections().Get(ctx, keep.ConnectionID)
	require.NoError(t, err)
	eps, err := st.Endpoints().List(ctx, domain.DefaultOwnerID)
	require.NoError(t, err)
	assert.Len(t, eps, 7, "6 demo endpoints plus the one that is not demo data")
	conns, err := st.Connections().List(ctx, domain.DefaultOwnerID, "")
	require.NoError(t, err)
	assert.Len(t, conns, 2)

	// Reset on an empty database just seeds it.
	empty := demoConfig(t, true)
	res := runDemo(t, empty, true)
	assert.Equal(t, 0, res.RemovedEndpoints)
	assert.Len(t, res.Endpoints, 6)
}

func sum(m map[domain.DeliveryStatus]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}

func TestDevDemo_WhatsAppSkippedWhenDisabled(t *testing.T) {
	t.Parallel()
	cfg := demoConfig(t, false)
	res := runDemo(t, cfg, false)
	assert.Len(t, res.Endpoints, 5)
	require.Len(t, res.Skipped, 1)
	assert.Contains(t, res.Skipped[0], "On-call WhatsApp")
	assert.Contains(t, res.Skipped[0], "whatsapp.enabled")
	again := runDemo(t, cfg, false)
	assert.True(t, again.AlreadySeeded)
	assert.Len(t, again.Skipped, 1)
}

func TestDevDemo_Refusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	wild := demoConfig(t, false)
	wild.Server.Listen = ":8080"
	_, err := DevDemo(ctx, wild, DemoOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "loopback")

	metricsWild := demoConfig(t, false)
	metricsWild.Metrics.Listen = "0.0.0.0:9090"
	_, err = DevDemo(ctx, metricsWild, DemoOptions{})
	require.Error(t, err)

	noTG := demoConfig(t, false)
	noTG.Telegram.Enabled = false
	_, err = DevDemo(ctx, noTG, DemoOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "telegram")
}
