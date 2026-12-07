package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/NoobforAl/alert-relay/internal/dedupe"
	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

const (
	// defaultEnqueueTimeout bounds the enqueue transaction.
	defaultEnqueueTimeout = 10 * time.Second
	// defaultRetryAfter is the Retry-After hint when none is configured.
	defaultRetryAfter = 30 * time.Second
	// userAgentMax is the stored User-Agent length.
	userAgentMax = 200
	// logErrorMax caps the error text stored in a request log row.
	logErrorMax = 300
)

// Store is the part of store.Store the pipeline uses.
type Store interface {
	Rules() store.RuleRepo
	Outbox() store.OutboxRepo
	Requests() store.RequestRepo
}

// Metrics is the part of metrics.Recorder the pipeline reports to. The
// Recorder of internal/metrics satisfies it structurally.
type Metrics interface {
	ParseError(source, reason string)
	DetectOutcome(outcome string)
	DedupeHit(kind string, n int)
	RenderDuration(provider string, d time.Duration)
	RenderEvent(event string)
}

type noopMetrics struct{}

func (noopMetrics) ParseError(string, string)            {}
func (noopMetrics) DetectOutcome(string)                 {}
func (noopMetrics) DedupeHit(string, int)                {}
func (noopMetrics) RenderDuration(string, time.Duration) {}
func (noopMetrics) RenderEvent(string)                   {}

// Deps are the collaborators and settings of the pipeline.
type Deps struct {
	Parser     Parser
	Router     Router
	Suppressor Suppressor
	Renderer   Renderer
	Store      Store

	// Metrics defaults to a no-op recorder.
	Metrics Metrics
	// Logger defaults to a discarding logger; the pipeline adds component=pipeline.
	Logger *slog.Logger
	// Now is the clock (default time.Now).
	Now func() time.Time

	// MaxAttempts is queue.max_attempts, copied onto every pending delivery.
	MaxAttempts int
	// MaxAge is queue.max_age; ExpiresAt = now + MaxAge.
	MaxAge time.Duration
	// IdempotencyWindow is dedupe.idempotency_window.
	IdempotencyWindow time.Duration
	// RetryAfter is the Retry-After hint of ErrTransient (queue.retry_after).
	RetryAfter time.Duration
	// StorePayloads is ingest.store_payloads.
	StorePayloads bool
	// EnqueueTimeout bounds the enqueue transaction (default 10s).
	EnqueueTimeout time.Duration
	// OnEnqueue is called with the number of pending rows inserted, after a
	// successful enqueue. The composition root wires it to the queue (Wake and
	// the cached depth).
	OnEnqueue func(pending int)
}

// New returns the Pipeline. Parser, Router, Suppressor, Renderer and Store are
// required.
func New(d Deps) (Pipeline, error) {
	switch {
	case d.Parser == nil:
		return nil, errors.New("pipeline: Deps.Parser is required")
	case d.Router == nil:
		return nil, errors.New("pipeline: Deps.Router is required")
	case d.Suppressor == nil:
		return nil, errors.New("pipeline: Deps.Suppressor is required")
	case d.Renderer == nil:
		return nil, errors.New("pipeline: Deps.Renderer is required")
	case d.Store == nil:
		return nil, errors.New("pipeline: Deps.Store is required")
	}
	if d.Metrics == nil {
		d.Metrics = noopMetrics{}
	}
	if d.Logger == nil {
		d.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.EnqueueTimeout <= 0 {
		d.EnqueueTimeout = defaultEnqueueTimeout
	}
	if d.RetryAfter <= 0 {
		d.RetryAfter = defaultRetryAfter
	}
	if d.MaxAttempts <= 0 {
		d.MaxAttempts = 12
	}
	if d.MaxAge <= 0 {
		d.MaxAge = 6 * time.Hour
	}
	if d.IdempotencyWindow <= 0 {
		d.IdempotencyWindow = 2 * time.Minute
	}
	return &handler{d: d, log: d.Logger.With("component", "pipeline")}, nil
}

type handler struct {
	d   Deps
	log *slog.Logger
}

// item is one outbox row under construction.
type item struct {
	delivery domain.Delivery
	marks    []store.RepeatMark
}

// Handle runs parse, route, suppress, render and enqueue for one
// authenticated request.
//
// A request whose body cannot be parsed gets its request-log row written here
// (outcome invalid or unrecognized) so the delivery log shows it; the ingest
// handler must not insert a second row for it. The enqueue itself is one
// transaction (request row, delivery rows, repeat marks) and runs detached from
// client cancellation.
func (h *handler) Handle(ctx context.Context, req Request) (Outcome, error) {
	now := h.d.Now()

	parsed, err := h.d.Parser.Parse(ctx, req)
	h.d.Metrics.DetectOutcome(parsed.Detection.Outcome)
	if err != nil {
		return Outcome{Detection: parsed.Detection}, h.parseFailure(ctx, req, parsed, err)
	}
	if len(req.Tags) > 0 {
		parsed.Group.Tags = req.Tags
	}
	g := parsed.Group
	ep := req.Endpoint

	rules, err := h.d.Store.Rules().List(ctx, ep.ID)
	if err != nil {
		return Outcome{}, h.transient(ctx, req, parsed, "load rules", err)
	}
	plans := h.d.Router.Resolve(ep, rules, g, now)
	if len(plans) == 0 {
		return h.noPlans(ctx, req, parsed)
	}

	// Idempotency keys are computed from the routed plans BEFORE suppression so a
	// retried request produces the same keys whatever the suppression state.
	keys := make([]string, len(plans))
	for i, pl := range plans {
		partition := dedupe.Partition(pl.RuleID, pl.Destination)
		if req.Test {
			partition, err = dedupe.NoncePartition(pl.RuleID, pl.Destination)
			if err != nil {
				return Outcome{}, h.transient(ctx, req, parsed, "test nonce", err)
			}
		}
		keys[i] = dedupe.IdempotencyKey(ep.ID, pl.Group, partition)
	}

	items := make([]*item, len(plans))
	var muted, suppressed int

	// Mute plans become terminal rows; everything else goes to suppression.
	deliverIdx := make([]int, 0, len(plans))
	deliverPlans := make([]domain.DeliveryPlan, 0, len(plans))
	for i, pl := range plans {
		if pl.Action == domain.ActionMute {
			muted += len(pl.Group.Alerts)
			items[i] = h.terminalItem(req, parsed, pl, keys[i], domain.DeliveryMuted,
				fmt.Sprintf("muted by rule %q: %d alerts", pl.RuleName, len(pl.Group.Alerts)), now)
			continue
		}
		deliverIdx = append(deliverIdx, i)
		deliverPlans = append(deliverPlans, pl)
	}

	kept, dropped, nSuppressed, err := h.suppress(ctx, req, deliverPlans, deliverIdx, now)
	if err != nil {
		return Outcome{}, h.transient(ctx, req, parsed, "suppress", err)
	}
	suppressed = nSuppressed
	for _, i := range dropped {
		pl := plans[i]
		items[i] = h.terminalItem(req, parsed, pl, keys[i], domain.DeliverySuppressed,
			fmt.Sprintf("suppressed repeat of rule %q: %d alerts", pl.RuleName, len(pl.Group.Alerts)), now)
	}

	for _, kp := range kept {
		rendered, rerr := h.d.Renderer.Render(ctx, ep, kp.plan)
		if rerr != nil {
			return Outcome{}, h.transient(ctx, req, parsed, "render", rerr)
		}
		h.recordRender(ep.Service, rendered)
		items[kp.idx] = &item{
			delivery: h.pendingDelivery(req, parsed, kp.plan, keys[kp.idx], rendered, now),
			marks:    kp.marks,
		}
	}

	return h.enqueue(ctx, req, parsed, items, muted, suppressed, now)
}

// keptPlan is a deliver plan that survived suppression: the plan, its index in
// the routed plan list and the repeat marks to write with its row.
type keptPlan struct {
	plan  domain.DeliveryPlan
	idx   int
	marks []store.RepeatMark
}

// suppress runs stage 3 over the deliver plans and maps the result back to
// indexes into the routed plan list. Test requests bypass suppression.
func (h *handler) suppress(ctx context.Context, req Request, plans []domain.DeliveryPlan, idx []int, now time.Time) (
	kept []keptPlan, dropped []int, n int, err error,
) {
	if len(plans) == 0 {
		return nil, nil, 0, nil
	}
	if len(idx) != len(plans) {
		return nil, nil, 0, errors.New("deliver plans and their indexes differ in length")
	}
	if req.Test {
		kept = make([]keptPlan, len(plans))
		for k, pl := range plans {
			kept[k] = keptPlan{plan: pl, idx: idx[k]}
		}
		return kept, nil, 0, nil
	}
	res, err := h.d.Suppressor.Filter(ctx, req.Endpoint, plans, now)
	if err != nil {
		return nil, nil, 0, err
	}
	if len(res.Kept) != len(res.Plans) || len(res.Marks) != len(res.Plans) {
		return nil, nil, 0, errors.New("suppressor returned inconsistent Kept/Marks lengths")
	}
	kept = make([]keptPlan, len(res.Kept))
	for k, in := range res.Kept {
		if in < 0 || in >= len(idx) {
			return nil, nil, 0, errors.New("suppressor returned an out-of-range plan index")
		}
		kept[k] = keptPlan{plan: res.Plans[k], idx: idx[in], marks: res.Marks[k]}
	}
	for _, in := range res.Dropped {
		if in < 0 || in >= len(idx) {
			return nil, nil, 0, errors.New("suppressor returned an out-of-range plan index")
		}
		dropped = append(dropped, idx[in])
	}
	return kept, dropped, res.Suppressed, nil
}

func (h *handler) recordRender(service string, r Rendered) {
	h.d.Metrics.RenderDuration(service, r.Result.Duration)
	if r.Result.Fallback {
		h.d.Metrics.RenderEvent("fallback_template")
		h.log.Warn("fallback template used", "provider", service, "rule_id", r.Plan.RuleID)
	}
	if r.Result.Hidden > 0 {
		h.d.Metrics.RenderEvent("summarized")
	}
	if r.Result.Truncated {
		h.d.Metrics.RenderEvent("truncated")
	}
}

// baseDelivery fills the fields common to every row kind.
func (h *handler) baseDelivery(req Request, parsed Parsed, pl domain.DeliveryPlan, key string, now time.Time) domain.Delivery {
	ep := req.Endpoint
	return domain.Delivery{
		ID:            domain.NewID(),
		EndpointID:    ep.ID,
		RequestID:     req.RequestID,
		RuleID:        pl.RuleID,
		RuleName:      pl.RuleName,
		Provider:      ep.Service,
		ConnectionID:  ep.ConnectionID,
		Destination:   pl.Destination,
		Source:        parsed.Group.Source,
		GroupKey:      pl.Group.GroupKey,
		AlertCount:    len(pl.Group.Alerts),
		MaxAttempts:   h.d.MaxAttempts,
		NextAttemptAt: now,
		DedupeKey:     key,
		IsTest:        req.Test,
		CreatedAt:     now,
		UpdatedAt:     now,
		ExpiresAt:     now.Add(h.d.MaxAge),
	}
}

func (h *handler) pendingDelivery(req Request, parsed Parsed, pl domain.DeliveryPlan, key string, r Rendered, now time.Time) domain.Delivery {
	d := h.baseDelivery(req, parsed, pl, key, now)
	d.Status = domain.DeliveryPending
	d.Message = r.Result.Text
	d.Dialect = r.Result.Dialect
	return d
}

// terminalItem builds a muted or suppressed row: never rendered, never sent.
func (h *handler) terminalItem(req Request, parsed Parsed, pl domain.DeliveryPlan, key string, status domain.DeliveryStatus, note string, now time.Time) *item {
	d := h.baseDelivery(req, parsed, pl, key, now)
	d.Status = status
	d.Message = note
	d.Dialect = domain.DialectPlain
	return &item{delivery: d}
}

// enqueue writes the request log row, every delivery row and the repeat marks in
// one store call and derives the Outcome.
func (h *handler) enqueue(ctx context.Context, req Request, parsed Parsed, items []*item, muted, suppressed int, now time.Time) (Outcome, error) {
	batchItems := make([]store.EnqueueItem, 0, len(items))
	status := make(map[string]domain.DeliveryStatus, len(items))
	pending := 0
	for _, it := range items {
		if it == nil {
			continue
		}
		batchItems = append(batchItems, store.EnqueueItem{Delivery: it.delivery, RepeatMarks: it.marks})
		status[it.delivery.ID] = it.delivery.Status
		if it.delivery.Status == domain.DeliveryPending {
			pending++
		}
	}

	rl := h.requestLog(req, parsed, now)
	switch {
	case pending > 0:
		rl.Outcome, rl.HTTPStatus = domain.RequestAccepted, 202
	case suppressed > 0 && muted == 0:
		rl.Outcome, rl.HTTPStatus = domain.RequestSuppressed, 200
	default:
		rl.Outcome, rl.HTTPStatus = domain.RequestMuted, 200
	}

	ectx, cancel := context.WithTimeout(context.WithoutCancel(ctx), h.d.EnqueueTimeout)
	defer cancel()
	res, err := h.d.Store.Outbox().Enqueue(ectx, store.EnqueueBatch{
		Request:           rl,
		Items:             batchItems,
		Now:               now,
		IdempotencyWindow: h.d.IdempotencyWindow,
	})
	if err != nil {
		h.log.Error("enqueue failed", "request_id", req.RequestID, "endpoint_id", req.Endpoint.ID, "err", err)
		return Outcome{}, &RetryAfterError{Err: fmt.Errorf("%w: enqueue: %w", ErrTransient, err), RetryAfter: h.d.RetryAfter}
	}

	insertedPending := 0
	insertedMuted, insertedSuppressed := 0, 0
	for _, id := range res.Inserted {
		switch status[id] {
		case domain.DeliveryPending:
			insertedPending++
		case domain.DeliveryMuted:
			insertedMuted++
		case domain.DeliverySuppressed:
			insertedSuppressed++
		}
	}

	out := Outcome{
		DeliveryIDs: res.Inserted,
		Duplicates:  res.Duplicates,
		Muted:       muted,
		Suppressed:  suppressed,
		Detection:   parsed.Detection,
		AlertCount:  len(parsed.Group.Alerts),
	}
	switch {
	case len(res.Inserted) == 0 && res.Duplicates > 0:
		out.Kind = OutcomeDuplicate
	case insertedPending > 0:
		out.Kind = OutcomeAccepted
	case insertedSuppressed > 0 && insertedMuted == 0:
		out.Kind = OutcomeSuppressed
	default:
		out.Kind = OutcomeMuted
	}

	if res.Duplicates > 0 {
		h.d.Metrics.DedupeHit("idempotency", res.Duplicates)
	}
	if suppressed > 0 {
		h.d.Metrics.DedupeHit("repeat_suppression", suppressed)
	}
	if insertedPending > 0 && h.d.OnEnqueue != nil {
		h.d.OnEnqueue(insertedPending)
	}
	h.log.Info("request handled",
		"request_id", req.RequestID, "endpoint_id", req.Endpoint.ID,
		"source", string(req.Endpoint.Source), "source_detected", string(parsed.Detection.Source),
		"outcome", string(out.Kind), "alerts", out.AlertCount, "deliveries", len(res.Inserted), "duplicates", res.Duplicates)
	return out, nil
}

// requestLog builds the request-log row for a parsed request.
func (h *handler) requestLog(req Request, parsed Parsed, now time.Time) domain.RequestLog {
	g := parsed.Group
	firing, _ := g.Counts()
	rl := h.baseRequestLog(req, now)
	rl.SourceDetected = parsed.Detection.Source
	rl.DetectOutcome = parsed.Detection.Outcome
	rl.DetectScore = int(parsed.Detection.Score)
	rl.Format = g.Format
	rl.AlertCount = len(g.Alerts)
	rl.FiringCount = firing
	rl.GroupKey = g.GroupKey
	rl.TruncatedAlerts = g.TruncatedAlerts
	return rl
}

func (h *handler) baseRequestLog(req Request, now time.Time) domain.RequestLog {
	received := req.ReceivedAt
	if received.IsZero() {
		received = now
	}
	rl := domain.RequestLog{
		ID:              req.RequestID,
		EndpointID:      req.Endpoint.ID,
		ReceivedAt:      received,
		RemoteIP:        req.RemoteIP,
		Method:          req.Method,
		ContentLength:   int64(len(req.Body)),
		UserAgent:       truncateUTF8(req.Header.Get("User-Agent"), userAgentMax),
		SourceRequested: req.Endpoint.Source,
		DurationMS:      max(h.d.Now().Sub(received).Milliseconds(), 0),
		Tags:            req.Tags,
	}
	if h.d.StorePayloads && utf8.Valid(req.Body) && !strings.ContainsRune(string(req.Body), 0) {
		rl.Payload = string(req.Body)
	}
	return rl
}

// parseFailure records the request-log row of a request that could not be
// parsed and returns err unchanged when it is one of the typed 4xx errors,
// or wrapped as transient otherwise.
func (h *handler) parseFailure(ctx context.Context, req Request, parsed Parsed, err error) error {
	rl := h.baseRequestLog(req, h.d.Now())
	rl.SourceDetected = parsed.Detection.Source
	rl.DetectOutcome = parsed.Detection.Outcome
	rl.DetectScore = int(parsed.Detection.Score)
	rl.Error = truncateUTF8(err.Error(), logErrorMax)

	src := string(req.Endpoint.Source)
	switch {
	case errors.Is(err, ErrInvalidPayload):
		rl.Outcome, rl.HTTPStatus = domain.RequestInvalid, 400
		reason := "invalid_json"
		if len(req.Body) == 0 {
			reason = "empty"
		}
		h.d.Metrics.ParseError(src, reason)
	case errors.Is(err, ErrUnrecognized):
		rl.Outcome, rl.HTTPStatus = domain.RequestUnrecognized, 422
		h.d.Metrics.ParseError(src, "unrecognized")
		h.log.Warn("unrecognized payload", "request_id", req.RequestID, "endpoint_id", req.Endpoint.ID, "source", src)
	default:
		rl.Outcome, rl.HTTPStatus = domain.RequestError, 503
		h.log.Error("parse stage failed", "request_id", req.RequestID, "endpoint_id", req.Endpoint.ID, "err", err)
		err = &RetryAfterError{Err: fmt.Errorf("%w: %w", ErrTransient, err), RetryAfter: h.d.RetryAfter}
	}
	h.insertRequest(ctx, rl)
	return err
}

// transient logs the failure, records the request row on a best-effort basis
// and returns the 503 error.
func (h *handler) transient(ctx context.Context, req Request, parsed Parsed, stage string, err error) error {
	h.log.Error("pipeline stage failed", "request_id", req.RequestID, "endpoint_id", req.Endpoint.ID, "stage", stage, "err", err)
	rl := h.requestLog(req, parsed, h.d.Now())
	rl.Outcome, rl.HTTPStatus = domain.RequestError, 503
	rl.Error = truncateUTF8(stage+": "+err.Error(), logErrorMax)
	h.insertRequest(ctx, rl)
	return &RetryAfterError{Err: fmt.Errorf("%w: %s: %w", ErrTransient, stage, err), RetryAfter: h.d.RetryAfter}
}

// noPlans handles a router that produced no plan: the request is logged as
// muted and nothing is delivered.
func (h *handler) noPlans(ctx context.Context, req Request, parsed Parsed) (Outcome, error) {
	rl := h.requestLog(req, parsed, h.d.Now())
	rl.Outcome, rl.HTTPStatus = domain.RequestMuted, 200
	h.insertRequest(ctx, rl)
	return Outcome{Kind: OutcomeMuted, Detection: parsed.Detection, AlertCount: len(parsed.Group.Alerts), Muted: len(parsed.Group.Alerts)}, nil
}

func (h *handler) insertRequest(ctx context.Context, rl domain.RequestLog) {
	ictx, cancel := context.WithTimeout(context.WithoutCancel(ctx), h.d.EnqueueTimeout)
	defer cancel()
	if err := h.d.Store.Requests().Insert(ictx, rl); err != nil {
		h.log.Warn("request log insert failed", "request_id", rl.ID, "err", err)
	}
}

// truncateUTF8 cuts s to at most max bytes on a rune boundary.
func truncateUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
