// Package tags parses, validates and merges webhook tags.
//
// A tag is a small string key/value pair that travels with ONE webhook request
// and is available to templates ({{ .Tags.env }}) and routing (tag.env).
// Effective tags are built from three sources, in increasing precedence:
//
//  1. the endpoint's default tags (configured in the admin API or UI),
//  2. query-string args of the webhook URL (?env=prod&team=db),
//  3. request headers X-Alert-Relay-Tag-<Name>: value.
//
// Tags are untrusted input and are never a reason to reject an alert: an
// invalid, reserved or surplus tag is dropped and reported as a Drop, never as
// an error. Pure functions; standard library only.
package tags

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits of the tag model.
const (
	// MaxTags is the most tags one request (or one endpoint default set) holds.
	MaxTags = 20
	// MaxNameLen is the longest tag name in bytes.
	MaxNameLen = 32
	// MaxValueRunes is the longest tag value in characters.
	MaxValueRunes = 128
	// HeaderPrefix is the request header prefix that carries a tag.
	HeaderPrefix = "X-Alert-Relay-Tag-"
)

// Reasons of a dropped tag. The set is closed: it is a metric label.
const (
	ReasonInvalidName  = "invalid_name"
	ReasonInvalidValue = "invalid_value"
	ReasonReserved     = "reserved"
	ReasonLimit        = "limit"
)

// Reasons lists every drop reason, for metric pre-registration and docs.
var Reasons = []string{ReasonInvalidName, ReasonInvalidValue, ReasonReserved, ReasonLimit}

// Drop describes one tag that was not used.
type Drop struct {
	// Name is the offending name, lower-cased and clipped for logging.
	Name   string
	Reason string
}

// reserved holds the names that look like credentials. They are refused so a
// misconfigured sender cannot put a secret into logs and chat messages.
var reserved = map[string]struct{}{
	"secret": {}, "token": {}, "key": {}, "password": {}, "passwd": {}, "auth": {},
	"authorization": {}, "api_key": {}, "apikey": {}, "signature": {},
}

// IsReserved reports whether name (already lower-case) is a reserved name.
func IsReserved(name string) bool {
	_, ok := reserved[name]
	return ok
}

// ReservedNames returns the reserved names, sorted.
func ReservedNames() []string {
	out := make([]string, 0, len(reserved))
	for k := range reserved {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// ValidName reports whether name matches [a-z][a-z0-9_]{0,31}. It does not
// lower-case; see Normalize.
func ValidName(name string) bool {
	if name == "" || len(name) > MaxNameLen {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z':
		case i > 0 && (c >= '0' && c <= '9' || c == '_'):
		default:
			return false
		}
	}
	return true
}

// Normalize lower-cases name and checks its shape and that it is not reserved.
// reason is "" when the name is usable.
func Normalize(name string) (norm, reason string) {
	norm = strings.ToLower(name)
	switch {
	case !ValidName(norm):
		return norm, ReasonInvalidName
	case IsReserved(norm):
		return norm, ReasonReserved
	}
	return norm, ""
}

// CleanValue strips control characters and invalid UTF-8 from v, trims
// surrounding space and checks the length. ok is false when nothing usable is
// left or the value is longer than MaxValueRunes.
func CleanValue(v string) (clean string, ok bool) {
	if !utf8.ValidString(v) {
		v = strings.ToValidUTF8(v, "")
	}
	v = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == ' ' || r == ' ' || r == utf8.RuneError {
			return -1
		}
		return r
	}, v)
	v = strings.TrimSpace(v)
	if v == "" || utf8.RuneCountInString(v) > MaxValueRunes {
		return "", false
	}
	return v, true
}

// Clean validates one name/value pair. On success it returns the normalised
// name and the cleaned value.
func Clean(name, value string) (n, v, reason string) {
	n, reason = Normalize(name)
	if reason != "" {
		return n, "", reason
	}
	v, ok := CleanValue(value)
	if !ok {
		return n, "", ReasonInvalidValue
	}
	return n, v, ""
}

// clipName makes an untrusted name safe and short for logs.
func clipName(s string) string {
	s = strings.ToValidUTF8(s, "?")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '?'
		}
		return r
	}, s)
	if len(s) > 40 {
		s = s[:40]
	}
	return s
}

// Merge builds the effective tag set of one request. defaults are the endpoint
// default tags (already stored in clean form but re-checked anyway), query the
// URL query values, header the request headers. A later source overrides an
// earlier one by name; a repeated query arg uses its last value. Tags beyond
// MaxTags are dropped (the first MaxTags names in precedence order are kept:
// defaults, then query args, then headers, each in name order). The result is
// nil when no tag survives. drops lists everything that was refused.
func Merge(defaults map[string]string, query url.Values, header http.Header) (map[string]string, []Drop) {
	var drops []Drop
	out := make(map[string]string, len(defaults)+len(query))

	add := func(name, value string) {
		n, v, reason := Clean(name, value)
		if reason != "" {
			drops = append(drops, Drop{Name: clipName(n), Reason: reason})
			return
		}
		if _, exists := out[n]; !exists && len(out) >= MaxTags {
			drops = append(drops, Drop{Name: n, Reason: ReasonLimit})
			return
		}
		out[n] = v
	}

	for _, k := range sortedKeys(defaults) {
		add(k, defaults[k])
	}

	qnames := make([]string, 0, len(query))
	for k := range query {
		qnames = append(qnames, k)
	}
	slices.Sort(qnames)
	for _, k := range qnames {
		vals := query[k]
		if len(vals) == 0 {
			continue
		}
		add(k, vals[len(vals)-1]) // repeated arg: last wins
	}

	hnames := make([]string, 0, len(header))
	for k := range header {
		if len(k) > len(HeaderPrefix) && strings.EqualFold(k[:len(HeaderPrefix)], HeaderPrefix) {
			hnames = append(hnames, k)
		}
	}
	slices.Sort(hnames)
	for _, k := range hnames {
		vals := header[k]
		if len(vals) == 0 {
			continue
		}
		add(k[len(HeaderPrefix):], vals[len(vals)-1])
	}

	if len(out) == 0 {
		return nil, drops
	}
	return out, drops
}

// Validate checks a set of endpoint default tags strictly (an admin gets an
// error instead of a silent drop). The result maps a field path suffix (the
// tag name, as sent) to the problem; it is empty when the set is valid. It
// also returns the normalised map to store (nil for none).
func Validate(in map[string]string) (clean map[string]string, problems map[string]string) {
	problems = map[string]string{}
	if len(in) > MaxTags {
		problems[""] = "at most 20 tags are allowed"
	}
	clean = make(map[string]string, len(in))
	for _, k := range sortedKeys(in) {
		n := strings.ToLower(k)
		if _, dup := clean[n]; dup {
			problems[k] = "duplicates another tag name (names are case-insensitive)"
			continue
		}
		switch {
		case !ValidName(n):
			problems[k] = "name must match [a-z][a-z0-9_]{0,31}"
			continue
		case IsReserved(n):
			problems[k] = "name is reserved (it looks like a credential)"
			continue
		}
		v, ok := CleanValue(in[k])
		if !ok || v != in[k] {
			problems[k] = "value must be 1 to 128 printable characters without control characters or surrounding space"
			continue
		}
		clean[n] = v
	}
	if len(clean) == 0 {
		clean = nil
	}
	return clean, problems
}

// Sorted returns the pairs of m ordered by name.
func Sorted(m map[string]string) [][2]string {
	out := make([][2]string, 0, len(m))
	for _, k := range sortedKeys(m) {
		out = append(out, [2]string{k, m[k]})
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
