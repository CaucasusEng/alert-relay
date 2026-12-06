package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/render"
	"github.com/NoobforAl/alert-relay/internal/store"
)

var testNow = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

// fixture reads a file of the repository-level testdata directory.
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", name))
	require.NoError(t, err)
	return b
}

type fakeOutbox struct {
	store.OutboxRepo
	mu      sync.Mutex
	batches []store.EnqueueBatch
	seen    map[string]bool // dedupe keys already stored
	err     error
}

func (o *fakeOutbox) Enqueue(_ context.Context, b store.EnqueueBatch) (store.EnqueueResult, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err != nil {
		return store.EnqueueResult{}, o.err
	}
	o.batches = append(o.batches, b)
	if o.seen == nil {
		o.seen = map[string]bool{}
	}
	var res store.EnqueueResult
	for _, it := range b.Items {
		if o.seen[it.Delivery.DedupeKey] {
			res.Duplicates++
			continue
		}
		o.seen[it.Delivery.DedupeKey] = true
		res.Inserted = append(res.Inserted, it.Delivery.ID)
	}
	return res, nil
}

func (o *fakeOutbox) last(t *testing.T) store.EnqueueBatch {
	t.Helper()
	o.mu.Lock()
	defer o.mu.Unlock()
	require.NotEmpty(t, o.batches)
	return o.batches[len(o.batches)-1]
}

type fakeRules struct {
	store.RuleRepo
	rules []domain.Rule
	err   error
	calls int
}

func (r *fakeRules) List(context.Context, string) ([]domain.Rule, error) {
	r.calls++
	return r.rules, r.err
}

type fakeRequests struct {
	store.RequestRepo
	mu   sync.Mutex
	rows []domain.RequestLog
	err  error
}

func (r *fakeRequests) Insert(_ context.Context, l domain.RequestLog) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows = append(r.rows, l)
	return r.err
}

type fakeStore struct {
	outbox   *fakeOutbox
	rules    *fakeRules
	requests *fakeRequests
}

func newFakeStore() *fakeStore {
	return &fakeStore{outbox: &fakeOutbox{}, rules: &fakeRules{}, requests: &fakeRequests{}}
}

func (s *fakeStore) Rules() store.RuleRepo       { return s.rules }
func (s *fakeStore) Outbox() store.OutboxRepo    { return s.outbox }
func (s *fakeStore) Requests() store.RequestRepo { return s.requests }

type fakeMetrics struct {
	mu     sync.Mutex
	events []string
}

func (m *fakeMetrics) add(s string) { m.mu.Lock(); m.events = append(m.events, s); m.mu.Unlock() }
func (m *fakeMetrics) has(s string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Contains(m.events, s)
}
func (m *fakeMetrics) ParseError(src, reason string) { m.add("parse_error:" + src + ":" + reason) }
func (m *fakeMetrics) DetectOutcome(o string)        { m.add("detect:" + o) }
func (m *fakeMetrics) DedupeHit(kind string, n int)  { m.add("dedupe:" + kind + ":" + itoa(n)) }
func (m *fakeMetrics) RenderDuration(p string, _ time.Duration) {
	m.add("render_duration:" + p)
}
func (m *fakeMetrics) RenderEvent(e string) { m.add("render_event:" + e) }

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// fakeEngine records requests and returns a canned result.
type fakeEngine struct {
	mu     sync.Mutex
	reqs   []render.Request
	result render.Result
	err    error
}

func (e *fakeEngine) Render(ctx context.Context, r render.Request) (render.Result, error) {
	return e.RenderOrFallback(ctx, r)
}

func (e *fakeEngine) RenderOrFallback(_ context.Context, r render.Request) (render.Result, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.reqs = append(e.reqs, r)
	if e.err != nil {
		return render.Result{}, e.err
	}
	res := e.result
	if res.Text == "" {
		res.Text = "rendered:" + r.Template
		res.Dialect = r.Dialect
	}
	return res, nil
}

func (e *fakeEngine) Validate(string) ([]render.Warning, error) { return nil, nil }

func (e *fakeEngine) last(t *testing.T) render.Request {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	require.NotEmpty(t, e.reqs)
	return e.reqs[len(e.reqs)-1]
}

// fakeProvider is a minimal provider. dialectProvider adds DialectResolver.
type fakeProvider struct{ name string }

func (p fakeProvider) Name() string                               { return p.name }
func (p fakeProvider) ValidateConfig(json.RawMessage) error       { return nil }
func (p fakeProvider) DefaultTemplate(s domain.SourceKind) string { return "default-for-" + string(s) }
func (p fakeProvider) MaxMessageLength() int                      { return 4096 }
func (p fakeProvider) Escape(s string) string                     { return "esc(" + s + ")" }
func (p fakeProvider) Send(context.Context, provider.Destination, provider.Message) (provider.Result, error) {
	return provider.Result{}, errors.New("not used")
}

type dialectProvider struct{ fakeProvider }

func (dialectProvider) Dialect(cfg json.RawMessage) domain.Dialect {
	var c struct {
		ParseMode string `json:"parse_mode"`
	}
	_ = json.Unmarshal(cfg, &c)
	if c.ParseMode == "HTML" {
		return domain.DialectTelegramHTML
	}
	return domain.DialectPlain
}

func registry(t *testing.T, ps ...provider.Provider) provider.Registry {
	t.Helper()
	reg := provider.NewRegistry()
	for _, p := range ps {
		require.NoError(t, reg.Register(p, provider.Meta{}))
	}
	return reg
}

// fakeParser returns a fixed Parsed or error.
type fakeParser struct {
	parsed Parsed
	err    error
}

func (p fakeParser) Parse(context.Context, Request) (Parsed, error) { return p.parsed, p.err }

// fakeRouter returns fixed plans.
type fakeRouter struct{ plans []domain.DeliveryPlan }

func (r fakeRouter) Resolve(domain.Endpoint, []domain.Rule, domain.AlertGroup, time.Time) []domain.DeliveryPlan {
	return r.plans
}

// fakeSuppressor returns a scripted result and counts calls.
type fakeSuppressor struct {
	mu    sync.Mutex
	calls int
	got   []domain.DeliveryPlan
	fn    func(plans []domain.DeliveryPlan) (SuppressResult, error)
}

func (s *fakeSuppressor) Filter(_ context.Context, _ domain.Endpoint, plans []domain.DeliveryPlan, _ time.Time) (SuppressResult, error) {
	s.mu.Lock()
	s.calls++
	s.got = plans
	s.mu.Unlock()
	return s.fn(plans)
}

// fakeRenderer renders "text:<rule name>".
type fakeRenderer struct {
	err error
}

func (r fakeRenderer) Render(_ context.Context, _ domain.Endpoint, plan domain.DeliveryPlan) (Rendered, error) {
	if r.err != nil {
		return Rendered{}, r.err
	}
	return Rendered{Plan: plan, Result: render.Result{Text: "text:" + plan.RuleName, Dialect: domain.DialectPlain}}, nil
}

func testEndpoint() domain.Endpoint {
	return domain.Endpoint{
		ID:           "ep1",
		Name:         "Ops",
		Source:       domain.SourceAlertmanager,
		Service:      "telegram",
		ConnectionID: "conn1",
		Destination:  json.RawMessage(`{"chat_id":"42"}`),
		Enabled:      true,
	}
}

func testRequest(body []byte) Request {
	return Request{
		RequestID:  "req-1",
		Endpoint:   testEndpoint(),
		Header:     http.Header{"User-Agent": []string{"Alertmanager/0.28"}},
		Body:       body,
		RemoteIP:   "10.0.0.1",
		Method:     http.MethodPost,
		ReceivedAt: testNow,
	}
}
