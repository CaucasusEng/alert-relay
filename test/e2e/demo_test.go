package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/app"
	"github.com/NoobforAl/alert-relay/internal/config"
)

// TestDemoDataThroughAdminAPIAndWeb seeds the demo dataset, boots the whole
// application (WhatsApp enabled but unpaired) on that database and checks that
// every admin list and page has content.
func TestDemoDataThroughAdminAPIAndWeb(t *testing.T) {
	env := NewEnv(t, plainCookies, func(c *config.Config) { c.WhatsApp.Enabled = true })
	res, err := app.DevDemo(t.Context(), env.Cfg, app.DemoOptions{})
	require.NoError(t, err)
	require.Len(t, res.Endpoints, 6)
	env.Start()
	a := env.adminLogin()

	// Endpoint list with stats.
	out := a.must(http.StatusOK, http.MethodGet, "/api/v1/endpoints", nil)
	items, _ := out["items"].([]any)
	byName := map[string]map[string]any{}
	for _, it := range items {
		m, _ := it.(map[string]any)
		name, _ := m["name"].(string)
		byName[name] = m
	}
	stats := func(name string) map[string]any {
		t.Helper()
		m, ok := byName[app.DemoPrefix+name]
		require.True(t, ok, "endpoint %q is listed", name)
		s, ok := m["stats"].(map[string]any)
		require.True(t, ok, "endpoint %q has stats", name)
		return s
	}
	g := stats("Production Grafana")
	assert.Greater(t, g["delivered_24h"], float64(0), "healthy and busy")
	assert.Equal(t, "delivered", g["last_delivery_status"])
	assert.NotNil(t, g["last_request_at"])
	assert.Equal(t, "dead", stats("Billing")["last_delivery_status"])
	assert.Greater(t, stats("Billing")["dead_24h"], float64(0))
	assert.Equal(t, "dead", stats("Staging (auto-detect)")["last_delivery_status"], "the latest alert failed")
	assert.Greater(t, stats("Infrastructure Alertmanager")["pending"], float64(0))
	assert.Greater(t, stats("On-call WhatsApp")["pending"], float64(0))
	assert.Equal(t, false, byName[app.DemoPrefix+"Old test endpoint"]["enabled"])
	assert.Equal(t, float64(300), byName[app.DemoPrefix+"Infrastructure Alertmanager"]["repeat_suppress_seconds"])

	// Rules of the Infrastructure endpoint.
	var infraID string
	for _, e := range res.Endpoints {
		if e.Name == app.DemoPrefix+"Infrastructure Alertmanager" {
			infraID = e.ID
		}
	}
	rules := a.must(http.StatusOK, http.MethodGet, "/api/v1/endpoints/"+infraID+"/rules", nil)
	assert.Len(t, rules["items"], 3)

	// Every delivery status and request outcome has rows through the API.
	for _, status := range []string{"delivered", "pending", "dead", "cancelled", "muted", "suppressed"} {
		got := a.must(http.StatusOK, http.MethodGet, "/api/v1/deliveries?status="+status, nil)
		assert.NotEmpty(t, got["items"], "deliveries with status %s", status)
	}
	for _, outcome := range []string{"accepted", "duplicate", "invalid", "unrecognized", "muted", "suppressed"} {
		got := a.must(http.StatusOK, http.MethodGet, "/api/v1/requests?outcome="+outcome, nil)
		assert.NotEmpty(t, got["items"], "requests with outcome %s", outcome)
	}
	dead := a.must(http.StatusOK, http.MethodGet, "/api/v1/deliveries?status=dead", nil)
	reasons := map[string]bool{}
	for _, it := range dead["items"].([]any) {
		m, _ := it.(map[string]any)
		id, _ := m["id"].(string)
		detail := a.must(http.StatusOK, http.MethodGet, "/api/v1/deliveries/"+id, nil)
		blob := toJSON(t, detail)
		assert.Contains(t, blob, "attempts")
		for _, r := range []string{"permanent", "exhausted"} {
			if strings.Contains(blob, `"dead_reason":"`+r+`"`) {
				reasons[r] = true
			}
		}
	}
	assert.True(t, reasons["permanent"] && reasons["exhausted"], "both dead reasons are visible: %v", reasons)

	// WhatsApp is enabled but unpaired: no connection attempt, state says so.
	wa := a.must(http.StatusOK, http.MethodGet, "/api/v1/whatsapp/status", nil)
	assert.NotEqual(t, "connected", wa["state"])
	assert.NotContains(t, strings.ToLower(env.Logs.String()), "qr")

	// The web pages render with the demo data.
	for _, p := range []string{"/endpoints", "/deliveries", "/settings", "/whatsapp"} {
		resp, err := a.hc.Get(a.base + p)
		require.NoError(t, err, p)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode, p)
		assert.NotEmpty(t, body, p)
	}

	// The printed secret works against the real ingest path, and the parked
	// pending rows are never sent: the fake Telegram sees exactly one message.
	var secret, path string
	for _, e := range res.Endpoints {
		if e.ID == infraID {
			secret, path = e.Secret, e.Path
		}
	}
	body, err := os.ReadFile("../../testdata/alertmanager/v4_firing.json")
	require.NoError(t, err)
	resp := env.Send(Webhook{Path: path, Secret: secret, Body: body})
	assert.Equal(t, http.StatusAccepted, resp.Status, string(resp.Body))
	Eventually(t, func() bool { return len(env.TG.Sends()) == 1 }, "the new message is sent")
	time.Sleep(400 * time.Millisecond) // workers poll every 50 ms
	assert.Len(t, env.TG.Sends(), 1, "no demo row was sent to Telegram")
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}
