package ingest

import (
	"log/slog"
	"net/http"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/tags"
)

// tagMetrics is the optional metrics surface of tag parsing. metrics.Recorder
// implementations provide it; a Metrics value without it records nothing.
type tagMetrics interface {
	TagsDropped(reason string)
}

// requestTags builds the effective webhook tags of one authenticated request:
// the endpoint's default tags, overridden by URL query args, overridden by
// X-Alert-Relay-Tag-<Name> headers. It never fails: an invalid, reserved or
// surplus tag is dropped (debug log plus alertrelay_tags_dropped_total), the
// alert is processed regardless. The query string is read for tags only and is
// never logged; credentials are not taken from it (authentication has already
// happened, from headers and body).
func (h *Handler) requestTags(c *reqCtx, ep domain.Endpoint, r *http.Request) map[string]string {
	eff, drops := tags.Merge(ep.Tags, r.URL.Query(), r.Header)
	if len(drops) == 0 {
		return eff
	}
	tm, _ := h.cfg.Metrics.(tagMetrics)
	for _, d := range drops {
		if tm != nil {
			tm.TagsDropped(d.Reason)
		}
		c.log.Debug("webhook tag dropped", slog.String("reason", d.Reason), slog.String("tag", d.Name))
	}
	return eff
}
