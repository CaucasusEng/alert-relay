package ingest_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/httpapi/ingest"
	"github.com/NoobforAl/alert-relay/internal/httpapi/middleware"
	"github.com/NoobforAl/alert-relay/internal/pipeline"
	"github.com/NoobforAl/alert-relay/internal/ratelimit"
	"github.com/NoobforAl/alert-relay/internal/store"
)

const (
	epID      = "0123456789abcdef0123456789abcdef"
	secretNew = "fake-primary-secret-0001"
	secretOld = "fake-previous-secret-0002"
	basicUser = "grafana"
)

var epoch = time.Unix(1_700_000_000, 0)

// ---- fakes ----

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

type fakeEndpoints struct {
	mu    sync.Mutex
	eps   map[string]domain.Endpoint
	err   error
	gets  atomic.Int64
	delay chan struct{} // when non-nil, Get blocks until closed
}

func (f *fakeEndpoints) Get(_ context.Context, id string) (domain.Endpoint, error) {
	f.gets.Add(1)
	if f.delay != nil {
		<-f.delay
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return domain.Endpoint{}, f.err
	}
	ep, ok := f.eps[id]
	if !ok {
		return domain.Endpoint{}, store.ErrNotFound
	}
	return ep, nil
}

func (f *fakeEndpoints) put(ep domain.Endpoint) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.eps[ep.ID] = ep
}

type fakeSecrets struct {
	mu   sync.Mutex
	rows []domain.EndpointSecret
	err  error
	n    atomic.Int64
}

func (f *fakeSecrets) Active(_ context.Context, _ string, _ time.Time) ([]domain.EndpointSecret, error) {
	f.n.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.EndpointSecret(nil), f.rows...), f.err
}

func (f *fakeSecrets) set(rows ...domain.EndpointSecret) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = rows
}

// fakeBox "decrypts" a blob to itself when key id and AAD are the expected ones.
type fakeBox struct{}

func (fakeBox) ActiveKeyID() string   { return "k1" }
func (fakeBox) HasKey(id string) bool { return id == "k1" }
func (fakeBox) Seal([]byte, string) (string, []byte, error) {
	return "", nil, errors.New("not used")
}

func (fakeBox) Open(keyID string, blob []byte, aad string) ([]byte, error) {
	if keyID != "k1" {
		return nil, errors.New("unknown key")
	}
	row, ok := strings.CutPrefix(aad, "endpoint_secrets|secret_blob|")
	if !ok || row == "" {
		return nil, errors.New("bad aad")
	}
	return blob, nil
}

func secretRow(id, label, plain string, expires time.Time) domain.EndpointSecret {
	return domain.EndpointSecret{
		ID: id, EndpointID: epID, Label: label, ExpiresAt: expires,
		Enc: domain.EncryptedSecret{KeyID: "k1", Blob: []byte(plain)},
	}
}

type fakePipeline struct {
	mu    sync.Mutex
	calls []pipeline.Request
	out   pipeline.Outcome
	err   error
	hook  func()
}

func (f *fakePipeline) Handle(_ context.Context, req pipeline.Request) (pipeline.Outcome, error) {
	f.mu.Lock()
	f.calls = append(f.calls, req)
	f.mu.Unlock()
	if f.hook != nil {
		f.hook()
	}
	return f.out, f.err
}

func (f *fakePipeline) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakePipeline) last() pipeline.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1]
}

type fakeQueue struct {
	depth atomic.Int64
	wakes atomic.Int64
}

func (q *fakeQueue) Depth() int64 { return q.depth.Load() }
func (q *fakeQueue) Wake()        { q.wakes.Add(1) }

type fakeMetrics struct {
	mu       sync.Mutex
	requests []string
	failures []string
	limits   []string
	tagDrops []string
}

func (m *fakeMetrics) WebhookRequest(service, source string, status int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests = append(m.requests, service+"/"+source+"/"+strconv.Itoa(status))
}

func (m *fakeMetrics) AuthFailure(service, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failures = append(m.failures, service+"/"+reason)
}

func (m *fakeMetrics) RateLimitRejection(scope string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.limits = append(m.limits, scope)
}

func (m *fakeMetrics) snapshot() (requests, failures, limits []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.requests...), append([]string(nil), m.failures...), append([]string(nil), m.limits...)
}

// ---- environment ----

type env struct {
	clock    *fakeClock
	eps      *fakeEndpoints
	secs     *fakeSecrets
	pipe     *fakePipeline
	queue    *fakeQueue
	metrics  *fakeMetrics
	logs     *bytes.Buffer
	handler  *ingest.Handler
	server   http.Handler // full middleware stack around the mux
	throttle *ratelimit.FailureThrottle
	loaded   []string
}

type envOpt func(*envConfig)

type envConfig struct {
	cfg  ingest.Config
	ep   domain.Endpoint
	rows []domain.EndpointSecret
}

func defaultEndpoint() domain.Endpoint {
	return domain.Endpoint{
		ID: epID, OwnerID: domain.DefaultOwnerID, Name: "n", Source: domain.SourceAlertmanager, Service: "telegram",
		Enabled: true, Auth: domain.EndpointAuth{Mode: domain.AuthBearer},
	}
}

func withEndpoint(f func(*domain.Endpoint)) envOpt { return func(c *envConfig) { f(&c.ep) } }
func withConfig(f func(*ingest.Config)) envOpt     { return func(c *envConfig) { f(&c.cfg) } }
func withSecrets(rows ...domain.EndpointSecret) envOpt {
	return func(c *envConfig) { c.rows = rows }
}

func newEnv(t *testing.T, opts ...envOpt) *env {
	t.Helper()
	e := &env{
		clock:   &fakeClock{t: epoch},
		pipe:    &fakePipeline{out: pipeline.Outcome{Kind: pipeline.OutcomeAccepted, DeliveryIDs: []string{"d1", "d2"}}},
		queue:   &fakeQueue{},
		metrics: &fakeMetrics{},
		logs:    &bytes.Buffer{},
		secs:    &fakeSecrets{},
	}
	e.throttle = ratelimit.NewFailureThrottle(5, e.clock.Now)
	logger := slog.New(slog.NewJSONHandler(&syncWriter{w: e.logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))

	ec := &envConfig{
		ep:   defaultEndpoint(),
		rows: []domain.EndpointSecret{secretRow("s1", "primary", secretNew, time.Time{})},
		cfg: ingest.Config{
			Box: fakeBox{}, Pipeline: e.pipe, Throttle: e.throttle, Queue: e.queue, Metrics: e.metrics,
			ProviderRegistered: func(s string) bool { return s == "telegram" || s == "whatsapp" },
			Logger:             logger, Now: e.clock.Now,
			RequireContentType: true,
			CacheTTL:           15 * time.Second,
			MaxQueueDepth:      5000,
			RetryAfter:         30 * time.Second,
			OnSecretLoaded:     func(s string) { e.loaded = append(e.loaded, s) },
		},
	}
	for _, o := range opts {
		o(ec)
	}
	e.eps = &fakeEndpoints{eps: map[string]domain.Endpoint{ec.ep.ID: ec.ep}}
	e.secs.set(ec.rows...)
	ec.cfg.Endpoints, ec.cfg.Secrets = e.eps, e.secs

	h, err := ingest.New(ec.cfg)
	require.NoError(t, err)
	e.handler = h

	mux := http.NewServeMux()
	h.Register(mux)
	e.server = middleware.Recover(logger)(middleware.RequestID(logger)(middleware.AccessLog(logger, nil)(middleware.SecurityHeaders(false)(mux))))
	return e
}

// syncWriter serialises writes so concurrent requests can share one buffer.
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// ---- request building ----

type reqSpec struct {
	method  string
	path    string
	headers map[string]string
	body    string
	// length overrides ContentLength (-1 = unknown) when set via hasLength.
	length    int64
	hasLength bool
	remote    string
	reader    io.Reader
}

func hook(path string) string { return "/webhook/telegram/" + path }

func (s reqSpec) build() *http.Request {
	method := s.method
	if method == "" {
		method = http.MethodPost
	}
	path := s.path
	if path == "" {
		path = hook(epID)
	}
	var body io.Reader = strings.NewReader(s.body)
	if s.reader != nil {
		body = s.reader
	}
	r := httptest.NewRequest(method, path, body)
	for k, v := range s.headers {
		r.Header.Set(k, v)
	}
	if _, ok := s.headers["Content-Type"]; !ok {
		r.Header.Set("Content-Type", "application/json")
	}
	if s.hasLength {
		r.ContentLength = s.length
	}
	if s.remote != "" {
		r.RemoteAddr = s.remote
	}
	return r
}

type response struct {
	Code    int
	Body    string
	Headers http.Header
}

func (e *env) do(s reqSpec) response {
	rec := httptest.NewRecorder()
	e.server.ServeHTTP(rec, s.build())
	return response{Code: rec.Code, Body: rec.Body.String(), Headers: rec.Header()}
}

func (r response) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(r.Body), &m), r.Body)
	return m
}

func bearer(secret string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + secret}
}

func hmacHex(key, ts, body string) string {
	m := hmac.New(sha256.New, []byte(key))
	if ts != "" {
		m.Write([]byte(ts + ":"))
	}
	m.Write([]byte(body))
	return hex.EncodeToString(m.Sum(nil))
}

const goodBody = `{"receiver":"x","status":"firing","alerts":[{"status":"firing"}]}`

func encodeBase64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// TagsDropped records dropped webhook tags (the optional tag metrics surface).
func (m *fakeMetrics) TagsDropped(reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tagDrops = append(m.tagDrops, reason)
}

func (m *fakeMetrics) drops() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.tagDrops...)
}
