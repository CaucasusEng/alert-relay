package metrics

import (
	"net/http"
	"time"
)

// noop is the Recorder used when metrics.enabled=false. It owns no registry and
// no collectors; every method does nothing and Handler returns nil.
type noop struct{}

// NewNoop returns the no-op Recorder.
func NewNoop() Recorder { return noop{} }

func (noop) WebhookRequest(string, string, int)             {}
func (noop) AuthFailure(string, string)                     {}
func (noop) ParseError(string, string)                      {}
func (noop) DetectOutcome(string)                           {}
func (noop) DedupeHit(string, int)                          {}
func (noop) RateLimitRejection(string)                      {}
func (noop) RenderDuration(string, time.Duration)           {}
func (noop) RenderEvent(string)                             {}
func (noop) DeliveryResult(string, string)                  {}
func (noop) DeliveryRetry(string)                           {}
func (noop) DeadLetter(string, string)                      {}
func (noop) DeliveryDuration(string, string, time.Duration) {}
func (noop) QueueDepth(int64, int64, int64)                 {}
func (noop) WhatsAppState(string)                           {}
func (noop) WhatsAppEvent(string)                           {}
func (noop) RetentionDeleted(string, int64)                 {}
func (noop) QueueBackendUp(string, bool)                    {}
func (noop) QueueBackendError(string)                       {}
func (noop) TagsDropped(string)                             {}
func (noop) Handler() http.Handler                          { return nil }
