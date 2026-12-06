package render

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

func TestFormatterFor_Escape(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		d    domain.Dialect
		in   string
		want string
	}{
		{"html all four", domain.DialectTelegramHTML, `a & b < c > d "e"`, `a &amp; b &lt; c &gt; d &quot;e&quot;`},
		{"html amp first", domain.DialectTelegramHTML, `&lt;`, `&amp;lt;`},
		{"html untouched", domain.DialectTelegramHTML, `plain 日本 😀 '`, `plain 日本 😀 '`},
		{"html empty", domain.DialectTelegramHTML, ``, ``},
		{"plain identity", domain.DialectPlain, `<b>&*_</b>`, `<b>&*_</b>`},
		{"unknown dialect is plain", domain.Dialect("nope"), `<b>`, `<b>`},
		{"wa snake case untouched", domain.DialectWhatsApp, `snake_case_name`, `snake_case_name`},
		{"wa italic markers", domain.DialectWhatsApp, `_x_`, "\u200b_\u200bx\u200b_\u200b"},
		{"wa bold markers", domain.DialectWhatsApp, `*x*`, "\u200b*\u200bx\u200b*\u200b"},
		{"wa strike", domain.DialectWhatsApp, `~x~`, "\u200b~\u200bx\u200b~\u200b"},
		{"wa code", domain.DialectWhatsApp, "`x`", "\u200b`\u200bx\u200b`\u200b"},
		{"wa mixed", domain.DialectWhatsApp, `a*b c*d`, `a*b c*d`},
		{"wa marker at edges", domain.DialectWhatsApp, `a_`, "a\u200b_\u200b"},
		{"wa digits count as alnum", domain.DialectWhatsApp, `1*2`, `1*2`},
		{"wa unicode letters count", domain.DialectWhatsApp, `日_本`, `日_本`},
		{"wa double marker", domain.DialectWhatsApp, `a__b`, "a\u200b_\u200b_\u200bb"},
		{"wa no markers", domain.DialectWhatsApp, `hello`, `hello`},
		{"mdv2 specials", domain.DialectTelegramMDV2, "_*[]()~`>#+-=|{}.!\\", "\\_\\*\\[\\]\\(\\)\\~\\`\\>\\#\\+\\-\\=\\|\\{\\}\\.\\!\\\\"},
		{"mdv2 untouched", domain.DialectTelegramMDV2, `abc 日本 123 ,:;?`, `abc 日本 123 ,:;?`},
		{"mdv2 dots", domain.DialectTelegramMDV2, `v1.2.3`, `v1\.2\.3`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, FormatterFor(tt.d, nil).Escape(tt.in))
		})
	}
	t.Run("custom uses provider func", func(t *testing.T) {
		t.Parallel()
		f := FormatterFor(domain.DialectCustom, strings.ToUpper)
		assert.Equal(t, "ABC", f.Escape("abc"))
		assert.Equal(t, 3, f.VisibleLen("<b>"), "measuring is plain-text")
		assert.Equal(t, "<b>", f.Strip("<b>"))
	})
	t.Run("custom without func is identity", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, "<b>", FormatterFor(domain.DialectCustom, nil).Escape("<b>"))
	})
}

func TestFormatter_VisibleLen(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		d    domain.Dialect
		in   string
		want int
	}{
		{"plain ascii", domain.DialectPlain, "hello", 5},
		{"plain bmp", domain.DialectPlain, "日本語", 3},
		{"plain astral counts two units", domain.DialectPlain, "😀", 2},
		{"plain emoji sequence", domain.DialectPlain, "🔥 x", 4},
		{"plain markup counts", domain.DialectPlain, "<b>x</b>", 8},
		{"plain invalid byte", domain.DialectPlain, "a\xffb", 3},
		{"wa zwsp counts", domain.DialectWhatsApp, "_\u200bx_\u200b", 5},
		{"html tags ignored", domain.DialectTelegramHTML, "<b>hi</b> <i>x</i>", 4},
		{"html tag with attrs", domain.DialectTelegramHTML, `<a href="https://e.com/?a=1&amp;b=2">go</a>`, 2},
		{"html entities count once", domain.DialectTelegramHTML, "a&amp;b&lt;&gt;&quot;", 6},
		{"html numeric entity", domain.DialectTelegramHTML, "&#65;&#x42;", 2},
		{"html numeric astral entity", domain.DialectTelegramHTML, "&#128512;", 2},
		{"html astral", domain.DialectTelegramHTML, "<b>😀</b>", 2},
		{"html unknown entity is literal", domain.DialectTelegramHTML, "&nbsp;", 6},
		{"html lone ampersand", domain.DialectTelegramHTML, "a & b", 5},
		{"html lone less-than", domain.DialectTelegramHTML, "a < b", 5},
		{"html unclosed tag is text", domain.DialectTelegramHTML, "<b", 2},
		{"html bad numeric entity literal", domain.DialectTelegramHTML, "&#0;", 4},
		{"html self closing", domain.DialectTelegramHTML, "a<br/>b", 2},
		{"html empty", domain.DialectTelegramHTML, "", 0},
		{"mdv2 escape pair is one", domain.DialectTelegramMDV2, `a\.b\\`, 4},
		{"mdv2 markers ignored", domain.DialectTelegramMDV2, "*bold* _it_ `c`", 9},
		{"mdv2 fence ignored", domain.DialectTelegramMDV2, "```\nx\n```", 3},
		{"mdv2 trailing backslash", domain.DialectTelegramMDV2, `a\`, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, FormatterFor(tt.d, nil).VisibleLen(tt.in))
		})
	}
}

func TestFormatter_Strip(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		d    domain.Dialect
		in   string
		want string
	}{
		{"html", domain.DialectTelegramHTML, `<b>a &amp; b</b> <a href="x">l</a> &lt;&#65;&#x42;&gt;`, `a & b l <AB>`},
		{"html unknown entity kept", domain.DialectTelegramHTML, `&nbsp;&`, `&nbsp;&`},
		{"html stray lt", domain.DialectTelegramHTML, `1 < 2`, `1 < 2`},
		{"mdv2", domain.DialectTelegramMDV2, `a\.b \\`, `a.b \`},
		{"plain unchanged", domain.DialectPlain, `<b>x</b>`, `<b>x</b>`},
		{"wa unchanged", domain.DialectWhatsApp, `*x*`, `*x*`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, FormatterFor(tt.d, nil).Strip(tt.in))
		})
	}
}

func TestFormatter_Escape_Strip_RoundTrip(t *testing.T) {
	t.Parallel()
	in := `a<b>&"c" 'd' 日本 😀 1.2-3 *x* _y_`
	for _, d := range []domain.Dialect{domain.DialectTelegramHTML, domain.DialectTelegramMDV2, domain.DialectPlain} {
		f := FormatterFor(d, nil)
		assert.Equal(t, in, f.Strip(f.Escape(in)), d)
		assert.Equal(t, f.VisibleLen(f.Escape(in)), plainLen(in), d)
	}
}

func TestFormatter_Truncate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		d    domain.Dialect
		in   string
		max  int
		ell  string
		want string
	}{
		{"plain fits", domain.DialectPlain, "hello", 5, "…", "hello"},
		{"plain cut", domain.DialectPlain, "hello world", 6, "…", "hello…"},
		{"plain no ellipsis", domain.DialectPlain, "hello world", 4, "", "hell"},
		{"plain max zero", domain.DialectPlain, "hello", 0, "…", ""},
		{"plain negative", domain.DialectPlain, "hello", -3, "…", ""},
		{"plain max one", domain.DialectPlain, "hello", 1, "…", "…"},
		{"plain never splits a surrogate pair", domain.DialectPlain, "ab😀cd", 4, "…", "ab…"},
		{"plain pair fits exactly", domain.DialectPlain, "ab😀cd", 5, "…", "ab😀…"},
		{"plain ellipsis too long", domain.DialectPlain, "hello", 2, "...", "he"},
		{"plain invalid utf8 sanitised", domain.DialectPlain, "a\xff\xfeb", 10, "…", "a�b"},
		{"wa cut", domain.DialectWhatsApp, "*bold text*", 6, "…", "*bold…"},
		{"html fits", domain.DialectTelegramHTML, "<b>hi</b>", 2, "…", "<b>hi</b>"},
		{"html cut closes tag", domain.DialectTelegramHTML, "<b>hello world</b>", 6, "…", "<b>hello…</b>"},
		{"html nested closes in reverse", domain.DialectTelegramHTML, "<b>a<i>bcdef</i></b>", 4, "…", "<b>a<i>bc…</i></b>"},
		{"html never cuts a tag", domain.DialectTelegramHTML, `x<a href="https://e.com">link text</a>`, 3, "…", `x<a href="https://e.com">l…</a>`},
		{"html entity atomic", domain.DialectTelegramHTML, "ab&amp;cd", 4, "…", "ab&amp;…"},
		{"html entity not split", domain.DialectTelegramHTML, "ab&amp;cd", 3, "…", "ab…"},
		{"html astral not split", domain.DialectTelegramHTML, "a😀b", 3, "…", "a…"},
		{"html stray closer dropped", domain.DialectTelegramHTML, "</b>hello world", 6, "…", "hello…"},
		{"html misnested", domain.DialectTelegramHTML, "<b>a<i>b</b>cdefgh", 4, "…", "<b>a<i>b</i></b>c…"},
		{"html escapes ellipsis", domain.DialectTelegramHTML, "hello world", 6, "<", "hello&lt;"},
		{"html max zero", domain.DialectTelegramHTML, "<b>x</b>", 0, "…", ""},
		{"html open tag at cut without text", domain.DialectTelegramHTML, "abcdef<b>ghi</b>", 4, "…", "abc…"},
		{"html lone amp is text", domain.DialectTelegramHTML, "a & b c d", 5, "…", "a & …"},
		{"mdv2 escape pair atomic", domain.DialectTelegramMDV2, `ab\.cd`, 3, "…", `ab…`},
		{"mdv2 pair kept whole", domain.DialectTelegramMDV2, `ab\.cd`, 4, "…", `ab\.…`},
		{"mdv2 closes bold", domain.DialectTelegramMDV2, `*hello world*`, 6, "…", `*hello…*`},
		{"mdv2 closes italic and code", domain.DialectTelegramMDV2, "_a`bcdefgh`_", 4, "…", "_a`bc…`_"},
		{"mdv2 closes fence", domain.DialectTelegramMDV2, "```\nabcdefgh\n```", 5, "…", "```\nabc…```"},
		{"mdv2 trailing backslash dropped", domain.DialectTelegramMDV2, `abcd\`, 3, "…", `ab…`},
		{"mdv2 escapes ellipsis dot", domain.DialectTelegramMDV2, `abcdefgh`, 5, "...", `ab\.\.\.`},
		{"custom plain cut", domain.DialectCustom, "hello world", 6, "…", "hello…"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := FormatterFor(tt.d, nil)
			got := f.Truncate(tt.in, tt.max, tt.ell)
			assert.Equal(t, tt.want, got)
			assert.LessOrEqual(t, f.VisibleLen(got), max(tt.max, 0))
			assert.True(t, utf8.ValidString(got))
		})
	}
}

// ---------------------------------------------------------------------- fuzz

// markupBalanced reports whether every tag in s is closed in order.
func markupBalanced(s string) bool {
	var stack []string
	for i := 0; i < len(s); {
		t, w := nextHTMLToken(s[i:])
		i += w
		switch t.kind {
		case htmlOpen:
			stack = append(stack, t.name)
		case htmlClose:
			if len(stack) == 0 || stack[len(stack)-1] != t.name {
				return false
			}
			stack = stack[:len(stack)-1]
		}
	}
	return len(stack) == 0
}

// noDanglingAmp reports whether every '&' in the text of s starts a recognised
// entity (tags are skipped).
func noDanglingAmp(s string) bool {
	for i := 0; i < len(s); {
		t, w := nextHTMLToken(s[i:])
		i += w
		if t.kind == htmlText && t.raw == "&" {
			return false
		}
	}
	return true
}

// wellFormedHTML reports whether s is balanced markup whose text contains no
// raw '<' and no dangling '&' (so Truncate's output must keep those properties).
func wellFormedHTML(s string) bool {
	if !markupBalanced(s) || !utf8.ValidString(s) {
		return false
	}
	for i := 0; i < len(s); {
		t, w := nextHTMLToken(s[i:])
		i += w
		if t.kind == htmlText && (t.raw == "<" || t.raw == "&") {
			return false
		}
	}
	return true
}

// trailingBackslashes counts the backslashes at the end of s.
func trailingBackslashes(s string) int {
	return len(s) - len(strings.TrimRight(s, `\`))
}

func FuzzTruncate(f *testing.F) {
	for _, s := range []string{
		"", "hello world", "<b>hello</b> world", "a &amp; b &lt;", "😀😀😀", `<a href="https://e.com/?a=1&amp;b=2">x</a>`,
		`*bold* _it_ ` + "`code`", `a\.b\\c`, "_\u200bx_\u200b", "\xff\xfe", "<b><i>x</b></i>", "&#128512;&#x1F600;", "</b>", "&", "<",
		"```\ncode\n```", "<pre><code>x</code></pre>",
		`[link *b*](https://e.com/a\)b) tail`, "`a\\`b`", "__u__ ||s|| ~x~", `[a](b`, "*a _b* c_",
	} {
		for _, d := range []uint8{0, 1, 2, 3, 4} {
			f.Add(s, 5, d)
			f.Add(s, 0, d)
			f.Add(s, 1000, d)
		}
	}
	dialects := []domain.Dialect{
		domain.DialectPlain, domain.DialectTelegramHTML, domain.DialectWhatsApp, domain.DialectTelegramMDV2, domain.DialectCustom,
	}
	f.Fuzz(func(t *testing.T, s string, maxLen int, which uint8) {
		d := dialects[int(which)%len(dialects)]
		fm := FormatterFor(d, nil)
		maxLen %= 5000
		out := fm.Truncate(s, maxLen, "…")
		if !utf8.ValidString(out) {
			t.Fatalf("invalid UTF-8 from %q", s)
		}
		if got := fm.VisibleLen(out); got > max(maxLen, 0) {
			t.Fatalf("%s: visible %d > max %d for %q -> %q", d, got, maxLen, s, out)
		}
		if d == domain.DialectTelegramHTML && wellFormedHTML(s) {
			if !markupBalanced(out) || !noDanglingAmp(out) {
				t.Fatalf("html output not well formed: %q -> %q", s, out)
			}
		}
		if d == domain.DialectTelegramMDV2 && trailingBackslashes(out)%2 == 1 && trailingBackslashes(s)%2 == 0 {
			t.Fatalf("mdv2 dangling backslash: %q -> %q", s, out)
		}
		if d == domain.DialectTelegramMDV2 && mdv2Balanced(s) && !mdv2Balanced(out) {
			t.Fatalf("mdv2 output not balanced: %q -> %q", s, out)
		}
		if d == domain.DialectWhatsApp || d == domain.DialectPlain || d == domain.DialectCustom {
			// Plain truncation is a pure prefix of the (sanitised) input plus the ellipsis.
			clean := strings.ToValidUTF8(s, "�")
			if maxLen > 0 && fm.VisibleLen(clean) > maxLen {
				body, ok := strings.CutSuffix(out, "…")
				if !ok || !strings.HasPrefix(clean, body) {
					t.Fatalf("%s: %q is not a prefix of %q plus an ellipsis", d, out, s)
				}
			}
		}
		// Measuring and stripping never panic.
		_ = fm.Strip(s)
	})
}

// TestTruncate_EscapedInputStaysWellFormed drives the HTML truncator with
// structured, escaped input at every possible budget.
func TestTruncate_EscapedInputStaysWellFormed(t *testing.T) {
	t.Parallel()
	f := FormatterFor(domain.DialectTelegramHTML, nil)
	raw := `a<b>&"c" 😀 日本 x&y`
	in := "<b>" + f.Escape(raw) + "<i>" + f.Escape(raw) + "</i></b> " + `<a href="https://e.com/?a=1&amp;b=2">` + f.Escape(raw) + "</a>"
	require.True(t, wellFormedHTML(in))
	for max := 0; max <= f.VisibleLen(in)+2; max++ {
		out := f.Truncate(in, max, "…")
		require.LessOrEqual(t, f.VisibleLen(out), max, "max=%d out=%q", max, out)
		require.True(t, markupBalanced(out), "max=%d out=%q", max, out)
		require.True(t, noDanglingAmp(out), "max=%d out=%q", max, out)
		require.True(t, utf8.ValidString(out))
	}
}

// TestWhatsAppEscape_MarkersWrappedOnBothSides checks the invariant: a
// marker that is not inside a word has U+200B directly before and after it,
// and the length is measured in UTF-16 units including those characters.
func TestWhatsAppEscape_MarkersWrappedOnBothSides(t *testing.T) {
	t.Parallel()
	d := FormatterFor(domain.DialectWhatsApp, nil)
	for _, in := range []string{"*x*", "_x_ ~y~ `z`", "a *b* c", "**", "_", "x_ y", "😀*😀*", "a__b", "*_~`"} {
		out := d.Escape(in)
		rs := []rune(out)
		for i, r := range rs {
			if r != '*' && r != '_' && r != '~' && r != '`' {
				continue
			}
			require.Greater(t, i, 0, "%q -> %q", in, out)
			require.Less(t, i, len(rs)-1, "%q -> %q", in, out)
			assert.Equal(t, '​', rs[i-1], "before marker in %q -> %q", in, out)
			assert.Equal(t, '​', rs[i+1], "after marker in %q -> %q", in, out)
		}
		units := 0
		for _, r := range out {
			units += utf16Units(r)
		}
		assert.Equal(t, units, d.VisibleLen(out), in)
		assert.LessOrEqual(t, d.VisibleLen(d.Truncate(out, 5, "…")), 5, in)
	}
	assert.Equal(t, "a_b", d.Escape("a_b"), "intra-word marker untouched")
}
