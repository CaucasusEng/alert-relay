package logging

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// Redacted is the replacement text for every scrubbed value.
const Redacted = "[REDACTED]"

// MinSecretLen is the shortest value RegisterSecret accepts; shorter strings
// would match far too much text.
const MinSecretLen = 8

// maxRegistered bounds the registry so per-session tokens cannot grow it
// without limit; the oldest values are evicted first.
const maxRegistered = 4096

// sensitiveKeyRe matches attribute keys whose value is always replaced
// (case-insensitive substring).
var sensitiveKeyRe = regexp.MustCompile(`(?i)password|passwd|secret|token|authorization|cookie|api_key|apikey|dsn|qr|signature|private`)

// valuePatterns scrub secret-shaped substrings from messages and string
// values. Order matters only for readability; replacements do not overlap.
var valuePatterns = []struct {
	re   *regexp.Regexp
	repl string
}{
	// WhatsApp QR payload: ref,noise-key,identity-key,adv-secret.
	{regexp.MustCompile(`\b\d@[A-Za-z0-9+/=_-]{16,}(?:,[A-Za-z0-9+/=_-]{8,})+`), Redacted},
	// Telegram bot token. No leading \b: in API URLs it follows "bot".
	{regexp.MustCompile(`\d{5,}:[A-Za-z0-9_-]{30,}`), Redacted},
	// Authorization schemes.
	{regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`), "$1 " + Redacted},
	// URL userinfo (DSNs, basic-auth URLs).
	{regexp.MustCompile(`://[^/\s:@]+:[^/\s@]+@`), "://" + Redacted + "@"},
	// Cookie and Set-Cookie header lines, Authorization header lines.
	{regexp.MustCompile(`(?i)\b(set-cookie|cookie|authorization)\s*:[ \t]*[^\r\n]*`), "$1: " + Redacted},
	// Keyword/value DSNs and URL query secrets.
	{regexp.MustCompile(`(?i)\b(password|passwd|pwd)=[^\s&]+`), "$1=" + Redacted},
}

var registry struct {
	mu       sync.RWMutex
	values   []string // oldest first
	replacer *strings.Replacer
	dirty    bool
	sinks    []func(string)
}

// RegisterSecret adds an exact-substring replacement: every later log message
// and string attribute containing s has it replaced with [REDACTED]. Values
// shorter than MinSecretLen are ignored. The application registers every
// configured secret at startup, every decrypted endpoint and connection secret
// when first loaded, and each new session token. Registered values are also
// forwarded to every sink added with AddSecretSink.
func RegisterSecret(s string) {
	if len(s) < MinSecretLen {
		return
	}
	registry.mu.Lock()
	for i, v := range registry.values {
		if v == s {
			registry.values = append(registry.values[:i], registry.values[i+1:]...)
			break
		}
	}
	registry.values = append(registry.values, s)
	if len(registry.values) > maxRegistered {
		registry.values = registry.values[len(registry.values)-maxRegistered:]
	}
	registry.dirty = true
	sinks := append([](func(string))(nil), registry.sinks...)
	registry.mu.Unlock()
	for _, sink := range sinks {
		sink(s)
	}
}

// AddSecretSink forwards every registered secret (already registered ones
// immediately, later ones as they arrive) to fn. The application uses it to
// keep secrets.SanitizeError in sync, because the logging and secrets packages
// may not import each other.
func AddSecretSink(fn func(string)) {
	registry.mu.Lock()
	registry.sinks = append(registry.sinks, fn)
	existing := append([]string(nil), registry.values...)
	registry.mu.Unlock()
	for _, v := range existing {
		fn(v)
	}
}

// ResetSecrets removes every registered secret and sink. Intended for tests.
func ResetSecrets() {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	registry.values = nil
	registry.replacer = nil
	registry.dirty = false
	registry.sinks = nil
}

func currentReplacer() *strings.Replacer {
	registry.mu.RLock()
	dirty, r := registry.dirty, registry.replacer
	registry.mu.RUnlock()
	if !dirty {
		return r
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if registry.dirty {
		sorted := append([]string(nil), registry.values...)
		// Longest first so an overlapping shorter secret cannot leave a tail.
		sort.SliceStable(sorted, func(i, j int) bool { return len(sorted[i]) > len(sorted[j]) })
		pairs := make([]string, 0, 2*len(sorted))
		for _, v := range sorted {
			pairs = append(pairs, v, Redacted)
		}
		if len(pairs) == 0 {
			registry.replacer = nil
		} else {
			registry.replacer = strings.NewReplacer(pairs...)
		}
		registry.dirty = false
	}
	return registry.replacer
}

// Scrub applies the registered-secret replacement and every value pattern to s.
func Scrub(s string) string {
	if s == "" {
		return s
	}
	if r := currentReplacer(); r != nil {
		s = r.Replace(s)
	}
	for _, p := range valuePatterns {
		s = p.re.ReplaceAllString(s, p.repl)
	}
	return s
}

// SensitiveKey reports whether an attribute key marks its value as secret.
func SensitiveKey(key string) bool { return sensitiveKeyRe.MatchString(key) }

// redactHandler wraps a slog.Handler and scrubs every record before it is
// passed on.
type redactHandler struct {
	inner slog.Handler
}

// NewRedactHandler wraps inner with the redaction layer: sensitive
// attribute keys have their value replaced, messages and values are scrubbed
// with the value patterns and the registered secrets, slog.LogValuer values are
// resolved before inspection and groups are walked recursively.
func NewRedactHandler(inner slog.Handler) slog.Handler {
	if r, ok := inner.(*redactHandler); ok {
		return r
	}
	return &redactHandler{inner: inner}
}

func (h *redactHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.inner.Enabled(ctx, l)
}

func (h *redactHandler) Handle(ctx context.Context, r slog.Record) error {
	out := slog.NewRecord(r.Time, r.Level, Scrub(r.Message), r.PC)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(redactAttr(a))
		return true
	})
	return h.inner.Handle(ctx, out)
}

func (h *redactHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	red := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		red[i] = redactAttr(a)
	}
	return &redactHandler{inner: h.inner.WithAttrs(red)}
}

func (h *redactHandler) WithGroup(name string) slog.Handler {
	return &redactHandler{inner: h.inner.WithGroup(name)}
}

func redactAttr(a slog.Attr) slog.Attr {
	a.Value = a.Value.Resolve()
	if SensitiveKey(a.Key) {
		// An empty string carries no secret; keep it so "unset" stays visible.
		if a.Value.Kind() == slog.KindString && a.Value.String() == "" {
			return a
		}
		return slog.String(a.Key, Redacted)
	}
	switch a.Value.Kind() {
	case slog.KindGroup:
		group := a.Value.Group()
		out := make([]slog.Attr, len(group))
		for i, g := range group {
			out[i] = redactAttr(g)
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(out...)}
	case slog.KindString:
		s := a.Value.String()
		if c := Scrub(s); c != s {
			return slog.String(a.Key, c)
		}
	case slog.KindAny:
		v := a.Value.Any()
		var s string
		if err, ok := v.(error); ok {
			s = err.Error()
		} else {
			s = fmt.Sprintf("%+v", v)
		}
		if c := Scrub(s); c != s {
			return slog.String(a.Key, c)
		}
	default:
		// Numbers, bools, durations and times cannot carry secrets.
	}
	return a
}
