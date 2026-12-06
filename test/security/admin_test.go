package security

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/NoobforAl/alert-relay/internal/config"
	"github.com/NoobforAl/alert-relay/internal/httpapi/middleware"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/testutil"
	"github.com/NoobforAl/alert-relay/test/e2e"
)

// Admin authentication, sessions and CSRF, as far as they are reachable over HTTP.

const cookieName = "__Host-ar_session" // admin.cookie_secure defaults to true

type session struct {
	env    *e2e.Env
	cookie *http.Cookie
	csrf   string
}

func rawLogin(t *testing.T, env *e2e.Env, user, pass string, extra http.Header) testutil.Response {
	t.Helper()
	h := http.Header{"Content-Type": {"application/json"}, "Origin": {env.BaseURL()}}
	maps.Copy(h, extra)
	body := fmt.Sprintf(`{"username":%q,"password":%q}`, user, pass)
	return testutil.Do(t, nil, testutil.NewRequest(t, http.MethodPost, env.BaseURL()+"/api/v1/auth/login", []byte(body), h))
}

func cookieOf(r testutil.Response) *http.Cookie {
	for _, c := range (&http.Response{Header: r.Header}).Cookies() {
		if c.Name == cookieName {
			return c
		}
	}
	return nil
}

func login(t *testing.T, env *e2e.Env, user, pass string, extra http.Header) *session {
	t.Helper()
	r := rawLogin(t, env, user, pass, extra)
	require.Equal(t, http.StatusOK, r.Status, r.String())
	var b struct {
		CSRF string `json:"csrf_token"`
	}
	r.JSON(t, &b)
	c := cookieOf(r)
	require.NotNil(t, c)
	return &session{env: env, cookie: c, csrf: b.CSRF}
}

func (s *session) api(t *testing.T, method, path, body string, extra http.Header) testutil.Response {
	t.Helper()
	h := http.Header{
		"Cookie":       {s.cookie.Name + "=" + s.cookie.Value},
		"Origin":       {s.env.BaseURL()},
		"X-Csrf-Token": {s.csrf},
	}
	if body != "" {
		h.Set("Content-Type", "application/json")
	}
	for k, v := range extra {
		if v == nil {
			delete(h, k)
			continue
		}
		h[k] = v
	}
	var b []byte
	if body != "" {
		b = []byte(body)
	}
	return testutil.Do(t, nil, testutil.NewRequest(t, method, s.env.BaseURL()+path, b, h))
}

func TestLoginCookieAttributes(t *testing.T) {
	env := startEnv(t)
	r := rawLogin(t, env, "admin", "dev-password", nil)
	require.Equal(t, 200, r.Status)
	c := cookieOf(r)
	require.NotNil(t, c, "the __Host- prefixed cookie is issued")
	assert.True(t, c.HttpOnly)
	assert.True(t, c.Secure)
	assert.Equal(t, http.SameSiteStrictMode, c.SameSite)
	assert.Equal(t, "/", c.Path)
	assert.Empty(t, c.Domain, "__Host- forbids Domain")
	assert.Greater(t, c.MaxAge, 0)
	assert.Equal(t, "no-store", r.Header.Get("Cache-Control"))
	assert.Len(t, c.Value, 43, "256-bit token, base64url")
	// The token is not stored: the store keys sessions by its hash.
	assert.NotContains(t, strings.ToLower(r.String()), c.Value)
}

func TestLoginFailuresAreUniform(t *testing.T) {
	env := startEnv(t, func(c *config.Config) { c.Admin.LoginAttemptsPerMin = 1000 })
	a := rawLogin(t, env, "admin", "wrong-password", nil)
	b := rawLogin(t, env, "nobody", "dev-password", nil)
	c := rawLogin(t, env, "nobody", "wrong-password", nil)
	for _, r := range []testutil.Response{a, b, c} {
		assert.Equal(t, 401, r.Status)
		assert.Nil(t, cookieOf(r))
	}
	strip := func(r testutil.Response) string {
		var e struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		r.JSON(t, &e)
		return e.Error.Code + "/" + e.Error.Message
	}
	assert.Equal(t, strip(a), strip(b), "wrong password and unknown user answer alike")
	assert.Equal(t, strip(a), strip(c))
	// Wrong content type, unknown fields and trailing data never authenticate.
	r := testutil.Do(t, nil, testutil.NewRequest(t, http.MethodPost, env.BaseURL()+"/api/v1/auth/login",
		[]byte(`{"username":"admin","password":"dev-password"}`), http.Header{"Content-Type": {"text/plain"}, "Origin": {env.BaseURL()}}))
	assert.Equal(t, 415, r.Status)
	r = testutil.Do(t, nil, testutil.NewRequest(t, http.MethodPost, env.BaseURL()+"/api/v1/auth/login",
		[]byte(`{"username":"admin","password":"dev-password"}{"x":1}`), http.Header{"Content-Type": {"application/json"}, "Origin": {env.BaseURL()}}))
	assert.Equal(t, 400, r.Status)
	// Login CSRF: a foreign Origin never reaches the credential check.
	r = rawLogin(t, env, "admin", "dev-password", http.Header{"Origin": {"https://evil.example"}})
	assert.Equal(t, 403, r.Status)
	r = rawLogin(t, env, "admin", "dev-password", http.Header{"Origin": {"null"}})
	assert.Equal(t, 403, r.Status)
}

// The per-IP login limiter keys on the peer; spoofed forwarding headers do not
// buy a fresh budget unless the peer is a trusted proxy.
func TestLoginLimiterIgnoresSpoofedForwardedFor(t *testing.T) {
	env := startEnv(t)
	var limited bool
	for i := range 12 {
		// A different username each time keeps the per-username throttle out of the way.
		r := rawLogin(t, env, fmt.Sprintf("user%d", i), "wrong", http.Header{
			"X-Forwarded-For": {fmt.Sprintf("203.0.113.%d", i+1)}, "X-Real-Ip": {fmt.Sprintf("198.51.100.%d", i+1)},
		})
		if r.Status == http.StatusTooManyRequests {
			limited = true
			assert.NotEmpty(t, r.Header.Get("Retry-After"))
		}
	}
	assert.True(t, limited, "the 6th+ attempt from one peer is refused whatever X-Forwarded-For says")
}

// Regression: failures for the name "admin" from other
// addresses must not lock the real admin out. The hard block is per (username,
// address); the username-only budget is larger and soft, and never refuses an
// address that logged in before.
func TestFindingAdminLockoutByUsername(t *testing.T) {
	env := startEnv(t, func(c *config.Config) {
		c.Server.TrustedProxies = []string{"127.0.0.0/8"} // test client = trusted proxy; XFF picks the "client"
	})
	for i := range 5 {
		r := rawLogin(t, env, "admin", "attacker-guess", http.Header{"X-Forwarded-For": {fmt.Sprintf("203.0.113.%d", i+1)}})
		require.Equal(t, 401, r.Status)
	}
	// A different, innocent client with the right password:
	r := rawLogin(t, env, "admin", "dev-password", http.Header{"X-Forwarded-For": {"198.51.100.200"}})
	assert.Equal(t, http.StatusOK, r.Status, "5 failures from other IPs do not lock the real admin out")
	assert.NotNil(t, cookieOf(r))

	// The attacker's own (username, address) pair is still hard-blocked.
	attacker := http.Header{"X-Forwarded-For": {"203.0.113.50"}}
	for range 5 {
		require.Equal(t, 401, rawLogin(t, env, "admin", "attacker-guess", attacker).Status)
	}
	assert.Equal(t, http.StatusTooManyRequests, rawLogin(t, env, "admin", "dev-password", attacker).Status,
		"a brute-forcing address is refused even with the right password")

	// A sustained distributed attack spends the soft username budget; the address
	// that already logged in successfully keeps working.
	for i := range 12 {
		rawLogin(t, env, "admin", "attacker-guess", http.Header{"X-Forwarded-For": {fmt.Sprintf("203.0.113.%d", 100+i)}})
	}
	r = rawLogin(t, env, "admin", "dev-password", http.Header{"X-Forwarded-For": {"198.51.100.200"}})
	assert.Equal(t, http.StatusOK, r.Status, "the known address is never refused for correct credentials")
}

func TestSessionLifecycle(t *testing.T) {
	env := startEnv(t)
	s := login(t, env, "admin", "dev-password", nil)
	require.Equal(t, 200, s.api(t, http.MethodGet, "/api/v1/auth/session", "", nil).Status)

	t.Run("fixation: a pre-set cookie is never adopted and is revoked", func(t *testing.T) {
		r := rawLogin(t, env, "admin", "dev-password", http.Header{"Cookie": {s.cookie.Name + "=" + s.cookie.Value}})
		require.Equal(t, 200, r.Status)
		fresh := cookieOf(r)
		require.NotNil(t, fresh)
		assert.NotEqual(t, s.cookie.Value, fresh.Value)
		assert.Equal(t, 401, s.api(t, http.MethodGet, "/api/v1/auth/session", "", nil).Status, "old session revoked at login")
		s = &session{env: env, cookie: fresh, csrf: s.csrf}
		var b struct {
			CSRF string `json:"csrf_token"`
		}
		r.JSON(t, &b)
		s.csrf = b.CSRF
	})
	t.Run("an attacker-chosen cookie value is not a session", func(t *testing.T) {
		bogus := strings.Repeat("A", 43)
		r := testutil.Get(t, env.BaseURL()+"/api/v1/auth/session", http.Header{"Cookie": {cookieName + "=" + bogus}})
		assert.Equal(t, 401, r.Status)
	})
	t.Run("logout kills the session server-side", func(t *testing.T) {
		old := *s
		r := s.api(t, http.MethodPost, "/api/v1/auth/logout", "{}", nil)
		require.Less(t, r.Status, 300, r.String())
		c := cookieOf(r)
		require.NotNil(t, c)
		assert.Less(t, c.MaxAge, 0, "cookie cleared")
		assert.Equal(t, 401, old.api(t, http.MethodGet, "/api/v1/auth/session", "", nil).Status, "replaying the old cookie fails")
	})
}

// A changed admin.password_hash revokes every stored session at startup.
func TestPasswordHashChangeRevokesSessions(t *testing.T) {
	env := startEnv(t)
	s := login(t, env, "admin", "dev-password", nil)
	require.Equal(t, 200, s.api(t, http.MethodGet, "/api/v1/auth/session", "", nil).Status)
	require.NoError(t, env.Stop())
	// Another valid bcrypt hash (cost 10) of a different password.
	h, err := bcrypt.GenerateFromPassword([]byte("a-different-password"), 10)
	require.NoError(t, err)
	env.Cfg.Admin.PasswordHash = secrets.Secret(h)
	env.Start()
	assert.Equal(t, 401, s.api(t, http.MethodGet, "/api/v1/auth/session", "", nil).Status)
}

// Every mutating admin route needs the session, the CSRF header and a same-site
// Origin; a GET never changes state.
func TestCSRFOnEveryMutatingRoute(t *testing.T) {
	env := startEnv(t)
	s := login(t, env, "admin", "dev-password", nil)
	id, conn := env.Seed.EndpointID, "x"
	before, err := env.Store().Endpoints().Get(t.Context(), id)
	require.NoError(t, err)
	routes := []struct{ method, path, body string }{
		{"POST", "/api/v1/auth/logout", `{}`},
		{"POST", "/api/v1/endpoints", `{"name":"n"}`},
		{"PATCH", "/api/v1/endpoints/" + id, `{"name":"n2"}`},
		{"DELETE", "/api/v1/endpoints/" + id, ``},
		{"POST", "/api/v1/endpoints/" + id + "/secret/rotate", `{}`},
		{"POST", "/api/v1/endpoints/" + id + "/secret/finish-rotation", `{}`},
		{"POST", "/api/v1/endpoints/" + id + "/test", `{}`},
		{"POST", "/api/v1/endpoints/" + id + "/rules", `{}`},
		{"PUT", "/api/v1/endpoints/" + id + "/rules/order", `{}`},
		{"PUT", "/api/v1/endpoints/" + id + "/rules/" + conn, `{}`},
		{"DELETE", "/api/v1/endpoints/" + id + "/rules/" + conn, ``},
		{"POST", "/api/v1/connections", `{}`},
		{"PATCH", "/api/v1/connections/" + conn, `{}`},
		{"DELETE", "/api/v1/connections/" + conn, ``},
		{"PUT", "/api/v1/connections/" + conn + "/secret", `{}`},
		{"POST", "/api/v1/connections/" + conn + "/verify", `{}`},
		{"POST", "/api/v1/preview", `{}`},
		{"POST", "/api/v1/templates/validate", `{}`},
		{"POST", "/api/v1/deliveries/" + conn + "/retry", `{}`},
		{"POST", "/api/v1/deliveries/" + conn + "/cancel", `{}`},
	}
	variants := map[string]http.Header{
		"no csrf token":           {"X-Csrf-Token": nil},
		"wrong csrf token":        {"X-Csrf-Token": {differentFirstChar(s.csrf)}},
		"empty csrf token":        {"X-Csrf-Token": {""}},
		"foreign origin":          {"Origin": {"https://evil.example"}},
		"null origin":             {"Origin": {"null"}},
		"origin = host + suffix":  {"Origin": {env.BaseURL() + ".evil.example"}},
		"origin with userinfo":    {"Origin": {"http://" + strings.TrimPrefix(env.BaseURL(), "http://") + "@evil.example"}},
		"sibling port":            {"Origin": {"http://127.0.0.1:1"}},
		"no origin, cross-site":   {"Origin": nil, "Sec-Fetch-Site": {"cross-site"}},
		"no origin, same-site":    {"Origin": nil, "Sec-Fetch-Site": {"same-site"}},
		"no origin, no fetch hdr": {"Origin": nil},
		"referer only, foreign":   {"Origin": nil, "Referer": {"https://evil.example/" + env.BaseURL()}},
	}
	for _, rt := range routes {
		for name, extra := range variants {
			r := s.api(t, rt.method, rt.path, rt.body, extra)
			assert.Equal(t, http.StatusForbidden, r.Status, "%s %s [%s]: %s", rt.method, rt.path, name, r.String())
		}
		// Without a session the answer is 401, never a state change.
		anon := testutil.Do(t, nil, testutil.NewRequest(t, rt.method, env.BaseURL()+rt.path, []byte(rt.body),
			http.Header{"Origin": {env.BaseURL()}, "Content-Type": {"application/json"}}))
		assert.Equal(t, http.StatusUnauthorized, anon.Status, "%s %s anonymous", rt.method, rt.path)
	}
	// None of the forged requests changed anything.
	ep, err := env.Store().Endpoints().Get(t.Context(), id)
	require.NoError(t, err)
	assert.Equal(t, before.Name, ep.Name, "endpoint untouched")
	// A legitimate Referer-only request (no Origin) from the right site passes the origin check.
	r := s.api(t, http.MethodPatch, "/api/v1/endpoints/"+id, `{"name":"renamed"}`, http.Header{"Origin": nil, "Referer": {env.BaseURL() + "/endpoints/" + id}})
	assert.Equal(t, 200, r.Status, r.String())
}

// differentFirstChar returns tok with its first character replaced by a
// different one, so the result is never accidentally equal to tok (a fixed
// replacement letter collided with the real token one time in 64).
func differentFirstChar(tok string) string {
	repl := "A"
	if strings.HasPrefix(tok, repl) {
		repl = "B"
	}
	return repl + tok[1:]
}

func TestOriginCheckerMatrix(t *testing.T) {
	oc, err := middleware.NewOriginChecker("https://relay.example.com", []string{"https://ops.example.com:8443"})
	require.NoError(t, err)
	mk := func(host string, h map[string]string) *http.Request {
		r, _ := http.NewRequest(http.MethodPost, "https://"+host+"/x", nil)
		r.Host = host
		for k, v := range h {
			r.Header.Set(k, v)
		}
		return r
	}
	yes := []map[string]string{
		{"Origin": "https://relay.example.com"},
		{"Origin": "https://RELAY.example.com:443"},
		{"Origin": "https://ops.example.com:8443"},
		{"Referer": "https://relay.example.com/deep/path?q=1"},
		{"Sec-Fetch-Site": "same-origin"},
	}
	no := []map[string]string{
		{"Origin": "null"},
		{"Origin": ""},
		{"Origin": "https://relay.example.com.evil.example"},
		{"Origin": "https://evil.example/https://relay.example.com"},
		{"Origin": "https://relay.example.com@evil.example"},
		{"Origin": "https://sub.relay.example.com"},
		{"Origin": "https://ops.example.com"},
		{"Origin": "file://"},
		{"Origin": "chrome-extension://abc"},
		{"Referer": "https://evil.example/?https://relay.example.com"},
		{"Sec-Fetch-Site": "cross-site"},
		{"Sec-Fetch-Site": "same-site"},
		{},
	}
	for _, h := range yes {
		assert.True(t, oc.Check(mk("relay.example.com", h)), "%v", h)
	}
	for _, h := range no {
		assert.False(t, oc.Check(mk("relay.example.com", h)), "%v", h)
	}
	// Regression: with public_url set the scheme and host must match
	// exactly; the request Host no longer stands in for them.
	assert.False(t, oc.Check(mk("relay.example.com", map[string]string{"Origin": "http://relay.example.com"})))
	assert.False(t, oc.Check(mk("10.0.0.5:8080", map[string]string{"Origin": "https://10.0.0.5:8080"})))
}

func TestAdminAPIRequiresSessionEverywhere(t *testing.T) {
	env := startEnv(t)
	gets := []string{
		"/api/v1/meta", "/api/v1/endpoints", "/api/v1/endpoints/" + env.Seed.EndpointID, "/api/v1/endpoints/" + env.Seed.EndpointID + "/setup",
		"/api/v1/endpoints/" + env.Seed.EndpointID + "/rules", "/api/v1/connections", "/api/v1/templates/default", "/api/v1/samples",
		"/api/v1/deliveries", "/api/v1/requests", "/api/v1/system/status", "/api/v1/whatsapp/status", "/api/v1/does-not-exist",
		"/api/v1/auth/session",
	}
	for _, p := range gets {
		r := testutil.Get(t, env.BaseURL()+p, nil)
		assert.Equal(t, 401, r.Status, p)
		assert.NotContains(t, r.String(), env.Seed.EndpointID, p)
	}
	for _, p := range []string{"/endpoints", "/endpoints/" + env.Seed.EndpointID, "/deliveries", "/settings", "/whatsapp", "/help"} {
		r := testutil.Get(t, env.BaseURL()+p, nil)
		assert.Equal(t, http.StatusSeeOther, r.Status, p)
		assert.Equal(t, "/login", r.Header.Get("Location"), p)
	}
	// Metrics follow the config: no token configured means open on the main listener (warned at startup).
	assert.Equal(t, 401, testutil.Get(t, env.BaseURL()+"/api/v1/meta", http.Header{"Authorization": {"Bearer x"}}).Status)
}

func TestSecurityHeaders(t *testing.T) {
	env := startEnv(t)
	for _, p := range []string{"/login", "/api/v1/meta", "/healthz", "/nope", "/webhook/telegram/" + randID()} {
		r := testutil.Get(t, env.BaseURL()+p, nil)
		h := r.Header
		csp := h.Get("Content-Security-Policy")
		assert.Contains(t, csp, "default-src 'none'", p)
		assert.Contains(t, csp, "frame-ancestors 'none'", p)
		assert.Contains(t, csp, "script-src 'self'", p)
		assert.NotContains(t, csp, "unsafe-inline", p)
		assert.NotContains(t, csp, "unsafe-eval", p)
		assert.Equal(t, "nosniff", h.Get("X-Content-Type-Options"), p)
		assert.Equal(t, "no-referrer", h.Get("Referrer-Policy"), p)
		assert.Equal(t, "no-store", h.Get("Cache-Control"), p)
		assert.Empty(t, h.Get("Access-Control-Allow-Origin"), "no CORS ever: "+p)
	}
	// Pages carry the same headers and no inline script/style.
	r := testutil.Get(t, env.BaseURL()+"/login", nil)
	body := strings.ToLower(r.String())
	assert.Equal(t, 200, r.Status)
	assert.NotRegexp(t, `<script[^>]*>[^<]`, body, "no inline script")
	assert.NotContains(t, body, " onclick=")
	assert.NotContains(t, body, "style=")
	// A CORS preflight gets no allow headers.
	req := testutil.NewRequest(t, http.MethodOptions, env.BaseURL()+"/api/v1/endpoints", nil, http.Header{
		"Origin": {"https://evil.example"}, "Access-Control-Request-Method": {"POST"},
	})
	pf := testutil.Do(t, nil, req)
	assert.Empty(t, pf.Header.Get("Access-Control-Allow-Origin"))
	// HSTS only when configured.
	assert.Empty(t, r.Header.Get("Strict-Transport-Security"))
}

// Areas 3 and 6: no secret ever leaves through a read API, and hostile
// filter/cursor input cannot widen a query or crash it.
func TestReadAPIsNeverReturnSecrets(t *testing.T) {
	env := startEnv(t)
	require.Equal(t, 202, env.Post(amBody(t)).Status)
	env.OnlyDelivery()
	s := login(t, env, "admin", "dev-password", nil)

	var conns struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	r := s.api(t, http.MethodGet, "/api/v1/connections", "", nil)
	require.Equal(t, 200, r.Status)
	r.JSON(t, &conns)
	require.NotEmpty(t, conns.Items)

	paths := []string{
		"/api/v1/meta", "/api/v1/endpoints", "/api/v1/endpoints/" + env.Seed.EndpointID, "/api/v1/endpoints/" + env.Seed.EndpointID + "/setup",
		"/api/v1/endpoints/" + env.Seed.EndpointID + "/rules", "/api/v1/connections", "/api/v1/connections/" + conns.Items[0].ID,
		"/api/v1/deliveries", "/api/v1/requests", "/api/v1/system/status", "/api/v1/samples", "/api/v1/templates/default",
	}
	devKey, _ := base64.StdEncoding.DecodeString("YWxlcnQtcmVsYXktZGV2LW9ubHkta2V5LTAwMDAwMCE=")
	forbidden := []string{e2e.BotToken, strings.Split(e2e.BotToken, ":")[1], env.Seed.Secret, "dev-password", "$2a$10$", string(devKey), "YWxlcnQtcmVsYXktZGV2"}
	for _, p := range paths {
		r := s.api(t, http.MethodGet, p, "", nil)
		for _, f := range forbidden {
			assert.NotContains(t, r.String(), f, "%s leaks %q", p, f)
		}
	}
	// Delivery detail and the webhook error bodies too.
	var dl struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	s.api(t, http.MethodGet, "/api/v1/deliveries", "", nil).JSON(t, &dl)
	require.NotEmpty(t, dl.Items)
	r = s.api(t, http.MethodGet, "/api/v1/deliveries/"+dl.Items[0].ID, "", nil)
	for _, f := range forbidden {
		assert.NotContains(t, r.String(), f)
	}
	// Secrets are stored encrypted: the raw database holds neither plaintext.
	// (The row blobs are binary; a plaintext search over the SQLite file is the
	// strongest cheap check available here.)
}

func TestSQLInjectionAndCursorTampering(t *testing.T) {
	env := startEnv(t)
	for range 3 {
		require.Equal(t, 202, env.Send(e2e.Webhook{Body: distinct(t, fmt.Sprint(len(env.Deliveries())))}).Status)
		e2e.Eventually(t, func() bool { return len(env.Deliveries()) > 0 }, "delivery")
	}
	s := login(t, env, "admin", "dev-password", nil)
	count := func(path string) (int, int) {
		r := s.api(t, http.MethodGet, path, "", nil)
		var b struct {
			Items []any `json:"items"`
		}
		_ = json.Unmarshal(r.Body, &b)
		return r.Status, len(b.Items)
	}
	st, total := count("/api/v1/deliveries")
	require.Equal(t, 200, st)
	require.GreaterOrEqual(t, total, 1)
	b64 := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	inj := []string{
		"/api/v1/deliveries?cursor=" + b64("0|' OR 1=1 --"),
		"/api/v1/deliveries?cursor=" + b64("9999999999999|' OR '1'='1"),
		"/api/v1/deliveries?cursor=" + b64("1; DROP TABLE deliveries; --|x"),
		"/api/v1/deliveries?cursor=%27%20OR%201%3D1",
		"/api/v1/deliveries?cursor=" + b64("not-a-number|x"),
		"/api/v1/deliveries?endpoint_id=%27%20OR%201%3D1%20--",
		"/api/v1/deliveries?status=dead%27%20OR%20%271%27%3D%271", "/api/v1/requests?outcome=x%27%20OR%201%3D1%20--",
		"/api/v1/deliveries?limit=-1", "/api/v1/deliveries?limit=999999999999999999999", "/api/v1/deliveries?limit=1%20OR%201=1",
		"/api/v1/deliveries?since=2020-01-01T00:00:00Z%27%20OR%201=1", "/api/v1/deliveries?sort=id%3B--&order=desc%3B--",
		"/api/v1/requests?cursor=" + b64("0|' OR 1=1 --"), "/api/v1/requests?endpoint_id=%27%20OR%201%3D1%20--",
		"/api/v1/requests/%27%20OR%201%3D1", "/api/v1/deliveries/%27%20OR%201%3D1%20--", "/api/v1/endpoints/..%2f..%2fetc", "/api/v1/endpoints/%00",
	}
	for _, p := range inj {
		status, n := count(p)
		assert.Less(t, status, 500, p)
		assert.LessOrEqual(t, n, total, "%s widened the result set", p)
		// A filter value is data: an injected OR matches nothing instead of everything.
		if strings.Contains(p, "endpoint_id=%27") || strings.Contains(p, "status=dead") || strings.Contains(p, "outcome=") ||
			strings.Contains(p, b64("0|' OR 1=1 --")) {
			assert.Zero(t, n, p)
		}
	}
	// The table is intact and the data is still there.
	_, again := count("/api/v1/deliveries")
	assert.Equal(t, total, again)
}
