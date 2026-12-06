package render

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// mdv2Dialect implements Telegram MarkdownV2.
//
// Escaping: every character of mdv2Special is prefixed with a backslash;
// inside code and pre only ` and \ are escaped; inside the URL part of a link
// only ) and \.
//
// Measuring: a backslash and the character it escapes count as one visible
// unit. Formatting markers (* _ __ ~ || ` ```), link brackets and the URL part
// of a link are not visible. Everything inside code and pre is literal text.
//
// Truncation never leaves a trailing backslash, never cuts inside an escape
// pair or a link target, and closes open entities (bold, italic, underline,
// strike, spoiler, code, pre, link) in reverse order after the ellipsis.
type mdv2Dialect struct{}

const mdv2Special = "_*[]()~`>#+-=|{}.!\\"

func (mdv2Dialect) Escape(s string) string { return mdv2Escape(s, mdv2Special) }

func mdv2Escape(s, special string) string {
	if !strings.ContainsAny(s, special) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for _, r := range s {
		if r < utf8.RuneSelf && strings.ContainsRune(special, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

type mdKind int

const (
	mdText      mdKind = iota // one visible character
	mdEscape                  // backslash + character: one visible character
	mdOpen                    // formatting or code marker that opens an entity
	mdClose                   // marker that closes the entity on top of the stack
	mdLinkOpen                // "["
	mdLinkClose               // "](url)"
	mdLone                    // a trailing backslash with nothing to escape
)

type mdTok struct {
	kind   mdKind
	raw    string
	units  int    // visible UTF-16 units
	plain  string // visible text
	closer string // mdLinkOpen: the "](url)" that ends the link
}

// mdScanner turns MarkdownV2 text into tokens, tracking the open entities.
type mdScanner struct {
	s     string
	i     int
	stack []string // "*", "_", "__", "~", "||", "`", "```", "["
}

func (sc *mdScanner) top() string {
	if len(sc.stack) == 0 {
		return ""
	}
	return sc.stack[len(sc.stack)-1]
}

func (sc *mdScanner) inCode() bool {
	t := sc.top()
	return t == "`" || t == "```"
}

// scanURL returns the length of "(url)" at the start of t, honouring
// backslash escapes, or -1.
func scanURL(t string) int {
	if len(t) == 0 || t[0] != '(' {
		return -1
	}
	for j := 1; j < len(t); j++ {
		switch t[j] {
		case '\\':
			j++
		case ')':
			return j + 1
		}
	}
	return -1
}

// matchLink checks that s (which starts with "[") is a complete
// [text](url) link and returns the "](url)" part.
func matchLink(s string) (string, bool) {
	for j := 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case '[':
			return "", false
		case ']':
			n := scanURL(s[j+1:])
			if n < 0 {
				return "", false
			}
			return s[j : j+1+n], true
		}
	}
	return "", false
}

// next returns the next token; ok is false at the end of the input.
func (sc *mdScanner) next() (mdTok, bool) {
	if sc.i >= len(sc.s) {
		return mdTok{}, false
	}
	rest := sc.s[sc.i:]
	tok, n := sc.scan(rest)
	sc.i += n
	return tok, true
}

func (sc *mdScanner) scan(rest string) (mdTok, int) {
	c := rest[0]
	if c == '\\' {
		if len(rest) == 1 {
			return mdTok{kind: mdLone, raw: rest}, 1
		}
		r, w := utf8.DecodeRuneInString(rest[1:])
		return mdTok{kind: mdEscape, raw: rest[:1+w], units: utf16Units(r), plain: string(r)}, 1 + w
	}
	if sc.inCode() {
		closing := sc.top()
		if strings.HasPrefix(rest, closing) {
			sc.stack = sc.stack[:len(sc.stack)-1]
			return mdTok{kind: mdClose, raw: closing}, len(closing)
		}
		return textTok(rest)
	}
	switch {
	case strings.HasPrefix(rest, "```"):
		return sc.toggle("```", 3)
	case c == '`':
		return sc.toggle("`", 1)
	case c == '*':
		return sc.toggle("*", 1)
	case c == '~':
		return sc.toggle("~", 1)
	case strings.HasPrefix(rest, "__"):
		return sc.toggle("__", 2)
	case c == '_':
		return sc.toggle("_", 1)
	case strings.HasPrefix(rest, "||"):
		return sc.toggle("||", 2)
	case c == '[':
		if closer, ok := matchLink(rest); ok {
			sc.stack = append(sc.stack, "[")
			return mdTok{kind: mdLinkOpen, raw: "[", closer: closer}, 1
		}
	case c == ']':
		// The link target also closes any entity opened inside the link text.
		idx := -1
		for j := len(sc.stack) - 1; j >= 0 && idx < 0; j-- {
			if sc.stack[j] == "[" {
				idx = j
			}
		}
		if idx >= 0 {
			if n := scanURL(rest[1:]); n >= 0 {
				sc.stack = sc.stack[:idx]
				return mdTok{kind: mdLinkClose, raw: rest[:1+n]}, 1 + n
			}
		}
	}
	return textTok(rest)
}

func (sc *mdScanner) toggle(marker string, n int) (mdTok, int) {
	if sc.top() == marker {
		sc.stack = sc.stack[:len(sc.stack)-1]
		return mdTok{kind: mdClose, raw: marker}, n
	}
	sc.stack = append(sc.stack, marker)
	return mdTok{kind: mdOpen, raw: marker}, n
}

func textTok(rest string) (mdTok, int) {
	r, w := utf8.DecodeRuneInString(rest)
	return mdTok{kind: mdText, raw: rest[:w], units: utf16Units(r), plain: string(r)}, w
}

func (mdv2Dialect) VisibleLen(s string) int {
	sc := mdScanner{s: s}
	n := 0
	for {
		t, ok := sc.next()
		if !ok {
			return n
		}
		n += t.units
	}
}

func (mdv2Dialect) Strip(s string) string {
	sc := mdScanner{s: s}
	var b strings.Builder
	for {
		t, ok := sc.next()
		if !ok {
			return b.String()
		}
		b.WriteString(t.plain)
	}
}

// mdv2Balanced reports whether every entity of s is closed and no backslash
// dangles (used by tests and by Truncate's self-check).
func mdv2Balanced(s string) bool {
	sc := mdScanner{s: s}
	for {
		t, ok := sc.next()
		if !ok {
			return len(sc.stack) == 0
		}
		if t.kind == mdLone {
			return false
		}
	}
}

func (d mdv2Dialect) Truncate(s string, max int, ell string) string {
	if max <= 0 {
		return ""
	}
	s = validUTF8(s)
	if d.VisibleLen(s) <= max {
		return s
	}
	ellRendered := d.Escape(validUTF8(ell))
	ellUnits := d.VisibleLen(ellRendered)
	if ellUnits > max || !mdv2Balanced(ellRendered) {
		ellRendered, ellUnits = "", 0
	}
	budget := max - ellUnits

	type open struct {
		closer string
		piece  int // index in pieces of the opening token
		link   bool
	}
	var (
		pieces []string
		stack  []open
		used   int
		sc     = mdScanner{s: s}
	)
scan:
	for {
		t, ok := sc.next()
		if !ok {
			break
		}
		switch t.kind {
		case mdLone:
			break scan
		case mdOpen:
			stack = append(stack, open{closer: t.raw, piece: len(pieces)})
			pieces = append(pieces, t.raw)
		case mdLinkOpen:
			stack = append(stack, open{closer: t.closer, piece: len(pieces), link: true})
			pieces = append(pieces, t.raw)
		case mdClose:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			pieces = append(pieces, t.raw)
		case mdLinkClose:
			// mirrors the scanner: the target closes everything opened since "["
			for len(stack) > 0 {
				wasLink := stack[len(stack)-1].link
				stack = stack[:len(stack)-1]
				if wasLink {
					break
				}
			}
			pieces = append(pieces, t.raw)
		default:
			if used+t.units > budget {
				break scan
			}
			pieces = append(pieces, t.raw)
			used += t.units
		}
	}
	// An entity opened right before the cut has no visible content: drop it.
	for len(stack) > 0 && stack[len(stack)-1].piece == len(pieces)-1 {
		pieces = pieces[:len(pieces)-1]
		stack = stack[:len(stack)-1]
	}
	var out strings.Builder
	for _, p := range pieces {
		out.WriteString(p)
	}
	out.WriteString(ellRendered)
	for _, s := range slices.Backward(stack) {
		out.WriteString(s.closer)
	}
	return out.String()
}

func (d mdv2Dialect) bold(s string) string   { return wrap("*", d.Escape(s), "*") }
func (d mdv2Dialect) italic(s string) string { return wrap("_", d.Escape(s), "_") }
func (d mdv2Dialect) code(s string) string {
	return wrap("`", mdv2Escape(s, "`\\"), "`")
}
func (d mdv2Dialect) pre(s string) string {
	return wrap("```\n", mdv2Escape(s, "`\\"), "\n```")
}
func (d mdv2Dialect) link(rawURL, text string) string {
	if text == "" {
		text = rawURL
	}
	return "[" + d.Escape(text) + "](" + mdv2Escape(rawURL, ")\\") + ")"
}
