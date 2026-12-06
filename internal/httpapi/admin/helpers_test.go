package admin

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"flag"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/argon2"

	"github.com/NoobforAl/alert-relay/internal/adminauth"
	"github.com/NoobforAl/alert-relay/internal/httpapi/middleware"
	"github.com/NoobforAl/alert-relay/internal/pipeline"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/provider/telegram"
	"github.com/NoobforAl/alert-relay/internal/render"
	"github.com/NoobforAl/alert-relay/internal/routing"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/service"
	"github.com/NoobforAl/alert-relay/internal/source"
	"github.com/NoobforAl/alert-relay/internal/source/alertmanager"
	"github.com/NoobforAl/alert-relay/internal/source/grafana"
	"github.com/NoobforAl/alert-relay/internal/store/sqlite"
)

var update = flag.Bool("update", false, "rewrite golden files")

const (
	publicURL = "https://relay.example.com"
	adminUser = "admin"
	adminPass = "correct horse battery staple"
	goodTok   = "123456789:AAHgoodtokenabcdefghijklmnopqrstuvwxyz01"
	badTok    = "987654321:AAHbadtokenabcdefghijklmnopqrstuvwxyz0123"
	canaryTok = "555555555:AAHcanarytokenabcdefghijklmnopqrstuvwx99"
)

var epoch = time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type fakeInvalidator struct {
	mu  sync.Mutex
	ids []string
}

func (f *fakeInvalidator) InvalidateEndpoint(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ids = append(f.ids, id)
}
func (f *fakeInvalidator) InvalidateAll() {}

func (f *fakeInvalidator) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ids...)
}

type fakeQueue struct{}

func (fakeQueue) Depth() int64  { return 3 }
func (fakeQueue) Healthy() bool { return true }
func (fakeQueue) Wake()         {}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type env struct {
	h     http.Handler
	st    *sqlite.Store
	clock *fakeClock
	inv   *fakeInvalidator
	logs  *syncBuf
	auth  *adminauth.Service
	box   secrets.Box
	token string
	csrf  string
	connI string // id of the "ops-bot" connection
}

func lowCostArgon2(password string) string {
	salt := []byte("0123456789abcdef")
	key := argon2.IDKey([]byte(password), salt, 1, 64, 1, 32)
	enc := base64.RawStdEncoding
	return "$argon2id$v=19$m=64,t=1,p=1$" + enc.EncodeToString(salt) + "$" + enc.EncodeToString(key)
}

func newBotAPI(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/bot"+goodTok+"/getMe") {
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":1,"is_bot":true,"username":"ops_bot"}}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":401,"description":"Unauthorized"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

type envOpt func(*Deps)

// newEnv builds the full admin stack: real store, real adminauth (with the
// three auth routes), real service and handlers, and a logged-in session.
func newEnv(t *testing.T, opts ...envOpt) *env { return newEnvWith(t, nil, opts...) }

// newEnvWith is newEnv with a hook that may change the service dependencies
// (extra providers, a fake Bot API) before the service is built.
func newEnvWith(t *testing.T, svcMod func(*service.Deps), opts ...envOpt) *env {
	t.Helper()
	dir, err := os.MkdirTemp("", "alert-relay-admin-*")
	require.NoError(t, err)
	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(dir, "t.db"), Migrate: true})
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = st.Close()
		deadline := time.Now().Add(5 * time.Second)
		for os.RemoveAll(dir) != nil && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
	})
	_, err = st.Users().EnsureDefault(t.Context(), adminUser)
	require.NoError(t, err)

	key, err := secrets.GenerateKey()
	require.NoError(t, err)
	box, err := secrets.NewBoxFromBase64("k1", map[string]string{"k1": key})
	require.NoError(t, err)

	srcs := source.NewRegistry()
	require.NoError(t, srcs.Register(alertmanager.New()))
	require.NoError(t, srcs.Register(grafana.New()))
	api := newBotAPI(t)
	tg, err := telegram.New(telegram.Options{APIBaseURL: api.URL})
	require.NoError(t, err)
	provs := provider.NewRegistry()
	require.NoError(t, provs.Register(tg, telegram.Meta()))

	clock := &fakeClock{t: epoch}
	engine := render.NewEngine(render.Options{})
	router := routing.New()
	pipe, err := pipeline.New(pipeline.Deps{
		Parser: pipeline.NewParser(srcs), Router: router, Suppressor: pipeline.NewNoopSuppressor(),
		Renderer: pipeline.NewRenderer(pipeline.RendererConfig{Engine: engine, Providers: provs, Now: clock.Now}),
		Store:    st, Now: clock.Now, MaxAttempts: 8, MaxAge: 24 * time.Hour, IdempotencyWindow: time.Hour,
		RetryAfter: 5 * time.Second, StorePayloads: true,
	})
	require.NoError(t, err)

	logs := &syncBuf{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	inv := &fakeInvalidator{}
	sd := service.Deps{
		Store: st, Box: box, Providers: provs, Sources: srcs, Engine: engine, Router: router, Pipeline: pipe,
		Queue: fakeQueue{}, Ingest: inv, Logger: logger, Now: clock.Now, MaxQueueDepth: 1000,
		Limits:    service.Limits{MaxBodyBytes: 1 << 20, MaxTemplateBytes: 16384, MaxAlerts: 100},
		Build:     service.BuildInfo{Version: "test", Commit: "abc", GoVersion: "go1.27"},
		StartedAt: epoch.Add(-time.Hour),
	}
	if svcMod != nil {
		svcMod(&sd)
	}
	svc, err := service.New(sd)
	require.NoError(t, err)

	oc, err := middleware.NewOriginChecker(publicURL, nil)
	require.NoError(t, err)
	auth, err := adminauth.New(adminauth.Config{
		Enabled: true, Username: adminUser, PasswordHash: secrets.Secret(lowCostArgon2(adminPass)),
		SessionTTL: 12 * time.Hour, IdleTimeout: 2 * time.Hour, CookieSecure: true, LoginAttemptsPerMin: 50,
		Sessions: st.AdminSessions(), Origin: oc, Logger: logger, Now: clock.Now,
	})
	require.NoError(t, err)

	d := Deps{Service: svc, Auth: auth, PublicURL: publicURL, Logger: logger, Now: clock.Now}
	for _, o := range opts {
		o(&d)
	}
	mux := http.NewServeMux()
	auth.Register(mux)
	_, err = Register(mux, d)
	require.NoError(t, err)

	e := &env{
		h: middleware.RequestID(logger)(mux), st: st, clock: clock, inv: inv, logs: logs, auth: auth, box: box,
	}
	r := e.do(call{method: http.MethodPost, path: adminauth.LoginPath, body: `{"username":"admin","password":"` + adminPass + `"}`,
		headers: map[string]string{"Content-Type": "application/json", "Origin": publicURL}})
	require.Equal(t, http.StatusOK, r.Code, r.Body)
	c := r.cookie(auth.CookieName())
	require.NotNil(t, c)
	e.token = c.Value
	e.csrf = r.json(t)["csrf_token"].(string)

	conn := e.must(t, call{method: http.MethodPost, path: "/api/v1/connections", body: `{"provider":"telegram","name":"ops-bot","secret":"` + goodTok + `"}`}, http.StatusCreated)
	e.connI = conn["id"].(string)
	return e
}

type resp struct {
	Code    int
	Body    string
	Headers http.Header
	cookies []*http.Cookie
}

func (r resp) cookie(name string) *http.Cookie {
	for _, c := range r.cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func (r resp) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(r.Body), &m), r.Body)
	return m
}

// errBody decodes the envelope and fails if the body is not one.
func (r resp) errBody(t *testing.T) errorBody {
	t.Helper()
	var env errorEnvelope
	dec := json.NewDecoder(strings.NewReader(r.Body))
	dec.DisallowUnknownFields()
	require.NoError(t, dec.Decode(&env), "not an error envelope: %s", r.Body)
	require.NotEmpty(t, env.Error.Code, r.Body)
	require.NotEmpty(t, env.Error.Message, r.Body)
	return env.Error
}

type call struct {
	method  string
	path    string
	body    string
	headers map[string]string
	// anon sends no session cookie; noCSRF omits the CSRF header; noOrigin omits Origin.
	anon, noCSRF, noOrigin bool
	badCSRF                bool
	contentType            string
	remote                 string
}

func (e *env) do(c call) resp {
	method := c.method
	if method == "" {
		method = http.MethodGet
	}
	r := httptest.NewRequest(method, c.path, strings.NewReader(c.body))
	r.RemoteAddr = "203.0.113.10:5000"
	if c.remote != "" {
		r.RemoteAddr = c.remote
	}
	if c.body != "" {
		ct := "application/json"
		if c.contentType != "" {
			ct = c.contentType
		}
		r.Header.Set("Content-Type", ct)
	}
	mutating := method != http.MethodGet && method != http.MethodHead
	if e.token != "" && !c.anon {
		r.AddCookie(&http.Cookie{Name: e.auth.CookieName(), Value: e.token})
		if mutating && !c.noCSRF {
			r.Header.Set(adminauth.CSRFHeader, e.csrf)
			if c.badCSRF {
				r.Header.Set(adminauth.CSRFHeader, "wrong-"+e.csrf)
			}
		}
	}
	if mutating && !c.noOrigin {
		r.Header.Set("Origin", publicURL)
	}
	for k, v := range c.headers {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, r)
	res := rec.Result()
	return resp{Code: rec.Code, Body: rec.Body.String(), Headers: rec.Header(), cookies: res.Cookies()}
}

// must performs a call, expects status, and returns the JSON object body.
func (e *env) must(t *testing.T, c call, status int) map[string]any {
	t.Helper()
	r := e.do(c)
	require.Equal(t, status, r.Code, "%s %s: %s", c.method, c.path, r.Body)
	if r.Body == "" {
		return nil
	}
	return r.json(t)
}

func (e *env) createEndpoint(t *testing.T, name string) (id, secret string) {
	t.Helper()
	body := `{"name":"` + name + `","source":"auto","service":"telegram","connection_id":"` + e.connI +
		`","destination":{"chat_id":"-1001234567890","parse_mode":"HTML"},"auth":{"mode":"bearer"}}`
	m := e.must(t, call{method: http.MethodPost, path: "/api/v1/endpoints", body: body}, http.StatusCreated)
	return m["endpoint"].(map[string]any)["id"].(string), m["secret"].(string)
}

var (
	durationRE = regexp.MustCompile(`"duration_ms": *\d+`)
	hexIDRE    = regexp.MustCompile(`[0-9a-f]{32}`)
	uuidRE     = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	hintRE     = regexp.MustCompile(`"secret_hint": *"[^"]*"`)
)

// golden compares got (re-indented JSON) with testdata/<name>.golden.json.
func golden(t *testing.T, name, got string) {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, json.Indent(&buf, []byte(got), "", "  "), got)
	out := buf.Bytes()
	out = append(out, '\n')
	path := filepath.Join("testdata", name+".golden.json")
	if *update {
		require.NoError(t, os.MkdirAll("testdata", 0o755))
		require.NoError(t, os.WriteFile(path, out, 0o644))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "missing golden file; run with -update")
	require.Equal(t, string(want), string(out))
}
