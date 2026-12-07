// Package render turns an AlertGroup into a provider-ready message using a
// sandboxed text/template. This file is the public API; the engine lives in
// sibling files.
package render

import (
	"context"
	"errors"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// The render errors. Callers match them with errors.Is.
var (
	ErrParse          = errors.New("render: template parse error") // permanent, user error
	ErrForbidden      = errors.New("render: forbidden construct")  // permanent, user error
	ErrTimeout        = errors.New("render: execution timeout")
	ErrOutputTooLarge = errors.New("render: output exceeds limit")
	ErrExec           = errors.New("render: execution error")
)

// EndpointInfo is the only endpoint data templates can see.
type EndpointInfo struct {
	ID   string
	Name string
}

// Request is one render call.
type Request struct {
	Template string // template text; must be non-empty (the caller resolves defaults)
	Group    domain.AlertGroup
	Endpoint EndpointInfo
	Dialect  domain.Dialect
	// Escape is used when Dialect == domain.DialectCustom (Provider.Escape).
	Escape   func(string) string
	MaxLen   int            // visible-length budget in UTF-16 units
	Location *time.Location // nil = UTC
	Now      time.Time      // zero = time.Now()
}

// Warning is a non-fatal finding (lint at save time, notes at render time).
type Warning struct {
	Code    string // "no_more_ref" | "raw_on_data" | "nesting_deep" | "truncated" | "summarized" | ...
	Message string
	Line    int // 0 if unknown
	// Column is the 1-based character column on Line, 0 if unknown.
	Column int
	// Key is the label, annotation or tag name a key warning is about, and
	// Suggest the closest known name ("" if none is close).
	Key     string
	Suggest string
}

// KnownValidator is implemented by engines that can also compare the label,
// annotation and tag names a template reads with the keys an endpoint
// carries. It is separate from Engine so that existing Engine fakes keep
// working; use ValidateWithKnown to call it.
type KnownValidator interface {
	// ValidateWithKnown is Validate plus the unknown_label, unknown_annotation
	// and unknown_tag warnings. Unknown keys are warnings, never errors.
	ValidateWithKnown(template string, known KnownKeys) ([]Warning, error)
}

// ValidateWithKnown runs the key check when the engine supports it and plain
// Validate otherwise.
func ValidateWithKnown(e Engine, template string, known KnownKeys) ([]Warning, error) {
	if kv, ok := e.(KnownValidator); ok {
		return kv.ValidateWithKnown(template, known)
	}
	return e.Validate(template)
}

// Result is a rendered, fitted message.
type Result struct {
	Text       string
	Dialect    domain.Dialect
	VisibleLen int  // UTF-16 units of visible text
	Shown      int  // alerts exposed to the template in the final render
	Hidden     int  // alerts omitted to fit (the "and N more" count)
	Truncated  bool // hard truncation was needed even after summarising
	Fallback   bool // the built-in minimal template was used (template failed)
	Warnings   []Warning
	Duration   time.Duration
}

// Engine is safe for concurrent use.
type Engine interface {
	// Render never returns a half result: on error Result is zero. Callers that
	// must not lose alerts use RenderOrFallback.
	Render(ctx context.Context, r Request) (Result, error)
	// RenderOrFallback renders r.Template; on any error it renders the built-in
	// minimal plain template and sets Result.Fallback. It returns an error only
	// if even the fallback fails (which is a bug).
	RenderOrFallback(ctx context.Context, r Request) (Result, error)
	// Validate is the save-time check: size, parse, forbidden constructs, lint
	// warnings, and a dry-run execution against built-in sample groups (this is
	// what catches a typo such as .Statuss on a struct, which text/template only
	// reports at execution time).
	Validate(template string) ([]Warning, error)
}

// Formatter is the per-dialect text toolkit. Provider adapters use it for
// fallbacks (strip markup) and the engine uses it for escaping and fitting.
type Formatter interface {
	Escape(plain string) string
	// VisibleLen counts UTF-16 code units of the text a user sees (tags and
	// entity syntax excluded).
	VisibleLen(rendered string) int
	// Strip converts rendered markup to plain visible text (for plain fallbacks).
	Strip(rendered string) string
	// Truncate cuts rendered text to at most max visible units, never inside a
	// tag or entity, closes open tags, and appends ellipsis.
	Truncate(rendered string, max int, ellipsis string) string
}

// FormatterFor returns the Formatter of a dialect. For DialectCustom the
// supplied escape func is used and measuring/stripping are plain-text.
func FormatterFor(d domain.Dialect, customEscape func(string) string) Formatter {
	return dialectFor(d, customEscape)
}
