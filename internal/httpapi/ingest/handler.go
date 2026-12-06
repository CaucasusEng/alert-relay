package ingest

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/NoobforAl/alert-relay/internal/auth"
	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/pipeline"
	"github.com/NoobforAl/alert-relay/internal/ratelimit"
)

// Route is the mux pattern the handler is registered under. The method is not
// part of the pattern so that other methods get the JSON 405
// instead of the mux's plain-text one.
const Route = "/webhook/{service}/{endpoint_id}"

const (
	unknownLabel = "unknown"
	requestIDHdr = "X-Request-Id"
)

// Handler serves POST|PUT /webhook/{service}/{endpoint_id}.
type Handler struct {
	cfg   Config
	cache *endpointCache
}

// New validates cfg and builds the handler.
func New(cfg Config) (*Handler, error) {
	if err := cfg.applyDefaults(); err != nil {
		return nil, err
	}
	return &Handler{cfg: cfg, cache: newEndpointCache(cfg)}, nil
}

// Register mounts the handler on mux under Route.
func (h *Handler) Register(mux *http.ServeMux) { mux.Handle(Route, h) }

// InvalidateEndpoint drops the cached endpoint and secrets of id (call it after
// an edit, delete or secret rotation in this process). Other instances see the
// change after the cache TTL.
func (h *Handler) InvalidateEndpoint(id string) { h.cache.invalidate(id) }

// InvalidateAll empties the endpoint cache.
func (h *Handler) InvalidateAll() { h.cache.invalidateAll() }

// reqCtx carries the per-request facts the response paths need.
type reqCtx struct {
	w           http.ResponseWriter
	r           *http.Request
	id          string // request id
	ip          string // the client address as logged
	key         string // ratelimit.ClientKey(ip): an IPv6 client is its /64
	throttleKey string // endpoint id and key: failures never cross endpoints
	service     string // metric label: registered provider name or "unknown"
	source      string // metric label
	endpoint    *domain.Endpoint
	log         *slog.Logger
	basicAuth   bool
	blocked     bool // the (endpoint, client) failure budget was spent on arrival
	authed      bool // credentials verified: later rejections are invalid-payload ones
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c := &reqCtx{w: w, r: r, service: unknownLabel, source: unknownLabel}
	c.id = w.Header().Get(requestIDHdr)
	if c.id == "" {
		c.id = domain.NewID()
		w.Header().Set(requestIDHdr, c.id)
	}
	c.log = h.cfg.Logger.With(slog.String("component", "ingest"), slog.String("request_id", c.id))

	// Step 1: endpoint lookup. Four causes, one response. The method is checked
	// after it so that a wrong method on a live endpoint is charged to the
	// sender's failure budget like any other unauthenticated request.
	pathID := r.PathValue("endpoint_id")
	if !wellFormedID(pathID) {
		h.notFound(c, "malformed id")
		return
	}
	c.ip = h.cfg.ClientIP(r)
	c.key = ratelimit.ClientKey(c.ip)
	e, err := h.cache.get(r.Context(), pathID, func() bool { return !h.cfg.ProbeThrottle.Blocked(c.key) })
	if errors.Is(err, errLoadRefused) {
		// This client has spent its budget of unknown-endpoint probes: no
		// database read for it until the budget refills.
		h.tooMany(c, "unknown_endpoint")
		return
	}
	if err != nil {
		c.log.Error("endpoint lookup failed", slog.Any("err", err))
		h.unavailable(c, h.cfg.RetryAfter)
		return
	}
	switch {
	case !e.found:
		h.probeMiss(c, "unknown endpoint")
		return
	case !e.ep.Enabled:
		h.probeMiss(c, "disabled endpoint")
		return
	case e.ep.Service != r.PathValue("service"):
		h.probeMiss(c, "service mismatch")
		return
	case !h.cfg.ProviderRegistered(e.ep.Service):
		h.probeMiss(c, "provider not registered")
		return
	}
	ep := e.ep
	c.endpoint = &ep
	c.service = ep.Service
	c.source = string(ep.Source)
	c.basicAuth = ep.Auth.Mode == domain.AuthBasic
	c.throttleKey = ep.ID + "|" + c.key
	c.log = c.log.With(slog.String("endpoint_id", ep.ID), slog.String("service", ep.Service), slog.String("remote_ip", c.ip))
	now := h.cfg.Now()

	// Step 2: the failure budget of this (endpoint, client). It never refuses a
	// request outright: a blocked client's request is still authenticated, and
	// only one that fails (or is rejected before authentication succeeded) is
	// answered 429 instead of its usual status. A request that verifies is
	// processed normally.
	c.blocked = h.cfg.Throttle.Blocked(c.throttleKey)

	// Step 3: method.
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		c.w.Header().Set("Allow", "POST, PUT")
		h.reject(c, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	authCfg := ep.Auth
	if authCfg.Mode == domain.AuthHMAC && authCfg.TimestampHeader != "" && authCfg.ReplayWindow <= 0 {
		authCfg.ReplayWindow = h.cfg.ReplayWindow
	}
	valid := e.validSecrets(now)

	// Step 4: header credentials, before the body is read.
	if !auth.NeedsBody(authCfg) {
		if err := auth.Verify(authCfg, r.Header, nil, valid, now); err != nil {
			h.authFailed(c, reasonOf(err))
			return
		}
		c.authed = true
	}

	// Step 5: content type and declared length. For an HMAC endpoint the sender
	// is not authenticated yet, so these count as unauthenticated rejections.
	if h.cfg.RequireContentType && !isJSON(r.Header.Get("Content-Type")) {
		h.reject(c, http.StatusUnsupportedMediaType, "unsupported media type")
		return
	}
	if r.ContentLength > h.cfg.MaxBodyBytes {
		h.reject(c, http.StatusRequestEntityTooLarge, "payload too large")
		return
	}

	// Step 6: read the body once.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.cfg.MaxBodyBytes))
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			h.reject(c, http.StatusRequestEntityTooLarge, "payload too large")
			return
		}
		c.log.Debug("body read failed", slog.Any("err", err))
		h.reject(c, http.StatusBadRequest, "invalid request")
		return
	}

	// Step 7: HMAC over the raw bytes.
	if auth.NeedsBody(authCfg) {
		if err := auth.Verify(authCfg, r.Header, body, valid, now); err != nil {
			h.authFailed(c, reasonOf(err))
			return
		}
		c.authed = true
	}

	// Step 7b: an HMAC signature without a timestamp has no freshness of its
	// own. An identical signed request inside the replay window may be a replay
	// or a legitimate repeat (Grafana resends identical bodies), and a valid
	// alert is never refused, so it is only logged; the pipeline's deduplication
	// collapses true duplicates.
	var replayKey string
	if auth.NeedsReplayCache(authCfg) {
		replayKey = auth.ReplayKey(ep.ID, authCfg, r.Header)
		if h.cfg.Replay.Seen(replayKey, now) {
			c.log.Warn("identical signed request repeated inside the replay window (no timestamp header configured)")
		}
	}

	// Step 8: backpressure. The only reasons to refuse a valid alert are real
	// capacity: this, the body limit and an unavailable store.
	if q := h.cfg.Queue; q != nil && h.cfg.MaxQueueDepth > 0 && q.Depth() >= h.cfg.MaxQueueDepth {
		c.log.Warn("queue full, shedding request", slog.Int64("depth", q.Depth()))
		h.unavailable(c, h.cfg.RetryAfter)
		return
	}

	// Step 9: the pipeline.
	out, err := h.cfg.Pipeline.Handle(r.Context(), pipeline.Request{
		RequestID:  c.id,
		Endpoint:   ep,
		Header:     passthroughHeaders(r.Header, ep.Auth),
		Body:       body,
		RemoteIP:   c.ip,
		Method:     r.Method,
		ReceivedAt: now,
		Tags:       h.requestTags(c, ep, r),
	})
	if err != nil {
		h.pipelineError(c, err)
		return
	}

	// A signature is remembered only once the request was accepted, so a sender
	// retrying after a 5xx is not mistaken for a replay.
	if replayKey != "" {
		window := authCfg.ReplayWindow
		if window <= 0 {
			window = h.cfg.ReplayWindow
		}
		h.cfg.Replay.Remember(replayKey, window, now)
	}

	// Step 10: respond.
	h.respond(c, out)
}

func (h *Handler) respond(c *reqCtx, out pipeline.Outcome) {
	status := http.StatusOK
	body := map[string]any{"status": string(out.Kind), "request_id": c.id}
	if out.Kind == pipeline.OutcomeAccepted {
		status = http.StatusAccepted
		body["deliveries"] = len(out.DeliveryIDs)
		if q := h.cfg.Queue; q != nil {
			q.Wake()
		}
	}
	c.log.Info("webhook handled",
		slog.String("outcome", string(out.Kind)),
		slog.Int("status", status),
		slog.String("source_detected", string(out.Detection.Source)),
		slog.Int("alerts", out.AlertCount),
		slog.Int("deliveries", len(out.DeliveryIDs)),
		slog.Int("duplicates", out.Duplicates),
		slog.Int("muted", out.Muted),
		slog.Int("suppressed", out.Suppressed))
	h.writeJSON(c, status, body)
}

// pipelineError maps the typed pipeline errors to HTTP.
func (h *Handler) pipelineError(c *reqCtx, err error) {
	switch {
	case errors.Is(err, pipeline.ErrInvalidPayload):
		c.log.Warn("invalid payload", slog.String("outcome", "invalid"))
		h.reject(c, http.StatusBadRequest, "invalid request")
	case errors.Is(err, pipeline.ErrUnrecognized):
		c.log.Warn("unrecognized payload", slog.String("outcome", "unrecognized"))
		h.reject(c, http.StatusUnprocessableEntity, "unprocessable payload")
	default:
		wait := h.cfg.RetryAfter
		var ra *pipeline.RetryAfterError
		if errors.As(err, &ra) && ra.RetryAfter > 0 {
			wait = ra.RetryAfter
		}
		if errors.Is(err, pipeline.ErrBackpressure) {
			c.log.Warn("pipeline reported backpressure")
		} else {
			c.log.Error("pipeline failed", slog.Any("err", err))
		}
		h.unavailable(c, wait)
	}
}

// authFailed answers a failed authentication: the generic 401 and a charge to
// the (endpoint, client) failure budget. When that budget is already spent the
// answer is 429 with Retry-After and nothing is counted or logged, so the
// client learns nothing about its credential.
func (h *Handler) authFailed(c *reqCtx, reason auth.Reason) {
	if c.blocked {
		h.tooMany(c, "auth_failures")
		return
	}
	h.cfg.Throttle.Fail(c.throttleKey)
	h.cfg.Metrics.AuthFailure(c.service, string(reason))
	c.log.Warn("ingest authentication failed", slog.String("reason", string(reason)))
	if c.basicAuth {
		c.w.Header().Set("WWW-Authenticate", `Basic realm="alert-relay"`)
	}
	h.reply(c, http.StatusUnauthorized, "unauthorized")
}

// reject answers a request that is invalid rather than a credential failure
// (wrong method, content type, size, unreadable or invalid payload) with its
// own status, charging the right budget: before authentication succeeded it is
// the failure budget, afterwards the invalid-payload budget. A client whose
// budget is already spent gets 429 instead. The invalid-payload budget is only
// consulted here, i.e. after the request was found invalid, so it can never
// affect a valid request.
func (h *Handler) reject(c *reqCtx, status int, msg string) {
	if !c.authed {
		if c.blocked {
			h.tooMany(c, "auth_failures")
			return
		}
		h.cfg.Throttle.Fail(c.throttleKey)
		h.reply(c, status, msg)
		return
	}
	if h.cfg.InvalidThrottle.Blocked(c.throttleKey) {
		h.tooMany(c, "invalid_payload")
		return
	}
	h.cfg.InvalidThrottle.Fail(c.throttleKey)
	h.reply(c, status, msg)
}

// tooMany answers 429 with Retry-After and records the rejection scope.
func (h *Handler) tooMany(c *reqCtx, scope string) {
	h.cfg.Metrics.RateLimitRejection(scope)
	h.unavailableStatus(c, http.StatusTooManyRequests, "too many requests", h.cfg.RetryAfter)
}

// probeMiss answers 404 for a well-formed id that does not lead to a live
// endpoint of this service and charges the client's probe budget.
// Every cause costs the same, so the four causes stay indistinguishable.
func (h *Handler) probeMiss(c *reqCtx, cause string) {
	h.cfg.ProbeThrottle.Fail(c.key)
	h.notFound(c, cause)
}

func (h *Handler) notFound(c *reqCtx, cause string) {
	// The cause is for the operator's debug log only; it never reaches the
	// response and the requested id/service are not logged (attacker input).
	c.log.Debug("webhook target not found", slog.String("cause", cause))
	h.reply(c, http.StatusNotFound, "not found")
}

func (h *Handler) unavailable(c *reqCtx, retry time.Duration) {
	h.unavailableStatus(c, http.StatusServiceUnavailable, "service unavailable", retry)
}

func (h *Handler) unavailableStatus(c *reqCtx, status int, msg string, retry time.Duration) {
	c.w.Header().Set("Retry-After", retryAfterSeconds(retry))
	h.reply(c, status, msg)
}

// reply writes a generic error response and records the request metric.
func (h *Handler) reply(c *reqCtx, status int, msg string) {
	h.writeJSON(c, status, map[string]string{"error": msg})
}

func (h *Handler) writeJSON(c *reqCtx, status int, body any) {
	hdr := c.w.Header()
	hdr.Set("Content-Type", "application/json")
	hdr.Set("X-Content-Type-Options", "nosniff")
	c.w.WriteHeader(status)
	_ = json.NewEncoder(c.w).Encode(body)
	h.cfg.Metrics.WebhookRequest(c.service, c.source, status)
}

func retryAfterSeconds(d time.Duration) string {
	secs := max(int64((d+time.Second-1)/time.Second), 1)
	return strconv.FormatInt(secs, 10)
}

func reasonOf(err error) auth.Reason {
	if ae, ok := errors.AsType[*auth.Error](err); ok {
		return ae.Reason
	}
	return auth.ReasonInvalid
}

func isJSON(v string) bool {
	mt, _, err := mime.ParseMediaType(v)
	return err == nil && mt == "application/json"
}

// idLen is the length of every generated endpoint id: 16 random bytes in
// lower-case hex. wellFormedID is the single place that knows the format, so a
// future change of the id scheme (or tolerance for legacy ids) is made here.
const idLen = 32

// wellFormedID reports whether id has exactly the generated format. Anything
// else cannot name a real endpoint and is rejected before the cache and the
// database are consulted.
func wellFormedID(id string) bool {
	if len(id) != idLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		ch := id[i]
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') {
			return false
		}
	}
	return true
}

// passthroughHeaders is what the pipeline sees: the request headers minus every
// credential (Authorization, Proxy-Authorization, Cookie and the endpoint's
// own credential header), so no later stage can persist or log one by accident.
func passthroughHeaders(h http.Header, a domain.EndpointAuth) http.Header {
	out := h.Clone()
	out.Del("Authorization")
	out.Del("Proxy-Authorization")
	out.Del("Cookie")
	if a.Mode == domain.AuthHeader && a.HeaderName != "" && !strings.EqualFold(a.HeaderName, "Content-Type") {
		out.Del(a.HeaderName)
	}
	return out
}
