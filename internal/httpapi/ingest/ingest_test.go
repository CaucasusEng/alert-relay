package ingest_test

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/httpapi/ingest"
	"github.com/NoobforAl/alert-relay/internal/pipeline"
	"github.com/NoobforAl/alert-relay/internal/ratelimit"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// TestResponseMatrix is one case per row (plus the sub-causes the
// matrix groups together).
func TestResponseMatrix(t *testing.T) {
	t.Parallel()
	outcome := func(k pipeline.OutcomeKind) func(*env) {
		return func(e *env) { e.pipe.out = pipeline.Outcome{Kind: k, DeliveryIDs: []string{"d1", "d2"}} }
	}
	pipeErr := func(err error) func(*env) {
		return func(e *env) { e.pipe.err = err }
	}

	tests := []struct {
		name       string
		opts       []envOpt
		prep       func(*env)
		req        reqSpec
		wantStatus int
		wantErr    string // "" for success bodies
		wantBody   map[string]any
		wantHeader map[string]string
		wantNoHdr  []string
		pipeCalls  int
	}{
		{
			name: "accepted", req: reqSpec{headers: bearer(secretNew), body: goodBody},
			wantStatus: 202, wantBody: map[string]any{"status": "accepted", "deliveries": float64(2)}, pipeCalls: 1,
		},
		{
			name: "duplicate", prep: outcome(pipeline.OutcomeDuplicate), req: reqSpec{headers: bearer(secretNew), body: goodBody},
			wantStatus: 200, wantBody: map[string]any{"status": "duplicate"}, pipeCalls: 1,
		},
		{
			name: "muted", prep: outcome(pipeline.OutcomeMuted), req: reqSpec{headers: bearer(secretNew), body: goodBody},
			wantStatus: 200, wantBody: map[string]any{"status": "muted"}, pipeCalls: 1,
		},
		{
			name: "suppressed", prep: outcome(pipeline.OutcomeSuppressed), req: reqSpec{headers: bearer(secretNew), body: goodBody},
			wantStatus: 200, wantBody: map[string]any{"status": "suppressed"}, pipeCalls: 1,
		},
		{
			name: "PUT is accepted like POST", req: reqSpec{method: http.MethodPut, headers: bearer(secretNew), body: goodBody},
			wantStatus: 202, wantBody: map[string]any{"status": "accepted"}, pipeCalls: 1,
		},
		{
			name: "404 unknown id", req: reqSpec{path: hook("ffffffffffffffffffffffffffffffff"), headers: bearer(secretNew), body: goodBody},
			wantStatus: 404, wantErr: "not found",
		},
		{
			name: "404 disabled endpoint", opts: []envOpt{withEndpoint(func(e *domain.Endpoint) { e.Enabled = false })},
			req: reqSpec{headers: bearer(secretNew), body: goodBody}, wantStatus: 404, wantErr: "not found",
		},
		{
			name: "404 service mismatch", req: reqSpec{path: "/webhook/whatsapp/" + epID, headers: bearer(secretNew), body: goodBody},
			wantStatus: 404, wantErr: "not found",
		},
		{
			name: "404 provider not registered", opts: []envOpt{withEndpoint(func(e *domain.Endpoint) { e.Service = "slack" })},
			req: reqSpec{path: "/webhook/slack/" + epID, headers: bearer(secretNew), body: goodBody}, wantStatus: 404, wantErr: "not found",
		},
		{
			name: "404 implausible id", req: reqSpec{path: hook("not%20an%20id"), headers: bearer(secretNew), body: goodBody},
			wantStatus: 404, wantErr: "not found",
		},
		{
			name: "405 GET", req: reqSpec{method: http.MethodGet}, wantStatus: 405, wantErr: "method not allowed",
			wantHeader: map[string]string{"Allow": "POST, PUT"},
		},
		{
			name: "405 DELETE", req: reqSpec{method: http.MethodDelete, headers: bearer(secretNew)}, wantStatus: 405, wantErr: "method not allowed",
			wantHeader: map[string]string{"Allow": "POST, PUT"},
		},
		{
			name: "401 missing credentials (bearer)", req: reqSpec{body: goodBody}, wantStatus: 401, wantErr: "unauthorized",
			wantNoHdr: []string{"WWW-Authenticate"},
		},
		{
			name: "401 wrong secret (bearer)", req: reqSpec{headers: bearer("wrong-secret-value"), body: goodBody},
			wantStatus: 401, wantErr: "unauthorized", wantNoHdr: []string{"WWW-Authenticate"},
		},
		{
			name: "401 wrong secret (basic) carries WWW-Authenticate",
			opts: []envOpt{withEndpoint(func(e *domain.Endpoint) {
				e.Auth = domain.EndpointAuth{Mode: domain.AuthBasic, Username: basicUser}
			})},
			req:        reqSpec{headers: map[string]string{"Authorization": "Basic " + b64(basicUser+":nope")}, body: goodBody},
			wantStatus: 401, wantErr: "unauthorized", wantHeader: map[string]string{"WWW-Authenticate": `Basic realm="alert-relay"`},
		},
		{
			name: "401 wrong header secret",
			opts: []envOpt{withEndpoint(func(e *domain.Endpoint) {
				e.Auth = domain.EndpointAuth{Mode: domain.AuthHeader, HeaderName: "X-Relay-Key"}
			})},
			req: reqSpec{headers: map[string]string{"X-Relay-Key": "nope"}, body: goodBody}, wantStatus: 401, wantErr: "unauthorized",
		},
		{
			name:       "401 bad HMAC",
			opts:       []envOpt{withEndpoint(func(e *domain.Endpoint) { e.Auth = domain.EndpointAuth{Mode: domain.AuthHMAC} })},
			req:        reqSpec{headers: map[string]string{"X-Grafana-Alerting-Signature": hmacHex("other-key-0000000", "", goodBody)}, body: goodBody},
			wantStatus: 401, wantErr: "unauthorized", wantNoHdr: []string{"WWW-Authenticate"},
		},
		{
			name: "401 stale HMAC timestamp",
			opts: []envOpt{withEndpoint(func(e *domain.Endpoint) {
				e.Auth = domain.EndpointAuth{Mode: domain.AuthHMAC, TimestampHeader: "X-Ts", ReplayWindow: time.Minute}
			})},
			req: reqSpec{headers: map[string]string{
				"X-Grafana-Alerting-Signature": hmacHex(secretNew, "1699990000", goodBody), "X-Ts": "1699990000",
			}, body: goodBody},
			wantStatus: 401, wantErr: "unauthorized",
		},
		{
			name: "415 content type", req: reqSpec{headers: merge(bearer(secretNew), map[string]string{"Content-Type": "text/plain"}), body: goodBody},
			wantStatus: 415, wantErr: "unsupported media type",
		},
		{
			name: "413 declared length", opts: []envOpt{withConfig(func(c *ingest.Config) { c.MaxBodyBytes = 1024 })},
			req:        reqSpec{headers: bearer(secretNew), body: goodBody, hasLength: true, length: 2048},
			wantStatus: 413, wantErr: "payload too large",
		},
		{
			name: "413 overflow with unknown length", opts: []envOpt{withConfig(func(c *ingest.Config) { c.MaxBodyBytes = 1024 })},
			req:        reqSpec{headers: bearer(secretNew), reader: strings.NewReader(strings.Repeat("x", 4096)), hasLength: true, length: -1},
			wantStatus: 413, wantErr: "payload too large",
		},
		{
			name: "400 invalid json", prep: pipeErr(pipeline.ErrInvalidPayload), req: reqSpec{headers: bearer(secretNew), body: "{nope"},
			wantStatus: 400, wantErr: "invalid request", pipeCalls: 1,
		},
		{
			name: "400 wrapped invalid payload", prep: pipeErr(fmt.Errorf("parse: %w", pipeline.ErrInvalidPayload)), req: reqSpec{headers: bearer(secretNew)},
			wantStatus: 400, wantErr: "invalid request", pipeCalls: 1,
		},
		{
			name: "422 unrecognized", prep: pipeErr(pipeline.ErrUnrecognized), req: reqSpec{headers: bearer(secretNew), body: `{"custom":1}`},
			wantStatus: 422, wantErr: "unprocessable payload", pipeCalls: 1,
		},
		{
			name: "503 backpressure from queue depth",
			prep: func(e *env) { e.queue.depth.Store(5000) },
			req:  reqSpec{headers: bearer(secretNew), body: goodBody}, wantStatus: 503, wantErr: "service unavailable",
			wantHeader: map[string]string{"Retry-After": "30"},
		},
		{
			name: "503 pipeline backpressure with its own retry-after",
			prep: pipeErr(&pipeline.RetryAfterError{Err: pipeline.ErrBackpressure, RetryAfter: 90 * time.Second}),
			req:  reqSpec{headers: bearer(secretNew), body: goodBody}, wantStatus: 503, wantErr: "service unavailable",
			wantHeader: map[string]string{"Retry-After": "90"}, pipeCalls: 1,
		},
		{
			name: "503 transient", prep: pipeErr(pipeline.ErrTransient), req: reqSpec{headers: bearer(secretNew), body: goodBody},
			wantStatus: 503, wantErr: "service unavailable", wantHeader: map[string]string{"Retry-After": "30"}, pipeCalls: 1,
		},
		{
			name: "503 any unexpected error", prep: pipeErr(errors.New("boom: db exploded")), req: reqSpec{headers: bearer(secretNew), body: goodBody},
			wantStatus: 503, wantErr: "service unavailable", wantHeader: map[string]string{"Retry-After": "30"}, pipeCalls: 1,
		},
		{
			name: "503 database unavailable on endpoint lookup",
			prep: func(e *env) { e.eps.err = errors.New("connection refused") },
			req:  reqSpec{headers: bearer(secretNew), body: goodBody}, wantStatus: 503, wantErr: "service unavailable",
			wantHeader: map[string]string{"Retry-After": "30"},
		},
		{
			name: "500 panic", prep: func(e *env) { e.pipe.hook = func() { panic("handler bug") } },
			req: reqSpec{headers: bearer(secretNew), body: goodBody}, wantStatus: 500, wantErr: "internal error", pipeCalls: 1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, tc.opts...)
			if tc.prep != nil {
				tc.prep(e)
			}
			resp := e.do(tc.req)

			require.Equal(t, tc.wantStatus, resp.Code, resp.Body)
			assert.Equal(t, "application/json", resp.Headers.Get("Content-Type"))
			assert.NotEmpty(t, resp.Headers.Get("X-Request-Id"))
			body := resp.json(t)
			if tc.wantErr != "" {
				assert.Equal(t, map[string]any{"error": tc.wantErr}, body, "error bodies are generic and contain nothing else")
			} else {
				assert.Equal(t, resp.Headers.Get("X-Request-Id"), body["request_id"])
				for k, v := range tc.wantBody {
					assert.Equal(t, v, body[k], k)
				}
			}
			for k, v := range tc.wantHeader {
				assert.Equal(t, v, resp.Headers.Get(k), k)
			}
			for _, k := range tc.wantNoHdr {
				assert.Empty(t, resp.Headers.Get(k), k)
			}
			assert.Equal(t, tc.pipeCalls, e.pipe.count(), "pipeline invocations")
			if tc.wantStatus == 202 {
				assert.EqualValues(t, 1, e.queue.wakes.Load(), "claimer woken after acceptance")
			} else {
				assert.Zero(t, e.queue.wakes.Load(), "claimer not woken without an enqueue")
			}
		})
	}
}

func b64(s string) string { return encodeBase64(s) }

func merge(a, b map[string]string) map[string]string {
	out := map[string]string{}
	maps.Copy(out, a)
	maps.Copy(out, b)
	return out
}

// A valid authenticated alert is never rate limited: only real capacity
// (queue backpressure, body size) may refuse it.
func TestValidAlertsAreNeverRateLimited(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for i := range 2000 {
		body := strings.Replace(goodBody, `"receiver":"x"`, fmt.Sprintf(`"receiver":"x%d"`, i), 1)
		resp := e.do(reqSpec{headers: bearer(secretNew), body: body})
		require.Equal(t, 202, resp.Code, "alert %d", i)
	}
	assert.Equal(t, 2000, e.pipe.count())
	_, _, limits := e.metrics.snapshot()
	assert.Empty(t, limits)
}

func TestBackpressure_DepthThreshold(t *testing.T) {
	t.Parallel()
	e := newEnv(t, withConfig(func(c *ingest.Config) { c.MaxQueueDepth = 10; c.RetryAfter = 45 * time.Second }))
	req := reqSpec{headers: bearer(secretNew), body: goodBody}
	e.queue.depth.Store(9)
	assert.Equal(t, 202, e.do(req).Code)
	e.queue.depth.Store(10)
	resp := e.do(req)
	assert.Equal(t, 503, resp.Code)
	assert.Equal(t, "45", resp.Headers.Get("Retry-After"))
	_, _, limits := e.metrics.snapshot()
	assert.Empty(t, limits, "backpressure is not a rate-limit rejection")
}

// bodyProbe records whether the handler read the request body.
type bodyProbe struct {
	r    io.Reader
	read bool
	mu   sync.Mutex
}

func (b *bodyProbe) Read(p []byte) (int, error) {
	b.mu.Lock()
	b.read = true
	b.mu.Unlock()
	return b.r.Read(p)
}

func (b *bodyProbe) wasRead() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.read
}

func TestHeaderAuth_RunsBeforeBodyIsRead(t *testing.T) {
	t.Parallel()
	modes := []struct {
		name    string
		auth    domain.EndpointAuth
		headers map[string]string
	}{
		{"bearer", domain.EndpointAuth{Mode: domain.AuthBearer}, bearer("wrong")},
		{"basic", domain.EndpointAuth{Mode: domain.AuthBasic, Username: basicUser}, map[string]string{"Authorization": "Basic " + b64(basicUser+":wrong")}},
		{"header", domain.EndpointAuth{Mode: domain.AuthHeader, HeaderName: "X-Relay-Key"}, map[string]string{"X-Relay-Key": "wrong"}},
		{"bearer missing", domain.EndpointAuth{Mode: domain.AuthBearer}, nil},
	}
	for _, m := range modes {
		t.Run(m.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, withEndpoint(func(ep *domain.Endpoint) { ep.Auth = m.auth }))
			probe := &bodyProbe{r: strings.NewReader(goodBody)}
			resp := e.do(reqSpec{headers: m.headers, reader: probe})
			assert.Equal(t, 401, resp.Code)
			assert.False(t, probe.wasRead(), "an unauthenticated caller's body must not be read")
		})
	}

	t.Run("hmac reads the body before verifying", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, withEndpoint(func(ep *domain.Endpoint) { ep.Auth = domain.EndpointAuth{Mode: domain.AuthHMAC} }))
		probe := &bodyProbe{r: strings.NewReader(goodBody)}
		resp := e.do(reqSpec{headers: map[string]string{"X-Grafana-Alerting-Signature": hmacHex(secretNew, "", goodBody)}, reader: probe})
		assert.Equal(t, 202, resp.Code)
		assert.True(t, probe.wasRead())
	})

	t.Run("authenticated caller's body is read", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		probe := &bodyProbe{r: strings.NewReader(goodBody)}
		assert.Equal(t, 202, e.do(reqSpec{headers: bearer(secretNew), reader: probe}).Code)
		assert.True(t, probe.wasRead())
	})
}

func TestIdentical404ForTheFourCauses(t *testing.T) {
	t.Parallel()
	type cause struct {
		name string
		opts []envOpt
		path string
	}
	causes := []cause{
		{"unknown id", nil, hook("00000000000000000000000000000000")},
		{"disabled", []envOpt{withEndpoint(func(e *domain.Endpoint) { e.Enabled = false })}, hook(epID)},
		{"service mismatch", nil, "/webhook/whatsapp/" + epID},
		{"provider not registered", []envOpt{withEndpoint(func(e *domain.Endpoint) { e.Service = "slack" })}, "/webhook/slack/" + epID},
	}
	var bodies, ctypes, lens []string
	for _, c := range causes {
		e := newEnv(t, c.opts...)
		resp := e.do(reqSpec{path: c.path, headers: bearer(secretNew), body: goodBody})
		require.Equal(t, 404, resp.Code, c.name)
		bodies = append(bodies, resp.Body)
		ctypes = append(ctypes, resp.Headers.Get("Content-Type"))
		lens = append(lens, fmt.Sprint(len(resp.Headers)))
		assert.Empty(t, resp.Headers.Get("WWW-Authenticate"), c.name)
		assert.Equal(t, 0, e.pipe.count())
	}
	for i := 1; i < len(bodies); i++ {
		assert.Equal(t, bodies[0], bodies[i], "404 body must be byte-identical (%s)", causes[i].name)
		assert.Equal(t, ctypes[0], ctypes[i])
		assert.Equal(t, lens[0], lens[i], "same set of response headers")
	}
	assert.JSONEq(t, `{"error":"not found"}`, bodies[0])
}

func TestHMAC_OverHTTP(t *testing.T) {
	t.Parallel()
	hm := func(a domain.EndpointAuth) envOpt {
		return withEndpoint(func(e *domain.Endpoint) { e.Auth = a })
	}
	ts := func(e *env, delta time.Duration) string { return fmt.Sprint(e.clock.Now().Add(delta).Unix()) }

	t.Run("without timestamp", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, hm(domain.EndpointAuth{Mode: domain.AuthHMAC}))
		resp := e.do(reqSpec{headers: map[string]string{"X-Grafana-Alerting-Signature": hmacHex(secretNew, "", goodBody)}, body: goodBody})
		assert.Equal(t, 202, resp.Code)
		// Tampered body.
		resp = e.do(reqSpec{headers: map[string]string{"X-Grafana-Alerting-Signature": hmacHex(secretNew, "", goodBody)}, body: goodBody + " "})
		assert.Equal(t, 401, resp.Code)
		// Missing signature.
		assert.Equal(t, 401, e.do(reqSpec{body: goodBody}).Code)
		// A bearer header is not a credential in hmac mode.
		assert.Equal(t, 401, e.do(reqSpec{headers: bearer(secretNew), body: goodBody}).Code)
	})

	t.Run("with timestamp and replay window", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, hm(domain.EndpointAuth{Mode: domain.AuthHMAC, TimestampHeader: "X-Grafana-Alerting-Timestamp", ReplayWindow: time.Minute}))
		send := func(tsv string) int {
			return e.do(reqSpec{headers: map[string]string{
				"X-Grafana-Alerting-Signature": hmacHex(secretNew, tsv, goodBody), "X-Grafana-Alerting-Timestamp": tsv,
			}, body: goodBody}).Code
		}
		assert.Equal(t, 202, send(ts(e, 0)))
		assert.Equal(t, 202, send(ts(e, -59*time.Second)))
		assert.Equal(t, 401, send(ts(e, -2*time.Minute)), "stale")
		assert.Equal(t, 401, send(ts(e, 2*time.Minute)), "from the future")
		// A captured request replayed later falls outside the window.
		captured := ts(e, 0)
		assert.Equal(t, 202, send(captured))
		e.clock.Advance(90 * time.Second)
		assert.Equal(t, 401, send(captured))
		// Timestamp header missing although configured.
		assert.Equal(t, 401, e.do(reqSpec{headers: map[string]string{"X-Grafana-Alerting-Signature": hmacHex(secretNew, "", goodBody)}, body: goodBody}).Code)
	})

	t.Run("endpoint without window uses ingest.replay_window", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t,
			hm(domain.EndpointAuth{Mode: domain.AuthHMAC, TimestampHeader: "X-Ts"}),
			withConfig(func(c *ingest.Config) { c.ReplayWindow = 10 * time.Second }))
		send := func(delta time.Duration) int {
			tsv := ts(e, delta)
			return e.do(reqSpec{headers: map[string]string{"X-Grafana-Alerting-Signature": hmacHex(secretNew, tsv, goodBody), "X-Ts": tsv}, body: goodBody}).Code
		}
		assert.Equal(t, 202, send(-9*time.Second))
		assert.Equal(t, 401, send(-30*time.Second))
	})

	t.Run("renamed signature header", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, hm(domain.EndpointAuth{Mode: domain.AuthHMAC, SignatureHeader: "X-Sig"}))
		assert.Equal(t, 202, e.do(reqSpec{headers: map[string]string{"X-Sig": hmacHex(secretNew, "", goodBody)}, body: goodBody}).Code)
		assert.Equal(t, 401, e.do(reqSpec{headers: map[string]string{"X-Grafana-Alerting-Signature": hmacHex(secretNew, "", goodBody)}, body: goodBody}).Code)
	})
}

func TestSecretRotation_BothSecretsAccepted(t *testing.T) {
	t.Parallel()
	expires := epoch.Add(10 * time.Minute)
	rows := withSecrets(
		secretRow("s-new", "primary", secretNew, time.Time{}),
		secretRow("s-old", "previous", secretOld, expires),
	)

	t.Run("bearer", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, rows)
		assert.Equal(t, 202, e.do(reqSpec{headers: bearer(secretNew), body: goodBody}).Code)
		assert.Equal(t, 202, e.do(reqSpec{headers: bearer(secretOld), body: goodBody}).Code)
		assert.Equal(t, 401, e.do(reqSpec{headers: bearer("third-secret-value"), body: goodBody}).Code)
	})

	t.Run("hmac", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, rows, withEndpoint(func(ep *domain.Endpoint) { ep.Auth = domain.EndpointAuth{Mode: domain.AuthHMAC} }))
		for _, key := range []string{secretNew, secretOld} {
			assert.Equal(t, 202, e.do(reqSpec{headers: map[string]string{"X-Grafana-Alerting-Signature": hmacHex(key, "", goodBody)}, body: goodBody}).Code, key)
		}
	})

	t.Run("previous expires even while the entry is cached", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, rows, withConfig(func(c *ingest.Config) { c.CacheTTL = time.Hour }))
		assert.Equal(t, 202, e.do(reqSpec{headers: bearer(secretOld), body: goodBody}).Code)
		e.clock.Advance(11 * time.Minute)
		assert.Equal(t, 401, e.do(reqSpec{headers: bearer(secretOld), body: goodBody}).Code, "expired previous secret rejected")
		assert.Equal(t, 202, e.do(reqSpec{headers: bearer(secretNew), body: goodBody}).Code)
		assert.EqualValues(t, 1, e.secs.n.Load(), "served from the cache throughout")
	})

	t.Run("finish-rotation + invalidate drops the previous secret immediately", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, rows)
		assert.Equal(t, 202, e.do(reqSpec{headers: bearer(secretOld), body: goodBody}).Code)
		e.secs.set(secretRow("s-new", "primary", secretNew, time.Time{}))
		e.handler.InvalidateEndpoint(epID)
		assert.Equal(t, 401, e.do(reqSpec{headers: bearer(secretOld), body: goodBody}).Code)
		assert.Equal(t, 202, e.do(reqSpec{headers: bearer(secretNew), body: goodBody}).Code)
	})
}

// Once the (endpoint, client) failure budget is spent, a request that presents
// valid credentials is still processed; one that fails gets 429 + Retry-After
// (not 401), is not counted and does not reveal whether the credential was wrong.
func TestPerIPThrottle(t *testing.T) {
	t.Parallel()
	e := newEnv(t) // budget: 5 failures per minute
	bad := reqSpec{headers: bearer("wrong"), body: goodBody, remote: "203.0.113.5:1000"}
	good := reqSpec{headers: bearer(secretNew), body: goodBody, remote: "203.0.113.5:1000"}
	other := reqSpec{headers: bearer(secretNew), body: goodBody, remote: "198.51.100.8:1000"}

	for range 5 {
		require.Equal(t, 401, e.do(bad).Code)
	}
	_, failuresBefore, _ := e.metrics.snapshot()

	// Out of budget: correct credentials are still accepted...
	assert.Equal(t, 202, e.do(good).Code)
	assert.Equal(t, 1, e.pipe.count())
	// ...and a wrong credential is answered 429, generic, without counting.
	resp := e.do(bad)
	assert.Equal(t, 429, resp.Code)
	assert.JSONEq(t, `{"error":"too many requests"}`, resp.Body)
	assert.Equal(t, "30", resp.Headers.Get("Retry-After"))
	assert.Equal(t, 1, e.pipe.count())
	_, failuresAfter, limits := e.metrics.snapshot()
	assert.Equal(t, failuresBefore, failuresAfter, "a throttled failure is not counted again")
	assert.Contains(t, limits, "auth_failures")

	// Another client is unaffected, and so is the endpoint.
	assert.Equal(t, 202, e.do(other).Code)

	// The budget recovers: 5/min => one token every 12 s.
	e.clock.Advance(13 * time.Second)
	assert.Equal(t, 401, e.do(bad).Code)
}

// Requests rejected before authentication succeeded (wrong method, content
// type, size, unreadable body) draw on the same failure budget, and for HMAC
// endpoints so do those that happen after the body was read.
func TestPreAuthRejectionsCountAndThrottle(t *testing.T) {
	t.Parallel()
	hmacSig := map[string]string{"X-Grafana-Alerting-Signature": hmacHex(secretNew, "", goodBody)}
	cases := []struct {
		name string
		opts []envOpt
		req  reqSpec
		want int
	}{
		{"405", nil, reqSpec{method: http.MethodGet, headers: bearer("wrong")}, 405},
		{"415 on an hmac endpoint", []envOpt{withEndpoint(func(ep *domain.Endpoint) { ep.Auth = domain.EndpointAuth{Mode: domain.AuthHMAC} })},
			reqSpec{headers: merge(map[string]string{"Content-Type": "text/plain"}, hmacSig), body: goodBody}, 415},
		{"413 on an hmac endpoint", []envOpt{
			withEndpoint(func(ep *domain.Endpoint) { ep.Auth = domain.EndpointAuth{Mode: domain.AuthHMAC} }),
			withConfig(func(c *ingest.Config) { c.MaxBodyBytes = 16 })},
			reqSpec{headers: hmacSig, body: goodBody}, 413},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, tc.opts...)
			tc.req.remote = "203.0.113.9:1"
			for range 5 {
				require.Equal(t, tc.want, e.do(tc.req).Code)
			}
			resp := e.do(tc.req)
			assert.Equal(t, 429, resp.Code, "the sixth is throttled")
			assert.NotEmpty(t, resp.Headers.Get("Retry-After"))
		})
	}

	t.Run("a valid request is not affected by pre-auth noise", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		for range 20 {
			e.do(reqSpec{method: http.MethodGet, remote: "203.0.113.9:1"})
		}
		assert.Equal(t, 202, e.do(reqSpec{headers: bearer(secretNew), body: goodBody, remote: "203.0.113.9:1"}).Code)
	})
}

// Authenticated requests whose payload is invalid draw on a separate budget;
// valid requests of the same client are never refused.
func TestInvalidPayloadBudget(t *testing.T) {
	t.Parallel()
	e := newEnv(t, withConfig(func(c *ingest.Config) {
		c.InvalidThrottle = ratelimit.NewFailureThrottle(4, c.Now)
	}))
	e.pipe.err = pipeline.ErrInvalidPayload
	req := reqSpec{headers: bearer(secretNew), body: "{", remote: "203.0.113.7:1"}
	for range 4 {
		require.Equal(t, 400, e.do(req).Code)
	}
	resp := e.do(req)
	assert.Equal(t, 429, resp.Code)
	assert.NotEmpty(t, resp.Headers.Get("Retry-After"))
	_, failures, limits := e.metrics.snapshot()
	assert.Contains(t, limits, "invalid_payload")
	assert.Empty(t, failures, "authenticated: nothing counts as an authentication failure")

	// 422 draws on the same budget.
	e.pipe.err = pipeline.ErrUnrecognized
	assert.Equal(t, 429, e.do(req).Code)

	// A valid alert from the same client still goes through, and so does a
	// wrong credential (its own budget is untouched).
	e.pipe.err = nil
	assert.Equal(t, 202, e.do(reqSpec{headers: bearer(secretNew), body: goodBody, remote: "203.0.113.7:1"}).Code)
	assert.Equal(t, 401, e.do(reqSpec{headers: bearer("wrong"), body: goodBody, remote: "203.0.113.7:1"}).Code)
	// Another client has its own budget.
	e.pipe.err = pipeline.ErrInvalidPayload
	assert.Equal(t, 400, e.do(reqSpec{headers: bearer(secretNew), body: "{", remote: "198.51.100.1:1"}).Code)
}

// Header-authenticated requests are authenticated before the content-type and
// size checks, so those rejections use the invalid-payload budget.
func TestAuthenticatedFormatErrorsUseInvalidBudget(t *testing.T) {
	t.Parallel()
	e := newEnv(t, withConfig(func(c *ingest.Config) {
		c.InvalidThrottle = ratelimit.NewFailureThrottle(2, c.Now)
	}))
	req := reqSpec{headers: merge(bearer(secretNew), map[string]string{"Content-Type": "text/plain"}), body: goodBody, remote: "203.0.113.7:1"}
	assert.Equal(t, 415, e.do(req).Code)
	assert.Equal(t, 415, e.do(req).Code)
	assert.Equal(t, 429, e.do(req).Code)
	assert.Equal(t, 202, e.do(reqSpec{headers: bearer(secretNew), body: goodBody, remote: "203.0.113.7:1"}).Code)
}

// A client over its failure budget can still authenticate with HMAC.
func TestThrottledClientCanStillUseHMAC(t *testing.T) {
	t.Parallel()
	e := newEnv(t, withEndpoint(func(ep *domain.Endpoint) {
		ep.Auth = domain.EndpointAuth{Mode: domain.AuthHMAC, TimestampHeader: "X-Ts"}
	}))
	ts := fmt.Sprint(e.clock.Now().Unix())
	good := reqSpec{headers: map[string]string{"X-Grafana-Alerting-Signature": hmacHex(secretNew, ts, goodBody), "X-Ts": ts}, body: goodBody, remote: "203.0.113.5:1"}
	bad := reqSpec{headers: map[string]string{"X-Grafana-Alerting-Signature": hmacHex("wrong-key-0000000", ts, goodBody), "X-Ts": ts}, body: goodBody, remote: "203.0.113.5:1"}
	for range 5 {
		require.Equal(t, 401, e.do(bad).Code)
	}
	assert.Equal(t, 429, e.do(bad).Code)
	assert.Equal(t, 202, e.do(good).Code)
}

func TestPerIPThrottle_SuccessfulRequestsDoNotConsumeBudget(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	good := reqSpec{headers: bearer(secretNew), body: goodBody, remote: "203.0.113.5:1"}
	for range 50 {
		require.Equal(t, 202, e.do(good).Code)
	}
}

func TestPerIPThrottle_404sDoNotConsumeBudget(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for range 50 {
		require.Equal(t, 404, e.do(reqSpec{path: hook("ffffffffffffffffffffffffffffffff"), remote: "203.0.113.5:1"}).Code)
	}
	assert.Equal(t, 202, e.do(reqSpec{headers: bearer(secretNew), body: goodBody, remote: "203.0.113.5:1"}).Code)
}

func TestPipelineRequest_FieldsAndSanitizedHeaders(t *testing.T) {
	t.Parallel()
	e := newEnv(t,
		withEndpoint(func(ep *domain.Endpoint) {
			ep.Auth = domain.EndpointAuth{Mode: domain.AuthHeader, HeaderName: "X-Relay-Key"}
		}),
	)
	resp := e.do(reqSpec{
		method: http.MethodPut,
		headers: map[string]string{
			"X-Relay-Key": secretNew, "Authorization": "Bearer other-credential-value", "Cookie": "s=1",
			"User-Agent": "Grafana/12", "X-Grafana-Alerting-Signature": "abc", "Proxy-Authorization": "Basic zzz",
		},
		body: goodBody, remote: "203.0.113.5:4242",
	})
	require.Equal(t, 202, resp.Code)
	got := e.pipe.last()
	assert.Equal(t, resp.Headers.Get("X-Request-Id"), got.RequestID)
	assert.Equal(t, epID, got.Endpoint.ID)
	assert.Equal(t, []byte(goodBody), got.Body, "exact raw bytes")
	assert.Equal(t, "203.0.113.5", got.RemoteIP)
	assert.Equal(t, http.MethodPut, got.Method)
	assert.Equal(t, epoch, got.ReceivedAt)
	assert.False(t, got.Test)
	for _, h := range []string{"X-Relay-Key", "Authorization", "Cookie", "Proxy-Authorization"} {
		assert.Empty(t, got.Header.Get(h), "%s must not reach the pipeline", h)
	}
	assert.Equal(t, "Grafana/12", got.Header.Get("User-Agent"))
	assert.Equal(t, "abc", got.Header.Get("X-Grafana-Alerting-Signature"), "kept: source detection scores on its presence")
}

func TestMetrics_StatusLabels(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.do(reqSpec{headers: bearer(secretNew), body: goodBody})
	e.do(reqSpec{headers: bearer("wrong"), body: goodBody})
	e.do(reqSpec{path: "/webhook/anything-goes/ffffffffffffffffffffffffffffffff"})
	e.do(reqSpec{method: http.MethodGet})
	requests, failures, _ := e.metrics.snapshot()
	assert.Equal(t, []string{
		"telegram/alertmanager/202",
		"telegram/alertmanager/401",
		"unknown/unknown/404",
		"telegram/alertmanager/405",
	}, requests, "service label comes from the endpoint, never from the URL")
	assert.Equal(t, []string{"telegram/invalid"}, failures)
}

func TestEndpointCache(t *testing.T) {
	t.Parallel()

	t.Run("hit within TTL, reload after", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		req := reqSpec{headers: bearer(secretNew), body: goodBody}
		for range 5 {
			require.Equal(t, 202, e.do(req).Code)
		}
		assert.EqualValues(t, 1, e.eps.gets.Load())
		e.clock.Advance(16 * time.Second)
		require.Equal(t, 202, e.do(req).Code)
		assert.EqualValues(t, 2, e.eps.gets.Load())
	})

	t.Run("edits are visible after TTL; invalidate is immediate", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		req := reqSpec{headers: bearer(secretNew), body: goodBody}
		require.Equal(t, 202, e.do(req).Code)
		ep := defaultEndpoint()
		ep.Enabled = false
		e.eps.put(ep)
		assert.Equal(t, 202, e.do(req).Code, "stale within TTL")
		e.handler.InvalidateEndpoint(epID)
		assert.Equal(t, 404, e.do(req).Code)

		ep.Enabled = true
		e.eps.put(ep)
		assert.Equal(t, 404, e.do(req).Code, "negative/disabled entry cached")
		e.handler.InvalidateAll()
		assert.Equal(t, 202, e.do(req).Code)
	})

	t.Run("unknown ids are cached negatively", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		for range 10 {
			require.Equal(t, 404, e.do(reqSpec{path: hook("ffffffffffffffffffffffffffffffff")}).Code)
		}
		assert.EqualValues(t, 1, e.eps.gets.Load())
	})

	t.Run("TTL 0 disables the cache", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, withConfig(func(c *ingest.Config) { c.CacheTTL = 0 }))
		req := reqSpec{headers: bearer(secretNew), body: goodBody}
		for range 3 {
			require.Equal(t, 202, e.do(req).Code)
		}
		assert.EqualValues(t, 3, e.eps.gets.Load())
	})

	t.Run("errors are not cached", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.eps.err = errors.New("db down")
		req := reqSpec{headers: bearer(secretNew), body: goodBody}
		require.Equal(t, 503, e.do(req).Code)
		e.eps.mu.Lock()
		e.eps.err = nil
		e.eps.mu.Unlock()
		require.Equal(t, 202, e.do(req).Code)
	})

	t.Run("secret decryption failure is a 503, not a 401", func(t *testing.T) {
		t.Parallel()
		bad := secretRow("s1", "primary", secretNew, time.Time{})
		bad.Enc.KeyID = "retired-key"
		e := newEnv(t, withSecrets(bad))
		resp := e.do(reqSpec{headers: bearer(secretNew), body: goodBody})
		assert.Equal(t, 503, resp.Code)
		assert.Equal(t, "30", resp.Headers.Get("Retry-After"))
	})

	t.Run("loaded secrets are registered with the redactor", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, withSecrets(
			secretRow("s-new", "primary", secretNew, time.Time{}),
			secretRow("s-old", "previous", secretOld, epoch.Add(time.Hour)),
		))
		require.Equal(t, 202, e.do(reqSpec{headers: bearer(secretNew), body: goodBody}).Code)
		assert.ElementsMatch(t, []string{secretNew, secretOld}, e.loaded)
	})

	t.Run("concurrent first requests share one load", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		gate := make(chan struct{})
		e.eps.delay = gate
		const n = 20
		var wg sync.WaitGroup
		codes := make([]int, n)
		for i := range n {
			wg.Go(func() {
				codes[i] = e.do(reqSpec{headers: bearer(secretNew), body: goodBody}).Code
			})
		}
		// Late arrivals hit the cache after the gate opens: one load either way.
		for e.eps.gets.Load() == 0 {
			runtime.Gosched()
		}
		close(gate)
		wg.Wait()
		for _, c := range codes {
			assert.Equal(t, 202, c)
		}
		assert.EqualValues(t, 1, e.eps.gets.Load())
	})
}

func TestStoreNotFoundIsWrappedSafely(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.eps.err = fmt.Errorf("wrapped: %w", store.ErrNotFound)
	assert.Equal(t, 404, e.do(reqSpec{headers: bearer(secretNew), body: goodBody}).Code)
}

func TestRequireContentTypeCanBeDisabled(t *testing.T) {
	t.Parallel()
	e := newEnv(t, withConfig(func(c *ingest.Config) { c.RequireContentType = false }))
	resp := e.do(reqSpec{headers: merge(bearer(secretNew), map[string]string{"Content-Type": "text/plain"}), body: goodBody})
	assert.Equal(t, 202, resp.Code)
}

func TestContentTypeCharsetAccepted(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	resp := e.do(reqSpec{headers: merge(bearer(secretNew), map[string]string{"Content-Type": "application/json; charset=utf-8"}), body: goodBody})
	assert.Equal(t, 202, resp.Code)
}

func TestBodyLimitBoundary(t *testing.T) {
	t.Parallel()
	e := newEnv(t, withConfig(func(c *ingest.Config) { c.MaxBodyBytes = 64 }))
	exact := strings.Repeat("a", 64)
	assert.Equal(t, 202, e.do(reqSpec{headers: bearer(secretNew), body: exact}).Code)
	assert.Equal(t, 413, e.do(reqSpec{headers: bearer(secretNew), body: exact + "a"}).Code)
}

func TestNewValidatesRequiredFields(t *testing.T) {
	t.Parallel()
	_, err := ingest.New(ingest.Config{})
	require.Error(t, err)
}
