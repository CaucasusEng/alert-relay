package service

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/pipeline"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/provider/telegram"
	"github.com/NoobforAl/alert-relay/internal/render"
	"github.com/NoobforAl/alert-relay/internal/routing"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/source"
	"github.com/NoobforAl/alert-relay/internal/source/alertmanager"
	"github.com/NoobforAl/alert-relay/internal/source/grafana"
	"github.com/NoobforAl/alert-relay/internal/store/sqlite"
)

const (
	baseURL  = "https://relay.example.com"
	goodTok  = "123456789:AAHgoodtokenabcdefghijklmnopqrstuvwxyz01"
	badTok   = "987654321:AAHbadtokenabcdefghijklmnopqrstuvwxyz0123"
	canaryCN = "555555555:AAHcanarytokenabcdefghijklmnopqrstuvwx99"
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
	all int
}

func (f *fakeInvalidator) InvalidateEndpoint(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ids = append(f.ids, id)
}

func (f *fakeInvalidator) InvalidateAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.all++
}

func (f *fakeInvalidator) invalidated() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.ids...)
}

type fakeQueue struct {
	depth   int64
	healthy bool
	wakes   int
}

func (q *fakeQueue) Depth() int64  { return q.depth }
func (q *fakeQueue) Healthy() bool { return q.healthy }
func (q *fakeQueue) Wake()         { q.wakes++ }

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
	svc   *Service
	st    *sqlite.Store
	box   secrets.Box
	clock *fakeClock
	inv   *fakeInvalidator
	queue *fakeQueue
	logs  *syncBuf
	conn  domain.Connection
	deps  Deps
}

// newBotAPI is a fake Telegram Bot API answering getMe.
func newBotAPI(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/bot"+goodTok+"/getMe"):
			_, _ = w.Write([]byte(`{"ok":true,"result":{"id":1,"is_bot":true,"username":"ops_bot"}}`))
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":401,"description":"Unauthorized"}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func openStore(t *testing.T) *sqlite.Store {
	t.Helper()
	dir, err := os.MkdirTemp("", "alert-relay-service-*")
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
	_, err = st.Users().EnsureDefault(t.Context(), "admin")
	require.NoError(t, err)
	return st
}

type envOpt func(*Deps)

// newEnv builds the service over the real SQLite store, the real Telegram
// provider (talking to a fake Bot API), the real sources, engine, router and
// pipeline. A connection "ops-bot" with a valid token exists.
func newEnv(t *testing.T, opts ...envOpt) *env {
	t.Helper()
	st := openStore(t)
	box, err := newBox()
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
	q := &fakeQueue{healthy: true}
	d := Deps{
		Store: st, Box: box, Providers: provs, Sources: srcs, Engine: engine, Router: router, Pipeline: pipe,
		Queue: q, Ingest: inv, Logger: logger, Now: clock.Now, MaxQueueDepth: 1000,
		Limits:    Limits{MaxBodyBytes: 1 << 20, MaxTemplateBytes: 16384, MaxAlerts: 100},
		Build:     BuildInfo{Version: "test", Commit: "abc", GoVersion: "go1.27"},
		StartedAt: epoch.Add(-time.Hour),
	}
	for _, o := range opts {
		o(&d)
	}
	svc, err := New(d)
	require.NoError(t, err)
	e := &env{svc: svc, st: st, box: box, clock: clock, inv: inv, queue: q, logs: logs, deps: d}
	e.conn = e.newConnection(t, "ops-bot", goodTok)
	return e
}

func newBox() (secrets.Box, error) {
	key, err := secrets.GenerateKey()
	if err != nil {
		return nil, err
	}
	return secrets.NewBoxFromBase64("k1", map[string]string{"k1": key})
}

func (e *env) newConnection(t *testing.T, name, token string) domain.Connection {
	t.Helper()
	v, err := e.svc.CreateConnection(t.Context(), ConnectionCreate{Provider: "telegram", Name: name, Secret: token})
	require.NoError(t, err)
	c, err := e.st.Connections().Get(t.Context(), v.ID)
	require.NoError(t, err)
	return c
}

func raw(s string) json.RawMessage { return json.RawMessage(s) }

// validCreate is a valid endpoint body referencing the env connection.
func (e *env) validCreate(name string) EndpointCreate {
	return EndpointCreate{
		Name: name, Source: "auto", Service: "telegram", ConnectionID: e.conn.ID,
		Destination: raw(`{"chat_id":"-1001234567890","parse_mode":"HTML"}`), Auth: AuthInput{Mode: "bearer"},
	}
}

func (e *env) newEndpoint(t *testing.T, name string) (EndpointView, string) {
	t.Helper()
	v, secret, err := e.svc.CreateEndpoint(t.Context(), e.validCreate(name), baseURL)
	require.NoError(t, err)
	return v, secret
}

func requireCode(t *testing.T, err error, code Code) *Error {
	t.Helper()
	require.Error(t, err)
	se, ok := AsError(err)
	require.True(t, ok, "not a service error: %v", err)
	require.Equal(t, code, se.Code, se.Error())
	return se
}
