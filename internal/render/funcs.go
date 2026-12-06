package render

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"text/template"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// maxStringBytes caps the result of every helper that can grow its input
	// (printf, replace, join, ...). It stops doubling loops
	// ({{ $x = printf "%s%s" $x $x }}) from exhausting memory.
	maxStringBytes = 256 << 10
	// maxReplaceInput is the cap on the subject of replace.
	maxReplaceInput = 64 << 10
	// maxListItems caps join and split.
	maxListItems = 1000
	// maxLayoutBytes caps the layout of date and dateIn.
	maxLayoutBytes = 64
)

var (
	errTick      = fmt.Errorf("%w: execution deadline reached", ErrTimeout)
	errSteps     = fmt.Errorf("%w: step budget exhausted", ErrTimeout)
	errStringCap = errors.New("string result too large")
)

func formatInt(n int64) string { return strconv.FormatInt(n, 10) }

// execState is the per-execution state the bound helpers close over. It is
// used by one executing goroutine at a time.
type execState struct {
	e        *engine
	ctx      ctxLike
	d        dialect
	loc      *time.Location
	now      time.Time
	emoji    bool
	steps    int
	maxSteps int
}

// ctxLike is the part of context.Context the helpers need.
type ctxLike interface{ Err() error }

// funcMap returns every helper bound to st. The names are the contract of
// the template contract; a zero execState yields a map that is only good for parsing.
func (st *execState) funcMap() template.FuncMap {
	return template.FuncMap{
		// internal (rewrite targets); user templates naming them are rejected
		"_out":  st.out,
		"_tick": st.tick,

		"upper":      strings.ToUpper,
		"lower":      strings.ToLower,
		"capitalize": capitalize,
		"trim":       func(s string) string { return strings.TrimFunc(s, unicode.IsSpace) },
		"trimPrefix": func(prefix, s string) string { return strings.TrimPrefix(s, prefix) },
		"trimSuffix": func(suffix, s string) string { return strings.TrimSuffix(s, suffix) },
		"replace":    replace,
		"truncate":   truncate,
		"oneline":    oneline,
		"contains":   func(sub, s string) bool { return strings.Contains(s, sub) },
		"hasPrefix":  func(prefix, s string) bool { return strings.HasPrefix(s, prefix) },
		"hasSuffix":  func(suffix, s string) bool { return strings.HasSuffix(s, suffix) },
		"join":       join,
		"split":      split,
		"default":    orDefault,
		"coalesce":   coalesce,
		"optional":   optional,

		"hasLabel": hasLabel,
		"label":    func(m map[string]string, key string) string { return m[key] },
		"labelOr":  func(m map[string]string, key, def string) string { return orDefault(def, m[key]) },
		"keys":     sortedKeys,
		"sorted":   sortedKV,
		"omit":     omit,
		"pick":     pick,
		"limit":    limit,

		"add":    func(a, b any) (int, error) { return arith(a, b, 1) },
		"sub":    func(a, b any) (int, error) { return arith(a, b, -1) },
		"plural": plural,

		// builtin overrides with output caps
		"printf":   printf,
		"print":    func(args ...any) (string, error) { return capStr(fmt.Sprint(args...)) },
		"println":  func(args ...any) (string, error) { return capStr(fmt.Sprintln(args...)) },
		"html":     func(args ...any) (string, error) { return capStr(template.HTMLEscaper(args...)) },
		"js":       func(args ...any) (string, error) { return capStr(template.JSEscaper(args...)) },
		"urlquery": func(args ...any) (string, error) { return capStr(template.URLQueryEscaper(args...)) },

		"date":     st.date,
		"dateIn":   st.dateIn,
		"unix":     unixOf,
		"duration": duration,
		"since":    st.since,

		"statusEmoji":   st.statusEmoji,
		"severityEmoji": st.severityEmoji,

		"bold":   func(s string) Markup { return Markup(st.d.bold(s)) },
		"italic": func(s string) Markup { return Markup(st.d.italic(s)) },
		"code":   func(s string) Markup { return Markup(st.d.code(s)) },
		"pre":    func(s string) Markup { return Markup(st.d.pre(s)) },
		"link":   st.link,
		"raw":    func(s string) Markup { return Markup(s) },
	}
}

// ---------------------------------------------------------------- engine hooks

// tick is inserted into every loop and branch body: it spends one step and
// checks the deadline.
func (st *execState) tick() (string, error) {
	if err := st.ctx.Err(); err != nil {
		return "", errTick
	}
	st.steps--
	if st.steps < 0 {
		return "", errSteps
	}
	return "", nil
}

// out is the automatic output escaper appended to every output action.
func (st *execState) out(v any) (string, error) {
	switch x := v.(type) {
	case nil:
		return "", nil
	case Markup:
		return string(x), nil
	case string:
		return st.d.Escape(x), nil
	case bool:
		return strconv.FormatBool(x), nil
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.String:
		return st.d.Escape(rv.String()), nil
	case reflect.Bool:
		return strconv.FormatBool(rv.Bool()), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return st.d.Escape(strconv.FormatInt(rv.Int(), 10)), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return st.d.Escape(strconv.FormatUint(rv.Uint(), 10)), nil
	case reflect.Float32, reflect.Float64:
		return st.d.Escape(fmt.Sprint(rv.Interface())), nil
	}
	return "", fmt.Errorf("cannot print a value of type %T: print a field or use a helper", v)
}

// ------------------------------------------------------------- string helpers

func capStr(s string) (string, error) {
	if len(s) > maxStringBytes {
		return "", errStringCap
	}
	return s, nil
}

func orDefault(def, v string) string {
	if v == "" {
		return def
	}
	return v
}

func capitalize(s string) string {
	r, w := utf8.DecodeRuneInString(s)
	if w == 0 || r == utf8.RuneError && w == 1 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[w:]
}

func replace(old, repl, s string) (string, error) {
	if len(s) > maxReplaceInput {
		s = validUTF8(s[:maxReplaceInput])
	}
	// Bound the result before building it.
	if old != "" {
		if n := strings.Count(s, old); n > 0 && len(repl) > len(old) &&
			len(s)+n*(len(repl)-len(old)) > maxStringBytes {
			return "", errStringCap
		}
	} else if len(s)+(utf8.RuneCountInString(s)+1)*len(repl) > maxStringBytes {
		return "", errStringCap
	}
	return capStr(strings.ReplaceAll(s, old, repl))
}

// truncate keeps at most n runes (clamped to 1-4096); when it cuts, the last
// kept rune becomes an ellipsis.
func truncate(n any, s string) (string, error) {
	v, err := toInt64(n)
	if err != nil {
		return "", err
	}
	v = min(max(v, 1), 4096)
	cnt, cut, last := int64(0), -1, 0
	for i := range s {
		if cnt == v-1 {
			last = i
		}
		if cnt == v {
			cut = i
			break
		}
		cnt++
	}
	if cut < 0 {
		return s, nil
	}
	return s[:last] + "…", nil
}

func oneline(s string) string { return strings.Join(strings.Fields(s), " ") }

func join(sep string, items []string) (string, error) {
	if len(items) > maxListItems {
		items = items[:maxListItems]
	}
	total := len(sep) * len(items)
	for _, it := range items {
		total += len(it)
		if total > maxStringBytes {
			return "", errStringCap
		}
	}
	return strings.Join(items, sep), nil
}

func split(sep, s string) []string {
	parts := strings.SplitN(s, sep, maxListItems+1)
	if len(parts) > maxListItems {
		parts = parts[:maxListItems]
	}
	return parts
}

func coalesce(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func optional(prefix, suffix, v string) (string, error) {
	if strings.TrimFunc(v, unicode.IsSpace) == "" {
		return "", nil
	}
	if len(prefix)+len(v)+len(suffix) > maxStringBytes {
		return "", errStringCap
	}
	return prefix + v + suffix, nil
}

// --------------------------------------------------------------- map helpers

func hasLabel(m map[string]string, key string) bool { return m[key] != "" }

func sortedKeys(m map[string]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func sortedKV(m map[string]string) []KV {
	ks := sortedKeys(m)
	out := make([]KV, len(ks))
	for i, k := range ks {
		out[i] = KV{Key: k, Value: m[k]}
	}
	return out
}

func omit(m map[string]string, keys ...string) map[string]string {
	drop := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		drop[k] = struct{}{}
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if _, ok := drop[k]; !ok {
			out[k] = v
		}
	}
	return out
}

func pick(m map[string]string, keys ...string) map[string]string {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := m[k]; ok {
			out[k] = v
		}
	}
	return out
}

// limit returns the first n elements of any slice (same slice type).
func limit(n, list any) (any, error) {
	v, err := toInt64(n)
	if err != nil {
		return nil, err
	}
	rv := reflect.ValueOf(list)
	if rv.Kind() != reflect.Slice {
		return nil, fmt.Errorf("limit: want a slice, got %T", list)
	}
	v = min(max(v, 0), int64(rv.Len()))
	return rv.Slice(0, int(v)).Interface(), nil
}

// ------------------------------------------------------------ number helpers

// toInt64 converts any integer (and, truncating toward zero, float) value.
func toInt64(v any) (int64, error) {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int(), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		u := rv.Uint()
		if u > math.MaxInt64 {
			return 0, fmt.Errorf("integer %d out of range", u)
		}
		return int64(u), nil
	case reflect.Float32, reflect.Float64:
		f := rv.Float()
		if math.IsNaN(f) || f > math.MaxInt64 || f < math.MinInt64 {
			return 0, fmt.Errorf("number %v out of range", f)
		}
		return int64(f), nil
	}
	return 0, fmt.Errorf("want an integer, got %T", v)
}

func arith(a, b any, sign int64) (int, error) {
	x, err := toInt64(a)
	if err != nil {
		return 0, err
	}
	y, err := toInt64(b)
	if err != nil {
		return 0, err
	}
	return int(x + sign*y), nil
}

func plural(n any, one, many string) (string, error) {
	v, err := toInt64(n)
	if err != nil {
		return "", err
	}
	if v == 1 {
		return one, nil
	}
	return many, nil
}

// printf is the restricted printf: verbs %s %d %v %q %f %t %%, flags - and 0,
// width/precision of at most three digits, no * and no %[n].
func printf(format string, args ...any) (string, error) {
	if err := checkFormat(format); err != nil {
		return "", err
	}
	return capStr(fmt.Sprintf(format, args...))
}

func checkFormat(f string) error {
	for i := 0; i < len(f); i++ {
		if f[i] != '%' {
			continue
		}
		i++
		for i < len(f) && (f[i] == '-' || f[i] == '0') {
			i++
		}
		digits := 0
		for i < len(f) && f[i] >= '0' && f[i] <= '9' {
			i++
			digits++
		}
		if digits > 3 {
			return errors.New("printf: width too large")
		}
		if i < len(f) && f[i] == '.' {
			i++
			digits = 0
			for i < len(f) && f[i] >= '0' && f[i] <= '9' {
				i++
				digits++
			}
			if digits > 3 {
				return errors.New("printf: precision too large")
			}
		}
		if i >= len(f) {
			return errors.New("printf: format ends inside a verb")
		}
		switch f[i] {
		case 's', 'd', 'v', 'q', 'f', 't', '%':
		default:
			return fmt.Errorf("printf: verb %%%c is not allowed", f[i])
		}
	}
	return nil
}

// ------------------------------------------------------------- time helpers

// timeOf converts an RFC 3339 string or integer unix seconds. ok is false for
// "", 0 and unparsable input.
func timeOf(t any) (time.Time, bool) {
	switch x := t.(type) {
	case string:
		if x == "" {
			return time.Time{}, false
		}
		p, err := time.Parse(time.RFC3339, x)
		if err != nil {
			return time.Time{}, false
		}
		return p, true
	case nil:
		return time.Time{}, false
	}
	n, err := toInt64(t)
	if err != nil || n == 0 {
		return time.Time{}, false
	}
	return time.Unix(n, 0), true
}

func unixOf(t any) int64 {
	p, ok := timeOf(t)
	if !ok {
		return 0
	}
	return p.Unix()
}

func clampLayout(layout string) string {
	if len(layout) > maxLayoutBytes {
		layout = validUTF8(layout[:maxLayoutBytes])
	}
	return layout
}

func (st *execState) date(layout string, t any) string {
	p, ok := timeOf(t)
	if !ok {
		return ""
	}
	return p.In(st.loc).Format(clampLayout(layout))
}

func (st *execState) dateIn(zone, layout string, t any) string {
	p, ok := timeOf(t)
	if !ok {
		return ""
	}
	loc := st.e.location(zone)
	if loc == nil {
		return ""
	}
	return p.In(loc).Format(clampLayout(layout))
}

func (st *execState) since(t any) string {
	p, ok := timeOf(t)
	if !ok {
		return ""
	}
	return duration(st.now.Unix() - p.Unix())
}

// duration renders seconds with at most two units: 0s, 42s, 5m 12s, 3h 4m,
// 2d 5h. Negative and non-numeric input counts as 0.
func duration(seconds any) string {
	n, err := toInt64(seconds)
	if err != nil || n < 0 {
		n = 0
	}
	switch {
	case n < 60:
		return formatInt(n) + "s"
	case n < 3600:
		return formatInt(n/60) + "m " + formatInt(n%60) + "s"
	case n < 86400:
		return formatInt(n/3600) + "h " + formatInt(n%3600/60) + "m"
	default:
		return formatInt(n/86400) + "d " + formatInt(n%86400/3600) + "h"
	}
}

// -------------------------------------------------------------- emoji helpers

func (st *execState) statusEmoji(status string) string {
	if !st.emoji {
		return ""
	}
	switch status {
	case "firing":
		return "🔥"
	case "resolved":
		return "✅"
	default:
		return "❔"
	}
}

func (st *execState) severityEmoji(sev string) string {
	if !st.emoji {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "critical", "fatal", "emergency", "page":
		return "🔴"
	case "error", "major", "high":
		return "🟠"
	case "warning", "warn", "medium":
		return "🟡"
	case "info", "notice", "low":
		return "🔵"
	default:
		return "⚪"
	}
}

// link renders a hyperlink for http and https URLs and plain text otherwise.
func (st *execState) link(rawURL, text string) Markup {
	if !safeURL(rawURL) {
		return Markup(st.d.Escape(text))
	}
	return Markup(st.d.link(rawURL, text))
}
