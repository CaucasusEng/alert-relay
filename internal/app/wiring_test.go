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
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/httpapi/middleware"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/store/sqlite"
)

// TestWiring_ShutdownOrder drives the real wiring with probe components in
// every phase and checks the order: the admin streams end first, then the HTTP
// server stops accepting, then the queue, janitors, providers and finally the
// store go, and each stage still finds what it needs from the earlier phases.
func TestWiring_ShutdownOrder(t *testing.T) {
	t.Parallel()
	stub := newTelegramStub(t)
	cfg := sliceConfig(t, stub)

	var mu sync.Mutex
	var order []string
	record := func(name string) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, name)
	}
	probe := func(name string, phase Phase, stop func(*Runner)) func(*Runner) {
		return func(r *Runner) {
			r.Register(Component{Name: "probe-" + name, Phase: phase, Stop: func(context.Context) error {
				stop(r)
				record(name)
				return nil
			}})
		}
	}
	regs := []func(*Runner){
		probe("drain", PhaseDrain, func(r *Runner) {
			// The listener still serves, readiness already says draining.
			code, _ := get(t, "http://"+r.Addrs()[0]+"/healthz")
			assert.Equal(t, 200, code, "HTTP must still accept while the streams drain")
			code, body := get(t, "http://"+r.Addrs()[0]+"/readyz")
			assert.Equal(t, 503, code)
			assert.Contains(t, body, "draining")
		}),
		probe("http", PhaseHTTP, func(r *Runner) {
			// Runs after the HTTP component stopped: nothing listens, the queue still runs.
			c, err := (&net.Dialer{Timeout: time.Second}).DialContext(context.Background(), "tcp", r.Addrs()[0])
			if err == nil {
				_ = c.Close()
			}
			assert.Error(t, err, "listener must be closed once the HTTP stage is done")
			assert.True(t, r.Queue().Healthy(), "the queue keeps running until after HTTP")
		}),
		probe("queue", PhaseQueue, func(*Runner) {}),
		probe("pipeline", PhasePipeline, func(r *Runner) {
			assert.NotNil(t, r.Providers(), "providers outlive the pipeline stage")
		}),
		probe("registries", PhaseRegistries, func(r *Runner) {
			assert.NotNil(t, r.Store(), "the store outlives the providers")
		}),
		probe("database", PhaseDatabase, func(r *Runner) {
			assert.NoError(t, r.Store().Ping(context.Background()), "the store is still open at the last stage")
		}),
	}
	opts := []Option{WithLogWriters(&syncBuf{}, &syncBuf{})}
	for _, fn := range regs {
		opts = append(opts, WithRegistrar(fn))
	}
	r, err := NewRunner(cfg, opts...)
	require.NoError(t, err)
	stop := startRunner(t, r)

	start := time.Now()
	require.NoError(t, stop())
	assert.Less(t, time.Since(start), cfg.Server.ShutdownTimeout, "shutdown fits the configured timeout")
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"drain", "http", "queue", "pipeline", "registries", "database"}, order)
}

func TestWiring_MetricsSeparateListenerAndDisabled(t *testing.T) {
	t.Parallel()
	stub := newTelegramStub(t)

	cfg := sliceConfig(t, stub)
	cfg.Metrics.Enabled = true
	cfg.Metrics.Listen = "127.0.0.1:0"
	r, err := NewRunner(cfg, WithLogWriters(&syncBuf{}, &syncBuf{}))
	require.NoError(t, err)
	stop := startRunner(t, r)
	addrs := r.Addrs()
	require.Len(t, addrs, 2, "main and metrics listeners")
	code, _ := get(t, "http://"+addrs[0]+"/metrics")
	assert.Equal(t, 404, code, "the main listener does not serve metrics when metrics.listen is set")
	code, body := get(t, "http://"+addrs[1]+"/metrics")
	assert.Equal(t, 200, code)
	assert.Contains(t, body, "alertrelay_build_info")
	require.NoError(t, stop())

	off := sliceConfig(t, stub)
	r2, err := NewRunner(off, WithLogWriters(&syncBuf{}, &syncBuf{}))
	require.NoError(t, err)
	stop2 := startRunner(t, r2)
	code, _ = get(t, "http://"+r2.Addrs()[0]+"/metrics")
	assert.Equal(t, 404, code, "metrics.enabled=false: no route")
	require.NoError(t, stop2())
}

// An endpoint without a template of its own and with parse_mode MarkdownV2 must
// get the MarkdownV2 built-in, not the HTML one.
func TestWiring_MarkdownV2EndpointGetsMarkdownV2Default(t *testing.T) {
	t.Parallel()
	stub := newTelegramStub(t)
	cfg := sliceConfig(t, stub)
	res := seedEndpoint(t, cfg)

	st, err := sqlite.Open(context.Background(), sqlite.Options{Path: cfg.Database.Path})
	require.NoError(t, err)
	require.NoError(t, st.Endpoints().PatchDestination(context.Background(), res.EndpointID, json.RawMessage(`{"parse_mode":"MarkdownV2"}`)))
	require.NoError(t, st.Close())

	r, err := NewRunner(cfg, WithLogWriters(&syncBuf{}, &syncBuf{}))
	require.NoError(t, err)
	stop := startRunner(t, r)
	base := "http://" + r.Addrs()[0]
	resp, _ := post(t, base+res.Path, res.Secret, fixture(t, "v4_firing.json"))
	require.Equal(t, 202, resp.StatusCode)
	waitCalls(t, stub, 1)
	c := stub.call(0)
	assert.Equal(t, "MarkdownV2", c.body["parse_mode"])
	text, _ := c.body["text"].(string)
	assert.NotContains(t, text, "<b>", "the HTML default must not be used for MarkdownV2")
	assert.True(t, strings.Contains(text, "*"), "MarkdownV2 bold markers expected: %q", text)
	require.NoError(t, stop())
}

func TestWiring_AdminDisabledMountsNothing(t *testing.T) {
	t.Parallel()
	cfg := sliceConfig(t, newTelegramStub(t))
	cfg.Admin.Enabled = false
	r, err := NewRunner(cfg, WithLogWriters(&syncBuf{}, &syncBuf{}))
	require.NoError(t, err)
	stop := startRunner(t, r)
	for _, p := range []string{"/api/v1/endpoints", "/api/v1/auth/session", "/api/v1/whatsapp/status"} {
		code, _ := get(t, "http://"+r.Addrs()[0]+p)
		assert.Equal(t, http.StatusNotFound, code, p)
	}
	require.NoError(t, stop())
}

func TestWiring_AdminEnabledRequiresSession(t *testing.T) {
	t.Parallel()
	cfg := sliceConfig(t, newTelegramStub(t))
	r, err := NewRunner(cfg, WithLogWriters(&syncBuf{}, &syncBuf{}))
	require.NoError(t, err)
	stop := startRunner(t, r)
	for _, p := range []string{"/api/v1/endpoints", "/api/v1/auth/session"} {
		code, _ := get(t, "http://"+r.Addrs()[0]+p)
		assert.Equal(t, http.StatusUnauthorized, code, p)
	}
	require.NoError(t, stop())
}

// secrets rotate moves every value to the new active key; afterwards the old key
// can be dropped from the configuration and the service still authenticates the
// endpoint and sends with the stored bot token.
func TestSecretsStatusAndRotate(t *testing.T) {
	t.Parallel()
	stub := newTelegramStub(t)
	cfg := sliceConfig(t, stub)
	res := seedEndpoint(t, cfg)

	newKey, err := secrets.GenerateKey()
	require.NoError(t, err)
	oldCfg := *cfg
	cfg.Crypto.Keys = map[string]secrets.Secret{"k1": oldCfg.Crypto.Keys["k1"], "k2": secrets.Secret(newKey)}
	cfg.Crypto.ActiveKeyID = "k2"

	var out strings.Builder
	require.NoError(t, SecretsStatus(context.Background(), cfg, &out))
	assert.Contains(t, out.String(), "key k1: 2 values")
	assert.Contains(t, out.String(), "key k2: 0 values (active)")

	out.Reset()
	require.NoError(t, SecretsRotate(context.Background(), cfg, true, &out))
	assert.Contains(t, out.String(), "dry run: 2 values")
	out.Reset()
	require.NoError(t, SecretsStatus(context.Background(), cfg, &out))
	assert.Contains(t, out.String(), "key k1: 2 values", "a dry run changes nothing")

	out.Reset()
	require.NoError(t, SecretsRotate(context.Background(), cfg, false, &out))
	assert.Contains(t, out.String(), "re-encrypted 2 values with key k2")
	out.Reset()
	require.NoError(t, SecretsRotate(context.Background(), cfg, false, &out), "idempotent")
	assert.Contains(t, out.String(), "re-encrypted 0 values")
	out.Reset()
	require.NoError(t, SecretsStatus(context.Background(), cfg, &out))
	assert.Contains(t, out.String(), "key k2: 2 values (active)")
	assert.Contains(t, out.String(), "key k1: 0 values (unused, can be removed)")
	assert.NotContains(t, out.String(), newKey)

	// Drop k1: startup passes the key-id check and the data still works.
	cfg.Crypto.Keys = map[string]secrets.Secret{"k2": secrets.Secret(newKey)}
	r, err := NewRunner(cfg, WithLogWriters(&syncBuf{}, &syncBuf{}))
	require.NoError(t, err)
	stop := startRunner(t, r)
	resp, _ := post(t, "http://"+r.Addrs()[0]+res.Path, res.Secret, fixture(t, "v4_firing.json"))
	require.Equal(t, 202, resp.StatusCode)
	waitCalls(t, stub, 1)
	assert.Equal(t, "/bot"+fakeBotToken+"/sendMessage", stub.call(0).path)
	require.NoError(t, stop())
}

// The web UI is mounted only with the admin API: unauthenticated visitors are
// sent to /login, the login page carries the strict CSP and no inline script,
// and a logged-in session reaches the pages.
func TestWiring_WebUI(t *testing.T) {
	t.Parallel()
	cfg := sliceConfig(t, newTelegramStub(t))
	cfg.Admin.CookieSecure = false
	r, err := NewRunner(cfg, WithLogWriters(&syncBuf{}, &syncBuf{}))
	require.NoError(t, err)
	stop := startRunner(t, r)
	base := "http://" + r.Addrs()[0]

	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	client := &http.Client{
		Jar:           jar,
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	do := func(method, path, body string) (*http.Response, string) {
		req, err := http.NewRequestWithContext(context.Background(), method, base+path, strings.NewReader(body))
		require.NoError(t, err)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Origin", base)
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}

	resp, _ := do(http.MethodGet, "/", "")
	assert.Equal(t, http.StatusSeeOther, resp.StatusCode)
	assert.Equal(t, "/login", resp.Header.Get("Location"), "the home page is guarded")
	resp, _ = do(http.MethodGet, "/endpoints", "")
	assert.Equal(t, http.StatusSeeOther, resp.StatusCode, "pages are guarded")
	assert.Equal(t, "/login", resp.Header.Get("Location"))

	resp, page := do(http.MethodGet, "/login", "")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, middleware.ContentSecurityPolicy, resp.Header.Get("Content-Security-Policy"), "global SecurityHeaders wrap the web pages")
	assert.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
	for _, tag := range regexp.MustCompile(`(?i)<script[^>]*>`).FindAllString(page, -1) {
		assert.Contains(t, tag, "src=", "inline script: %s", tag)
	}
	assert.NotRegexp(t, `(?i)<style|\son[a-z]+\s*=|javascript:`, page, "no inline style or handlers")

	resp, _ = do(http.MethodGet, "/static/does-not-exist.js", "")
	assert.Equal(t, middleware.ContentSecurityPolicy, resp.Header.Get("Content-Security-Policy"), "static files get the headers too")

	resp, _ = do(http.MethodPost, "/api/v1/auth/login", `{"username":"admin","password":"dev-password"}`)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	resp, page = do(http.MethodGet, "/endpoints", "")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, middleware.ContentSecurityPolicy, resp.Header.Get("Content-Security-Policy"))
	assert.Contains(t, strings.ToLower(page), "endpoints")
	resp, page = do(http.MethodGet, "/", "")
	require.Equal(t, http.StatusOK, resp.StatusCode, "the root is the Home page once logged in")
	assert.Contains(t, page, `data-page="dashboard"`)
	resp, _ = do(http.MethodGet, "/whatsapp", "")
	assert.Equal(t, http.StatusOK, resp.StatusCode, "the WhatsApp page is always there and explains when WhatsApp is off")

	require.NoError(t, stop())
}

func TestWiring_WebUIAbsentWithoutAdmin(t *testing.T) {
	t.Parallel()
	cfg := sliceConfig(t, newTelegramStub(t))
	cfg.Admin.Enabled = false
	r, err := NewRunner(cfg, WithLogWriters(&syncBuf{}, &syncBuf{}))
	require.NoError(t, err)
	stop := startRunner(t, r)
	for _, p := range []string{"/", "/login", "/endpoints", "/static/core.js"} {
		code, _ := get(t, "http://"+r.Addrs()[0]+p)
		assert.Equal(t, http.StatusNotFound, code, p)
	}
	require.NoError(t, stop())
}
