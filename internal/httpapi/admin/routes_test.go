package admin

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func endpointPath(id string, rest ...string) string {
	return "/api/v1/endpoints/" + id + strings.Join(rest, "")
}

func TestEndpointsCRUD(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	// create: 201 with the secret exactly once.
	body := `{"name":"prod","source":"auto","service":"telegram","connection_id":"` + e.connI +
		`","destination":{"chat_id":"-1001234567890","parse_mode":"HTML"},"auth":{"mode":"bearer"}}`
	r := e.do(call{method: http.MethodPost, path: "/api/v1/endpoints", body: body})
	require.Equal(t, http.StatusCreated, r.Code, r.Body)
	created := r.json(t)
	ep := created["endpoint"].(map[string]any)
	secret := created["secret"].(string)
	id := ep["id"].(string)
	assert.Len(t, secret, 43)
	assert.Equal(t, secret[39:], ep["secret_hint"])
	assert.Equal(t, publicURL+"/webhook/telegram/"+id, ep["url"])
	assert.Nil(t, ep["previous_secret_expires_at"])
	assert.Equal(t, "no-store", r.Headers.Get("Cache-Control"))
	assert.Equal(t, []string{id}, e.inv.calls())

	// get / list never return the secret.
	for _, path := range []string{endpointPath(id), "/api/v1/endpoints"} {
		got := e.do(call{path: path})
		require.Equal(t, http.StatusOK, got.Code)
		assert.NotContains(t, got.Body, secret)
	}
	list := e.must(t, call{path: "/api/v1/endpoints"}, http.StatusOK)
	assert.Len(t, list["items"], 1)
	assert.Equal(t, "", list["next_cursor"])

	// patch: 200, merge patch on destination.
	patched := e.must(t, call{method: http.MethodPatch, path: endpointPath(id),
		body: `{"name":"prod2","destination":{"thread_id":9},"enabled":false}`}, http.StatusOK)
	assert.Equal(t, "prod2", patched["name"])
	assert.Equal(t, false, patched["enabled"])
	assert.Equal(t, map[string]any{"chat_id": "-1001234567890", "parse_mode": "HTML", "thread_id": float64(9)}, patched["destination"])
	assert.Len(t, e.inv.calls(), 2)

	// delete: 204, then 404.
	d := e.do(call{method: http.MethodDelete, path: endpointPath(id)})
	assert.Equal(t, http.StatusNoContent, d.Code)
	assert.Empty(t, d.Body)
	assert.Len(t, e.inv.calls(), 3)
	assert.Equal(t, "not_found", e.do(call{path: endpointPath(id)}).errBody(t).Code)
	assert.Equal(t, http.StatusNotFound, e.do(call{method: http.MethodDelete, path: endpointPath(id)}).Code)
	assert.Equal(t, http.StatusNotFound, e.do(call{method: http.MethodPatch, path: endpointPath(id), body: `{}`}).Code)
}

func TestEndpointCreate_ErrorStatuses(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id, _ := e.createEndpoint(t, "dup")
	_ = id

	tests := []struct {
		name   string
		body   string
		status int
		code   string
		field  string
	}{
		{"missing chat id", `{"name":"x","source":"auto","service":"telegram","connection_id":"` + e.connI + `","destination":{},"auth":{"mode":"bearer"}}`,
			422, "validation_failed", "destination.chat_id"},
		{"bad template", `{"name":"x","source":"auto","service":"telegram","connection_id":"` + e.connI + `","destination":{"chat_id":"1"},"auth":{"mode":"bearer"},"template":"a\n{{ .X "}`,
			422, "template_error", "template"},
		{"duplicate name", `{"name":"dup","source":"auto","service":"telegram","connection_id":"` + e.connI + `","destination":{"chat_id":"1"},"auth":{"mode":"bearer"}}`,
			409, "conflict", "name"},
		{"unknown json field", `{"name":"x","bogus":1}`, 400, "bad_request", ""},
		{"malformed json", `{"name":`, 400, "bad_request", ""},
		{"wrong type", `{"name":5}`, 400, "bad_request", ""},
		{"trailing data", `{"name":"x"} {}`, 400, "bad_request", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := e.do(call{method: http.MethodPost, path: "/api/v1/endpoints", body: tc.body})
			require.Equal(t, tc.status, r.Code, r.Body)
			eb := r.errBody(t)
			assert.Equal(t, tc.code, eb.Code)
			assert.NotEmpty(t, eb.RequestID)
			if tc.field != "" {
				assert.Contains(t, eb.Fields, tc.field)
			}
			assert.Equal(t, "no-store", r.Headers.Get("Cache-Control"))
		})
	}

	t.Run("empty body", func(t *testing.T) {
		t.Parallel()
		r := e.do(call{method: http.MethodPost, path: "/api/v1/endpoints"})
		require.Equal(t, 400, r.Code)
		assert.Equal(t, "bad_request", r.errBody(t).Code)
	})
	t.Run("unsupported media type", func(t *testing.T) {
		t.Parallel()
		r := e.do(call{method: http.MethodPost, path: "/api/v1/endpoints", body: `{}`, contentType: "text/plain"})
		require.Equal(t, 415, r.Code)
		assert.Equal(t, "unsupported_media_type", r.errBody(t).Code)
	})
	t.Run("payload too large", func(t *testing.T) {
		t.Parallel()
		big := `{"name":"` + strings.Repeat("a", 1<<20) + `"}`
		r := e.do(call{method: http.MethodPost, path: "/api/v1/endpoints", body: big})
		require.Equal(t, 413, r.Code)
		assert.Equal(t, "payload_too_large", r.errBody(t).Code)
	})
}

func TestRotateSecretRoutes(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id, first := e.createEndpoint(t, "rot")

	// Empty body: default 24h grace.
	r := e.must(t, call{method: http.MethodPost, path: endpointPath(id, "/secret/rotate")}, http.StatusOK)
	second := r["secret"].(string)
	assert.Len(t, second, 43)
	assert.NotEqual(t, first, second)
	assert.Equal(t, "2026-12-05T09:00:00Z", r["previous_expires_at"])

	got := e.do(call{path: endpointPath(id)})
	assert.NotContains(t, got.Body, first)
	assert.NotContains(t, got.Body, second)
	assert.Contains(t, got.Body, `"previous_secret_expires_at":"2026-12-05T09:00:00Z"`)

	r = e.must(t, call{method: http.MethodPost, path: endpointPath(id, "/secret/rotate"), body: `{"grace_seconds":0}`}, http.StatusOK)
	assert.Nil(t, r["previous_expires_at"])

	bad := e.do(call{method: http.MethodPost, path: endpointPath(id, "/secret/rotate"), body: `{"grace_seconds":604801}`})
	require.Equal(t, 422, bad.Code)
	assert.Contains(t, bad.errBody(t).Fields, "grace_seconds")

	fin := e.do(call{method: http.MethodPost, path: endpointPath(id, "/secret/finish-rotation")})
	assert.Equal(t, http.StatusNoContent, fin.Code)
	assert.Equal(t, http.StatusNotFound, e.do(call{method: http.MethodPost, path: endpointPath("nope", "/secret/rotate")}).Code)
	assert.Equal(t, http.StatusNotFound, e.do(call{method: http.MethodPost, path: endpointPath("nope", "/secret/finish-rotation")}).Code)
	assert.GreaterOrEqual(t, len(e.inv.calls()), 4, "creation, two rotations and finish all invalidate the ingest cache")
}

func TestRulesRoutes(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id, _ := e.createEndpoint(t, "rules")
	rule := `{"name":"crit","match":{"sources":["grafana"],"status":"firing","conditions":[{"field":"label.severity","op":"eq","value":"critical"}]},"action":"deliver","destination_override":{"chat_id":"-1009876543210"}}`

	var ids []string
	for i := range 2 {
		r := e.must(t, call{method: http.MethodPost, path: endpointPath(id, "/rules"), body: rule}, http.StatusCreated)
		assert.EqualValues(t, i, r["position"])
		assert.Equal(t, true, r["enabled"])
		ids = append(ids, r["id"].(string))
	}
	list := e.must(t, call{path: endpointPath(id, "/rules")}, http.StatusOK)
	assert.Len(t, list["items"], 2)

	got := e.must(t, call{path: endpointPath(id, "/rules/"+ids[0])}, http.StatusOK)
	assert.Equal(t, "crit", got["name"])

	put := e.must(t, call{method: http.MethodPut, path: endpointPath(id, "/rules/"+ids[0]),
		body: `{"name":"renamed","action":"deliver","enabled":false}`}, http.StatusOK)
	assert.Equal(t, "renamed", put["name"])
	assert.Equal(t, false, put["enabled"])

	ord := e.must(t, call{method: http.MethodPut, path: endpointPath(id, "/rules/order"), body: `{"rule_ids":["` + ids[1] + `","` + ids[0] + `"]}`}, http.StatusOK)
	items := ord["items"].([]any)
	assert.Equal(t, ids[1], items[0].(map[string]any)["id"])

	badOrder := e.do(call{method: http.MethodPut, path: endpointPath(id, "/rules/order"), body: `{"rule_ids":["` + ids[1] + `"]}`})
	require.Equal(t, 422, badOrder.Code)
	assert.Contains(t, badOrder.errBody(t).Fields, "rule_ids")

	bad := e.do(call{method: http.MethodPost, path: endpointPath(id, "/rules"),
		body: `{"name":"x","action":"deliver","match":{"conditions":[{"field":"label.a","op":"like","value":"1"}]}}`})
	require.Equal(t, 422, bad.Code)
	assert.Contains(t, bad.errBody(t).Fields, "match.conditions[0].op")

	assert.Equal(t, http.StatusNoContent, e.do(call{method: http.MethodDelete, path: endpointPath(id, "/rules/"+ids[0])}).Code)
	assert.Equal(t, http.StatusNotFound, e.do(call{method: http.MethodDelete, path: endpointPath(id, "/rules/"+ids[0])}).Code)
	assert.Equal(t, http.StatusNotFound, e.do(call{path: endpointPath(id, "/rules/"+ids[0])}).Code)
	assert.Equal(t, http.StatusNotFound, e.do(call{path: endpointPath("nope", "/rules")}).Code)
	assert.Equal(t, http.StatusNotFound, e.do(call{method: http.MethodPut, path: endpointPath(id, "/rules/nope"), body: `{"name":"x","action":"deliver"}`}).Code)
}

func TestConnectionsRoutes(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	r := e.do(call{method: http.MethodPost, path: "/api/v1/connections", body: `{"provider":"telegram","name":"second","secret":"` + canaryTok + `"}`})
	require.Equal(t, http.StatusCreated, r.Code, r.Body)
	assert.NotContains(t, r.Body, canaryTok)
	c := r.json(t)
	id := c["id"].(string)
	assert.Equal(t, canaryTok[len(canaryTok)-4:], c["secret_hint"])

	for _, path := range []string{"/api/v1/connections", "/api/v1/connections/" + id, "/api/v1/connections?provider=telegram"} {
		got := e.do(call{path: path})
		require.Equal(t, http.StatusOK, got.Code)
		assert.NotContains(t, got.Body, canaryTok)
	}

	p := e.must(t, call{method: http.MethodPatch, path: "/api/v1/connections/" + id, body: `{"name":"third"}`}, http.StatusOK)
	assert.Equal(t, "third", p["name"])

	s := e.do(call{method: http.MethodPut, path: "/api/v1/connections/" + id + "/secret", body: `{"secret":"` + goodTok + `"}`})
	require.Equal(t, http.StatusOK, s.Code, s.Body)
	assert.NotContains(t, s.Body, goodTok)

	v := e.must(t, call{method: http.MethodPost, path: "/api/v1/connections/" + id + "/verify"}, http.StatusOK)
	assert.Equal(t, true, v["ok"])
	assert.Equal(t, "@ops_bot", v["info"])

	badConn := e.must(t, call{method: http.MethodPost, path: "/api/v1/connections", body: `{"provider":"telegram","name":"bad","secret":"` + badTok + `"}`}, http.StatusCreated)
	vr := e.do(call{method: http.MethodPost, path: "/api/v1/connections/" + badConn["id"].(string) + "/verify"})
	require.Equal(t, http.StatusOK, vr.Code, "a rejected credential is still HTTP 200")
	assert.Equal(t, false, vr.json(t)["ok"])
	assert.NotContains(t, vr.Body, badTok)

	// Duplicate name 409, invalid token 422 without echo, unknown 404.
	dup := e.do(call{method: http.MethodPost, path: "/api/v1/connections", body: `{"provider":"telegram","name":"ops-bot","secret":"` + goodTok + `"}`})
	assert.Equal(t, http.StatusConflict, dup.Code)
	inv := e.do(call{method: http.MethodPost, path: "/api/v1/connections", body: `{"provider":"telegram","name":"x","secret":"CANARY-not-a-token"}`})
	require.Equal(t, 422, inv.Code)
	assert.Contains(t, inv.errBody(t).Fields, "secret")
	assert.NotContains(t, inv.Body, "CANARY-not-a-token")
	assert.Equal(t, 404, e.do(call{path: "/api/v1/connections/nope"}).Code)
	assert.Equal(t, 404, e.do(call{method: http.MethodPost, path: "/api/v1/connections/nope/verify"}).Code)
	assert.Equal(t, 404, e.do(call{method: http.MethodPut, path: "/api/v1/connections/nope/secret", body: `{"secret":"` + goodTok + `"}`}).Code)
	assert.Equal(t, 404, e.do(call{method: http.MethodPatch, path: "/api/v1/connections/nope", body: `{"name":"x"}`}).Code)

	// Delete: 409 while referenced, 204 afterwards.
	epID, _ := e.createEndpoint(t, "uses")
	blocked := e.do(call{method: http.MethodDelete, path: "/api/v1/connections/" + e.connI})
	require.Equal(t, http.StatusConflict, blocked.Code)
	assert.Equal(t, "conflict", blocked.errBody(t).Code)
	assert.Equal(t, 204, e.do(call{method: http.MethodDelete, path: endpointPath(epID)}).Code)
	assert.Equal(t, 204, e.do(call{method: http.MethodDelete, path: "/api/v1/connections/" + e.connI}).Code)
	assert.Equal(t, 404, e.do(call{method: http.MethodDelete, path: "/api/v1/connections/" + e.connI}).Code)
}

func TestTestSendAndLogsRoutes(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id, _ := e.createEndpoint(t, "ts")

	r := e.must(t, call{method: http.MethodPost, path: endpointPath(id, "/test"), body: `{}`}, http.StatusAccepted)
	reqID := r["request_id"].(string)
	dids := r["delivery_ids"].([]any)
	require.Len(t, dids, 1)
	did := dids[0].(string)
	// Empty body works too.
	e.must(t, call{method: http.MethodPost, path: endpointPath(id, "/test")}, http.StatusAccepted)

	list := e.must(t, call{path: "/api/v1/deliveries?endpoint_id=" + id + "&is_test=true&limit=1"}, http.StatusOK)
	assert.Len(t, list["items"], 1)
	assert.NotEmpty(t, list["next_cursor"])
	assert.EqualValues(t, 2, list["total"], "total counts every match, not just this page")
	next := e.must(t, call{path: "/api/v1/deliveries?endpoint_id=" + id + "&limit=1&cursor=" + list["next_cursor"].(string)}, http.StatusOK)
	assert.Len(t, next["items"], 1)

	d := e.must(t, call{path: "/api/v1/deliveries/" + did}, http.StatusOK)
	assert.Equal(t, true, d["is_test"])
	assert.Equal(t, "pending", d["status"])
	assert.Equal(t, reqID, d["request_id"])
	assert.NotEmpty(t, d["message"])
	assert.NotNil(t, d["destination"])
	assert.Equal(t, []any{}, d["attempts_log"])

	c := e.must(t, call{method: http.MethodPost, path: "/api/v1/deliveries/" + did + "/cancel"}, http.StatusOK)
	assert.Equal(t, "cancelled", c["status"])
	again := e.do(call{method: http.MethodPost, path: "/api/v1/deliveries/" + did + "/cancel"})
	assert.Equal(t, http.StatusConflict, again.Code)
	assert.Equal(t, "conflict", again.errBody(t).Code)
	rt := e.must(t, call{method: http.MethodPost, path: "/api/v1/deliveries/" + did + "/retry"}, http.StatusOK)
	assert.Equal(t, "pending", rt["status"])
	assert.Equal(t, http.StatusConflict, e.do(call{method: http.MethodPost, path: "/api/v1/deliveries/" + did + "/retry"}).Code)
	assert.Equal(t, 404, e.do(call{path: "/api/v1/deliveries/nope"}).Code)
	assert.Equal(t, 404, e.do(call{method: http.MethodPost, path: "/api/v1/deliveries/nope/retry"}).Code)
	assert.Equal(t, 404, e.do(call{method: http.MethodPost, path: "/api/v1/deliveries/nope/cancel"}).Code)

	for _, q := range []string{"limit=0", "limit=201", "status=weird", "since=yesterday", "is_test=maybe", "cursor=!!!"} {
		bad := e.do(call{path: "/api/v1/deliveries?" + q})
		require.Equal(t, 400, bad.Code, q)
		assert.Equal(t, "bad_request", bad.errBody(t).Code)
	}

	rq := e.must(t, call{path: "/api/v1/requests?endpoint_id=" + id + "&outcome=accepted"}, http.StatusOK)
	assert.Len(t, rq["items"], 2)
	assert.EqualValues(t, 2, rq["total"])
	one := e.must(t, call{path: "/api/v1/requests/" + reqID}, http.StatusOK)
	assert.Equal(t, "alertmanager", one["source_detected"])
	assert.NotNil(t, one["payload"])
	assert.Equal(t, 404, e.do(call{path: "/api/v1/requests/nope"}).Code)
	assert.Equal(t, 400, e.do(call{path: "/api/v1/requests?outcome=weird"}).Code)

	// Errors of the test send itself.
	assert.Equal(t, 422, e.do(call{method: http.MethodPost, path: endpointPath(id, "/test"), body: `{"payload":{"hello":"world"}}`}).Code)
	assert.Equal(t, 404, e.do(call{method: http.MethodPost, path: endpointPath("nope", "/test"), body: `{}`}).Code)
}

func TestMetaTemplatesSamplesStatusRoutes(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	m := e.must(t, call{path: "/api/v1/meta"}, http.StatusOK)
	provs := m["providers"].([]any)
	require.Len(t, provs, 1)
	assert.Equal(t, "telegram", provs[0].(map[string]any)["name"])
	assert.Equal(t, false, m["whatsapp_enabled"])
	assert.NotNil(t, m["limits"])
	assert.NotNil(t, m["build"])

	tpl := e.must(t, call{path: "/api/v1/templates/default?service=telegram&source=grafana"}, http.StatusOK)
	assert.NotEmpty(t, tpl["template"])
	bad := e.do(call{path: "/api/v1/templates/default?service=sms"})
	require.Equal(t, 422, bad.Code)
	assert.Contains(t, bad.errBody(t).Fields, "service")

	ok := e.must(t, call{method: http.MethodPost, path: "/api/v1/templates/validate", body: `{"template":"{{ .Status }} {{ .More }}"}`}, http.StatusOK)
	assert.Equal(t, true, ok["ok"])
	te := e.do(call{method: http.MethodPost, path: "/api/v1/templates/validate", body: `{"template":"x\n{{ .Nope }}"}`})
	require.Equal(t, 422, te.Code)
	eb := te.errBody(t)
	assert.Equal(t, "template_error", eb.Code)
	assert.Contains(t, eb.Fields["template"], "line 2")

	samples := e.must(t, call{path: "/api/v1/samples"}, http.StatusOK)
	assert.GreaterOrEqual(t, len(samples["items"].([]any)), 6)
	one := e.must(t, call{path: "/api/v1/samples/alertmanager/v4_firing"}, http.StatusOK)
	assert.NotNil(t, one["payload"])
	assert.Equal(t, 404, e.do(call{path: "/api/v1/samples/alertmanager/nope"}).Code)

	st := e.must(t, call{path: "/api/v1/system/status"}, http.StatusOK)
	assert.Equal(t, "sqlite", st["database"].(map[string]any)["driver"])
	assert.EqualValues(t, 3, st["queue"].(map[string]any)["depth"])
	assert.NotNil(t, st["providers"])
	assert.EqualValues(t, 3600, st["uptime_seconds"])
}

func TestSetupRoute(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id, secret := e.createEndpoint(t, "setup")
	r := e.do(call{path: endpointPath(id, "/setup")})
	require.Equal(t, 200, r.Code, r.Body)
	assert.NotContains(t, r.Body, secret)
	assert.Contains(t, r.Body, "<SECRET>", "the placeholder is emitted literally, not HTML-escaped")

	one := e.must(t, call{path: endpointPath(id, "/setup?source=grafana")}, http.StatusOK)
	assert.Len(t, one["guides"], 1)
	assert.Equal(t, 422, e.do(call{path: endpointPath(id, "/setup?source=nagios")}).Code)
	assert.Equal(t, 404, e.do(call{path: endpointPath("nope", "/setup")}).Code)
}

func TestPreviewRoute(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.do(call{method: http.MethodPost, path: "/api/v1/preview", body: `{"service":"telegram","destination":{"parse_mode":"HTML"},"sample":"alertmanager/v4_firing"}`})
	require.Equal(t, 200, r.Code, r.Body)
	m := r.json(t)
	assert.Equal(t, "provider_default", m["template_origin"])
	msgs := m["messages"].([]any)
	require.Len(t, msgs, 1)
	assert.Equal(t, "telegram_html", msgs[0].(map[string]any)["dialect"])

	for name, tc := range map[string]struct {
		body   string
		status int
		code   string
	}{
		"template error": {`{"service":"telegram","sample":"grafana/firing","template":"{{ .Foo "}`, 422, "template_error"},
		"no input":       {`{"service":"telegram"}`, 422, "validation_failed"},
		"unrecognized":   {`{"service":"telegram","payload":{"a":1}}`, 422, "unrecognized_payload"},
		"unknown field":  {`{"service":"telegram","sample":"grafana/firing","x":1}`, 400, "bad_request"},
	} {
		got := e.do(call{method: http.MethodPost, path: "/api/v1/preview", body: tc.body})
		require.Equal(t, tc.status, got.Code, name+": "+got.Body)
		assert.Equal(t, tc.code, got.errBody(t).Code, name)
	}
}

func TestPreviewIsRateLimitedPerSession(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(d *Deps) { d.PreviewPerMin = 3 })
	body := `{"service":"telegram","sample":"grafana/firing"}`
	for range 3 {
		require.Equal(t, 200, e.do(call{method: http.MethodPost, path: "/api/v1/preview", body: body}).Code)
	}
	r := e.do(call{method: http.MethodPost, path: "/api/v1/preview", body: body})
	require.Equal(t, http.StatusTooManyRequests, r.Code)
	assert.Equal(t, "rate_limited", r.errBody(t).Code)
	assert.NotEmpty(t, r.Headers.Get("Retry-After"))
	// Other routes are unaffected.
	assert.Equal(t, 200, e.do(call{path: "/api/v1/meta"}).Code)
}

func TestUnknownRouteUsesEnvelope(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.do(call{path: "/api/v1/nonexistent"})
	require.Equal(t, 404, r.Code)
	assert.Equal(t, "not_found", r.errBody(t).Code)
	anon := e.do(call{path: "/api/v1/nonexistent", anon: true})
	require.Equal(t, 401, anon.Code, "no hint whether the route exists")
	assert.Equal(t, "unauthenticated", anon.errBody(t).Code)
}

func TestStoreOutageIsUnavailable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	require.NoError(t, e.st.Close())
	r := e.do(call{path: "/api/v1/endpoints"})
	// Closing the store also invalidates the session lookup, so either the
	// session layer or the handler answers with an envelope.
	require.GreaterOrEqual(t, r.Code, 401, r.Body)
	r.errBody(t)
	assert.NotContains(t, r.Body, "sql")
}

// The per-endpoint rate limit was removed: old clients may still send the field
// (it is ignored) but no response ever carries it.
func TestEndpoint_LegacyRateLimitFieldAcceptedAndNeverReturned(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	body := `{"name":"legacy","source":"auto","service":"telegram","connection_id":"` + e.connI +
		`","destination":{"chat_id":"-1001234567890"},"auth":{"mode":"bearer"},"rate_limit_per_min":50}`
	r := e.do(call{method: http.MethodPost, path: "/api/v1/endpoints", body: body})
	require.Equal(t, http.StatusCreated, r.Code, r.Body)
	assert.NotContains(t, r.Body, "rate_limit_per_min")
	id := r.json(t)["endpoint"].(map[string]any)["id"].(string)

	r = e.do(call{method: http.MethodPatch, path: endpointPath(id), body: `{"rate_limit_per_min":7}`})
	require.Equal(t, http.StatusOK, r.Code, r.Body)
	assert.NotContains(t, r.Body, "rate_limit_per_min")
	r = e.do(call{method: http.MethodGet, path: endpointPath(id)})
	require.Equal(t, http.StatusOK, r.Code)
	assert.NotContains(t, r.Body, "rate_limit_per_min")
}
