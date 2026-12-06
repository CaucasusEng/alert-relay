// Package metrics exposes one typed Recorder. The Prometheus implementation owns
// a dedicated registry; the no-op implementation is used when metrics.enabled=false,
// so "disabled" means no registry, no collectors and no HTTP route.
package metrics

import (
	"net/http"
	"time"
)

// Recorder is the only metrics API other packages see. All label values are
// drawn from closed sets (see section 13); implementations must clamp unknown
// values to "unknown" to keep cardinality bounded.
type Recorder interface {
	WebhookRequest(service, source string, httpStatus int)
	AuthFailure(service, reason string)
	ParseError(source, reason string)
	DetectOutcome(outcome string)
	DedupeHit(kind string, n int)
	RateLimitRejection(scope string)
	RenderDuration(provider string, d time.Duration)
	RenderEvent(event string)
	DeliveryResult(provider, result string)
	DeliveryRetry(provider string)
	DeadLetter(provider, reason string)
	DeliveryDuration(provider, result string, d time.Duration)
	QueueDepth(pending, leased, dead int64)
	WhatsAppState(state string)
	WhatsAppEvent(event string)
	RetentionDeleted(table string, n int64)

	// Handler returns the Prometheus handler, or nil when metrics are disabled.
	Handler() http.Handler
}
