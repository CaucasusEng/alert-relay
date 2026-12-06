package middleware

import (
	"errors"
	"mime"
	"net/http"
)

// IsBodyTooLarge reports whether err comes from reading a body capped by
// http.MaxBytesReader (MaxBody or the ingest handler).
func IsBodyTooLarge(err error) bool {
	var mbe *http.MaxBytesError
	return errors.As(err, &mbe)
}

// MaxBody rejects requests whose declared Content-Length exceeds limit with
// 413 and caps the body of the others with http.MaxBytesReader (readers get an
// error for which IsBodyTooLarge is true).
func MaxBody(limit int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.ContentLength > limit {
				WriteError(w, http.StatusRequestEntityTooLarge, "payload too large")
				return
			}
			if r.Body != nil && r.Body != http.NoBody {
				r.Body = http.MaxBytesReader(w, r.Body, limit)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// IsJSONContentType reports whether a Content-Type header value is
// application/json (parameters such as charset are allowed).
func IsJSONContentType(v string) bool {
	mt, _, err := mime.ParseMediaType(v)
	return err == nil && mt == "application/json"
}

// RequireJSON answers 415 to POST, PUT and PATCH requests that carry a body
// whose Content-Type is not application/json. Requests without a body pass.
func RequireJSON() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodPost, http.MethodPut, http.MethodPatch:
				hasBody := r.ContentLength != 0 || (r.Body != nil && r.Body != http.NoBody)
				if hasBody && !IsJSONContentType(r.Header.Get("Content-Type")) {
					WriteError(w, http.StatusUnsupportedMediaType, "unsupported media type")
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}
