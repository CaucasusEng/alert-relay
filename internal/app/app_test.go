package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/config"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/store/storetest"
)

const testKey = "YWxlcnQtcmVsYXktZGV2LW9ubHkta2V5LTAwMDAwMCE="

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

func testConfig() *config.Config {
	c := config.DefaultConfig()
	c.Server.Listen = "127.0.0.1:0"
	c.Server.ShutdownTimeout = 5 * time.Second
	c.Log.Format = "json"
	c.Log.Level = "debug"
	c.Crypto.ActiveKeyID = "k1"
	c.Crypto.Keys["k1"] = testKey
	return c
}

func startRunner(t *testing.T, r *Runner) (stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	select {
	case <-r.Started():
	case err := <-done:
		cancel()
		t.Fatalf("runner exited before start: %v", err)
	case <-time.After(10 * time.Second):
		cancel()
		t.Fatal("runner did not start")
	}
	return func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			t.Fatal("runner did not stop")
			return nil
		}
	}
}

func get(t *testing.T, url string, header ...string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	require.NoError(t, err)
	if len(header) == 2 {
		req.Header.Set(header[0], header[1])
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestRunner_OrderedStartAndReverseStop(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var events []string
	rec := func(e string) { mu.Lock(); events = append(events, e); mu.Unlock() }
	comp := func(name string, p Phase) Component {
		return Component{
			Name: name, Phase: p,
			Start: func(context.Context) error { rec("start " + name); return nil },
			Stop:  func(context.Context) error { rec("stop " + name); return nil },
		}
	}
	r, err := NewRunner(testConfig(), WithLogWriters(&syncBuf{}, &syncBuf{}), WithoutWiring(), WithRegistrar(func(r *Runner) {
		// Registered out of order on purpose.
		r.Register(comp("queue", PhaseQueue))
		r.Register(comp("db", PhaseDatabase))
		r.Register(comp("providers", PhaseRegistries))
		r.Register(comp("migrate", PhaseMigrate))
		r.Register(comp("pipeline", PhasePipeline))
		r.Register(Component{Name: "http-probe", Phase: PhaseHTTP, Start: func(context.Context) error {
			// Runs with the built-in HTTP component in the same phase; readiness is not yet true.
			assert.False(t, r.Ready())
			return nil
		}})
	}))
	require.NoError(t, err)
	stop := startRunner(t, r)
	assert.True(t, r.Ready())
	require.NoError(t, stop())

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{
		"start db", "start migrate", "start providers", "start pipeline", "start queue",
		"stop queue", "stop pipeline", "stop providers", "stop migrate", "stop db",
	}, events)
	assert.False(t, r.Ready())
}

func TestRunner_StartFailureStopsStartedInReverse(t *testing.T) {
	t.Parallel()
	var events []string
	r, err := NewRunner(testConfig(), WithLogWriters(&syncBuf{}, &syncBuf{}), WithoutWiring(), WithRegistrar(func(r *Runner) {
		r.Register(Component{Name: "db", Phase: PhaseDatabase,
			Start: func(context.Context) error { events = append(events, "start db"); return nil },
			Stop:  func(context.Context) error { events = append(events, "stop db"); return nil }})
		r.Register(Component{Name: "migrate", Phase: PhaseMigrate,
			Start: func(context.Context) error { events = append(events, "start migrate"); return nil },
			Stop:  func(context.Context) error { events = append(events, "stop migrate"); return nil }})
		r.Register(Component{Name: "checks", Phase: PhaseChecks,
			Start: func(context.Context) error {
				return errors.New("secret key \"k1\" is referenced by stored data but not configured")
			},
			Stop: func(context.Context) error { events = append(events, "stop checks"); return nil }})
	}))
	require.NoError(t, err)
	err = r.Run(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "start checks")
	assert.Equal(t, []string{"start db", "start migrate", "stop migrate", "stop db"}, events)
	assert.False(t, r.Ready())
}

func TestRunner_HealthReadyAndDraining(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	r, err := NewRunner(cfg, WithLogWriters(&syncBuf{}, &syncBuf{}), WithoutWiring())
	require.NoError(t, err)
	var failing bool
	r.AddReadiness("db", func(context.Context) error {
		if failing {
			return errors.New("down")
		}
		return nil
	})
	slow := make(chan struct{})
	r.Register(Component{Name: "slow", Phase: PhaseQueue, Stop: func(context.Context) error {
		close(slow) // reached during shutdown, after the HTTP drain started
		return nil
	}})
	stop := startRunner(t, r)
	base := "http://" + r.Addrs()[0]

	code, body := get(t, base+"/healthz")
	assert.Equal(t, 200, code)
	assert.Equal(t, "ok\n", body)
	code, _ = get(t, base+"/readyz")
	assert.Equal(t, 200, code)
	failing = true
	code, body = get(t, base+"/readyz")
	assert.Equal(t, 503, code)
	assert.Contains(t, body, "not ready: db")
	failing = false

	// Metrics are disabled: plain 404, no route.
	code, _ = get(t, base+"/metrics")
	assert.Equal(t, 404, code)
	assert.Nil(t, r.Metrics().Handler())

	// healthcheck command against the live listener (wildcard host handling is
	// covered by the config below).
	hc := testConfig()
	hc.Server.Listen = r.Addrs()[0]
	require.NoError(t, HealthCheck(context.Background(), hc))

	require.NoError(t, stop())
	<-slow
	assert.False(t, r.Ready())
	assert.Error(t, HealthCheck(context.Background(), hc), "listener is closed after shutdown")
}

func TestRunner_MetricsRouteAndToken(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	cfg.Metrics.Enabled = true
	cfg.Metrics.Token = "0123456789abcdef"
	r, err := NewRunner(cfg, WithLogWriters(&syncBuf{}, &syncBuf{}), WithoutWiring(), WithVersion("v9"))
	require.NoError(t, err)
	require.NotNil(t, r.Metrics().Handler())
	stop := startRunner(t, r)
	defer func() { _ = stop() }()
	base := "http://" + r.Addrs()[0]

	code, _ := get(t, base+"/metrics")
	assert.Equal(t, 401, code)
	code, body := get(t, base+"/metrics", "Authorization", "Bearer 0123456789abcdef")
	assert.Equal(t, 200, code)
	assert.Contains(t, body, `alertrelay_build_info{go_version=`)
	assert.Contains(t, body, `version="v9"`)
}

func TestRunner_SeparateMetricsListener(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	cfg.Metrics.Enabled = true
	cfg.Metrics.Listen = "127.0.0.1:0"
	r, err := NewRunner(cfg, WithLogWriters(&syncBuf{}, &syncBuf{}), WithoutWiring())
	require.NoError(t, err)
	stop := startRunner(t, r)
	defer func() { _ = stop() }()
	addrs := r.Addrs()
	require.Len(t, addrs, 2)

	code, _ := get(t, "http://"+addrs[0]+"/metrics")
	assert.Equal(t, 404, code, "main listener must not serve metrics when metrics.listen is set")
	code, _ = get(t, "http://"+addrs[1]+"/metrics")
	assert.Equal(t, 200, code)
}

func TestRunner_UseWrapsMux(t *testing.T) {
	t.Parallel()
	r, err := NewRunner(testConfig(), WithLogWriters(&syncBuf{}, &syncBuf{}), WithoutWiring())
	require.NoError(t, err)
	r.Mux().HandleFunc("GET /hello", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hi") })
	r.Use(func(next http.Handler) http.Handler { // innermost
		return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) { w.Header().Set("X-Inner", "1"); next.ServeHTTP(w, q) })
	})
	r.Use(func(next http.Handler) http.Handler { // outermost
		return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) { w.Header().Set("X-Outer", "1"); next.ServeHTTP(w, q) })
	})
	stop := startRunner(t, r)
	defer func() { _ = stop() }()
	resp, err := http.Get("http://" + r.Addrs()[0] + "/hello") //nolint:noctx // test
	require.NoError(t, err)
	defer resp.Body.Close()
	assert.Equal(t, "1", resp.Header.Get("X-Inner"))
	assert.Equal(t, "1", resp.Header.Get("X-Outer"))
}

func TestNewRunner_RedactsConfiguredSecretsInLogs(t *testing.T) {
	// Not parallel: touches the process-wide secret registry.
	cfg := testConfig()
	cfg.Metrics.Token = "metrics-token-canary-0123456789"
	cfg.Database.DSN = "postgres://relay:dsn-password-canary@db/relay"
	cfg.Admin.PasswordHash = "$2a$10$canaryhashcanaryhashcanaryhashcanaryhashcanaryhash"
	var out, errOut syncBuf
	r, err := NewRunner(cfg, WithLogWriters(&out, &errOut), WithoutWiring())
	require.NoError(t, err)
	r.Logger().Info("probe "+cfg.Metrics.Token.Reveal(), "note", "dial "+cfg.Database.DSN.Reveal(), "hash", cfg.Admin.PasswordHash.Reveal())
	got := out.String()
	assert.NotContains(t, got, "metrics-token-canary")
	assert.NotContains(t, got, "dsn-password-canary")
	assert.NotContains(t, got, "canaryhashcanary")
	assert.Contains(t, got, "[REDACTED]")
}

func TestNewRunner_BadCryptoConfig(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	cfg.Crypto.ActiveKeyID = "missing"
	_, err := NewRunner(cfg, WithLogWriters(&syncBuf{}, &syncBuf{}), WithoutWiring())
	require.Error(t, err)
	assert.NotContains(t, err.Error(), testKey)
}

func TestHealthCheck_WildcardListenUsesLoopback(t *testing.T) {
	t.Parallel()
	r, err := NewRunner(testConfig(), WithLogWriters(&syncBuf{}, &syncBuf{}), WithoutWiring())
	require.NoError(t, err)
	stop := startRunner(t, r)
	defer func() { _ = stop() }()
	_, port, _ := strings.Cut(r.Addrs()[0], ":")
	cfg := testConfig()
	cfg.Server.Listen = ":" + port
	require.NoError(t, HealthCheck(context.Background(), cfg))
	cfg.Server.Listen = "nonsense"
	require.Error(t, HealthCheck(context.Background(), cfg))
}

func TestConfigCheck_NoSecretsInOutput(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	cfg.Admin.PasswordHash = "$2a$10$qERKHVTgYoUAV9007ybrfuBT02TaupTTE.cxdeo28/diWRBlcVs4q"
	cfg.Metrics.Token = "fake-token-0123456789"
	var out, errOut bytes.Buffer
	require.NoError(t, ConfigCheck(cfg, &out, &errOut))
	assert.NotContains(t, out.String(), "qERKHVTg")
	assert.NotContains(t, out.String(), "fake-token")
	assert.NotContains(t, out.String(), testKey)
	assert.Contains(t, out.String(), "[REDACTED]")
	assert.Contains(t, errOut.String(), "warning:")
}

func TestMigrate_SQLiteAndErrors(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	cfg.Database.Path = patientTempDir(t) + "/m.db"
	var out bytes.Buffer
	require.NoError(t, Migrate(context.Background(), cfg, "status", &out))
	assert.Contains(t, out.String(), "schema version: 0")
	out.Reset()
	require.NoError(t, Migrate(context.Background(), cfg, "up", &out))
	assert.NotContains(t, out.String(), "schema version: 0")
	assert.Contains(t, out.String(), "schema version: ")

	require.Error(t, Migrate(context.Background(), cfg, "down", &out))
	cfg.Database.Driver = "postgres" // no DSN configured
	err := Migrate(context.Background(), cfg, "up", &out)
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrNotWired)
}

func TestMigrate_Postgres(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	cfg.Database.Driver = "postgres"
	cfg.Database.DSN = secrets.Secret(storetest.PostgresDSN(t))
	var out bytes.Buffer
	require.NoError(t, Migrate(context.Background(), cfg, "status", &out))
	assert.Contains(t, out.String(), "schema version: 0")
	out.Reset()
	require.NoError(t, Migrate(context.Background(), cfg, "up", &out))
	assert.Contains(t, out.String(), "schema version: 5")
	out.Reset()
	require.NoError(t, Migrate(context.Background(), cfg, "up", &out), "idempotent")
	assert.Contains(t, out.String(), "schema version: 5")
}

// patientTempDir is t.TempDir with a retrying cleanup: on Windows SQLite file
// handles are released slightly after Close.
func patientTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "alert-relay-app-")
	require.NoError(t, err)
	t.Cleanup(func() {
		for range 50 {
			if os.RemoveAll(dir) == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	return dir
}
