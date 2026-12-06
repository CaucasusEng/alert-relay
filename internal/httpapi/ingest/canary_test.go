package ingest_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// TestCanary_NoSecretOrHeaderValueInLogs drives every kind of request through
// the full stack (recover, request id, access log, handler) and asserts that
// no credential, header value, signature, query string or body text reaches a
// log line, in any mode, success or failure.
func TestCanary_NoSecretOrHeaderValueInLogs(t *testing.T) {
	t.Parallel()
	const (
		canaryValid     = "canary-valid-secret-AAAA1111"
		canaryPresented = "canary-presented-wrong-BBBB2222"
		canaryHeader    = "canary-header-value-CCCC3333"
		canaryBody      = "canary-body-text-DDDD4444"
		canaryQuery     = "canary-query-EEEE5555"
		canaryCookie    = "canary-cookie-FFFF6666"
		canaryUA        = "canary-ua"
	)
	modes := []struct {
		name string
		auth domain.EndpointAuth
		good func(body string) map[string]string
		bad  func(body string) map[string]string
	}{
		{"bearer", domain.EndpointAuth{Mode: domain.AuthBearer},
			func(string) map[string]string { return bearer(canaryValid) },
			func(string) map[string]string { return bearer(canaryPresented) }},
		{"basic", domain.EndpointAuth{Mode: domain.AuthBasic, Username: "canary-user"},
			func(string) map[string]string {
				return map[string]string{"Authorization": "Basic " + b64("canary-user:"+canaryValid)}
			},
			func(string) map[string]string {
				return map[string]string{"Authorization": "Basic " + b64("canary-user:"+canaryPresented)}
			}},
		{"header", domain.EndpointAuth{Mode: domain.AuthHeader, HeaderName: "X-Relay-Key"},
			func(string) map[string]string { return map[string]string{"X-Relay-Key": canaryValid} },
			func(string) map[string]string { return map[string]string{"X-Relay-Key": canaryPresented} }},
		{"hmac", domain.EndpointAuth{Mode: domain.AuthHMAC},
			func(b string) map[string]string {
				return map[string]string{"X-Grafana-Alerting-Signature": hmacHex(canaryValid, "", b)}
			},
			func(b string) map[string]string {
				return map[string]string{"X-Grafana-Alerting-Signature": hmacHex(canaryPresented, "", b)}
			}},
	}
	for _, m := range modes {
		for _, format := range []string{"outcome-accepted", "pipeline-error"} {
			t.Run(m.name+"/"+format, func(t *testing.T) {
				t.Parallel()
				e := newEnv(t,
					withEndpoint(func(ep *domain.Endpoint) { ep.Auth = m.auth }),
					withSecrets(secretRow("s1", "primary", canaryValid, epoch.Add(24*3600*1e9))),
				)
				if format == "pipeline-error" {
					e.pipe.err = errors.New("pipeline exploded")
				}
				body := `{"note":"` + canaryBody + `"}`
				extra := map[string]string{
					"X-Custom": canaryHeader, "Cookie": "s=" + canaryCookie, "User-Agent": canaryUA,
				}
				withQuery := func(h map[string]string) reqSpec {
					return reqSpec{path: hook(epID) + "?token=" + canaryQuery, headers: merge(h, extra), body: body}
				}

				e.do(withQuery(m.good(body)))           // success (or pipeline error)
				e.do(withQuery(m.bad(body)))            // wrong credential
				e.do(withQuery(nil))                    // missing credential
				e.do(reqSpec{path: hook(canaryHeader)}) // 404 with attacker-controlled id
				e.do(reqSpec{method: http.MethodGet})   // 405
				e.do(reqSpec{path: "/webhook/" + canaryQuery + "/" + epID, headers: m.good(body), body: body})
				e.do(reqSpec{headers: merge(m.good(body), map[string]string{"Content-Type": "text/plain"}), body: body}) // 415
				for range 8 {                                                                                            // drive the throttle too
					e.do(reqSpec{headers: m.bad(body), body: body, remote: "203.0.113.77:1"})
				}

				logs := e.logs.String()
				require.NotEmpty(t, logs)
				for _, c := range []string{canaryValid, canaryPresented, canaryHeader, canaryBody, canaryQuery, canaryCookie,
					hmacHex(canaryValid, "", body), hmacHex(canaryPresented, "", body), b64("canary-user:" + canaryValid)} {
					assert.False(t, strings.Contains(logs, c), "log contains %q", c)
				}
				// canary-user is the (non-secret) basic username; it must not be logged either.
				assert.NotContains(t, logs, "canary-user")
				assert.NotContains(t, logs, canaryUA+"x")
				// The loaded secret is handed to the redactor hook, not to a log line.
				assert.Contains(t, e.loaded, canaryValid)
			})
		}
	}
}
