package admin

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCanary_NoSecretOrTokenInLogsOrLaterResponses drives every secret-handling
// route and checks that neither an endpoint secret nor a bot token appears in
// the logs or in any response other than the one that delivers it once.
func TestCanary_NoSecretOrTokenInLogsOrLaterResponses(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	var bodies []string
	record := func(r resp) resp {
		bodies = append(bodies, r.Body)
		return r
	}

	conn := e.must(t, call{method: http.MethodPost, path: "/api/v1/connections",
		body: `{"provider":"telegram","name":"canary-bot","secret":"` + canaryTok + `"}`}, http.StatusCreated)
	connID := conn["id"].(string)
	body := `{"name":"canary","source":"auto","service":"telegram","connection_id":"` + connID +
		`","destination":{"chat_id":"-100123"},"auth":{"mode":"bearer"}}`
	created := e.must(t, call{method: http.MethodPost, path: "/api/v1/endpoints", body: body}, http.StatusCreated)
	id := created["endpoint"].(map[string]any)["id"].(string)
	secret1 := created["secret"].(string)

	rot := e.must(t, call{method: http.MethodPost, path: endpointPath(id, "/secret/rotate"), body: `{"grace_seconds":600}`}, http.StatusOK)
	secret2 := rot["secret"].(string)

	for _, c := range []call{
		{path: "/api/v1/endpoints"},
		{path: endpointPath(id)},
		{path: endpointPath(id, "/setup")},
		{path: "/api/v1/connections"},
		{path: "/api/v1/connections/" + connID},
		{method: http.MethodPost, path: "/api/v1/connections/" + connID + "/verify"},
		{method: http.MethodPut, path: "/api/v1/connections/" + connID + "/secret", body: `{"secret":"` + badTok + `"}`},
		{method: http.MethodPost, path: "/api/v1/connections/" + connID + "/verify"},
		{method: http.MethodPost, path: endpointPath(id, "/test"), body: `{}`},
		{path: "/api/v1/deliveries"},
		{path: "/api/v1/requests"},
		{path: "/api/v1/system/status"},
		{path: "/api/v1/meta"},
		{method: http.MethodPost, path: "/api/v1/endpoints", body: `{"name":"` + secret1 + `"`}, // malformed: must not echo
		{method: http.MethodPost, path: "/api/v1/connections", body: `{"provider":"telegram","name":"x","secret":"` + secret2 + `"}`},
		{method: http.MethodPost, path: endpointPath(id, "/secret/finish-rotation")},
	} {
		record(e.do(c))
	}

	all := strings.Join(bodies, "\n")
	logs := e.logs.String()
	require.NotEmpty(t, logs)
	for name, v := range map[string]string{"secret1": secret1, "secret2": secret2, "token": canaryTok, "token2": badTok} {
		assert.NotContains(t, all, v, "response leaked "+name)
		assert.NotContains(t, logs, v, "log leaked "+name)
	}
	// The preview of a stored request payload never contains credentials either.
	assert.NotContains(t, logs, "Authorization")
}
