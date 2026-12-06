package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/config"
	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/store/sqlite"
)

const (
	fakeBotToken = "123456789:AAH-fake_bot_token_for_tests_0123456789"
	fakeChatID   = "-1001234567890"
	devHash      = "$2a$10$qERKHVTgYoUAV9007ybrfuBT02TaupTTE.cxdeo28/diWRBlcVs4q"
)

// telegramStub is a local Bot API: it records sendMessage calls and can hold the
// response until released.
type telegramStub struct {
	srv *httptest.Server

	mu       sync.Mutex
	calls    []stubCall
	hold     chan struct{} // when non-nil, responses wait for it to be closed
	received chan struct{} // receives one value per call
}

type stubCall struct {
	path string
	body map[string]any
}

func newTelegramStub(t *testing.T) *telegramStub {
	t.Helper()
	s := &telegramStub{received: make(chan struct{}, 16)}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		s.mu.Lock()
		s.calls = append(s.calls, stubCall{path: r.URL.Path, body: body})
		hold := s.hold
		s.mu.Unlock()
		s.received <- struct{}{}
		if hold != nil {
			<-hold
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":42}}`)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *telegramStub) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func (s *telegramStub) call(i int) stubCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[i]
}

func sliceConfig(t *testing.T, stub *telegramStub) *config.Config {
	t.Helper()
	cfg := testConfig()
	cfg.Database.Path = filepath.Join(patientTempDir(t), "relay.db")
	cfg.Admin.Username = "admin"
	cfg.Admin.PasswordHash = devHash
	cfg.Telegram.APIBaseURL = stub.srv.URL
	cfg.Queue.PollInterval = 50 * time.Millisecond
	cfg.Queue.Backoff.Initial = 100 * time.Millisecond
	cfg.Queue.Backoff.Max = time.Second
	cfg.Server.ShutdownTimeout = 10 * time.Second
	cfg.Server.Listen = "127.0.0.1:8080" // validate with a real port, then use an ephemeral one
	require.NoError(t, cfg.Validate())
	cfg.Server.Listen = "127.0.0.1:0"
	return cfg
}

func seedEndpoint(t *testing.T, cfg *config.Config) DevSeedResult {
	t.Helper()
	res, err := DevSeed(context.Background(), cfg, DevSeedOptions{ChatID: fakeChatID, BotToken: secrets.Secret(fakeBotToken)})
	require.NoError(t, err)
	return res
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "alertmanager", name))
	require.NoError(t, err)
	return b
}

func post(t *testing.T, url, secret string, body []byte) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func waitCalls(t *testing.T, stub *telegramStub, n int) {
	t.Helper()
	require.Eventually(t, func() bool { return stub.count() >= n }, 15*time.Second, 20*time.Millisecond)
}

func TestSlice_IngestDeliverMetricsAndDrain(t *testing.T) {
	t.Parallel()
	stub := newTelegramStub(t)
	cfg := sliceConfig(t, stub)
	cfg.Metrics.Enabled = true
	res := seedEndpoint(t, cfg)

	var logs syncBuf
	r, err := NewRunner(cfg, WithLogWriters(&logs, &logs))
	require.NoError(t, err)
	stop := startRunner(t, r)
	base := "http://" + r.Addrs()[0]
	body := fixture(t, "v4_firing.json")

	// Health and readiness.
	code, _ := get(t, base+"/healthz")
	assert.Equal(t, 200, code)
	require.Eventually(t, func() bool { c, _ := get(t, base+"/readyz"); return c == 200 }, 10*time.Second, 20*time.Millisecond)

	// Wrong secret and unknown endpoint are rejected.
	resp, _ := post(t, base+res.Path, "wrong-secret", body)
	assert.Equal(t, 401, resp.StatusCode)
	resp, _ = post(t, base+"/webhook/telegram/00000000000000000000000000000000", res.Secret, body)
	assert.Equal(t, 404, resp.StatusCode)

	// Accepted and delivered.
	resp, _ = post(t, base+res.Path, res.Secret, body)
	require.Equal(t, 202, resp.StatusCode)
	assert.NotEmpty(t, resp.Header.Get("X-Request-Id"))
	assert.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"), "security headers middleware is wired")
	waitCalls(t, stub, 1)
	c := stub.call(0)
	assert.Equal(t, "/bot"+fakeBotToken+"/sendMessage", c.path)
	assert.Equal(t, fakeChatID, fmt.Sprintf("%.0f", c.body["chat_id"]), "numeric chat ids go out as JSON numbers")
	assert.NotEmpty(t, c.body["text"])

	// An identical retry is collapsed by retry idempotency: no second message.
	resp, _ = post(t, base+res.Path, res.Secret, body)
	assert.Equal(t, 200, resp.StatusCode)

	// Metrics reflect the traffic.
	require.Eventually(t, func() bool {
		_, m := get(t, base+"/metrics")
		return strings.Contains(m, `alertrelay_deliveries_total{provider="telegram",result="delivered"} 1`)
	}, 10*time.Second, 50*time.Millisecond)
	_, m := get(t, base+"/metrics")
	assert.Contains(t, m, `alertrelay_webhook_requests_total{service="telegram",source="alertmanager",status="202"} 1`)
	assert.Contains(t, m, `alertrelay_webhook_auth_failures_total{reason="invalid",service="telegram"} 1`)

	require.NoError(t, stop())
	assert.Equal(t, 1, stub.count(), "the retry must not produce a second message")

	// Neither the bearer secret nor the bot token reached the log.
	for _, leak := range []string{res.Secret, fakeBotToken, "AAH-fake_bot_token"} {
		assert.NotContains(t, logs.String(), leak)
	}
	assert.Contains(t, logs.String(), `"msg":"listening"`)
}

func TestSlice_ShutdownWaitsForInflightSend(t *testing.T) {
	t.Parallel()
	stub := newTelegramStub(t)
	stub.hold = make(chan struct{})
	cfg := sliceConfig(t, stub)
	res := seedEndpoint(t, cfg)

	r, err := NewRunner(cfg, WithLogWriters(&syncBuf{}, &syncBuf{}))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	select {
	case <-r.Started():
	case err := <-done:
		t.Fatalf("runner exited before start: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("runner did not start")
	}
	base := "http://" + r.Addrs()[0]

	resp, _ := post(t, base+res.Path, res.Secret, fixture(t, "v4_firing.json"))
	require.Equal(t, 202, resp.StatusCode)
	<-stub.received // the send is in flight now

	cancel() // SIGTERM equivalent
	select {
	case err := <-done:
		t.Fatalf("Run returned while a send was still in flight: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	close(stub.hold) // the send completes
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after the in-flight send finished")
	}

	// The delivery was settled as delivered before the store closed.
	st, err := sqlite.Open(context.Background(), sqlite.Options{Path: cfg.Database.Path})
	require.NoError(t, err)
	defer st.Close()
	stats, err := st.Outbox().Stats(context.Background())
	require.NoError(t, err)
	assert.Zero(t, stats.Pending+stats.Leased, "nothing left pending or leased: %+v", stats)
	assert.Equal(t, 1, stub.count())
}

func TestSlice_StartupFailsWhenStoredKeyIsNotConfigured(t *testing.T) {
	t.Parallel()
	stub := newTelegramStub(t)
	cfg := sliceConfig(t, stub)
	seedEndpoint(t, cfg) // sealed with k1

	cfg.Crypto.ActiveKeyID = "k2"
	cfg.Crypto.Keys = map[string]secrets.Secret{"k2": "YWxlcnQtcmVsYXktZGV2LW9ubHkta2V5LTAwMDAwMSE="}
	r, err := NewRunner(cfg, WithLogWriters(&syncBuf{}, &syncBuf{}))
	require.NoError(t, err)
	err = r.Run(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), `secret key "k1" is referenced by stored data but not configured`)
	assert.False(t, r.Ready())
}

func TestSlice_PostgresWithoutDSNFailsToStart(t *testing.T) {
	t.Parallel()
	cfg := sliceConfig(t, newTelegramStub(t))
	cfg.Database.Driver = "postgres"
	r, err := NewRunner(cfg, WithLogWriters(&syncBuf{}, &syncBuf{}))
	require.NoError(t, err)
	err = r.Run(context.Background())
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrNotWired)
}

func TestSlice_AdminHashChangeRevokesSessionsMarker(t *testing.T) {
	t.Parallel()
	stub := newTelegramStub(t)
	cfg := sliceConfig(t, stub)

	run := func() {
		r, err := NewRunner(cfg, WithLogWriters(&syncBuf{}, &syncBuf{}))
		require.NoError(t, err)
		stop := startRunner(t, r)
		require.NoError(t, stop())
	}
	fingerprint := func() string {
		st, err := sqlite.Open(context.Background(), sqlite.Options{Path: cfg.Database.Path})
		require.NoError(t, err)
		defer st.Close()
		raw, err := st.Settings().Get(context.Background(), adminHashSetting)
		require.NoError(t, err)
		var fp string
		require.NoError(t, json.Unmarshal(raw, &fp))
		return fp
	}

	run()
	first := fingerprint()
	assert.Len(t, first, 64)
	run()
	assert.Equal(t, first, fingerprint(), "same hash keeps the fingerprint")

	cfg.Admin.PasswordHash = "$2a$10$abcdefghijklmnopqrstuuABCDEFGHIJKLMNOPQRSTUVWXYZ012346"
	run()
	assert.NotEqual(t, first, fingerprint(), "a changed hash stores a new fingerprint")
}

func TestSlice_ReadinessReflectsDatabase(t *testing.T) {
	t.Parallel()
	stub := newTelegramStub(t)
	cfg := sliceConfig(t, stub)
	r, err := NewRunner(cfg, WithLogWriters(&syncBuf{}, &syncBuf{}))
	require.NoError(t, err)
	stop := startRunner(t, r)
	base := "http://" + r.Addrs()[0]
	require.Eventually(t, func() bool { c, _ := get(t, base+"/readyz"); return c == 200 }, 10*time.Second, 20*time.Millisecond)
	assert.NotNil(t, r.Store())
	assert.NotNil(t, r.Providers())
	assert.NotNil(t, r.Sources())
	assert.NotNil(t, r.Queue())
	_, ok := r.Providers().Get("telegram")
	assert.True(t, ok)
	r.InvalidateEndpoint("anything") // must not panic
	require.NoError(t, stop())
}

func TestDevSeed_ReseedConflictAndNoTokenLeak(t *testing.T) {
	t.Parallel()
	cfg := sliceConfig(t, newTelegramStub(t))
	res := seedEndpoint(t, cfg)
	assert.Len(t, res.EndpointID, 32)
	assert.NotEmpty(t, res.Secret)
	assert.NotContains(t, res.Path+res.ConnectionID, fakeBotToken)

	_, err := DevSeed(context.Background(), cfg, DevSeedOptions{ChatID: fakeChatID, BotToken: secrets.Secret(fakeBotToken)})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already exists")
	assert.NotContains(t, err.Error(), fakeBotToken)

	_, err = DevSeed(context.Background(), cfg, DevSeedOptions{Name: "x", ChatID: "not a chat", BotToken: secrets.Secret(fakeBotToken)})
	require.Error(t, err)
	_, err = DevSeed(context.Background(), cfg, DevSeedOptions{Name: "y", ChatID: fakeChatID})
	require.Error(t, err)
}

func TestDevBaseURL(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	assert.Equal(t, "http://localhost:8080", DevBaseURL(cfg))
	cfg.Server.Listen = "127.0.0.1:9000"
	assert.Equal(t, "http://127.0.0.1:9000", DevBaseURL(cfg))
	cfg.Server.PublicURL = "https://relay.example.com/"
	assert.Equal(t, "https://relay.example.com", DevBaseURL(cfg))
}

func seedSource(t *testing.T, cfg *config.Config, name string, src domain.SourceKind) DevSeedResult {
	t.Helper()
	res, err := DevSeed(context.Background(), cfg, DevSeedOptions{
		Name: name, Source: src, ChatID: fakeChatID, BotToken: secrets.Secret(fakeBotToken),
	})
	require.NoError(t, err)
	return res
}

func sourceFixture(t *testing.T, dir, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", dir, name))
	require.NoError(t, err)
	return b
}

// TestSlice_GrafanaAndAutoEndpoints posts the Grafana fixture to a
// source=grafana and a source=auto endpoint, and an Alertmanager fixture to the
// auto endpoint (generic-am fallback is supplied by the Alertmanager parser).
func TestSlice_GrafanaAndAutoEndpoints(t *testing.T) {
	t.Parallel()
	stub := newTelegramStub(t)
	cfg := sliceConfig(t, stub)
	graf := seedSource(t, cfg, "graf", domain.SourceGrafana)
	auto := seedSource(t, cfg, "auto", domain.SourceAuto)

	r, err := NewRunner(cfg, WithLogWriters(&syncBuf{}, &syncBuf{}))
	require.NoError(t, err)
	stop := startRunner(t, r)
	base := "http://" + r.Addrs()[0]
	require.Eventually(t, func() bool { c, _ := get(t, base+"/readyz"); return c == 200 }, 10*time.Second, 20*time.Millisecond)

	grafBody := sourceFixture(t, "grafana", "firing.json")
	resp, _ := post(t, base+graf.Path, graf.Secret, grafBody)
	require.Equal(t, 202, resp.StatusCode)
	waitCalls(t, stub, 1)

	resp, _ = post(t, base+auto.Path, auto.Secret, grafBody)
	require.Equal(t, 202, resp.StatusCode, "auto endpoint detects a Grafana payload")
	waitCalls(t, stub, 2)

	resp, _ = post(t, base+auto.Path, auto.Secret, sourceFixture(t, "alertmanager", "v4_firing.json"))
	require.Equal(t, 202, resp.StatusCode, "auto endpoint detects an Alertmanager payload")
	waitCalls(t, stub, 3)

	// A payload of the wrong shape for a pinned source is rejected, not delivered.
	resp, _ = post(t, base+graf.Path, graf.Secret, []byte(`{"not":"grafana"`))
	assert.GreaterOrEqual(t, resp.StatusCode, 400)
	assert.Less(t, resp.StatusCode, 500)

	require.NoError(t, stop())
	assert.Equal(t, 3, stub.count())
}

func TestDevSeed_RejectsUnknownSource(t *testing.T) {
	t.Parallel()
	cfg := sliceConfig(t, newTelegramStub(t))
	_, err := DevSeed(context.Background(), cfg, DevSeedOptions{
		Source: "nagios", ChatID: fakeChatID, BotToken: secrets.Secret(fakeBotToken),
	})
	require.ErrorContains(t, err, "unknown source")
}
