package e2e

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/config"
	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/queue/queuetest"
	"github.com/NoobforAl/alert-relay/internal/secrets"
)

// redisCanary is a fake Redis password: it must never reach a log, the admin
// status or a metric.
const redisCanary = "redis-password-canary-0123456789"

// queueBackend reads queue.backend of GET /api/v1/system/status.
func queueBackend(t *testing.T, a *adminClient) map[string]any {
	t.Helper()
	code, body := a.call(http.MethodGet, "/api/v1/system/status", nil)
	require.Equal(t, http.StatusOK, code)
	q, _ := body["queue"].(map[string]any)
	require.NotNil(t, q, "status has a queue object")
	b, _ := q["backend"].(map[string]any)
	require.NotNil(t, b, "status has queue.backend")
	return b
}

func scrape(t *testing.T, e *Env) string {
	t.Helper()
	h := e.Runner().Metrics().Handler()
	require.NotNil(t, h, "metrics are enabled")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return rec.Body.String()
}

func metricsOn(c *config.Config) {
	c.Metrics.Enabled = true
	c.Metrics.Token = secrets.Secret("0123456789abcdef-test-token")
}

func TestRedis_BackendIsReportedAndRedisHoldsOnlyIDs(t *testing.T) {
	t.Parallel()
	addr := queuetest.RedisAddr(t)
	prefix := queuetest.UniquePrefix(t)
	e := NewEnv(t, plainCookies, metricsOn, RedisAt(addr, prefix), func(c *config.Config) { c.Queue.Redis.Password = "" })
	t.Cleanup(func() { queuetest.Flush(t, addr, prefix) })
	e.Start()
	a := e.adminLogin()

	b := queueBackend(t, a)
	assert.Equal(t, "redis", b["driver"])
	assert.Equal(t, true, b["up"])
	assert.Contains(t, scrape(t, e), `alertrelay_queue_backend_up{backend="redis"} 1`)

	for i := range 5 {
		require.Equal(t, http.StatusAccepted, e.Post(distinctFiring(t, i)).Status)
	}
	waitTelegram(t, e, 5)
	Eventually(t, func() bool {
		st, err := e.Store().Outbox().Stats(t.Context())
		return err == nil && st.Pending+st.Leased == 0
	}, "deliveries did not settle")
	for _, k := range queuetest.Keys(t, addr, prefix) {
		assert.Equal(t, prefix+"due", k, "the key layout is exactly <prefix>due")
	}
	assert.Zero(t, queuetest.ZCard(t, addr, prefix), "delivered rows are removed from Redis")
}

func TestRedis_LocalDriverReportsItselfInTheStatus(t *testing.T) {
	t.Parallel()
	e := NewEnv(t, plainCookies, metricsOn)
	e.Start()
	b := queueBackend(t, e.adminLogin())
	assert.Equal(t, "local", b["driver"])
	assert.Equal(t, true, b["up"])
	assert.NotContains(t, scrape(t, e), "alertrelay_queue_backend_up", "the local driver exports no backend gauge")
}

func TestRedis_TLSWithPrivateCAThroughTheApplication(t *testing.T) {
	t.Parallel()
	srv := queuetest.StartTLSServer(t)
	e := NewEnv(t, plainCookies, metricsOn, RedisAt(srv.Addr, queuetest.UniquePrefix(t)), func(c *config.Config) {
		c.Queue.Redis.TLS.Enabled = true
		c.Queue.Redis.TLS.CAFile = srv.CAFile
		c.Queue.Redis.TLS.ServerName = srv.ServerName
		c.Queue.Redis.DialTimeout, c.Queue.Redis.ReadTimeout, c.Queue.Redis.WriteTimeout = 2*time.Second, 2*time.Second, 2*time.Second
	})
	e.Start()
	for i := range 3 {
		require.Equal(t, http.StatusAccepted, e.Post(distinctFiring(t, i)).Status)
	}
	waitTelegram(t, e, 3)
	b := queueBackend(t, e.adminLogin())
	assert.Equal(t, true, b["up"], "TLS with the private CA works end to end: %v", b["detail"])
	assert.Contains(t, scrape(t, e), `alertrelay_queue_backend_up{backend="redis"} 1`)
}

func TestRedis_TLSWithTheWrongCAIsReportedNotFatal(t *testing.T) {
	t.Parallel()
	srv, other := queuetest.StartTLSServer(t), queuetest.StartTLSServer(t)
	e := NewEnv(t, plainCookies, RedisAt(srv.Addr, queuetest.UniquePrefix(t)), func(c *config.Config) {
		c.Queue.Redis.TLS.Enabled = true
		c.Queue.Redis.TLS.CAFile = other.CAFile // not the CA that signed srv
		c.Queue.Redis.TLS.ServerName = srv.ServerName
		c.Queue.Redis.DialTimeout, c.Queue.Redis.ReadTimeout, c.Queue.Redis.WriteTimeout = 2*time.Second, 2*time.Second, 2*time.Second
	})
	e.Start()
	require.Equal(t, http.StatusAccepted, e.Post(distinctFiring(t, 0)).Status)
	waitTelegram(t, e, 1) // delivered through the database
	b := queueBackend(t, e.adminLogin())
	assert.Equal(t, false, b["up"])
	assert.Contains(t, b["detail"], "certificate")
}

func closedPort(t *testing.T) string {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())
	return addr
}

func TestRedis_UnreachableAtStartDegradesToDatabasePolling(t *testing.T) {
	t.Parallel()
	e := NewEnv(t, plainCookies, metricsOn, RedisAt(closedPort(t), "t-down:"), func(c *config.Config) {
		c.Queue.Redis.Password = secrets.Secret(redisCanary)
	})
	e.Start() // an unreachable Redis is not a start-up error
	a := e.adminLogin()

	// Readiness stays OK: the database is the source of truth.
	assert.True(t, e.Runner().Ready())
	resp, err := http.Get(e.BaseURL() + "/readyz")
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	// Alerts are accepted and delivered by database polling.
	for i := range 4 {
		require.Equal(t, http.StatusAccepted, e.Post(distinctFiring(t, i)).Status)
	}
	waitTelegram(t, e, 4)
	Eventually(t, func() bool {
		st, err := e.Store().Outbox().Stats(t.Context())
		return err == nil && st.Pending+st.Leased == 0
	}, "deliveries did not settle")
	assert.Len(t, e.TG.Sends(), 4, "each alert is sent exactly once")

	b := queueBackend(t, a)
	assert.Equal(t, "redis", b["driver"])
	assert.Equal(t, false, b["up"])
	detail, _ := b["detail"].(string)
	assert.NotEmpty(t, detail, "the status says what is wrong")
	assert.NotContains(t, detail, redisCanary)

	m := scrape(t, e)
	assert.Contains(t, m, `alertrelay_queue_backend_up{backend="redis"} 0`)
	assert.Regexp(t, `alertrelay_queue_backend_errors_total\{op="(ping|take)"\} [1-9]`, m)
	assert.NotContains(t, m, redisCanary)

	logs := e.Logs.String()
	assert.Contains(t, logs, "queue backend unreachable", "a warning is logged")
	assert.Equal(t, 1, strings.Count(logs, "queue backend unreachable"), "and rate limited")
	assert.NotContains(t, logs, redisCanary, "the Redis password never reaches a log")
}

// secondInstance returns a second application on the same configuration, the
// same database and the same fake Telegram (a second replica of the service).
func secondInstance(t *testing.T, e *Env) *Env {
	t.Helper()
	cfg := *e.Cfg
	cfg.Server.Listen = "127.0.0.1:0"
	e2 := &Env{T: t, Cfg: &cfg, TG: e.TG, Seed: e.Seed, Logs: &SyncBuf{}}
	t.Cleanup(func() {
		if e2.runner != nil {
			_ = e2.Stop()
		}
	})
	return e2
}

const multiN = 40

// fastLimits lifts the per-instance Telegram pacing (the limiter is per process
// and the seeded chat is a group) so the tests measure the queue, not the pacing.
func fastLimits(c *config.Config) {
	c.RateLimits.Telegram.ChatPerSec = 5
	c.RateLimits.Telegram.ChatBurst = 10
	c.RateLimits.Telegram.GroupPerMin = 60
	c.RateLimits.Telegram.GroupBurst = 20
}

// postAll posts alerts [from,to) alternately to the two instances.
func postAll(t *testing.T, from, to int, es ...*Env) {
	t.Helper()
	for i := from; i < to; i++ {
		resp := es[i%len(es)].Post(distinctFiring(t, i))
		require.Equal(t, http.StatusAccepted, resp.Status, resp.String())
	}
}

// requireDeliveredOnce asserts n deliveries, all delivered, and exactly n
// sends to the fake Telegram.
func requireDeliveredOnce(t *testing.T, e *Env, n int) {
	t.Helper()
	Eventually(t, func() bool {
		st, err := e.Store().Outbox().Stats(t.Context())
		return err == nil && st.Pending+st.Leased == 0 && len(e.Deliveries()) == n
	}, "not every delivery settled")
	for _, d := range e.Deliveries() {
		assert.Equal(t, domain.DeliveryDelivered, d.Status)
	}
	// Give a duplicate a moment to show up before counting.
	time.Sleep(500 * time.Millisecond)
	assert.Len(t, e.TG.Sends(), n, "every alert reaches Telegram exactly once")
}

func TestRedisMultiInstance_PostgresDeliversEachAlertExactlyOnce(t *testing.T) {
	t.Parallel()
	pg := Postgres(t)
	e1 := NewEnv(t, pg, Redis(t), fastLimits, func(c *config.Config) { c.Queue.Workers = 3 })
	e2 := secondInstance(t, e1)
	e1.Start()
	e2.Start()

	postAll(t, 0, multiN, e1, e2)
	waitTelegram(t, e1, multiN)
	requireDeliveredOnce(t, e1, multiN)
	for _, e := range []*Env{e1, e2} {
		assert.Equal(t, "redis", e.Runner().Queue().BackendStatus().Driver)
		assert.True(t, backendUp(e))
	}
}

func TestRedisMultiInstance_KillingRedisMidRunLosesNothingAndRecovers(t *testing.T) {
	t.Parallel()
	srv := queuetest.StartServer(t)
	pg := Postgres(t)
	e1 := NewEnv(t, pg, RedisAt(srv.Addr, queuetest.UniquePrefix(t)), fastLimits, func(c *config.Config) {
		c.Queue.Workers = 3
		c.Queue.PollInterval = 100 * time.Millisecond
	})
	e2 := secondInstance(t, e1)
	e1.Start()
	e2.Start()

	postAll(t, 0, multiN/3, e1, e2)
	waitTelegram(t, e1, multiN/3)

	srv.Stop() // Redis is killed; its data is gone
	postAll(t, multiN/3, 2*multiN/3, e1, e2)
	waitTelegram(t, e1, 2*multiN/3) // database polling keeps delivering

	srv.Start() // Redis comes back empty
	postAll(t, 2*multiN/3, multiN, e1, e2)
	waitTelegram(t, e1, multiN)
	requireDeliveredOnce(t, e1, multiN)

	// Both instances notice the recovery.
	for _, e := range []*Env{e1, e2} {
		Eventually(t, func() bool { return backendUp(e) }, "an instance did not resume Redis dispatch")
	}
}

func backendUp(e *Env) bool { return e.Runner().Queue().BackendStatus().Up }
