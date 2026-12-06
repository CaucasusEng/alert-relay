package middleware

import (
	"log/slog"
	"net/http"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/logging"
)

// RequestID assigns a new UUIDv7 to every request (a client-supplied
// X-Request-Id is deliberately ignored), echoes it in the X-Request-Id response
// header and stores it in the context together with a request-scoped logger
// derived from logger and carrying request_id (see logging.RequestID and
// logging.FromContext).
func RequestID(logger *slog.Logger) func(http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := domain.NewID()
			w.Header().Set(RequestIDHeader, id)
			ctx := logging.NewContext(r.Context(), logger)
			ctx = logging.WithRequestID(ctx, id)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
