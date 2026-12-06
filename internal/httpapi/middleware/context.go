// Package middleware holds the shared HTTP middleware (recover, request id, access log, limits, security headers).
//
// Concurrency: every middleware is stateless apart from its configuration, so
// the handlers it returns are safe for concurrent use. The request id and the
// request-scoped logger travel in the context through the logging package
// (logging.RequestID, logging.FromContext).
package middleware

import (
	"encoding/json"
	"net/http"
)

// RequestIDHeader is the response header that carries the request id.
const RequestIDHeader = "X-Request-Id"

// WriteError writes the generic JSON error body {"error":msg}. It never
// echoes request data.
func WriteError(w http.ResponseWriter, status int, msg string) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
