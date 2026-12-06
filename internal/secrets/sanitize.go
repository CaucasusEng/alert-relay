package secrets

import (
	"errors"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// MinRegisteredLen is the shortest value RegisterSecret accepts; shorter
// strings would match far too much text.
const MinRegisteredLen = 8

// maxRegistered bounds the registry so per-session tokens cannot grow it
// without limit; the oldest values are evicted first.
const maxRegistered = 4096

const placeholder = "[REDACTED]"

// The patterns mirror the ones in internal/logging. They are
// duplicated on purpose: secrets and logging may not import each other.
var (
	botTokenRe  = regexp.MustCompile(`\d{5,}:[A-Za-z0-9_-]{30,}`)
	authSchemRe = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	userinfoRe  = regexp.MustCompile(`://[^/\s:@]+:[^/\s@]+@`)
	passwordRe  = regexp.MustCompile(`(?i)\b(password|passwd|pwd)=\S+`)
	qrRe        = regexp.MustCompile(`\b\d@[A-Za-z0-9+/=_-]{16,}(?:,[A-Za-z0-9+/=_-]{8,})+`)
)

var registry struct {
	mu       sync.RWMutex
	values   []string // oldest first
	replacer *strings.Replacer
	dirty    bool
}

// RegisterSecret adds an exact-substring replacement for s used by
// SanitizeError. Values shorter than MinRegisteredLen are ignored. The
// application registers decrypted secrets through logging.RegisterSecret, which
// forwards here once the two packages are wired together at startup.
func RegisterSecret(s string) {
	if len(s) < MinRegisteredLen {
		return
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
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
}

// ResetRegistered removes every registered secret. Intended for tests.
func ResetRegistered() {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	registry.values = nil
	registry.replacer = nil
	registry.dirty = false
}

// currentReplacer returns the replacer, rebuilding it lazily after changes so
// bursts of registrations cost one rebuild.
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
		registry.replacer = buildReplacer(registry.values)
		registry.dirty = false
	}
	return registry.replacer
}

func buildReplacer(values []string) *strings.Replacer {
	// strings.NewReplacer prefers earlier pairs on ties at one position, so put
	// longer secrets first to avoid leaving the tail of an overlapping value.
	sorted := append([]string(nil), values...)
	sort.SliceStable(sorted, func(i, j int) bool { return len(sorted[i]) > len(sorted[j]) })
	pairs := make([]string, 0, 2*len(sorted))
	for _, v := range sorted {
		pairs = append(pairs, v, placeholder)
	}
	return strings.NewReplacer(pairs...)
}

func scrubString(s string, urls []string) string {
	for _, u := range urls {
		if u != "" {
			s = strings.ReplaceAll(s, u, "[REDACTED_URL]")
		}
	}
	if r := currentReplacer(); r != nil {
		s = r.Replace(s)
	}
	s = qrRe.ReplaceAllString(s, placeholder)
	s = botTokenRe.ReplaceAllString(s, placeholder)
	s = authSchemRe.ReplaceAllString(s, "$1 "+placeholder)
	s = userinfoRe.ReplaceAllString(s, "://"+placeholder+"@")
	s = passwordRe.ReplaceAllString(s, "$1="+placeholder)
	return s
}

// sanitizedError carries the scrubbed message and keeps the original error in
// the chain so errors.Is and errors.As keep working.
type sanitizedError struct {
	msg string
	err error
}

func (e *sanitizedError) Error() string { return e.msg }
func (e *sanitizedError) Unwrap() error { return e.err }

func collectURLs(err error, out *[]string) {
	if err == nil {
		return
	}
	var ue *url.Error
	if errors.As(err, &ue) && ue != nil {
		*out = append(*out, ue.URL)
	}
	switch x := err.(type) { //nolint:errorlint // walking the tree explicitly
	case interface{ Unwrap() []error }:
		for _, e := range x.Unwrap() {
			collectURLs(e, out)
		}
	case interface{ Unwrap() error }:
		collectURLs(x.Unwrap(), out)
	}
}

func sanitizeError(err error) error {
	if err == nil {
		return nil
	}
	var urls []string
	collectURLs(err, &urls)
	msg := scrubString(err.Error(), urls)
	var se *sanitizedError
	if errors.As(err, &se) && se.msg == msg {
		return err
	}
	return &sanitizedError{msg: msg, err: err}
}
