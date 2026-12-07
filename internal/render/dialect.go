package render

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// zwsp is the zero-width space the WhatsApp escaper inserts to break accidental
// formatting markers.
const zwsp = "\u200b"

// dialect is the engine-internal view of a Formatter: it adds the markup
// helpers (bold, italic, ...). Arguments of the markup methods are plain text;
// the methods escape them for the dialect.
type dialect interface {
	Formatter
	bold(s string) string
	italic(s string) string
	code(s string) string
	pre(s string) string
	// link renders an already validated http(s) URL. text may be empty.
	link(rawURL, text string) string
}

func dialectFor(d domain.Dialect, customEscape func(string) string) dialect {
	switch d {
	case domain.DialectTelegramHTML:
		return htmlDialect{}
	case domain.DialectTelegramMDV2:
		return mdv2Dialect{}
	case domain.DialectWhatsApp:
		return waDialect{}
	case domain.DialectCustom:
		return plainDialect{escape: customEscape}
	default:
		return plainDialect{}
	}
}

// safeURL reports whether u may be turned into a link: http or https, a host,
// and no whitespace or control characters.
func safeURL(u string) bool {
	if u == "" || len(u) > 4096 {
		return false
	}
	for _, r := range u {
		if r <= ' ' || r == 0x7f || r == unicode.ReplacementChar {
			return false
		}
	}
	p, err := url.Parse(u)
	if err != nil {
		return false
	}
	return (p.Scheme == "http" || p.Scheme == "https") && p.Host != ""
}

// utf16Units returns the number of UTF-16 code units of r.
func utf16Units(r rune) int {
	if r >= 0x10000 {
		return 2
	}
	return 1
}

// plainLen counts UTF-16 units of s. Every invalid byte counts as one unit.
func plainLen(s string) int {
	n := 0
	for _, r := range s {
		n += utf16Units(r)
	}
	return n
}

func validUTF8(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return strings.ToValidUTF8(s, "�")
}

// plainTruncate cuts s to at most max UTF-16 units at a rune boundary and
// appends ell. It is shared by every dialect without structural markup.
func plainTruncate(s string, max int, ell string) string {
	if max <= 0 {
		return ""
	}
	s = validUTF8(s)
	if plainLen(s) <= max {
		return s
	}
	if plainLen(ell) > max {
		ell = ""
	}
	budget := max - plainLen(ell)
	units, cut := 0, 0
	for i, r := range s {
		w := utf16Units(r)
		if units+w > budget {
			cut = i
			break
		}
		units += w
	}
	return s[:cut] + ell
}

// ---------------------------------------------------------------- plain/custom

type plainDialect struct {
	escape func(string) string // nil = identity
}

func (d plainDialect) Escape(s string) string {
	if d.escape == nil {
		return s
	}
	return d.escape(s)
}
func (plainDialect) VisibleLen(s string) int                       { return plainLen(s) }
func (plainDialect) Strip(s string) string                         { return s }
func (plainDialect) Truncate(s string, max int, ell string) string { return plainTruncate(s, max, ell) }
func (d plainDialect) bold(s string) string                        { return d.Escape(s) }
func (d plainDialect) italic(s string) string                      { return d.Escape(s) }
func (d plainDialect) code(s string) string                        { return d.Escape(s) }
func (d plainDialect) pre(s string) string                         { return d.Escape(s) }
func (d plainDialect) link(rawURL, text string) string             { return plainLink(d, rawURL, text) }

// plainLink renders "text (url)" or just the URL when text is empty or equal
// to it. The URL is emitted verbatim (escaping would corrupt it).
func plainLink(d Formatter, rawURL, text string) string {
	if text == "" || text == rawURL {
		return rawURL
	}
	return d.Escape(text) + " (" + rawURL + ")"
}

// -------------------------------------------------------------------- whatsapp

type waDialect struct{}

func isAlnum(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// Escape puts U+200B on both sides of each marker (* _ ~ `) that is not
// surrounded by alphanumerics on both sides, so snake_case_name is untouched
// while _x_, *x* and ~x~ lose their meaning whether a client looks at the
// character before or after the marker. Adjacent markers share one U+200B.
// http(s) URLs are copied verbatim: a marker inside a URL cannot start
// formatting there, and a zero-width space would break the link.
func (waDialect) Escape(s string) string {
	if !strings.ContainsAny(s, "*_~`") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 16)
	var prev rune
	lastZ := false // the last rune written is a U+200B
	for i := 0; i < len(s); {
		if end := urlRunEnd(s, i, prev); end > i {
			b.WriteString(s[i:end])
			prev, _ = utf8.DecodeLastRuneInString(s[i:end])
			lastZ = false
			i = end
			continue
		}
		r, w := utf8.DecodeRuneInString(s[i:])
		if r == '*' || r == '_' || r == '~' || r == '`' {
			var next rune
			if i+w < len(s) {
				next, _ = utf8.DecodeRuneInString(s[i+w:])
			}
			if !isAlnum(prev) || !isAlnum(next) {
				if !lastZ && prev != '​' {
					b.WriteString(zwsp)
				}
				b.WriteString(s[i : i+w])
				b.WriteString(zwsp)
				lastZ = true
				prev = r
				i += w
				continue
			}
		}
		b.WriteString(s[i : i+w])
		lastZ = r == '​'
		prev = r
		i += w
	}
	return b.String()
}

// urlRunEnd returns the end of the http(s) URL starting at s[i] (up to the
// next whitespace), or i when no URL starts there. prev is the rune before i.
func urlRunEnd(s string, i int, prev rune) int {
	if isAlnum(prev) || (s[i] != 'h' && s[i] != 'H') {
		return i
	}
	rest := s[i:]
	if len(rest) < 8 {
		return i
	}
	head := strings.ToLower(rest[:8])
	if !strings.HasPrefix(head, "http://") && head != "https://" {
		return i
	}
	end := strings.IndexFunc(rest, unicode.IsSpace)
	if end < 0 {
		end = len(rest)
	}
	return i + end
}
func (waDialect) VisibleLen(s string) int                       { return plainLen(s) }
func (waDialect) Strip(s string) string                         { return s }
func (waDialect) Truncate(s string, max int, ell string) string { return plainTruncate(s, max, ell) }
func (d waDialect) bold(s string) string                        { return wrap("*", d.Escape(s), "*") }
func (d waDialect) italic(s string) string                      { return wrap("_", d.Escape(s), "_") }
func (d waDialect) code(s string) string                        { return wrap("`", d.Escape(s), "`") }
func (d waDialect) pre(s string) string                         { return wrap("```", d.Escape(s), "```") }
func (d waDialect) link(rawURL, text string) string             { return plainLink(d, rawURL, text) }

// wrap surrounds a non-empty body with markers; an empty body yields "".
func wrap(open, body, closing string) string {
	if body == "" {
		return ""
	}
	return open + body + closing
}

// ----------------------------------------------------------------- telegram_html

type htmlDialect struct{}

var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

func (htmlDialect) Escape(s string) string { return htmlEscaper.Replace(s) }

type htmlTokKind int

const (
	htmlText htmlTokKind = iota
	htmlEntity
	htmlOpen
	htmlClose
	htmlSelfClose
)

type htmlTok struct {
	kind  htmlTokKind
	raw   string // the token as written
	name  string // tag name, lower-case
	units int    // visible UTF-16 units (text and entity tokens)
	plain string // decoded text (text and entity tokens)
}

func isASCIILetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// nextHTMLToken scans one token from the start of s (len(s) > 0).
func nextHTMLToken(s string) (htmlTok, int) {
	switch s[0] {
	case '<':
		if len(s) > 1 && (isASCIILetter(s[1]) || s[1] == '/' && len(s) > 2 && isASCIILetter(s[2])) {
			if end := strings.IndexByte(s, '>'); end > 0 {
				raw := s[:end+1]
				t := htmlTok{raw: raw, kind: htmlOpen}
				nameStart := 1
				if s[1] == '/' {
					t.kind = htmlClose
					nameStart = 2
				}
				j := nameStart
				for j < len(raw)-1 && (isASCIILetter(raw[j]) || raw[j] >= '0' && raw[j] <= '9' || raw[j] == '-') {
					j++
				}
				t.name = strings.ToLower(raw[nameStart:j])
				if t.kind == htmlOpen && strings.HasSuffix(raw, "/>") {
					t.kind = htmlSelfClose
				}
				return t, end + 1
			}
		}
	case '&':
		if t, n, ok := scanEntity(s); ok {
			return t, n
		}
	}
	r, w := utf8.DecodeRuneInString(s)
	return htmlTok{kind: htmlText, raw: s[:w], units: utf16Units(r), plain: string(r)}, w
}

// scanEntity recognises the four named entities and numeric entities.
func scanEntity(s string) (htmlTok, int, bool) {
	end := strings.IndexByte(s, ';')
	if end < 2 || end > 10 {
		return htmlTok{}, 0, false
	}
	body := s[1:end]
	var r rune
	switch body {
	case "amp":
		r = '&'
	case "lt":
		r = '<'
	case "gt":
		r = '>'
	case "quot":
		r = '"'
	default:
		if body[0] != '#' || len(body) < 2 {
			return htmlTok{}, 0, false
		}
		var v uint64
		var err error
		if body[1] == 'x' || body[1] == 'X' {
			v, err = strconv.ParseUint(body[2:], 16, 32)
		} else {
			v, err = strconv.ParseUint(body[1:], 10, 32)
		}
		if err != nil || v == 0 || v > unicode.MaxRune || v >= 0xD800 && v <= 0xDFFF {
			return htmlTok{}, 0, false
		}
		r = rune(v)
	}
	return htmlTok{kind: htmlEntity, raw: s[:end+1], units: utf16Units(r), plain: string(r)}, end + 1, true
}

func (htmlDialect) VisibleLen(s string) int {
	n := 0
	for i := 0; i < len(s); {
		t, w := nextHTMLToken(s[i:])
		n += t.units
		i += w
	}
	return n
}

func (htmlDialect) Strip(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		t, w := nextHTMLToken(s[i:])
		if t.kind == htmlText || t.kind == htmlEntity {
			b.WriteString(t.plain)
		}
		i += w
	}
	return b.String()
}

func (d htmlDialect) Truncate(s string, max int, ell string) string {
	if max <= 0 {
		return ""
	}
	s = validUTF8(s)
	if d.VisibleLen(s) <= max {
		return s
	}
	ellRendered := d.Escape(validUTF8(ell))
	ellUnits := d.VisibleLen(ellRendered)
	if ellUnits > max {
		ellRendered, ellUnits = "", 0
	}
	budget := max - ellUnits
	var (
		out   strings.Builder
		stack = make([]string, 0, 8)
		used  int
	)
scan:
	for i := 0; i < len(s); {
		t, w := nextHTMLToken(s[i:])
		i += w
		switch t.kind {
		case htmlOpen:
			out.WriteString(t.raw)
			stack = append(stack, t.name)
		case htmlSelfClose:
			out.WriteString(t.raw)
		case htmlClose:
			idx := -1
			for j, s := range slices.Backward(stack) {
				if s == t.name {
					idx = j
					break
				}
			}
			if idx < 0 {
				continue // stray closer: dropped
			}
			for j := len(stack) - 1; j >= idx; j-- {
				out.WriteString("</" + stack[j] + ">")
			}
			stack = stack[:idx]
		default:
			if used+t.units > budget {
				break scan
			}
			out.WriteString(t.raw)
			used += t.units
		}
	}
	out.WriteString(ellRendered)
	for _, s := range slices.Backward(stack) {
		out.WriteString("</" + s + ">")
	}
	return out.String()
}

func (d htmlDialect) bold(s string) string   { return wrapTag("b", d.Escape(s)) }
func (d htmlDialect) italic(s string) string { return wrapTag("i", d.Escape(s)) }
func (d htmlDialect) code(s string) string   { return wrapTag("code", d.Escape(s)) }
func (d htmlDialect) pre(s string) string    { return wrapTag("pre", d.Escape(s)) }
func (d htmlDialect) link(rawURL, text string) string {
	if text == "" {
		text = rawURL
	}
	return `<a href="` + d.Escape(rawURL) + `">` + d.Escape(text) + `</a>`
}

func wrapTag(tag, body string) string {
	if body == "" {
		return ""
	}
	return "<" + tag + ">" + body + "</" + tag + ">"
}
