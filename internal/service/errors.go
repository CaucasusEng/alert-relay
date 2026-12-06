package service

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Code is the machine-readable error code of the admin API envelope.
type Code string

// The error codes the service layer produces. The HTTP layer maps each to a status.
const (
	CodeBadRequest   Code = "bad_request"
	CodeNotFound     Code = "not_found"
	CodeConflict     Code = "conflict"
	CodeValidation   Code = "validation_failed"
	CodeTemplate     Code = "template_error"
	CodeUnrecognized Code = "unrecognized_payload"
	CodeUnavailable  Code = "unavailable"
	CodeInternal     Code = "internal"
	// CodeNotConnected: the provider needs a live session first (WhatsApp not paired).
	CodeNotConnected Code = "not_connected"
	// CodeProviderUnavailable: Telegram or WhatsApp itself failed or refused.
	CodeProviderUnavailable Code = "provider_unavailable"
)

// Error is the typed error of every service method. Message is safe to show to
// the admin; Err (never shown) carries the cause for logs.
type Error struct {
	Code    Code
	Message string
	// Fields maps dotted JSON paths to messages (validation_failed, template_error, conflict).
	Fields map[string]string
	Err    error
}

// Error implements error.
func (e *Error) Error() string {
	var msg strings.Builder
	msg.WriteString(string(e.Code) + ": " + e.Message)
	if len(e.Fields) > 0 {
		keys := make([]string, 0, len(e.Fields))
		for k := range e.Fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			msg.WriteString("; " + k + ": " + e.Fields[k])
		}
	}
	return msg.String()
}

// Unwrap returns the underlying cause.
func (e *Error) Unwrap() error { return e.Err }

// AsError extracts a *Error from err.
func AsError(err error) (*Error, bool) {
	if se, ok := errors.AsType[*Error](err); ok {
		return se, true
	}
	return nil, false
}

// NotFound reports a missing resource.
func NotFound(what string) *Error {
	return &Error{Code: CodeNotFound, Message: what + " not found"}
}

// BadRequest reports a malformed request (query parameter, JSON shape).
func BadRequest(msg string) *Error { return &Error{Code: CodeBadRequest, Message: msg} }

// Conflict reports a state conflict (duplicate name, referenced connection).
func Conflict(msg string, fields map[string]string) *Error {
	return &Error{Code: CodeConflict, Message: msg, Fields: fields}
}

// Unavailable wraps a transient store or provider failure.
func Unavailable(err error) *Error {
	return &Error{Code: CodeUnavailable, Message: "service unavailable", Err: err}
}

// Internal wraps an unexpected failure; the cause is logged, never returned.
func Internal(err error) *Error {
	return &Error{Code: CodeInternal, Message: "internal error", Err: err}
}

// ValidationError reports field errors (code validation_failed).
func ValidationError(fields map[string]string) *Error {
	return &Error{Code: CodeValidation, Message: "one or more fields are invalid", Fields: fields}
}

// fieldErrors collects validation problems keyed by dotted path.
type fieldErrors map[string]string

func (f fieldErrors) add(field, format string, args ...any) {
	if _, dup := f[field]; !dup {
		f[field] = fmt.Sprintf(format, args...)
	}
}

func (f fieldErrors) err() *Error {
	if len(f) == 0 {
		return nil
	}
	return ValidationError(f)
}

var lineRE = regexp.MustCompile(`\(line (\d+)\)`)

// templateLine extracts the line number from a render error ("... (line 3): ...").
func templateLine(err error) int {
	m := lineRE.FindStringSubmatch(err.Error())
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}
