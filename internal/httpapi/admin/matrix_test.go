package admin

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// splitPattern turns "POST /api/v1/endpoints/{id}" into method and a concrete path.
func splitPattern(p string) (method, path string) {
	method, path, _ = strings.Cut(p, " ")
	for _, seg := range []string{"{id}", "{rule_id}", "{source}", "{name}"} {
		path = strings.ReplaceAll(path, seg, "x")
	}
	return method, path
}

func TestAuthAndCSRFMatrix_EveryRoute(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	routes := (&handler{}).routes()
	require.GreaterOrEqual(t, len(routes), 30)

	mutating := 0
	for _, rt := range routes {
		method, path := splitPattern(rt.pattern)
		isMutating := method != http.MethodGet
		t.Run(rt.pattern, func(t *testing.T) {
			t.Parallel()
			body := ""
			if isMutating {
				body = `{}`
			}

			// No session: 401 with the envelope, for every route including GET.
			anon := e.do(call{method: method, path: path, body: body, anon: true})
			require.Equal(t, http.StatusUnauthorized, anon.Code, anon.Body)
			assert.Equal(t, "unauthenticated", anon.errBody(t).Code)
			assert.Equal(t, "no-store", anon.Headers.Get("Cache-Control"))

			if !isMutating {
				// A session is enough for reads: never 401 or 403.
				ok := e.do(call{method: method, path: path})
				assert.NotContains(t, []int{401, 403}, ok.Code, ok.Body)
				return
			}

			// Session without CSRF header: 403 forbidden_csrf.
			noCSRF := e.do(call{method: method, path: path, body: body, noCSRF: true})
			require.Equal(t, http.StatusForbidden, noCSRF.Code, noCSRF.Body)
			assert.Equal(t, "forbidden_csrf", noCSRF.errBody(t).Code)

			// Wrong CSRF token.
			bad := e.do(call{method: method, path: path, body: body, badCSRF: true})
			require.Equal(t, http.StatusForbidden, bad.Code, bad.Body)
			assert.Equal(t, "forbidden_csrf", bad.errBody(t).Code)

			// Right token, cross-origin.
			cross := e.do(call{method: method, path: path, body: body, headers: map[string]string{"Origin": "https://evil.example.net"}})
			require.Equal(t, http.StatusForbidden, cross.Code, cross.Body)
			assert.Equal(t, "forbidden_csrf", cross.errBody(t).Code)

			// Right token, no Origin at all.
			none := e.do(call{method: method, path: path, body: body, noOrigin: true})
			require.Equal(t, http.StatusForbidden, none.Code, none.Body)

			// Everything correct: past the guard (any status but 401 or 403).
			good := e.do(call{method: method, path: path, body: body})
			assert.NotContains(t, []int{401, 403}, good.Code, good.Body)
			good.errBodyOrEmpty(t)
		})
		if isMutating {
			mutating++
		}
	}
	assert.Equal(t, 19, mutating, "the matrix must cover every mutating route")
}

// errBodyOrEmpty accepts either an empty body (204) or a success object or an envelope.
func (r resp) errBodyOrEmpty(t *testing.T) {
	t.Helper()
	if r.Code >= 400 {
		r.errBody(t)
	}
}

func TestRouteTableHasNoGapsAgainstThePlan(t *testing.T) {
	t.Parallel()
	want := []string{
		"GET /api/v1/meta", "GET /api/v1/endpoints", "POST /api/v1/endpoints",
		"GET /api/v1/endpoints/{id}", "PATCH /api/v1/endpoints/{id}", "DELETE /api/v1/endpoints/{id}",
		"POST /api/v1/endpoints/{id}/secret/rotate", "POST /api/v1/endpoints/{id}/secret/finish-rotation",
		"GET /api/v1/endpoints/{id}/setup", "POST /api/v1/endpoints/{id}/test",
		"GET /api/v1/endpoints/{id}/rules", "POST /api/v1/endpoints/{id}/rules",
		"PUT /api/v1/endpoints/{id}/rules/order",
		"GET /api/v1/endpoints/{id}/rules/{rule_id}", "PUT /api/v1/endpoints/{id}/rules/{rule_id}", "DELETE /api/v1/endpoints/{id}/rules/{rule_id}",
		"GET /api/v1/connections", "POST /api/v1/connections",
		"GET /api/v1/connections/{id}", "PATCH /api/v1/connections/{id}", "DELETE /api/v1/connections/{id}",
		"PUT /api/v1/connections/{id}/secret", "POST /api/v1/connections/{id}/verify",
		"GET /api/v1/destinations",
		"POST /api/v1/preview", "POST /api/v1/templates/validate", "GET /api/v1/templates/default", "GET /api/v1/samples", "GET /api/v1/samples/{source}/{name}",
		"GET /api/v1/deliveries", "GET /api/v1/deliveries/{id}",
		"POST /api/v1/deliveries/{id}/retry", "POST /api/v1/deliveries/{id}/cancel",
		"GET /api/v1/requests", "GET /api/v1/requests/{id}", "GET /api/v1/system/status", "GET /api/v1/dashboard",
	}
	have := map[string]bool{}
	for _, r := range (&handler{}).routes() {
		have[r.pattern] = true
	}
	for _, w := range want {
		assert.True(t, have[w], "documented route %s is missing", w)
	}
}
