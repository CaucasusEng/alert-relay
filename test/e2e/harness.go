package e2e

import (
	"bytes"
	"context"
	"maps"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/app"
	"github.com/NoobforAl/alert-relay/internal/config"
	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/queue/queuetest"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/store"
	"github.com/NoobforAl/alert-relay/internal/store/postgres"
	"github.com/NoobforAl/alert-relay/internal/store/sqlite"
	"github.com/NoobforAl/alert-relay/internal/store/storetest"
	"github.com/NoobforAl/alert-relay/internal/testutil"
)

// Obvious fake credentials; the canary test asserts they never reach a log.
const (
	// BotToken is the fake Telegram bot token sealed into the seeded connection.
	BotToken = "123456789:AAH-fake_bot_token_for_tests_0123456789"
	// ChatID is the seeded destination chat.
	ChatID = "-1001234567890"

	devHash = "$2a$10$qERKHVTgYoUAV9007ybrfuBT02TaupTTE.cxdeo28/diWRBlcVs4q"
	devKey  = "YWxlcnQtcmVsYXktZGV2LW9ubHkta2V5LTAwMDAwMCE="
)

// SyncBuf is a goroutine-safe log sink.
type SyncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

// Write implements io.Writer.
func (s *SyncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

// String returns everything written so far.
func (s *SyncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// Env is one in-process application on a temporary SQLite file (or, with the
// Postgres Tune, a throwaway Postgres schema), wired to a FakeTelegram, with a
// seeded Telegram connection, endpoint and bearer secret.
type Env struct {
	T    *testing.T
	Cfg  *config.Config
	TG   *testutil.FakeTelegram
	Seed app.DevSeedResult
	Logs *SyncBuf

	runner *app.Runner
	cancel context.CancelFunc
	done   chan error
}

// Tune mutates the configuration before the database is seeded.
type Tune func(*config.Config)

// NewEnv builds the configuration, starts the FakeTelegram and seeds the
// database; it does not start the application (call Start).
func NewEnv(t *testing.T, tunes ...Tune) *Env {
	t.Helper()
	tg := testutil.NewFakeTelegram(t)
	cfg := config.DefaultConfig()
	cfg.Log.Format = "json"
	cfg.Log.Level = "debug"
	cfg.Crypto.ActiveKeyID = "k1"
	cfg.Crypto.Keys["k1"] = secrets.Secret(devKey)
	cfg.Database.Path = tempDBPath(t)
	cfg.Admin.Username = "admin"
	cfg.Admin.PasswordHash = devHash
	cfg.Telegram.APIBaseURL = tg.URL()
	cfg.Telegram.HTTPTimeout = time.Second
	cfg.Ingest.EndpointCacheTTL = 0 // endpoint edits through the store are visible at once
	cfg.Queue.PollInterval = 50 * time.Millisecond
	cfg.Queue.Backoff.Initial = 100 * time.Millisecond
	cfg.Queue.Backoff.Max = time.Second
	cfg.Queue.Backoff.Jitter = 0
	cfg.Queue.SendTimeout = 2 * time.Second
	cfg.Server.ShutdownTimeout = 10 * time.Second
	for _, tune := range tunes {
		tune(cfg)
	}
	cfg.Server.Listen = "127.0.0.1:8080" // validate with a real port, then bind an ephemeral one
	require.NoError(t, cfg.Validate())
	cfg.Server.Listen = "127.0.0.1:0"

	seed, err := app.DevSeed(t.Context(), cfg, app.DevSeedOptions{ChatID: ChatID, BotToken: secrets.Secret(BotToken)})
	require.NoError(t, err)
	e := &Env{T: t, Cfg: cfg, TG: tg, Seed: seed, Logs: &SyncBuf{}}
	t.Cleanup(func() {
		if e.runner != nil {
			_ = e.Stop()
		}
	})
	return e
}

// tempDBPath returns a database path in a temp dir removed patiently (Windows
// may hold SQLite WAL files for a moment after Close).
func tempDBPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "alert-relay-e2e-")
	require.NoError(t, err)
	t.Cleanup(func() {
		for range 50 {
			if os.RemoveAll(dir) == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	return dir + string(os.PathSeparator) + "relay.db"
}

// Start boots a new application on the same database and waits until it is
// serving. It may be called again after Stop (restart on the same file).
func (e *Env) Start() {
	e.T.Helper()
	require.Nil(e.T, e.runner, "Start while running")
	r, err := app.NewRunner(e.Cfg, app.WithLogWriters(e.Logs, e.Logs))
	require.NoError(e.T, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	select {
	case <-r.Started():
	case err := <-done:
		cancel()
		e.T.Fatalf("runner exited before start: %v", err)
	case <-time.After(15 * time.Second):
		cancel()
		e.T.Fatal("runner did not start")
	}
	e.runner, e.cancel, e.done = r, cancel, done
}

// Cancel starts the shutdown (SIGTERM equivalent) without waiting for it.
func (e *Env) Cancel() { e.cancel() }

// Done is closed-by-value: it yields Run's result once the runner has stopped.
func (e *Env) Done() <-chan error { return e.done }

// Stop cancels the runner and waits for a clean exit.
func (e *Env) Stop() error {
	e.T.Helper()
	require.NotNil(e.T, e.runner, "Stop before Start")
	e.cancel()
	var err error
	select {
	case err = <-e.done:
	case <-time.After(20 * time.Second):
		e.T.Fatal("runner did not stop")
	}
	e.runner, e.cancel, e.done = nil, nil, nil
	return err
}

// Runner returns the running application (nil when stopped).
func (e *Env) Runner() *app.Runner { return e.runner }

// BaseURL is the HTTP base URL of the running application.
func (e *Env) BaseURL() string { return "http://" + e.runner.Addrs()[0] }

// Store returns the running application's store.
func (e *Env) Store() store.Store {
	e.T.Helper()
	require.NotNil(e.T, e.runner, "application is not running")
	return e.runner.Store()
}

// OpenStopped opens the database of a stopped application for inspection.
func (e *Env) OpenStopped() store.Store {
	e.T.Helper()
	require.Nil(e.T, e.runner, "application is running")
	var (
		st  store.Store
		err error
	)
	if e.Cfg.Database.Driver == "postgres" {
		st, err = postgres.Open(e.T.Context(), postgres.Options{DSN: e.Cfg.Database.DSN.Reveal()})
	} else {
		st, err = sqlite.Open(e.T.Context(), sqlite.Options{Path: e.Cfg.Database.Path})
	}
	require.NoError(e.T, err)
	e.T.Cleanup(func() { _ = st.Close() })
	return st
}

// Postgres returns a Tune that points the application at a fresh throwaway
// schema of the shared test Postgres (ALERT_RELAY_TEST_PG_DSN or a testcontainers
// postgres:16-alpine). The test skips without Postgres and fails instead when
// ALERT_RELAY_REQUIRE_PG=1. Call it before NewEnv: the schema is dropped after
// the application has stopped.
func Postgres(t *testing.T) Tune {
	t.Helper()
	dsn := storetest.PostgresDSN(t)
	return func(c *config.Config) {
		c.Database.Driver = "postgres"
		c.Database.Path = "" // validation: the path must be unset for postgres
		c.Database.DSN = secrets.Secret(dsn)
	}
}

// Redis returns a Tune that switches the application to queue.driver=redis on
// the shared test Redis (ALERT_RELAY_TEST_REDIS_ADDR or a testcontainers
// redis:7-alpine) with a key prefix no other test uses. The test skips without
// Redis and fails instead when ALERT_RELAY_REQUIRE_REDIS=1. It combines with
// Postgres(t).
func Redis(t *testing.T) Tune {
	t.Helper()
	addr := queuetest.RedisAddr(t)
	prefix := queuetest.UniquePrefix(t)
	t.Cleanup(func() { queuetest.Flush(t, addr, prefix) })
	return RedisAt(addr, prefix)
}

// RedisAt is the Tune of queue.driver=redis for an explicit address and prefix
// (the chaos tests use their own container).
func RedisAt(addr, prefix string) Tune {
	return func(c *config.Config) {
		c.Queue.Driver = "redis"
		c.Queue.Redis.Addr = addr
		c.Queue.Redis.KeyPrefix = prefix
		c.Queue.Redis.ReconcileInterval = time.Second
		c.Queue.Redis.DialTimeout = time.Second
		c.Queue.Redis.ReadTimeout = time.Second
		c.Queue.Redis.WriteTimeout = time.Second
	}
}

// Webhook describes one ingest request. Zero fields take the seeded defaults.
type Webhook struct {
	Path        string // default: the seeded /webhook/telegram/<id>
	Secret      string // default: the seeded secret; use NoAuth to send none
	NoAuth      bool
	ContentType string // default application/json; "-" omits the header
	Method      string // default POST
	Body        []byte
	Header      http.Header // extra headers
}

// Send performs the request against the running application.
func (e *Env) Send(w Webhook) testutil.Response {
	e.T.Helper()
	path, secret, method, ct := w.Path, w.Secret, w.Method, w.ContentType
	if path == "" {
		path = e.Seed.Path
	}
	if secret == "" && !w.NoAuth {
		secret = e.Seed.Secret
	}
	if method == "" {
		method = http.MethodPost
	}
	h := http.Header{}
	switch ct {
	case "":
		h.Set("Content-Type", "application/json")
	case "-":
	default:
		h.Set("Content-Type", ct)
	}
	h.Set("User-Agent", testutil.UserAgentAlertmanager)
	if secret != "" {
		h.Set("Authorization", testutil.BearerAuth(secret))
	}
	maps.Copy(h, w.Header)
	return testutil.Do(e.T, nil, testutil.NewRequest(e.T, method, e.BaseURL()+path, w.Body, h))
}

// Post sends body to the seeded endpoint with valid credentials.
func (e *Env) Post(body []byte) testutil.Response {
	e.T.Helper()
	return e.Send(Webhook{Body: body})
}

// Eventually polls cond every few milliseconds until it holds or 15 s pass.
func Eventually(t *testing.T, cond func() bool, msg string) {
	t.Helper()
	require.Eventually(t, cond, 15*time.Second, 10*time.Millisecond, msg)
}

// Deliveries lists every delivery of the seeded endpoint, newest first.
func (e *Env) Deliveries() []domain.Delivery {
	e.T.Helper()
	return deliveriesOf(e.T, e.Store(), e.Seed.EndpointID)
}

func deliveriesOf(t *testing.T, st store.Store, endpointID string) []domain.Delivery {
	t.Helper()
	res, err := st.Outbox().List(t.Context(), store.DeliveryFilter{EndpointID: endpointID}, store.Page{Limit: 200})
	require.NoError(t, err)
	return res.Items
}

// Requests lists every request-log row of the seeded endpoint, newest first.
func (e *Env) Requests() []domain.RequestLog {
	e.T.Helper()
	res, err := e.Store().Requests().List(e.T.Context(), store.RequestFilter{EndpointID: e.Seed.EndpointID}, store.Page{Limit: 200})
	require.NoError(e.T, err)
	return res.Items
}

// WaitStatus waits until the delivery has the status and returns it with its
// attempt rows.
func (e *Env) WaitStatus(id string, want domain.DeliveryStatus) (domain.Delivery, []domain.Attempt) {
	e.T.Helper()
	var d domain.Delivery
	var at []domain.Attempt
	Eventually(e.T, func() bool {
		var err error
		d, at, err = e.Store().Outbox().Get(e.T.Context(), id)
		return err == nil && d.Status == want
	}, "delivery "+id+" never reached status "+string(want))
	return d, at
}

// OnlyDelivery waits for exactly one delivery to exist and returns its id.
func (e *Env) OnlyDelivery() string {
	e.T.Helper()
	var ds []domain.Delivery
	Eventually(e.T, func() bool { ds = e.Deliveries(); return len(ds) >= 1 }, "no delivery row appeared")
	require.Len(e.T, ds, 1)
	return ds[0].ID
}
