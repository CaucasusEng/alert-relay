package middleware_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/httpapi/middleware"
	"github.com/NoobforAl/alert-relay/internal/logging"
)

type lockedBuf struct{ bytes.Buffer }

func newLogger() (*slog.Logger, *lockedBuf) {
	buf := &lockedBuf{}
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})), buf
}

func stack(logger *slog.Logger, h http.Handler) http.Handler {
	return middleware.Recover(logger)(middleware.RequestID(logger)(middleware.AccessLog(logger, nil)(middleware.SecurityHeaders(false)(h))))
}

func decodeLines(t *testing.T, buf *lockedBuf) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &m), line)
		out = append(out, m)
	}
	return out
}

func TestRecover_PanicBecomesGeneric500(t *testing.T) {
	t.Parallel()
	logger, buf := newLogger()
	h := stack(logger, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("canary-panic-value-with-secret")
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/x", nil))

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.JSONEq(t, `{"error":"internal error"}`, rec.Body.String())
	assert.NotEmpty(t, rec.Header().Get("X-Request-Id"))

	logs := buf.String()
	assert.Contains(t, logs, "panic recovered")
	assert.NotContains(t, logs, "canary-panic-value-with-secret", "the panic value must not be logged")
	lines := decodeLines(t, buf)
	var accessStatus any
	for _, l := range lines {
		if l["msg"] == "http request" {
			accessStatus = l["status"]
		}
	}
	assert.EqualValues(t, 500, accessStatus, "access log records the panic as 500")
}

func TestRecover_DoesNotOverwriteStartedResponse(t *testing.T) {
	t.Parallel()
	logger, _ := newLogger()
	h := stack(logger, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, "partial")
		panic("boom")
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	assert.Equal(t, http.StatusAccepted, rec.Code)
	assert.Equal(t, "partial", rec.Body.String())
}

func TestRecover_AbortHandlerPropagates(t *testing.T) {
	t.Parallel()
	logger, _ := newLogger()
	h := middleware.Recover(logger)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	assert.PanicsWithValue(t, http.ErrAbortHandler, func() {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	})
}

func TestRequestID(t *testing.T) {
	t.Parallel()
	logger, buf := newLogger()
	var seenID string
	h := middleware.RequestID(logger)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seenID = logging.RequestID(r.Context())
		logging.FromContext(r.Context()).Info("inside handler")
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Request-Id", "attacker-chosen")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	id := rec.Header().Get("X-Request-Id")
	assert.Equal(t, seenID, id)
	assert.NotEqual(t, "attacker-chosen", id, "client supplied ids are ignored")
	assert.Len(t, id, 36)
	assert.Equal(t, byte('7'), id[14], "UUIDv7")
	lines := decodeLines(t, buf)
	require.Len(t, lines, 1)
	assert.Equal(t, id, lines[0]["request_id"])
}

func TestAccessLog_RedactionSafeFields(t *testing.T) {
	t.Parallel()
	logger, buf := newLogger()
	mux := http.NewServeMux()
	mux.HandleFunc("/webhook/{service}/{endpoint_id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, "ok")
	})
	mux.HandleFunc("GET /api/v1/endpoints/{id}", func(http.ResponseWriter, *http.Request) {})
	h := stack(logger, mux)

	const id = "0123456789abcdef0123456789abcdef"
	req := httptest.NewRequest(http.MethodPost, "/webhook/telegram/"+id+"?token=canary-query-token", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer canary-bearer-secret")
	req.Header.Set("X-Api-Key", "canary-header-secret")
	req.Header.Set("X-Grafana-Alerting-Signature", "canary-signature")
	req.Header.Set("Cookie", "session=canary-cookie")
	req.Header.Set("User-Agent", "Grafana/12")
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "203.0.113.9:4444"
	h.ServeHTTP(httptest.NewRecorder(), req)

	// Garbage endpoint id shapes and an admin route.
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/webhook/telegram/canary-garbage-id", nil))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/endpoints/some-id", nil))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/nope/canary-path", nil))

	logs := buf.String()
	for _, canary := range []string{"canary-query-token", "canary-bearer-secret", "canary-header-secret",
		"canary-signature", "canary-cookie", "canary-garbage-id", "canary-path"} {
		assert.NotContains(t, logs, canary)
	}

	lines := decodeLines(t, buf)
	var access []map[string]any
	for _, l := range lines {
		if l["msg"] == "http request" {
			access = append(access, l)
		}
	}
	require.Len(t, access, 4)

	a := access[0]
	assert.Equal(t, "POST", a["method"])
	assert.Equal(t, "/webhook/{service}/{endpoint_id}", a["route"])
	assert.EqualValues(t, 202, a["status"])
	assert.EqualValues(t, 2, a["bytes"])
	assert.Equal(t, id, a["endpoint_id"])
	assert.Equal(t, "203.0.113.9", a["remote_ip"])
	assert.Equal(t, "Grafana/12", a["user_agent"])
	assert.Equal(t, "application/json", a["content_type"])
	assert.Equal(t, "2", a["content_length"])
	assert.NotEmpty(t, a["request_id"])
	assert.Equal(t, "INFO", a["level"])
	assert.Contains(t, a, "duration_ms")

	assert.NotContains(t, access[1], "endpoint_id", "malformed ids are not logged")
	assert.Equal(t, "/webhook/{service}/{endpoint_id}", access[1]["route"])
	assert.Equal(t, "/api/v1/endpoints/{id}", access[2]["route"], "method prefix of the pattern removed")
	assert.Equal(t, "unmatched", access[3]["route"], "raw path never logged")
	assert.Equal(t, "WARN", access[3]["level"])
}

func TestMaxBody(t *testing.T) {
	t.Parallel()
	read := func(w http.ResponseWriter, r *http.Request) {
		_, err := io.ReadAll(r.Body)
		if err != nil {
			status := http.StatusBadRequest
			if middleware.IsBodyTooLarge(err) {
				status = http.StatusRequestEntityTooLarge
			}
			middleware.WriteError(w, status, "x")
			return
		}
		w.WriteHeader(http.StatusOK)
	}
	h := middleware.MaxBody(10)(http.HandlerFunc(read))

	tests := []struct {
		name string
		req  func() *http.Request
		want int
	}{
		{"under limit", func() *http.Request { return httptest.NewRequest("POST", "/", strings.NewReader("12345")) }, 200},
		{"exactly limit", func() *http.Request { return httptest.NewRequest("POST", "/", strings.NewReader("1234567890")) }, 200},
		{"declared length over limit", func() *http.Request { return httptest.NewRequest("POST", "/", strings.NewReader("12345678901")) }, 413},
		{"unknown length over limit", func() *http.Request {
			r := httptest.NewRequest("POST", "/", io.NopCloser(strings.NewReader("12345678901")))
			r.ContentLength = -1
			return r
		}, 413},
		{"no body", func() *http.Request { return httptest.NewRequest("POST", "/", nil) }, 200},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, tc.req())
			assert.Equal(t, tc.want, rec.Code)
			if tc.want == 413 {
				assert.JSONEq(t, `{"error":"x"}`, strings.ReplaceAll(rec.Body.String(), "payload too large", "x"))
			}
		})
	}
}

func TestRequireJSON(t *testing.T) {
	t.Parallel()
	h := middleware.RequireJSON()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
	tests := []struct {
		name, method, ct, body string
		want                   int
	}{
		{"json", "POST", "application/json", "{}", 200},
		{"json charset", "PUT", "application/json; charset=utf-8", "{}", 200},
		{"json upper-case", "POST", "Application/JSON", "{}", 200},
		{"text", "POST", "text/plain", "{}", 415},
		{"form", "POST", "application/x-www-form-urlencoded", "a=b", 415},
		{"missing", "POST", "", "{}", 415},
		{"malformed", "POST", "application/json; =", "{}", 415},
		{"json-like", "POST", "application/jsonx", "{}", 415},
		{"no body needs no type", "POST", "", "", 200},
		{"get is exempt", "GET", "text/plain", "", 200},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var body io.Reader
			if tc.body != "" {
				body = strings.NewReader(tc.body)
			}
			req := httptest.NewRequest(tc.method, "/", body)
			if tc.ct != "" {
				req.Header.Set("Content-Type", tc.ct)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			assert.Equal(t, tc.want, rec.Code)
			if tc.want == 415 {
				assert.JSONEq(t, `{"error":"unsupported media type"}`, rec.Body.String())
			}
		})
	}
}

func TestSecurityHeaders(t *testing.T) {
	t.Parallel()
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {})
	for _, hsts := range []bool{false, true} {
		rec := httptest.NewRecorder()
		middleware.SecurityHeaders(hsts)(next).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
		h := rec.Header()
		assert.Equal(t, middleware.ContentSecurityPolicy, h.Get("Content-Security-Policy"))
		assert.Contains(t, h.Get("Content-Security-Policy"), "frame-ancestors 'none'")
		assert.Equal(t, "nosniff", h.Get("X-Content-Type-Options"))
		assert.Equal(t, "no-referrer", h.Get("Referrer-Policy"))
		assert.Equal(t, "same-origin", h.Get("Cross-Origin-Opener-Policy"))
		assert.Equal(t, "camera=(), microphone=(), geolocation=()", h.Get("Permissions-Policy"))
		assert.Equal(t, "no-store", h.Get("Cache-Control"))
		assert.Empty(t, h.Get("Access-Control-Allow-Origin"), "no CORS header is ever sent")
		if hsts {
			assert.NotEmpty(t, h.Get("Strict-Transport-Security"))
		} else {
			assert.Empty(t, h.Get("Strict-Transport-Security"))
		}
	}
}

func TestOriginChecker(t *testing.T) {
	t.Parallel()
	oc, err := middleware.NewOriginChecker("https://relay.example.com", []string{"https://admin.example.net:8443", "http://localhost:3000"})
	require.NoError(t, err)

	tests := []struct {
		name    string
		host    string
		headers map[string]string
		want    bool
	}{
		{"origin = public url", "relay.example.com", map[string]string{"Origin": "https://relay.example.com"}, true},
		{"origin default port normalised", "x", map[string]string{"Origin": "https://relay.example.com:443"}, true},
		{"origin case-insensitive", "x", map[string]string{"Origin": "https://RELAY.example.com"}, true},
		{"origin in allowed list", "x", map[string]string{"Origin": "https://admin.example.net:8443"}, true},
		{"origin equals request host but public_url is set", "10.0.0.5:8080", map[string]string{"Origin": "http://10.0.0.5:8080"}, false},
		{"http scheme refused for an https public url", "relay.example.com", map[string]string{"Origin": "http://relay.example.com"}, false},
		{"referer with wrong scheme refused", "relay.example.com", map[string]string{"Referer": "http://relay.example.com/x"}, false},
		{"origin cross-site", "relay.example.com", map[string]string{"Origin": "https://evil.example.org"}, false},
		{"origin right host wrong port", "x", map[string]string{"Origin": "https://admin.example.net:9999"}, false},
		{"origin null", "relay.example.com", map[string]string{"Origin": "null"}, false},
		{"origin wins over fetch metadata", "relay.example.com", map[string]string{"Origin": "https://evil.example.org", "Sec-Fetch-Site": "same-origin"}, false},
		{"origin ftp scheme", "x", map[string]string{"Origin": "ftp://relay.example.com"}, false},
		{"referer host matches", "relay.example.com", map[string]string{"Referer": "https://relay.example.com/admin/endpoints?x=1"}, true},
		{"referer cross-site", "relay.example.com", map[string]string{"Referer": "https://evil.example.org/"}, false},
		{"sec-fetch-site same-origin", "relay.example.com", map[string]string{"Sec-Fetch-Site": "same-origin"}, true},
		{"sec-fetch-site none", "relay.example.com", map[string]string{"Sec-Fetch-Site": "none"}, true},
		{"sec-fetch-site cross-site", "relay.example.com", map[string]string{"Sec-Fetch-Site": "cross-site"}, false},
		{"sec-fetch-site same-site", "relay.example.com", map[string]string{"Sec-Fetch-Site": "same-site"}, false},
		{"no headers at all", "relay.example.com", nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest("POST", "/api/v1/x", nil)
			req.Host = tc.host
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			assert.Equal(t, tc.want, oc.Check(req))
		})
	}
}

func TestOriginChecker_NoPublicURLFallsBackToRequestHost(t *testing.T) {
	t.Parallel()
	oc, err := middleware.NewOriginChecker("", nil)
	require.NoError(t, err)
	req := httptest.NewRequest("POST", "/api/v1/x", nil)
	req.Host = "10.0.0.5:8080"
	req.Header.Set("Origin", "http://10.0.0.5:8080")
	assert.True(t, oc.Check(req), "host-only fallback keeps working without a public url")
	req.Header.Set("Origin", "http://evil.example.org")
	assert.False(t, oc.Check(req))
}

// A loopback public URL also accepts the other loopback spellings (same scheme
// and port), so a developer can open the page as 127.0.0.1 or localhost; nothing
// else about the exact-match rule loosens.
func TestOriginChecker_LoopbackAliases(t *testing.T) {
	t.Parallel()
	oc, err := middleware.NewOriginChecker("http://localhost:8080", nil)
	require.NoError(t, err)
	tests := []struct {
		origin string
		want   bool
	}{
		{"http://localhost:8080", true},
		{"http://127.0.0.1:8080", true},
		{"http://[::1]:8080", true},
		{"http://127.0.0.1:8081", false},  // other port
		{"https://127.0.0.1:8080", false}, // other scheme
		{"http://127.0.0.2:8080", false},  // not one of the three spellings
		{"http://10.0.0.5:8080", false},   // a LAN address is not loopback
		{"http://localhost.evil.test:8080", false},
		{"http://127.0.0.1.evil.test:8080", false},
	}
	for _, tc := range tests {
		req := httptest.NewRequest("POST", "/api/v1/auth/login", nil)
		req.Host = "127.0.0.1:8080"
		req.Header.Set("Origin", tc.origin)
		assert.Equal(t, tc.want, oc.Check(req), tc.origin)
	}

	// A public (non-loopback) URL gets no aliases.
	pub, err := middleware.NewOriginChecker("https://relay.example.com", nil)
	require.NoError(t, err)
	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("Origin", "https://localhost")
	assert.False(t, pub.Check(req))
}

func TestOriginChecker_MiddlewareAndConstructor(t *testing.T) {
	t.Parallel()
	oc, err := middleware.NewOriginChecker("", nil)
	require.NoError(t, err)
	h := oc.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))

	get := httptest.NewRecorder()
	h.ServeHTTP(get, httptest.NewRequest("GET", "/", nil))
	assert.Equal(t, 200, get.Code, "safe methods are not checked")

	bad := httptest.NewRecorder()
	req := httptest.NewRequest("DELETE", "/", nil)
	req.Header.Set("Origin", "https://evil.example.org")
	h.ServeHTTP(bad, req)
	assert.Equal(t, 403, bad.Code)
	assert.JSONEq(t, `{"error":"forbidden"}`, bad.Body.String())

	_, err = middleware.NewOriginChecker("not a url", nil)
	assert.Error(t, err)
	_, err = middleware.NewOriginChecker("", []string{"javascript:alert(1)"})
	assert.Error(t, err)
}

func TestClientIPResolver(t *testing.T) {
	t.Parallel()
	res, err := middleware.NewClientIPResolver([]string{"10.0.0.0/8", "192.168.1.1", "fd00::/8"})
	require.NoError(t, err)
	none, err := middleware.NewClientIPResolver(nil)
	require.NoError(t, err)

	tests := []struct {
		name   string
		res    *middleware.ClientIPResolver
		remote string
		xff    []string
		want   string
	}{
		{"direct peer", res, "203.0.113.7:1234", nil, "203.0.113.7"},
		{"untrusted peer ignores xff", res, "203.0.113.7:1234", []string{"1.1.1.1"}, "203.0.113.7"},
		{"no trusted proxies never reads xff", none, "10.0.0.1:1", []string{"1.1.1.1"}, "10.0.0.1"},
		{"nil resolver", nil, "10.0.0.1:1", []string{"1.1.1.1"}, "10.0.0.1"},
		{"trusted peer, single hop", res, "10.0.0.1:1", []string{"198.51.100.4"}, "198.51.100.4"},
		{"right-most untrusted wins (spoofed prefix ignored)", res, "10.0.0.1:1", []string{"6.6.6.6, 198.51.100.4, 10.0.0.2"}, "198.51.100.4"},
		{"multiple header lines", res, "10.0.0.1:1", []string{"6.6.6.6", "198.51.100.4"}, "198.51.100.4"},
		{"all hops trusted -> left-most", res, "10.0.0.1:1", []string{"10.0.0.3, 192.168.1.1"}, "10.0.0.3"},
		{"garbage entry stops the walk", res, "10.0.0.1:1", []string{"6.6.6.6, not-an-ip, 10.0.0.2"}, "10.0.0.2"},
		{"trusted peer without xff", res, "10.0.0.1:1", nil, "10.0.0.1"},
		{"ipv6 trusted peer", res, "[fd00::1]:99", []string{"2001:db8::5"}, "2001:db8::5"},
		{"v4-mapped normalised", res, "[::ffff:203.0.113.7]:99", nil, "203.0.113.7"},
		{"peer without port", res, "203.0.113.7", nil, "203.0.113.7"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest("POST", "/", nil)
			req.RemoteAddr = tc.remote
			for _, v := range tc.xff {
				req.Header.Add("X-Forwarded-For", v)
			}
			assert.Equal(t, tc.want, tc.res.ClientIP(req))
		})
	}

	_, err = middleware.NewClientIPResolver([]string{"banana"})
	assert.Error(t, err)
}

func TestAccessLog_ProbePathsAreDebug(t *testing.T) {
	t.Parallel()
	tests := []struct {
		path   string
		status int
		want   string
	}{
		{"/healthz", 200, "DEBUG"},
		{"/readyz", 200, "DEBUG"},
		{"/readyz", 503, "WARN"},
		{"/healthz/", 200, "INFO"},
		{"/healthz2", 200, "INFO"},
		{"/api/v1/meta", 200, "INFO"},
		{"/", 200, "INFO"},
	}
	for _, tc := range tests {
		t.Run(tc.path+"/"+strings.TrimSpace(http.StatusText(tc.status)), func(t *testing.T) {
			t.Parallel()
			logger, buf := newLogger()
			h := stack(logger, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(tc.status) }))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
			var access map[string]any
			for _, l := range decodeLines(t, buf) {
				if l["msg"] == "http request" {
					access = l
				}
			}
			require.NotNil(t, access)
			assert.Equal(t, tc.want, access["level"])
			assert.NotEmpty(t, access["request_id"], "request id is still logged")
		})
	}

	t.Run("an info-level logger drops probe lines but keeps the rest", func(t *testing.T) {
		t.Parallel()
		buf := &lockedBuf{}
		logger := slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
		h := stack(logger, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))
		assert.Empty(t, strings.TrimSpace(buf.String()))
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))
		assert.Contains(t, buf.String(), "http request")
	})
}

// TestAccessLog_NeverLogsTheQueryString covers webhook tags: they travel in the
// URL query, which may carry anything the sender was configured with,
// including secret-looking args. The access log writes the route pattern and
// the endpoint id only.
func TestAccessLog_NeverLogsTheQueryString(t *testing.T) {
	t.Parallel()
	logger, buf := newLogger()
	mux := http.NewServeMux()
	mux.HandleFunc("/webhook/{service}/{endpoint_id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	})
	h := stack(logger, mux)

	const id = "0123456789abcdef0123456789abcdef"
	q := "env=canary-tag-env&token=canary-tok&api_key=canary-apikey&password=canary-pw&signature=canary-sig&secret=canary-sec&team=canary-team"
	for _, method := range []string{http.MethodPost, http.MethodGet} {
		req := httptest.NewRequest(method, "/webhook/telegram/"+id+"?"+q, strings.NewReader("{}"))
		req.Header.Set("X-Alert-Relay-Tag-Region", "canary-header-tag")
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	// Unknown route with the same query.
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/other?"+q, nil))

	logs := buf.String()
	require.Contains(t, logs, "http request")
	for _, canary := range []string{"canary-tag-env", "canary-tok", "canary-apikey", "canary-pw", "canary-sig",
		"canary-sec", "canary-team", "canary-header-tag", "env=", "token=", "api_key="} {
		assert.NotContains(t, logs, canary)
	}
}
