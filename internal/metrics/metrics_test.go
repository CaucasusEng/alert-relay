package metrics

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/tags"
)

func scrape(t *testing.T, r Recorder) string {
	t.Helper()
	require.NotNil(t, r.Handler())
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	return rec.Body.String()
}

func defaultFamilies(t *testing.T) map[string]bool {
	t.Helper()
	mfs, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	out := make(map[string]bool, len(mfs))
	for _, mf := range mfs {
		out[mf.GetName()] = true
	}
	return out
}

func hasAlertrelayFamily(fams map[string]bool) bool {
	for name := range fams {
		if strings.HasPrefix(name, "alertrelay_") {
			return true
		}
	}
	return false
}

func TestNew_DisabledIsNoop(t *testing.T) {
	r, err := New(Options{Enabled: false, Version: "v1"})
	require.NoError(t, err)
	assert.Nil(t, r.Handler())
	assert.IsType(t, noop{}, r)

	// Every method is callable and does nothing.
	r.WebhookRequest("telegram", "grafana", 200)
	r.AuthFailure("telegram", "invalid")
	r.ParseError("grafana", "empty")
	r.DetectOutcome("explicit")
	r.DedupeHit("idempotency", 3)
	r.RateLimitRejection("invalid_payload")
	r.RenderDuration("telegram", time.Millisecond)
	r.RenderEvent("timeout")
	r.DeliveryResult("telegram", "delivered")
	r.DeliveryRetry("telegram")
	r.DeadLetter("telegram", "expired")
	r.DeliveryDuration("telegram", "delivered", time.Second)
	r.QueueDepth(1, 2, 3)
	r.WhatsAppState("connected")
	r.WhatsAppEvent("connected")
	r.RetentionDeleted("requests", 5)

	// No collector was registered anywhere, including the global registry.
	assert.False(t, hasAlertrelayFamily(defaultFamilies(t)))
	assert.Nil(t, NewNoop().Handler())
}

func TestNewPrometheus_DedicatedRegistry(t *testing.T) {
	before := defaultFamilies(t)
	r1, err := New(Options{Enabled: true, Version: "v1.2.3"})
	require.NoError(t, err)
	r2, err := New(Options{Enabled: true}) // a second instance must not collide
	require.NoError(t, err)
	r1.RateLimitRejection("invalid_payload")
	require.NotNil(t, r2.Handler())

	after := defaultFamilies(t)
	assert.False(t, hasAlertrelayFamily(after))
	assert.Equal(t, len(before), len(after), "global registry must be untouched")

	body := scrape(t, r1)
	assert.Contains(t, body, `alertrelay_build_info{go_version="go`)
	assert.Contains(t, body, `version="v1.2.3"} 1`)
	assert.Contains(t, body, "go_goroutines")
	assert.Contains(t, body, "process_")
	assert.Contains(t, scrape(t, r2), `version="unknown"`)
}

func gather(t *testing.T, r Recorder) map[string]*dto.MetricFamily {
	t.Helper()
	pr, ok := r.(*promRecorder)
	require.True(t, ok)
	mfs, err := pr.reg.Gather()
	require.NoError(t, err)
	out := make(map[string]*dto.MetricFamily, len(mfs))
	for _, mf := range mfs {
		out[mf.GetName()] = mf
	}
	return out
}

func labelsOf(m *dto.Metric) string {
	var parts []string
	for _, lp := range m.GetLabel() {
		parts = append(parts, lp.GetName()+"="+lp.GetValue())
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

func counterValues(t *testing.T, r Recorder, name string) map[string]float64 {
	t.Helper()
	mf, ok := gather(t, r)[name]
	require.True(t, ok, name)
	out := map[string]float64{}
	for _, m := range mf.GetMetric() {
		switch {
		case m.Counter != nil:
			out[labelsOf(m)] = m.GetCounter().GetValue()
		case m.Gauge != nil:
			out[labelsOf(m)] = m.GetGauge().GetValue()
		case m.Histogram != nil:
			out[labelsOf(m)] = float64(m.GetHistogram().GetSampleCount())
		}
	}
	return out
}

func newProm(t *testing.T) Recorder {
	t.Helper()
	r, err := New(Options{Enabled: true, Version: "test"})
	require.NoError(t, err)
	return r
}

func TestPrometheus_RecordsAndClamps(t *testing.T) {
	t.Parallel()
	r := newProm(t)

	r.WebhookRequest("telegram", "grafana", 202)
	r.WebhookRequest("telegram", "grafana", 202)
	r.WebhookRequest("evil-"+strings.Repeat("x", 50), "weird", 418)
	assert.Equal(t, map[string]float64{
		"service=telegram,source=grafana,status=202":    2,
		"service=unknown,source=unknown,status=unknown": 1,
	}, counterValues(t, r, "alertrelay_webhook_requests_total"))

	r.AuthFailure("whatsapp", "bad_signature")
	r.AuthFailure("../etc", "because")
	assert.Equal(t, map[string]float64{
		"reason=bad_signature,service=whatsapp": 1,
		"reason=unknown,service=unknown":        1,
	}, counterValues(t, r, "alertrelay_webhook_auth_failures_total"))

	r.ParseError("alertmanager", "invalid_json")
	r.ParseError("x", "y")
	assert.Equal(t, map[string]float64{
		"reason=invalid_json,source=alertmanager": 1,
		"reason=unknown,source=unknown":           1,
	}, counterValues(t, r, "alertrelay_webhook_parse_errors_total"))

	r.DetectOutcome("ambiguous")
	r.DetectOutcome("???")
	assert.Equal(t, map[string]float64{"outcome=ambiguous": 1, "outcome=unknown": 1},
		counterValues(t, r, "alertrelay_source_detection_total"))

	r.DedupeHit("idempotency", 3)
	r.DedupeHit("repeat_suppression", 0) // zero adds nothing
	r.DedupeHit("nope", 2)
	assert.Equal(t, map[string]float64{"kind=idempotency": 3, "kind=unknown": 2},
		counterValues(t, r, "alertrelay_dedupe_hits_total"))

	r.RateLimitRejection("login")
	r.RateLimitRejection("endpoint-123")
	assert.Equal(t, map[string]float64{"scope=login": 1, "scope=unknown": 1},
		counterValues(t, r, "alertrelay_ratelimit_rejections_total"))

	r.DeliveryResult("telegram", "dead")
	r.DeliveryResult("telegram", "oops")
	assert.Equal(t, map[string]float64{"provider=telegram,result=dead": 1, "provider=telegram,result=unknown": 1},
		counterValues(t, r, "alertrelay_deliveries_total"))

	r.DeliveryRetry("telegram")
	assert.Equal(t, map[string]float64{"provider=telegram": 1}, counterValues(t, r, "alertrelay_delivery_retries_total"))

	r.DeadLetter("whatsapp", "exhausted")
	r.DeadLetter("whatsapp", "chat 12345 not found")
	assert.Equal(t, map[string]float64{"provider=whatsapp,reason=exhausted": 1, "provider=whatsapp,reason=unknown": 1},
		counterValues(t, r, "alertrelay_dead_letters_total"))

	r.RenderDuration("telegram", 3*time.Millisecond)
	r.RenderDuration("slack", time.Millisecond) // not in the registry set
	assert.Equal(t, map[string]float64{"provider=telegram": 1, "provider=unknown": 1},
		counterValues(t, r, "alertrelay_render_duration_seconds"))

	r.RenderEvent("step_budget")
	r.RenderEvent("zzz")
	assert.Equal(t, map[string]float64{"event=step_budget": 1, "event=unknown": 1},
		counterValues(t, r, "alertrelay_render_events_total"))

	r.DeliveryDuration("telegram", "delivered", 120*time.Millisecond)
	assert.Equal(t, map[string]float64{"provider=telegram,result=delivered": 1},
		counterValues(t, r, "alertrelay_delivery_duration_seconds"))

	r.WhatsAppEvent("temporary_ban")
	r.WhatsAppEvent("custom")
	assert.Equal(t, map[string]float64{"event=temporary_ban": 1, "event=unknown": 1},
		counterValues(t, r, "alertrelay_whatsapp_events_total"))

	r.RetentionDeleted("requests", 10)
	r.RetentionDeleted("requests", -4)
	r.RetentionDeleted("mystery", 2)
	assert.Equal(t, map[string]float64{"table=requests": 10, "table=unknown": 2},
		counterValues(t, r, "alertrelay_retention_deleted_total"))
}

func TestPrometheus_CustomServices(t *testing.T) {
	t.Parallel()
	r, err := New(Options{Enabled: true, Services: []string{"slack"}})
	require.NoError(t, err)
	r.DeliveryRetry("slack")
	r.DeliveryRetry("telegram")
	assert.Equal(t, map[string]float64{"provider=slack": 1, "provider=unknown": 1},
		counterValues(t, r, "alertrelay_delivery_retries_total"))
}

func TestPrometheus_Gauges(t *testing.T) {
	t.Parallel()
	r := newProm(t)
	assert.Equal(t, map[string]float64{"status=pending": 0, "status=leased": 0, "status=dead": 0},
		counterValues(t, r, "alertrelay_queue_depth"))
	r.QueueDepth(5, 2, 1)
	assert.Equal(t, map[string]float64{"status=pending": 5, "status=leased": 2, "status=dead": 1},
		counterValues(t, r, "alertrelay_queue_depth"))

	r.WhatsAppState("pairing")
	assert.Equal(t, map[string]float64{
		"state=disconnected": 0, "state=pairing": 1, "state=connected": 0, "state=logged_out": 0,
	}, counterValues(t, r, "alertrelay_whatsapp_connection_state"))
	r.WhatsAppState("connected")
	r.WhatsAppState("bogus") // ignored, keeps the previous one-hot vector
	assert.Equal(t, map[string]float64{
		"state=disconnected": 0, "state=pairing": 0, "state=connected": 1, "state=logged_out": 0,
	}, counterValues(t, r, "alertrelay_whatsapp_connection_state"))
}

func TestPrometheus_MetricNamesMatchPlan(t *testing.T) {
	t.Parallel()
	r := newProm(t)
	// Touch every vector so it appears in the output.
	r.WebhookRequest("telegram", "auto", 200)
	r.AuthFailure("telegram", "missing")
	r.ParseError("grafana", "empty")
	r.DetectOutcome("fallback")
	r.DedupeHit("idempotency", 1)
	r.RateLimitRejection("preview")
	r.RenderDuration("telegram", time.Millisecond)
	r.RenderEvent("truncated")
	r.DeliveryResult("telegram", "retry")
	r.DeliveryRetry("telegram")
	r.DeadLetter("telegram", "permanent")
	r.DeliveryDuration("telegram", "retry", time.Second)
	r.WhatsAppEvent("connected")
	r.RetentionDeleted("deliveries", 1)
	r.QueueDepth(0, 0, 0)

	var names []string
	for name := range gather(t, r) {
		if strings.HasPrefix(name, "alertrelay_") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	assert.Equal(t, sortedCopy([]string{
		"alertrelay_build_info",
		"alertrelay_dead_letters_total",
		"alertrelay_dedupe_hits_total",
		"alertrelay_delivery_duration_seconds",
		"alertrelay_delivery_retries_total",
		"alertrelay_deliveries_total",
		"alertrelay_queue_depth",
		"alertrelay_ratelimit_rejections_total",
		"alertrelay_render_duration_seconds",
		"alertrelay_render_events_total",
		"alertrelay_retention_deleted_total",
		"alertrelay_source_detection_total",
		"alertrelay_tags_dropped_total",
		"alertrelay_webhook_auth_failures_total",
		"alertrelay_webhook_parse_errors_total",
		"alertrelay_webhook_requests_total",
		"alertrelay_whatsapp_connection_state",
		"alertrelay_whatsapp_events_total",
	}), sortedCopy(names))
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func TestWithBearerToken(t *testing.T) {
	t.Parallel()
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	h := WithBearerToken(inner, "0123456789abcdef")
	tests := []struct {
		name   string
		header string
		want   int
	}{
		{"valid", "Bearer 0123456789abcdef", 200},
		{"valid lower scheme", "bearer 0123456789abcdef", 200},
		{"missing", "", 401},
		{"wrong", "Bearer 0123456789abcdeg", 401},
		{"prefix of token", "Bearer 0123456789abcde", 401},
		{"basic scheme", "Basic 0123456789abcdef", 401},
		{"scheme only", "Bearer ", 401},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			assert.Equal(t, tc.want, rec.Code)
		})
	}
	assert.NotNil(t, WithBearerToken(inner, ""))
	assert.Nil(t, WithBearerToken(nil, "x"))
}

// backendRecorder is the optional metrics surface of the queue dispatch backend.
type backendRecorder interface {
	QueueBackendUp(driver string, up bool)
	QueueBackendError(op string)
}

func TestPrometheus_QueueBackend(t *testing.T) {
	t.Parallel()
	r := newProm(t)
	b, ok := r.(backendRecorder)
	require.True(t, ok, "the Prometheus recorder implements the queue backend metrics")

	// Absent until the Redis backend reports (queue.driver=local exports nothing).
	_, present := gather(t, r)["alertrelay_queue_backend_up"]
	assert.False(t, present)

	b.QueueBackendUp("redis", true)
	assert.Equal(t, map[string]float64{"backend=redis": 1}, counterValues(t, r, "alertrelay_queue_backend_up"))
	assert.Equal(t, map[string]float64{"op=take": 0, "op=schedule": 0, "op=ack": 0, "op=fill": 0, "op=ping": 0},
		counterValues(t, r, "alertrelay_queue_backend_errors_total"), "the counters exist at 0 before the first failure")

	b.QueueBackendUp("redis", false)
	b.QueueBackendError("take")
	b.QueueBackendError("take")
	b.QueueBackendError("bogus")
	assert.Equal(t, map[string]float64{"backend=redis": 0}, counterValues(t, r, "alertrelay_queue_backend_up"))
	got := counterValues(t, r, "alertrelay_queue_backend_errors_total")
	assert.InDelta(t, 2, got["op=take"], 0)
	assert.InDelta(t, 1, got["op=unknown"], 0, "unknown operations are clamped")

	b.QueueBackendUp("etcd", true) // clamped, never a new label value
	assert.Contains(t, counterValues(t, r, "alertrelay_queue_backend_up"), "backend=unknown")
}

func TestNoop_QueueBackendIsInert(t *testing.T) {
	t.Parallel()
	b, ok := NewNoop().(backendRecorder)
	require.True(t, ok)
	b.QueueBackendUp("redis", false)
	b.QueueBackendError("take")
}

// tagRecorder is the optional metrics surface of webhook tag parsing.
type tagRecorder interface {
	TagsDropped(reason string)
}

func TestPrometheus_TagsDropped(t *testing.T) {
	t.Parallel()
	r := newProm(t)
	tr, ok := r.(tagRecorder)
	require.True(t, ok, "the Prometheus recorder implements TagsDropped")

	assert.Equal(t, map[string]float64{"reason=invalid_name": 0, "reason=invalid_value": 0, "reason=reserved": 0, "reason=limit": 0},
		counterValues(t, r, "alertrelay_tags_dropped_total"), "every reason exists at 0 before the first drop")

	tr.TagsDropped(tags.ReasonReserved)
	tr.TagsDropped(tags.ReasonReserved)
	tr.TagsDropped(tags.ReasonLimit)
	tr.TagsDropped("attacker-chosen-reason")
	got := counterValues(t, r, "alertrelay_tags_dropped_total")
	assert.InDelta(t, 2, got["reason=reserved"], 0)
	assert.InDelta(t, 1, got["reason=limit"], 0)
	assert.InDelta(t, 1, got["reason=unknown"], 0, "unknown reasons are clamped")
}

func TestPrometheus_TagReasonsMatchTagsPackage(t *testing.T) {
	t.Parallel()
	got := make([]string, 0, len(tagReasonValues))
	for k := range tagReasonValues {
		got = append(got, k)
	}
	assert.ElementsMatch(t, tags.Reasons, got)
}

func TestNoop_TagsDroppedIsInert(t *testing.T) {
	t.Parallel()
	tr, ok := NewNoop().(tagRecorder)
	require.True(t, ok)
	tr.TagsDropped(tags.ReasonInvalidName)
}
