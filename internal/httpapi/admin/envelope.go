package admin

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/service"
)

// maxBodyBytes caps every admin request body.
const maxBodyBytes = 1 << 20

type errorBody struct {
	Code      string            `json:"code"`
	Message   string            `json:"message"`
	Fields    map[string]string `json:"fields,omitempty"`
	RequestID string            `json:"request_id,omitempty"`
}

type errorEnvelope struct {
	Error errorBody `json:"error"`
}

// noStore marks every API response as uncacheable.
func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		http.Error(w, `{"error":{"code":"internal","message":"internal error"}}`, http.StatusInternalServerError)
		return
	}
	hd := w.Header()
	hd.Set("Content-Type", "application/json")
	hd.Set("Cache-Control", "no-store")
	hd.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func (h *handler) writeError(w http.ResponseWriter, r *http.Request, status int, code, msg string, fields map[string]string) {
	writeJSON(w, status, errorEnvelope{Error: errorBody{
		Code: code, Message: msg, Fields: fields, RequestID: w.Header().Get("X-Request-Id"),
	}})
}

// fail maps a service error to the envelope. Unknown errors are bugs: 500 and a
// log line with the request id (never the cause in the response).
func (h *handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	se, ok := service.AsError(err)
	if !ok {
		se = service.Internal(err)
	}
	status := http.StatusInternalServerError
	switch se.Code {
	case service.CodeBadRequest:
		status = http.StatusBadRequest
	case service.CodeNotFound:
		status = http.StatusNotFound
	case service.CodeConflict:
		status = http.StatusConflict
	case service.CodeValidation, service.CodeTemplate, service.CodeUnrecognized:
		status = http.StatusUnprocessableEntity
	case service.CodeUnavailable:
		status = http.StatusServiceUnavailable
	case service.CodeNotConnected:
		status = http.StatusConflict
	case service.CodeProviderUnavailable:
		status = http.StatusBadGateway
	case service.CodeInternal:
		status = http.StatusInternalServerError
	}
	if status >= http.StatusInternalServerError && se.Err != nil {
		h.log.Error("admin request failed", "method", r.Method, "path", r.URL.Path,
			"request_id", w.Header().Get("X-Request-Id"), "code", string(se.Code), "err", secrets.SanitizeError(se.Err))
	}
	if status == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "5")
	}
	h.writeError(w, r, status, string(se.Code), se.Message, se.Fields)
}

// decode reads a JSON body into dst: Content-Type must be application/json
// (415), the body at most 1 MiB (413), unknown fields and trailing data are
// rejected (400). It reports false after writing the error. allowEmpty treats
// an absent body as {}.
func (h *handler) decode(w http.ResponseWriter, r *http.Request, dst any, allowEmpty bool) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			h.writeError(w, r, http.StatusRequestEntityTooLarge, "payload_too_large", "request body is too large", nil)
		} else {
			h.writeError(w, r, http.StatusBadRequest, "bad_request", "could not read the request body", nil)
		}
		return false
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		if allowEmpty {
			return true
		}
		h.writeError(w, r, http.StatusBadRequest, "bad_request", "request body is required", nil)
		return false
	}
	if mt, _, perr := mime.ParseMediaType(r.Header.Get("Content-Type")); perr != nil || mt != "application/json" {
		h.writeError(w, r, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json", nil)
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		h.writeError(w, r, http.StatusBadRequest, "bad_request", decodeMessage(err), nil)
		return false
	}
	if dec.More() {
		h.writeError(w, r, http.StatusBadRequest, "bad_request", "request body must contain a single JSON value", nil)
		return false
	}
	return true
}

// decodeMessage turns a decoder error into a message that never echoes values.
func decodeMessage(err error) string {
	var ute *json.UnmarshalTypeError
	var se *json.SyntaxError
	switch {
	case errors.As(err, &ute):
		if ute.Field != "" {
			return "field " + ute.Field + " has the wrong type"
		}
		return "the request body has the wrong type"
	case errors.As(err, &se):
		return "the request body is not valid JSON"
	case strings.HasPrefix(err.Error(), "json: unknown field"):
		return "unknown field " + strings.TrimPrefix(err.Error(), "json: unknown field ")
	}
	return "the request body is not valid JSON"
}

// baseURL is server.public_url, or the scheme and host of the request.
func (h *handler) baseURL(r *http.Request) string {
	if h.publicURL != "" {
		return strings.TrimRight(h.publicURL, "/")
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return (&url.URL{Scheme: scheme, Host: r.Host}).String()
}

func (h *handler) listParams(r *http.Request) service.ListParams {
	q := r.URL.Query()
	return service.ListParams{
		EndpointID: q.Get("endpoint_id"), Status: q.Get("status"), Outcome: q.Get("outcome"),
		Since: q.Get("since"), Until: q.Get("until"), IsTest: q.Get("is_test"),
		Limit: q.Get("limit"), Cursor: q.Get("cursor"),
	}
}

func retryAfterSeconds(d time.Duration) string {
	s := max(int(d.Seconds())+1, 1)
	return strconv.Itoa(s)
}
