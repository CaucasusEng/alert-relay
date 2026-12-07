// Package pipeline wires parse -> route -> suppress -> render -> enqueue.
// Each stage is an interface so it can be tested and replaced independently.
package pipeline

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/render"
	"github.com/NoobforAl/alert-relay/internal/source"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// Request is an authenticated, size-limited ingest request.
type Request struct {
	RequestID  string
	Endpoint   domain.Endpoint
	Header     http.Header
	Body       []byte
	RemoteIP   string
	Method     string
	ReceivedAt time.Time
	// Test marks admin test-sends: dedupe keys get a random nonce, repeat
	// suppression is bypassed, deliveries carry IsTest.
	Test bool
	// Tags are the effective, already validated webhook tags of the request
	// (endpoint defaults, URL args, X-Alert-Relay-Tag-* headers). The pipeline
	// copies them onto the parsed group, so routing, rendering, dedupe and the
	// request log all see the same set. nil when there are none.
	Tags map[string]string
}

// Parsed is the output of the parse stage.
type Parsed struct {
	Group     domain.AlertGroup
	Detection source.Detection
}

// Typed pipeline errors. The ingest handler maps them to HTTP (section 5.2).
var (
	ErrInvalidPayload = errors.New("pipeline: invalid payload")      // -> 400
	ErrUnrecognized   = errors.New("pipeline: unrecognized payload") // -> 422
	ErrBackpressure   = errors.New("pipeline: queue full")           // -> 503 + Retry-After
	ErrTransient      = errors.New("pipeline: transient failure")    // -> 503 + Retry-After (DB down, ...)
)

// RetryAfterError carries the Retry-After hint of ErrBackpressure / ErrTransient.
type RetryAfterError struct {
	Err        error
	RetryAfter time.Duration
}

func (e *RetryAfterError) Error() string { return e.Err.Error() }
func (e *RetryAfterError) Unwrap() error { return e.Err }

// Parser is stage 1: choose the source (explicit or detect) and parse.
type Parser interface {
	Parse(ctx context.Context, req Request) (Parsed, error)
}

// Router is stage 2: ordered rules -> delivery plans (section 7). Pure.
type Router interface {
	Resolve(ep domain.Endpoint, rules []domain.Rule, g domain.AlertGroup, now time.Time) []domain.DeliveryPlan
}

// Suppressor is stage 3: repeat suppression (section 8.2). A no-op when the
// endpoint's RepeatSuppress is 0. It returns the plans with already-notified
// alerts removed (plans left with no alerts are dropped) and the marks to
// persist with each kept plan, keyed by plan index.
type Suppressor interface {
	Filter(ctx context.Context, ep domain.Endpoint, plans []domain.DeliveryPlan, now time.Time) (SuppressResult, error)
}

// SuppressResult is what a Suppressor returns: the plans to keep and what was removed.
type SuppressResult struct {
	Plans      []domain.DeliveryPlan
	Kept       []int                // Kept[i] = index in the input plans of Plans[i] (idempotency keys are computed before filtering)
	Marks      [][]store.RepeatMark // len == len(Plans)
	Suppressed int                  // alerts removed
	Dropped    []int                // input plan indexes left with no alerts (logged as suppressed rows)
}

// Rendered is the output of stage 4 for one plan.
type Rendered struct {
	Plan   domain.DeliveryPlan
	Result render.Result
}

// Renderer is stage 4: resolve the effective template (plan > endpoint >
// provider default), resolve the dialect, and render with fallback.
type Renderer interface {
	Render(ctx context.Context, ep domain.Endpoint, plan domain.DeliveryPlan) (Rendered, error)
}

// OutcomeKind summarises Handle for the HTTP layer.
type OutcomeKind string

// The outcomes, each with the HTTP status it maps to.
const (
	OutcomeAccepted   OutcomeKind = "accepted"   // >= 1 row inserted           -> 202
	OutcomeDuplicate  OutcomeKind = "duplicate"  // all rows were duplicates    -> 200
	OutcomeMuted      OutcomeKind = "muted"      // only mute rules matched     -> 200
	OutcomeSuppressed OutcomeKind = "suppressed" // everything repeat-suppressed -> 200
)

// Outcome is the result of Handle.
type Outcome struct {
	Kind        OutcomeKind
	DeliveryIDs []string
	Duplicates  int
	Muted       int // alerts matched by mute rules
	Suppressed  int // alerts removed by repeat suppression
	Detection   source.Detection
	AlertCount  int
}

// Pipeline is the whole ingest use case after authentication.
// Errors are the typed errors above (possibly wrapped in *RetryAfterError).
type Pipeline interface {
	Handle(ctx context.Context, req Request) (Outcome, error)
}
