package middleware

import (
	"log/slog"
	"net/http"
	"runtime"
	"runtime/debug"
)

// Recover turns a panic in the downstream handler into a logged generic 500.
// http.ErrAbortHandler is re-panicked so net/http aborts the connection as
// intended. The panic value is not logged (it could carry request data); only
// its type, the message of runtime errors and the stack are.
func Recover(logger *slog.Logger) func(http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sw := wrapWriter(w)
			defer func() {
				rec := recover()
				if rec == nil {
					return
				}
				if rec == http.ErrAbortHandler { //nolint:errorlint // sentinel panic value compared by identity, as net/http does
					panic(rec)
				}
				attrs := []any{
					slog.String("request_id", sw.Header().Get(RequestIDHeader)),
					slog.String("panic_type", typeName(rec)),
					slog.String("stack", string(debug.Stack())),
				}
				if re, ok := rec.(runtime.Error); ok {
					attrs = append(attrs, slog.Any("err", re))
				}
				logger.Error("panic recovered", attrs...)
				if !sw.wrote {
					WriteError(sw, http.StatusInternalServerError, "internal error")
				}
			}()
			next.ServeHTTP(sw, r)
		})
	}
}
