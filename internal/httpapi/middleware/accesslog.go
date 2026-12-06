package middleware

import (
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	webhookPrefix  = "/webhook/"
	webhookRoute   = "/webhook/{service}/{endpoint_id}"
	maxLoggedValue = 200
	endpointIDLen  = 32
)

// AccessLog writes one structured line per request after the response was
// sent. It logs only: method, route pattern, status, duration, response size,
// request id, client IP, the endpoint id of webhook calls (only when it has the
// shape of a real id) and the header allow-list User-Agent, Content-Type and
// Content-Length. It never logs the path, the query string, other headers or
// any body, so credentials in them cannot reach the log.
//
// Requests for exactly /healthz and /readyz are logged at debug level (warn
// for 5xx) so probes do not flood the log; every other route stays at info.
//
// clientIP may be nil (the peer address is used). It must be placed inside
// RequestID and must not wrap the request with a new context itself, so the
// route pattern the mux records on the request is visible here.
func AccessLog(logger *slog.Logger, clientIP func(*http.Request) string) func(http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	if clientIP == nil {
		clientIP = PeerIP
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			sw := wrapWriter(w)
			defer func() {
				p := recover()
				status := sw.status
				if p != nil && !sw.wrote {
					status = http.StatusInternalServerError
				} else if status == 0 {
					status = http.StatusOK
				}
				attrs := []slog.Attr{
					slog.String("request_id", sw.Header().Get(RequestIDHeader)),
					slog.String("method", r.Method),
					slog.String("route", route(r)),
					slog.Int("status", status),
					slog.Int64("duration_ms", time.Since(start).Milliseconds()),
					slog.Int64("bytes", sw.bytes),
					slog.String("remote_ip", clientIP(r)),
				}
				if id := webhookEndpointID(r.URL.Path); id != "" {
					attrs = append(attrs, slog.String("endpoint_id", id))
				}
				if v := r.Header.Get("User-Agent"); v != "" {
					attrs = append(attrs, slog.String("user_agent", clip(v)))
				}
				if v := r.Header.Get("Content-Type"); v != "" {
					attrs = append(attrs, slog.String("content_type", clip(v)))
				}
				if r.ContentLength >= 0 {
					attrs = append(attrs, slog.String("content_length", strconv.FormatInt(r.ContentLength, 10)))
				}
				level := slog.LevelInfo
				if status >= http.StatusBadRequest {
					level = slog.LevelWarn
				}
				if isProbePath(r.URL.Path) && status < http.StatusInternalServerError {
					// Container HEALTHCHECK and orchestrator probes hit these every few
					// seconds; they are logged at debug unless the server itself failed.
					level = slog.LevelDebug
				}
				logger.LogAttrs(r.Context(), level, "http request", attrs...)
				if p != nil {
					panic(p)
				}
			}()
			next.ServeHTTP(sw, r)
		})
	}
}

// isProbePath reports whether path is exactly a liveness or readiness probe.
func isProbePath(path string) bool { return path == "/healthz" || path == "/readyz" }

// route is the mux pattern of the request (method prefix removed). Webhook
// URLs never appear raw; unmatched requests log "unmatched" instead of the path.
func route(r *http.Request) string {
	if strings.HasPrefix(r.URL.Path, webhookPrefix) {
		return webhookRoute
	}
	pat := r.Pattern
	if pat == "" {
		return "unmatched"
	}
	if _, rest, ok := strings.Cut(pat, " "); ok {
		pat = rest
	}
	if strings.HasPrefix(pat, webhookPrefix) {
		return webhookRoute
	}
	return pat
}

// webhookEndpointID extracts the endpoint id of /webhook/{service}/{id} when it
// looks like a real id (32 lower-case hex characters). Anything else is
// attacker-chosen noise and is not logged.
func webhookEndpointID(path string) string {
	rest, ok := strings.CutPrefix(path, webhookPrefix)
	if !ok {
		return ""
	}
	_, id, ok := strings.Cut(rest, "/")
	if !ok || len(id) != endpointIDLen {
		return ""
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return ""
		}
	}
	return id
}

func clip(s string) string {
	if len(s) > maxLoggedValue {
		s = s[:maxLoggedValue]
	}
	return strings.ToValidUTF8(s, "?")
}
