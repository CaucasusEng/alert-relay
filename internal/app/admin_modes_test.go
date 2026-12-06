package app

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// freeAddr returns a loopback address with a port that was free a moment ago.
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())
	return addr
}

// adminClient is a cookie-keeping client for one admin listener.
type adminClient struct {
	t      *testing.T
	base   string
	client *http.Client
	csrf   string
}

func newAdminClient(t *testing.T, base string) *adminClient {
	t.Helper()
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	return &adminClient{t: t, base: base, client: &http.Client{
		Jar: jar, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *adminClient) do(method, path, origin, body string) (*http.Response, string) {
	c.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, c.base+path, strings.NewReader(body))
	require.NoError(c.t, err)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if c.csrf != "" {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	resp, err := c.client.Do(req)
	require.NoError(c.t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func status(t *testing.T, base, path string) int {
	t.Helper()
	code, _ := get(t, base+path)
	return code
}

// adminOnlyPaths are routes that must exist only where the admin is served.
var adminOnlyPaths = []string{"/", "/login", "/endpoints", "/deliveries", "/whatsapp", "/settings", "/help",
	"/api/v1/meta", "/api/v1/auth/session", "/api/v1/endpoints", "/api/v1/whatsapp/status"}

// Separate mode: the public listener serves the webhook and the probes only; the
// admin pages, API, assets and login live on the admin listener, whose CSRF
// origin check accepts the admin address and refuses the public one.
func TestAdminModes_SeparateListener(t *testing.T) {
	t.Parallel()
	stub := newTelegramStub(t)
	cfg := sliceConfig(t, stub)
	res := seedEndpoint(t, cfg)
	cfg.Admin.CookieSecure = false
	cfg.Server.Listen = freeAddr(t)
	cfg.Admin.Listen = freeAddr(t)
	cfg.Server.PublicURL = "http://" + cfg.Server.Listen
	cfg.Admin.PublicURL = "http://" + cfg.Admin.Listen
	require.NoError(t, cfg.Validate())

	var logs syncBuf
	r, err := NewRunner(cfg, WithLogWriters(&logs, &logs))
	require.NoError(t, err)
	stop := startRunner(t, r)
	pub, adm := "http://"+cfg.Server.Listen, "http://"+cfg.Admin.Listen
	assert.Equal(t, []string{cfg.Server.Listen, cfg.Admin.Listen}, r.Addrs(), "both listeners are listed")
	assert.Equal(t, cfg.Admin.Listen, r.AdminAddr())
	assert.Contains(t, logs.String(), "admin: listening on "+cfg.Admin.Listen+", open "+adm)

	// The public listener: webhook and probes work.
	resp, _ := post(t, pub+res.Path, res.Secret, fixture(t, "v4_firing.json"))
	require.Equal(t, http.StatusAccepted, resp.StatusCode)
	waitCalls(t, stub, 1)
	assert.Equal(t, 200, status(t, pub, "/healthz"))
	assert.Equal(t, 200, status(t, pub, "/readyz"))

	// Nothing of the admin is reachable there, not even the login page or an asset.
	for _, p := range adminOnlyPaths {
		assert.Equal(t, http.StatusNotFound, status(t, pub, p), "public listener: %s", p)
	}
	assert.Equal(t, http.StatusNotFound, status(t, pub, "/static/core.js"))

	// The admin listener serves the pages and assets, and only those.
	admin := newAdminClient(t, adm)
	resp, page := admin.do(http.MethodGet, "/login", "", "")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	css := regexp.MustCompile(`href="(/static/[^"]+\.css)"`).FindStringSubmatch(page)
	require.Len(t, css, 2, "the login page links its stylesheet")
	assert.Equal(t, 200, status(t, adm, css[1]), "assets are served on the admin listener")
	assert.Equal(t, http.StatusNotFound, status(t, pub, css[1]), "and not on the public one")
	assert.Equal(t, http.StatusNotFound, status(t, adm, res.Path), "no webhook on the admin listener")
	assert.Equal(t, http.StatusNotFound, status(t, adm, "/healthz"), "no probes on the admin listener")
	resp, _ = admin.do(http.MethodGet, "/", "", "")
	assert.Equal(t, http.StatusSeeOther, resp.StatusCode, "the home page is guarded")

	// Login works there. A login that carries the public origin is refused.
	login := `{"username":"admin","password":"dev-password"}`
	resp, _ = admin.do(http.MethodPost, "/api/v1/auth/login", pub, login)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode, "the public origin is not the admin origin")
	resp, body := admin.do(http.MethodPost, "/api/v1/auth/login", adm, login)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var lr struct {
		CSRF string `json:"csrf_token"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &lr))
	require.NotEmpty(t, lr.CSRF)
	admin.csrf = lr.CSRF
	resp, _ = admin.do(http.MethodGet, "/api/v1/auth/session", "", "")
	assert.Equal(t, http.StatusOK, resp.StatusCode, "the session cookie works on the admin listener")
	resp, page = admin.do(http.MethodGet, "/", "", "")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, page, `data-page="dashboard"`)
	resp, _ = admin.do(http.MethodGet, "/whatsapp", "", "")
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	// A state-changing request with the right token but the PUBLIC origin is rejected; with the admin origin it passes.
	resp, _ = admin.do(http.MethodPost, "/api/v1/auth/logout", pub, "")
	assert.Equal(t, http.StatusForbidden, resp.StatusCode, "CSRF origin check uses the admin address")
	resp, _ = admin.do(http.MethodPost, "/api/v1/auth/logout", adm, "")
	assert.Less(t, resp.StatusCode, 300)

	// The webhook address the admin shows is the public one.
	admin = newAdminClient(t, adm)
	resp, body = admin.do(http.MethodPost, "/api/v1/auth/login", adm, login)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.NoError(t, json.Unmarshal([]byte(body), &lr))
	admin.csrf = lr.CSRF
	_, body = admin.do(http.MethodGet, "/api/v1/endpoints/"+res.EndpointID+"/setup", "", "")
	assert.Contains(t, body, pub+"/webhook/", "webhook URLs use server.public_url")
	assert.NotContains(t, body, adm, "never the admin address")

	// Shutdown closes both listeners.
	require.NoError(t, stop())
	for _, addr := range []string{cfg.Server.Listen, cfg.Admin.Listen} {
		c, err := (&net.Dialer{Timeout: time.Second}).DialContext(context.Background(), "tcp", addr)
		if err == nil {
			_ = c.Close()
		}
		assert.Error(t, err, "%s is closed after shutdown", addr)
	}
}

// With the derived admin address (admin.public_url empty) the localhost spelling
// of the admin port is accepted, as is 127.0.0.1; the webhook URL base is derived
// from server.listen when server.public_url is empty.
func TestAdminModes_SeparateDerivedURL(t *testing.T) {
	t.Parallel()
	cfg := sliceConfig(t, newTelegramStub(t))
	cfg.Admin.CookieSecure = false
	cfg.Server.Listen = freeAddr(t)
	cfg.Admin.Listen = freeAddr(t)
	require.NoError(t, cfg.Validate())
	var logs syncBuf
	r, err := NewRunner(cfg, WithLogWriters(&logs, &logs))
	require.NoError(t, err)
	stop := startRunner(t, r)
	_, port, _ := net.SplitHostPort(cfg.Admin.Listen)
	assert.Contains(t, logs.String(), "open http://localhost:"+port)

	admin := newAdminClient(t, "http://"+cfg.Admin.Listen)
	login := `{"username":"admin","password":"dev-password"}`
	for _, origin := range []string{"http://localhost:" + port, "http://127.0.0.1:" + port} {
		resp, _ := admin.do(http.MethodPost, "/api/v1/auth/login", origin, login)
		assert.Equal(t, http.StatusOK, resp.StatusCode, origin)
	}
	resp, _ := admin.do(http.MethodPost, "/api/v1/auth/login", "https://evil.example.com", login)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	require.NoError(t, stop())
}

// An admin listener that cannot bind stops the start and leaves no listener behind.
func TestAdminModes_AdminListenerBusy(t *testing.T) {
	t.Parallel()
	cfg := sliceConfig(t, newTelegramStub(t))
	cfg.Server.Listen = freeAddr(t)
	busy, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer busy.Close()
	cfg.Admin.Listen = busy.Addr().String()
	r, err := NewRunner(cfg, WithLogWriters(&syncBuf{}, &syncBuf{}))
	require.NoError(t, err)
	err = r.Run(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "admin.listen")
	c, derr := (&net.Dialer{Timeout: time.Second}).DialContext(context.Background(), "tcp", cfg.Server.Listen)
	if derr == nil {
		_ = c.Close()
	}
	assert.Error(t, derr, "the public listener was closed again")
}

// admin.enabled=false: nothing admin-related is registered on any listener, the
// webhook and the metrics keep working, and the log says so.
func TestAdminModes_Disabled(t *testing.T) {
	t.Parallel()
	stub := newTelegramStub(t)
	cfg := sliceConfig(t, stub)
	res := seedEndpoint(t, cfg)
	cfg.Admin.Enabled = false
	cfg.Metrics.Enabled = true
	cfg.Metrics.Listen = "127.0.0.1:0"
	var logs syncBuf
	r, err := NewRunner(cfg, WithLogWriters(&logs, &logs))
	require.NoError(t, err)
	stop := startRunner(t, r)
	require.Len(t, r.Addrs(), 2, "public and metrics listeners only")
	assert.Empty(t, r.AdminAddr())
	assert.Contains(t, logs.String(), "admin: disabled")

	pub, met := "http://"+r.Addrs()[0], "http://"+r.Addrs()[1]
	for _, base := range []string{pub, met} {
		for _, p := range append(adminOnlyPaths, "/static/core.js") {
			assert.Equal(t, http.StatusNotFound, status(t, base, p), "%s%s", base, p)
		}
	}
	resp, _ := post(t, pub+res.Path, res.Secret, fixture(t, "v4_firing.json"))
	require.Equal(t, http.StatusAccepted, resp.StatusCode)
	waitCalls(t, stub, 1)
	assert.Equal(t, 200, status(t, pub, "/readyz"))
	code, body := get(t, met+"/metrics")
	assert.Equal(t, 200, code)
	assert.Contains(t, body, "alertrelay_build_info")
	require.NoError(t, stop())
}

// Shared mode (admin.listen empty) is unchanged: one listener, the admin on it.
func TestAdminModes_Shared(t *testing.T) {
	t.Parallel()
	cfg := sliceConfig(t, newTelegramStub(t))
	cfg.Admin.CookieSecure = false
	var logs syncBuf
	r, err := NewRunner(cfg, WithLogWriters(&logs, &logs))
	require.NoError(t, err)
	stop := startRunner(t, r)
	require.Len(t, r.Addrs(), 1)
	assert.Empty(t, r.AdminAddr())
	assert.Contains(t, logs.String(), "admin: shares the main listener")
	base := "http://" + r.Addrs()[0]
	assert.Equal(t, http.StatusOK, status(t, base, "/login"))
	assert.Equal(t, http.StatusUnauthorized, status(t, base, "/api/v1/meta"))
	assert.Equal(t, 200, status(t, base, "/healthz"))
	require.NoError(t, stop())
}
