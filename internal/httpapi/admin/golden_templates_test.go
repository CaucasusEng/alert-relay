package admin

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

const seenPayload = `{"receiver":"r","status":"firing","alerts":[{"status":"firing","labels":{"alertname":"HighCPU","severity":"critical","team":"db"},"annotations":{"summary":"CPU high"},"startsAt":"2026-12-04T09:00:00Z","endsAt":"0001-01-01T00:00:00Z"}],"groupLabels":{},"commonLabels":{"alertname":"HighCPU"},"commonAnnotations":{},"externalURL":"","version":"4","groupKey":"g"}`

// seedRequest stores one received request with its payload, so the endpoint
// has a history to learn label names from.
func seedRequest(t *testing.T, e *env, endpointID string) {
	t.Helper()
	require.NoError(t, e.st.Requests().Insert(t.Context(), domain.RequestLog{
		ID: domain.NewID(), EndpointID: endpointID, ReceivedAt: epoch.Add(-time.Minute), Method: "POST",
		SourceRequested: domain.SourceAuto, SourceDetected: domain.SourceAlertmanager, DetectOutcome: "alertmanager",
		Format: "alertmanager-v4", Outcome: domain.RequestAccepted, HTTPStatus: 202, AlertCount: 1, FiringCount: 1,
		Payload: seenPayload,
	}))
}

func TestGolden_MetaStarterTemplates(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	m := e.must(t, call{path: "/api/v1/meta"}, http.StatusOK)
	prov := m["providers"].([]any)[0].(map[string]any)
	st := prov["starter_templates"].(map[string]any)
	for _, src := range []string{"alertmanager", "grafana", "auto"} {
		list := st[src].([]any)
		require.Len(t, list, 3, src)
		var ids []string
		for _, x := range list {
			ids = append(ids, x.(map[string]any)["id"].(string))
		}
		assert.Equal(t, []string{"minimal", "standard", "detailed"}, ids)
	}
	out, err := json.Marshal(map[string]any{"alertmanager": st["alertmanager"]})
	require.NoError(t, err)
	golden(t, "meta_starter_templates", string(out))
}

func TestGolden_ValidateTemplateWarnings(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id, _ := e.createEndpoint(t, "known")
	typo := `{{ .CommonLabels.alertname }} {{ range .Alerts }}{{ .Labels.sevrity }} {{ .Annotations.sumary }} {{ $.Tags.env }}{{ end }}` //nolint:misspell // a deliberate typo
	body := func(extra string) string {
		b, err := json.Marshal(map[string]string{"template": typo})
		require.NoError(t, err)
		return string(b[:len(b)-1]) + extra + "}"
	}
	// An endpoint without any received alert: one neutral note, no per-key warning.
	r := e.do(call{method: http.MethodPost, path: "/api/v1/templates/validate", body: body(`,"endpoint_id":"` + id + `"`)})
	require.Equal(t, http.StatusOK, r.Code, r.Body)
	golden(t, "validate_no_history", normalize(r.Body))

	// The learned keys are cached for 30 seconds, so a second endpoint shows the
	// check with a history.
	id2, _ := e.createEndpoint(t, "known2")
	seedRequest(t, e, id2)
	r = e.do(call{method: http.MethodPost, path: "/api/v1/templates/validate", body: body(`,"endpoint_id":"` + id2 + `"`)})
	require.Equal(t, http.StatusOK, r.Code, r.Body)
	golden(t, "validate_unknown_keys", normalize(r.Body))

	// An unknown struct field is still an error, now with a hint.
	r = e.do(call{method: http.MethodPost, path: "/api/v1/templates/validate", body: `{"template":"{{ .Titel }}","endpoint_id":"` + id + `"}`})
	require.Equal(t, http.StatusUnprocessableEntity, r.Code, r.Body)
	assert.Contains(t, r.Body, "Did you mean .Title?")
	golden(t, "validate_struct_typo", normalize(r.Body))

	// Without an endpoint the source decides what is known.
	r = e.do(call{method: http.MethodPost, path: "/api/v1/templates/validate", body: `{"template":"{{ .CommonLabels.severity }}","source":"grafana"}`})
	require.Equal(t, http.StatusOK, r.Code, r.Body)
	golden(t, "validate_source_only", normalize(r.Body))
}

func TestGolden_SaveResponsesCarryTemplateWarnings(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id, _ := e.createEndpoint(t, "save")
	seedRequest(t, e, id)

	m := e.must(t, call{method: http.MethodPatch, path: endpointPath(id), body: `{"template":"{{ .CommonLabels.sevrity }} {{ .More }} {{ .Compact }}"}`}, http.StatusOK)
	ws := m["warnings"].([]any)
	require.Len(t, ws, 1, m)
	w := ws[0].(map[string]any)
	assert.Equal(t, "unknown_label", w["code"])
	assert.Equal(t, "sevrity", w["key"])
	assert.Equal(t, "severity", w["suggest"])
	assert.EqualValues(t, 1, w["line"])
	out, err := json.Marshal(ws)
	require.NoError(t, err)
	golden(t, "endpoint_save_warnings", string(out))

	// A clean template leaves the warnings as they were (none here).
	m = e.must(t, call{method: http.MethodPatch, path: endpointPath(id), body: `{"template":"{{ .CommonLabels.severity }} {{ .More }} {{ .Compact }}"}`}, http.StatusOK)
	assert.Empty(t, m["warnings"])

	rule := e.must(t, call{method: http.MethodPost, path: endpointPath(id, "/rules"),
		body: `{"name":"r1","action":"deliver","template":"{{ range .Alerts }}{{ .Labels.tem }}{{ end }} {{ .More }} {{ .Compact }}"}`}, http.StatusCreated)
	rw := rule["warnings"].([]any)
	require.Len(t, rw, 1, rule)
	assert.Equal(t, "team", rw[0].(map[string]any)["suggest"])
	out, err = json.Marshal(rw)
	require.NoError(t, err)
	golden(t, "rule_save_warnings", string(out))

	list := e.must(t, call{path: endpointPath(id, "/rules")}, http.StatusOK)
	for _, x := range list["items"].([]any) {
		assert.Empty(t, x.(map[string]any)["warnings"], "lists carry no warnings")
	}
}

func TestGolden_PreviewTemplateWarnings(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id, _ := e.createEndpoint(t, "pv")
	seedRequest(t, e, id)
	r := e.do(call{method: http.MethodPost, path: "/api/v1/preview",
		body: `{"endpoint_id":"` + id + `","sample":"alertmanager/v4_firing","template":"{{ range .Alerts }}{{ .Labels.sevrity }}{{ end }} {{ .More }} {{ .Compact }}"}`})
	require.Equal(t, http.StatusOK, r.Code, r.Body)
	golden(t, "preview_unknown_label", normalize(r.Body))
	assert.Contains(t, r.Body, `"suggest":"severity"`)
}
