package admin

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// normalize replaces values that change from run to run.
func normalize(s string) string {
	s = durationRE.ReplaceAllString(s, `"duration_ms": 0`)
	s = hintRE.ReplaceAllString(s, `"secret_hint": "<HINT>"`)
	s = uuidRE.ReplaceAllString(s, "<UUID>")
	return hexIDRE.ReplaceAllString(s, "<ID>")
}

func TestGolden_SetupGuides(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	cases := []struct {
		name string
		body string
	}{
		{"setup_auto_bearer", `"source":"auto","auth":{"mode":"bearer"}`},
		{"setup_alertmanager_basic", `"source":"alertmanager","auth":{"mode":"basic","username":"relay"}`},
		{"setup_alertmanager_header", `"source":"alertmanager","auth":{"mode":"header","header_name":"X-Relay-Token"}`},
		{"setup_grafana_bearer", `"source":"grafana","auth":{"mode":"bearer"}`},
		{"setup_grafana_basic", `"source":"grafana","auth":{"mode":"basic","username":"relay"}`},
		{"setup_grafana_header", `"source":"grafana","auth":{"mode":"header","header_name":"X-Relay-Token"}`},
		{"setup_grafana_hmac", `"source":"grafana","auth":{"mode":"hmac","timestamp_header":"X-Ts","replay_window_seconds":120}`},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"name":"g` + string(rune('a'+i)) + `","service":"telegram","connection_id":"` + e.connI +
				`","destination":{"chat_id":"-100123"},` + tc.body + `}`
			r := e.do(call{method: http.MethodPost, path: "/api/v1/endpoints", body: body})
			require.Equal(t, http.StatusCreated, r.Code, r.Body)
			id := r.json(t)["endpoint"].(map[string]any)["id"].(string)
			secret := r.json(t)["secret"].(string)

			setup := e.do(call{path: endpointPath(id, "/setup")})
			require.Equal(t, http.StatusOK, setup.Code, setup.Body)
			assert.NotContains(t, setup.Body, secret)
			assert.Contains(t, setup.Body, "<SECRET>")
			golden(t, tc.name, normalize(setup.Body))
		})
	}
}

func TestGolden_Preview(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	cases := []struct {
		name string
		body string
	}{
		{"preview_alertmanager_firing_html", `{"service":"telegram","destination":{"parse_mode":"HTML"},"sample":"alertmanager/v4_firing"}`},
		{"preview_grafana_firing_markdownv2", `{"service":"telegram","destination":{"parse_mode":"MarkdownV2"},"sample":"grafana/firing","source":"grafana"}`},
		{"preview_custom_template_plain", `{"service":"telegram","destination":{"parse_mode":"none"},"sample":"alertmanager/v4_resolved","template":"{{ .Status }}: {{ len .Alerts }} alert(s) {{ .More }}"}`},
		{"preview_payload_inline", `{"service":"telegram","payload":{"receiver":"r","status":"firing","alerts":[{"status":"firing","labels":{"alertname":"X"},"annotations":{},"startsAt":"2026-12-04T09:00:00Z","endsAt":"0001-01-01T00:00:00Z"}],"groupLabels":{},"commonLabels":{"alertname":"X"},"commonAnnotations":{},"externalURL":"","version":"4","groupKey":"g"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := e.do(call{method: http.MethodPost, path: "/api/v1/preview", body: tc.body})
			require.Equal(t, http.StatusOK, r.Code, r.Body)
			golden(t, tc.name, normalize(r.Body))
		})
	}
}

func TestGolden_PreviewWithRules(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id, _ := e.createEndpoint(t, "gp")
	e.must(t, call{method: http.MethodPost, path: endpointPath(id, "/rules"),
		body: `{"name":"crit","action":"deliver","continue":true,"template":"RULE {{ .Status }}","destination_override":{"chat_id":"-1009876543210"}}`}, http.StatusCreated)
	e.must(t, call{method: http.MethodPost, path: endpointPath(id, "/rules"), body: `{"name":"quiet","action":"mute","match":{"status":"resolved"}}`}, http.StatusCreated)
	r := e.do(call{method: http.MethodPost, path: "/api/v1/preview",
		body: `{"endpoint_id":"` + id + `","sample":"alertmanager/v4_firing","use_rules":true}`})
	require.Equal(t, http.StatusOK, r.Code, r.Body)
	golden(t, "preview_use_rules", normalize(r.Body))
}

func TestGolden_ErrorEnvelopeShape(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.do(call{method: http.MethodPost, path: "/api/v1/endpoints",
		body: `{"name":"","source":"auto","service":"telegram","connection_id":"` + e.connI + `","destination":{},"auth":{"mode":"bearer"}}`})
	require.Equal(t, 422, r.Code)
	got := strings.ReplaceAll(r.Body, r.errBody(t).RequestID, "<REQUEST_ID>")
	golden(t, "error_validation_failed", got)
}

func TestGolden_EndpointListWithStats(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id, _ := e.createEndpoint(t, "stats")
	e.must(t, call{method: http.MethodPost, path: endpointPath(id, "/test"), body: `{}`}, http.StatusAccepted)
	r := e.do(call{path: "/api/v1/endpoints"})
	require.Equal(t, http.StatusOK, r.Code, r.Body)
	golden(t, "endpoints_list_stats", normalize(r.Body))

	one := e.must(t, call{path: endpointPath(id)}, http.StatusOK)
	stats, ok := one["stats"].(map[string]any)
	require.True(t, ok, "single GET carries stats")
	assert.EqualValues(t, 1, stats["pending"])
	assert.Equal(t, "pending", stats["last_delivery_status"])
	assert.NotNil(t, stats["last_request_at"])

	// create and patch responses do not carry stats.
	p := e.must(t, call{method: http.MethodPatch, path: endpointPath(id), body: `{"name":"stats2"}`}, http.StatusOK)
	assert.NotContains(t, p, "stats")
}

// cursorRE matches the opaque next_cursor, which holds a random row id.
var cursorRE = regexp.MustCompile(`"next_cursor":\s*"[^"]+"`)

func TestGolden_DeliveriesListAndDashboard(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id, _ := e.createEndpoint(t, "dash")
	e.must(t, call{method: http.MethodPost, path: endpointPath(id, "/test"), body: `{}`}, http.StatusAccepted)
	e.must(t, call{method: http.MethodPost, path: endpointPath(id, "/test"), body: `{}`}, http.StatusAccepted)

	list := e.do(call{path: "/api/v1/deliveries?limit=1"})
	require.Equal(t, http.StatusOK, list.Code, list.Body)
	golden(t, "deliveries_list_total", cursorRE.ReplaceAllString(normalize(list.Body), `"next_cursor": "<CURSOR>"`))
	reqs := e.do(call{path: "/api/v1/requests?limit=1"})
	require.Equal(t, http.StatusOK, reqs.Code, reqs.Body)
	golden(t, "requests_list_total", cursorRE.ReplaceAllString(normalize(reqs.Body), `"next_cursor": "<CURSOR>"`))

	dash := e.do(call{path: "/api/v1/dashboard"})
	require.Equal(t, http.StatusOK, dash.Code, dash.Body)
	golden(t, "dashboard_24h", normalize(dash.Body))
	week := e.must(t, call{path: "/api/v1/dashboard?window=7d"}, http.StatusOK)
	assert.Equal(t, "7d", week["window"])
	assert.Equal(t, "2026-11-27T09:00:00Z", week["since"])

	bad := e.do(call{path: "/api/v1/dashboard?window=1y"})
	require.Equal(t, http.StatusUnprocessableEntity, bad.Code, bad.Body)
	assert.Equal(t, "validation_failed", bad.errBody(t).Code)
	golden(t, "dashboard_bad_window", normalize(bad.Body))
}
