package metrics

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const unknown = "unknown"

// Closed label value sets. Anything else is clamped to "unknown".
var (
	sourceValues      = setOf("grafana", "alertmanager", "auto", unknown)
	httpStatusValues  = setOf("200", "202", "400", "401", "404", "405", "413", "415", "422", "429", "500", "503")
	authReasonValues  = setOf("missing", "malformed", "invalid", "bad_signature", "expired_timestamp", "throttled")
	parseReasonValues = setOf("invalid_json", "unrecognized", "empty")
	detectValues      = setOf("explicit", "grafana", "alertmanager", "ambiguous", "fallback")
	dedupeKindValues  = setOf("idempotency", "repeat_suppression")
	rateScopeValues   = setOf("login", "auth_failures", "invalid_payload", "unknown_endpoint", "preview")
	tagReasonValues   = setOf("invalid_name", "invalid_value", "reserved", "limit")
	resultValues      = setOf("delivered", "retry", "dead", "deferred")
	deadReasonValues  = setOf("permanent", "exhausted", "expired")
	renderEventValues = setOf("summarized", "truncated", "fallback_template", "timeout", "step_budget")
	waStateValues     = []string{"disconnected", "pairing", "connected", "logged_out"}
	waEventValues     = setOf("connected", "disconnected", "logged_out", "stream_replaced", "temporary_ban",
		"client_outdated", "connect_failure", "pair_success", "pair_error", "user_logout")
	backendValues   = setOf("local", "redis")
	backendOpValues = []string{"take", "schedule", "ack", "fill", "ping"}
	retentionValues = setOf("deliveries", "requests", "payloads", "admin_sessions", "repeat_state", "endpoint_secrets")

	// defaultServices is the closed set of service and provider names used when
	// Options.Services is empty.
	defaultServices = []string{"telegram", "whatsapp"}
)

func setOf(values ...string) map[string]struct{} {
	m := make(map[string]struct{}, len(values))
	for _, v := range values {
		m[v] = struct{}{}
	}
	return m
}

func clamp(set map[string]struct{}, v string) string {
	if _, ok := set[v]; ok {
		return v
	}
	return unknown
}

// Options configures the Prometheus recorder.
type Options struct {
	// Enabled selects the Prometheus recorder. False yields the no-op recorder.
	Enabled bool
	// Version is exported as the version label of alertrelay_build_info.
	Version string
	// Services is the closed set of provider names accepted for the service and
	// provider labels (the provider registry's names). Defaults to telegram and
	// whatsapp. Names outside the set become "unknown": the service segment of a
	// webhook URL is attacker-controlled and is never used verbatim.
	Services []string
}

// New returns the Prometheus recorder when o.Enabled and the no-op recorder
// otherwise. With the no-op recorder no registry and no collector exists and
// Handler returns nil.
func New(o Options) (Recorder, error) {
	if !o.Enabled {
		return NewNoop(), nil
	}
	return NewPrometheus(o)
}

type promRecorder struct {
	reg      *prometheus.Registry
	handler  http.Handler
	services map[string]struct{}

	webhookRequests *prometheus.CounterVec
	authFailures    *prometheus.CounterVec
	parseErrors     *prometheus.CounterVec
	detection       *prometheus.CounterVec
	dedupeHits      *prometheus.CounterVec
	rateLimits      *prometheus.CounterVec
	queueDepth      *prometheus.GaugeVec
	deliveries      *prometheus.CounterVec
	retries         *prometheus.CounterVec
	deadLetters     *prometheus.CounterVec
	renderDuration  *prometheus.HistogramVec
	renderEvents    *prometheus.CounterVec
	deliveryTime    *prometheus.HistogramVec
	waState         *prometheus.GaugeVec
	waEvents        *prometheus.CounterVec
	retentionDel    *prometheus.CounterVec
	backendUp       *prometheus.GaugeVec
	backendErrors   *prometheus.CounterVec
	tagsDropped     *prometheus.CounterVec
}

// NewPrometheus builds the recorder on a dedicated registry (never the global
// default one) with the Go and process collectors and alertrelay_build_info.
func NewPrometheus(o Options) (Recorder, error) {
	services := o.Services
	if len(services) == 0 {
		services = defaultServices
	}
	serviceSet := setOf(append([]string{unknown}, services...)...)

	reg := prometheus.NewRegistry()
	r := &promRecorder{reg: reg, services: serviceSet}

	counter := func(name, help string, labels ...string) *prometheus.CounterVec {
		return prometheus.NewCounterVec(prometheus.CounterOpts{Name: name, Help: help}, labels)
	}
	r.webhookRequests = counter("alertrelay_webhook_requests_total", "Ingest requests by outcome.", "service", "source", "status")
	r.authFailures = counter("alertrelay_webhook_auth_failures_total", "Failed ingest authentications.", "service", "reason")
	r.parseErrors = counter("alertrelay_webhook_parse_errors_total", "Bodies that could not be parsed.", "source", "reason")
	r.detection = counter("alertrelay_source_detection_total", "Source resolution outcomes.", "outcome")
	r.dedupeHits = counter("alertrelay_dedupe_hits_total", "Rows or alerts skipped by dedupe.", "kind")
	r.rateLimits = counter("alertrelay_ratelimit_rejections_total", "Rate-limit rejections.", "scope")
	r.queueDepth = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "alertrelay_queue_depth", Help: "Outbox rows by state.",
	}, []string{"status"})
	r.deliveries = counter("alertrelay_deliveries_total", "Settled delivery attempts.", "provider", "result")
	r.retries = counter("alertrelay_delivery_retries_total", "Counted retries scheduled.", "provider")
	r.deadLetters = counter("alertrelay_dead_letters_total", "Rows dead-lettered.", "provider", "reason")
	r.renderDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "alertrelay_render_duration_seconds",
		Help:    "Render wall time.",
		Buckets: []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5},
	}, []string{"provider"})
	r.renderEvents = counter("alertrelay_render_events_total", "Render degradations.", "event")
	r.deliveryTime = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "alertrelay_delivery_duration_seconds",
		Help:    "Provider.Send wall time.",
		Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60},
	}, []string{"provider", "result"})
	r.waState = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "alertrelay_whatsapp_connection_state", Help: "1 for the current WhatsApp state, 0 for the others.",
	}, []string{"state"})
	r.waEvents = counter("alertrelay_whatsapp_events_total", "WhatsApp lifecycle events.", "event")
	r.retentionDel = counter("alertrelay_retention_deleted_total", "Rows purged by retention.", "table")
	r.backendUp = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "alertrelay_queue_backend_up", Help: "1 while the queue dispatch backend (Redis) is reachable, 0 while the database is polled instead. Absent for queue.driver=local.",
	}, []string{"backend"})
	r.backendErrors = counter("alertrelay_queue_backend_errors_total", "Failed queue dispatch backend (Redis) operations.", "op")
	r.tagsDropped = counter("alertrelay_tags_dropped_total", "Webhook tags that were not used.", "reason")

	buildInfo := prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "alertrelay_build_info", Help: "Constant 1 labelled with the build.",
	}, []string{"version", "go_version"})
	version := o.Version
	if version == "" {
		version = unknown
	}
	buildInfo.WithLabelValues(version, runtime.Version()).Set(1)

	for _, c := range []prometheus.Collector{
		r.webhookRequests, r.authFailures, r.parseErrors, r.detection, r.dedupeHits, r.rateLimits,
		r.queueDepth, r.deliveries, r.retries, r.deadLetters, r.renderDuration, r.renderEvents,
		r.deliveryTime, r.waState, r.waEvents, r.retentionDel, r.backendUp, r.backendErrors, r.tagsDropped, buildInfo,
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	} {
		if err := reg.Register(c); err != nil {
			return nil, fmt.Errorf("register metrics collector: %w", err)
		}
	}

	// Pre-create the fixed-cardinality gauges so a scrape shows every state.
	for _, s := range []string{"pending", "leased", "dead"} {
		r.queueDepth.WithLabelValues(s).Set(0)
	}
	for s := range tagReasonValues {
		r.tagsDropped.WithLabelValues(s)
	}
	for _, s := range waStateValues {
		r.waState.WithLabelValues(s).Set(0)
	}

	r.handler = promhttp.HandlerFor(reg, promhttp.HandlerOpts{})
	return r, nil
}

func (r *promRecorder) service(s string) string { return clamp(r.services, s) }

func (r *promRecorder) WebhookRequest(service, source string, httpStatus int) {
	r.webhookRequests.WithLabelValues(r.service(service), clamp(sourceValues, source),
		clamp(httpStatusValues, strconv.Itoa(httpStatus))).Inc()
}

func (r *promRecorder) AuthFailure(service, reason string) {
	r.authFailures.WithLabelValues(r.service(service), clamp(authReasonValues, reason)).Inc()
}

func (r *promRecorder) ParseError(source, reason string) {
	r.parseErrors.WithLabelValues(clamp(sourceValues, source), clamp(parseReasonValues, reason)).Inc()
}

func (r *promRecorder) DetectOutcome(outcome string) {
	r.detection.WithLabelValues(clamp(detectValues, outcome)).Inc()
}

func (r *promRecorder) DedupeHit(kind string, n int) {
	if n <= 0 {
		return
	}
	r.dedupeHits.WithLabelValues(clamp(dedupeKindValues, kind)).Add(float64(n))
}

func (r *promRecorder) RateLimitRejection(scope string) {
	r.rateLimits.WithLabelValues(clamp(rateScopeValues, scope)).Inc()
}

func (r *promRecorder) RenderDuration(provider string, d time.Duration) {
	r.renderDuration.WithLabelValues(r.service(provider)).Observe(d.Seconds())
}

func (r *promRecorder) RenderEvent(event string) {
	r.renderEvents.WithLabelValues(clamp(renderEventValues, event)).Inc()
}

func (r *promRecorder) DeliveryResult(provider, result string) {
	r.deliveries.WithLabelValues(r.service(provider), clamp(resultValues, result)).Inc()
}

func (r *promRecorder) DeliveryRetry(provider string) {
	r.retries.WithLabelValues(r.service(provider)).Inc()
}

func (r *promRecorder) DeadLetter(provider, reason string) {
	r.deadLetters.WithLabelValues(r.service(provider), clamp(deadReasonValues, reason)).Inc()
}

func (r *promRecorder) DeliveryDuration(provider, result string, d time.Duration) {
	r.deliveryTime.WithLabelValues(r.service(provider), clamp(resultValues, result)).Observe(d.Seconds())
}

func (r *promRecorder) QueueDepth(pending, leased, dead int64) {
	r.queueDepth.WithLabelValues("pending").Set(float64(pending))
	r.queueDepth.WithLabelValues("leased").Set(float64(leased))
	r.queueDepth.WithLabelValues("dead").Set(float64(dead))
}

func (r *promRecorder) WhatsAppState(state string) {
	state = strings.ToLower(state)
	known := false
	for s := range tagReasonValues {
		r.tagsDropped.WithLabelValues(s)
	}
	for _, s := range waStateValues {
		if s == state {
			known = true
		}
	}
	if !known {
		// Unknown states are not exported: the gauge set stays a closed one-hot
		// vector over the four known states.
		return
	}
	for s := range tagReasonValues {
		r.tagsDropped.WithLabelValues(s)
	}
	for _, s := range waStateValues {
		v := 0.0
		if s == state {
			v = 1
		}
		r.waState.WithLabelValues(s).Set(v)
	}
}

func (r *promRecorder) WhatsAppEvent(event string) {
	r.waEvents.WithLabelValues(clamp(waEventValues, event)).Inc()
}

func (r *promRecorder) RetentionDeleted(table string, n int64) {
	if n <= 0 {
		return
	}
	r.retentionDel.WithLabelValues(clamp(retentionValues, table)).Add(float64(n))
}

// QueueBackendUp sets alertrelay_queue_backend_up for the dispatch backend. The
// first call for the Redis backend also creates the error counters at 0, so a
// scrape shows them before the first failure.
func (r *promRecorder) QueueBackendUp(driver string, up bool) {
	driver = clamp(backendValues, driver)
	v := 0.0
	if up {
		v = 1
	}
	r.backendUp.WithLabelValues(driver).Set(v)
	if driver == "redis" {
		for _, op := range backendOpValues {
			r.backendErrors.WithLabelValues(op)
		}
	}
}

// QueueBackendError counts a failed dispatch backend operation.
func (r *promRecorder) QueueBackendError(op string) {
	if slices.Contains(backendOpValues, op) {
		r.backendErrors.WithLabelValues(op).Inc()
		return
	}
	r.backendErrors.WithLabelValues(unknown).Inc()
}

func (r *promRecorder) Handler() http.Handler { return r.handler }

// WithBearerToken wraps h so requests must carry "Authorization: Bearer
// <token>". The comparison is constant-time. An empty token returns h
// unchanged. Intended for the metrics handler (metrics.token).
func WithBearerToken(h http.Handler, token string) http.Handler {
	if h == nil || token == "" {
		return h
	}
	want := sha256.Sum256([]byte(token))
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		got := ""
		if v := req.Header.Get("Authorization"); len(v) > 7 && strings.EqualFold(v[:7], "bearer ") {
			got = strings.TrimSpace(v[7:])
		}
		sum := sha256.Sum256([]byte(got))
		if subtle.ConstantTimeCompare(sum[:], want[:]) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="metrics"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, req)
	})
}

// TagsDropped counts a webhook tag that was refused (alertrelay_tags_dropped_total).
// reason is one of invalid_name, invalid_value, reserved, limit; anything else
// is clamped to "unknown". It is an optional surface: callers type-assert for it.
func (r *promRecorder) TagsDropped(reason string) {
	r.tagsDropped.WithLabelValues(clamp(tagReasonValues, reason)).Inc()
}
