package render

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/render/defaults"
)

var mdv2 = FormatterFor(domain.DialectTelegramMDV2, nil)

// mdv2Valid is an independent-enough validity check for MarkdownV2: entities
// balanced, no dangling backslash, and no unescaped reserved character in
// plain text (outside code and pre).
func mdv2Valid(s string) error {
	sc := mdScanner{s: s}
	for {
		t, ok := sc.next()
		if !ok {
			break
		}
		switch t.kind {
		case mdLone:
			return fmt.Errorf("dangling backslash in %q", s)
		case mdText:
			if !sc.inCode() && strings.Contains(mdv2Special, t.raw) {
				return fmt.Errorf("unescaped %q in %q", t.raw, s)
			}
		}
	}
	if len(sc.stack) != 0 {
		return fmt.Errorf("unclosed entities %v in %q", sc.stack, s)
	}
	return nil
}

func TestMDV2_EscapeTable(t *testing.T) {
	t.Parallel()
	for _, c := range "_*[]()~`>#+-=|{}.!\\" {
		assert.Equal(t, `\`+string(c), mdv2.Escape(string(c)), "%q", c)
	}
	for _, c := range "abcXYZ019 :;,?/\"'@$%^&<é日😀\n" {
		assert.Equal(t, string(c), mdv2.Escape(string(c)), "%q is not reserved", c)
	}
}

func TestMDV2_HelpersEscapeContextually(t *testing.T) {
	t.Parallel()
	d := dialectFor(domain.DialectTelegramMDV2, nil)
	// code and pre escape only ` and \
	assert.Equal(t, "`a.b-c\\`d\\\\`", d.code("a.b-c`d\\"))
	assert.Equal(t, "```\na.b\n```", d.pre("a.b"))
	// the URL part of a link escapes only ) and \
	assert.Equal(t, `[a\.b](https://e.com/a_b-c\)\\)`, d.link(`https://e.com/a_b-c)\`, "a.b"))
	// bold/italic escape everything
	assert.Equal(t, `*a\.b\_c*`, d.bold("a.b_c"))
	assert.Equal(t, `_a\-b_`, d.italic("a-b"))
	for _, s := range []string{d.code("a.b`"), d.pre("x.y\\"), d.link("https://e.com/a)b", "t.x"), d.bold("a.b"), d.italic("a_b")} {
		require.NoError(t, mdv2Valid(s), s)
	}
}

func TestMDV2_VisibleLenAndStrip(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		in    string
		units int
		strip string
	}{
		{"plain", `abc`, 3, `abc`},
		{"escape pair is one unit", `a\.b\\c`, 5, `a.b\c`},
		{"bold italic", `*bo*ld _it_`, 7, `bold it`},
		{"underline", `__u__`, 1, `u`},
		{"strike", `~s~`, 1, `s`},
		{"spoiler", `||secret||`, 6, `secret`},
		{"inline code is literal", "`a*_.b`", 5, `a*_.b`},
		{"code with escaped backtick", "`a\\`b`", 3, "a`b"},
		{"fence", "```\nx*y\n```", 5, "\nx*y\n"},
		{"link text counts, url does not", `[text](https://e.com/very/long/url)`, 4, `text`},
		{"link url with escaped paren", `[t](https://e.com/a\)b)c`, 2, `tc`},
		{"link with formatting inside", `[*bo*ld](https://e.com)`, 4, `bold`},
		{"astral char", "*😀*", 2, "😀"},
		{"unmatched bracket is text", `[a] (b)`, 7, `[a] (b)`},
		{"bracket without url is text", `[a](b`, 5, `[a](b`},
		{"dangling backslash", `a\`, 1, `a`},
		{"empty", ``, 0, ``},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.units, mdv2.VisibleLen(tt.in))
			assert.Equal(t, tt.strip, mdv2.Strip(tt.in))
		})
	}
}

func TestMDV2_Truncate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		max  int
		want string
	}{
		{"fits", `*abc*`, 3, `*abc*`},
		{"closes bold", `*hello world*`, 6, `*hello…*`},
		{"nested closes in reverse", `*a _bcdefgh_*`, 4, `*a _b…_*`},
		{"underline", `__abcdefgh__`, 4, `__abc…__`},
		{"strike", `~abcdefgh~`, 4, `~abc…~`},
		{"spoiler", `||abcdefgh||`, 4, `||abc…||`},
		{"inline code", "`abcdefgh`", 4, "`abc…`"},
		{"fence", "```\nabcdefgh\n```", 5, "```\nabc…```"},
		{"escape pair is atomic", `ab\.cd`, 3, `ab…`},
		{"escape pair kept whole", `ab\.cd`, 4, `ab\.…`},
		{"dangling backslash dropped", `abcd\`, 3, `ab…`},
		{"link target is never cut and the link is closed", `x[link text](https://e.com/a\)b)`, 4, `x[li…](https://e.com/a\)b)`},
		{"link kept whole", `[ab](https://e.com) tail text`, 4, `[ab](https://e.com) …`},
		{"entity opened at the cut is dropped", `abc *bold*`, 4, `abc…`},
		{"link opened at the cut is dropped", `abc [text](https://e.com)`, 4, `abc…`},
		{"code escape pairs", "`a\\`bcdef`", 4, "`a\\`b…`"},
		{"markers inside code are text", "`a*b*cdef`", 5, "`a*b*…`"},
		{"ellipsis dots are escaped", `abcdefgh`, 5, `abcd…`},
		{"max zero", `*a*`, 0, ``},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := mdv2.Truncate(tt.in, tt.max, "…")
			assert.Equal(t, tt.want, got)
			assert.LessOrEqual(t, mdv2.VisibleLen(got), tt.max)
		})
	}
	t.Run("ellipsis is escaped", func(t *testing.T) {
		t.Parallel()
		got := mdv2.Truncate("abcdefgh", 5, "...")
		assert.Equal(t, `ab\.\.\.`, got)
		assert.Equal(t, 5, mdv2.VisibleLen(got))
		require.NoError(t, mdv2Valid(got))
	})
	t.Run("a marker in the ellipsis cannot unbalance the output", func(t *testing.T) {
		t.Parallel()
		got := mdv2.Truncate("abcdefgh", 5, "*")
		assert.Equal(t, "abcd"+`\`+"*", got)
		require.NoError(t, mdv2Valid(got))
	})
}

// TestMDV2_TruncateEveryBudget cuts a message built from every helper at every
// possible budget: the result must always be valid MarkdownV2 within budget.
func TestMDV2_TruncateEveryBudget(t *testing.T) {
	t.Parallel()
	d := dialectFor(domain.DialectTelegramMDV2, nil)
	raw := "a.b_c*d~e`f>g#h+i-j=k|l{m}n!o\\p [q] (r) 日本 😀"
	in := d.bold(raw) + " " + d.italic(raw) + "\n" + d.code(raw) + " " + d.link("https://e.com/a_(b)\\c", raw) +
		" " + d.pre(raw) + " " + d.Escape(raw) + " " + d.bold(d.Escape("x")+d.link("https://e.com", "l"))
	require.NoError(t, mdv2Valid(in))
	full := mdv2.VisibleLen(in)
	for max := 0; max <= full+2; max++ {
		out := mdv2.Truncate(in, max, "…")
		require.LessOrEqual(t, mdv2.VisibleLen(out), max, "max=%d out=%q", max, out)
		require.NoError(t, mdv2Valid(out), "max=%d", max)
		require.True(t, utf8.ValidString(out), "max=%d", max)
		if max >= full {
			require.Equal(t, in, out)
		}
	}
}

func TestMDV2_EscapeStripRoundTripASCII(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	for c := rune(1); c < 127; c++ {
		b.WriteRune(c)
	}
	in := b.String()
	esc := mdv2.Escape(in)
	require.NoError(t, mdv2Valid(esc))
	assert.Equal(t, in, mdv2.Strip(esc))
	assert.Equal(t, len(in), mdv2.VisibleLen(esc))
}

// mdv2Fixtures lists "<source>/<fixture>" of every fixture in testdata/.
func mdv2Fixtures(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, source := range []string{"alertmanager", "grafana"} {
		for _, n := range fixtureNames(t, source) {
			out = append(out, source+"/"+n)
		}
	}
	return out
}

// TestMDV2_DefaultTemplatesProduceValidMarkdown renders the MarkdownV2 default
// templates for every fixture and checks the result is valid MarkdownV2.
func TestMDV2_DefaultTemplatesProduceValidMarkdown(t *testing.T) {
	t.Parallel()
	e := testEngine()
	for _, fx := range mdv2Fixtures(t) {
		source, name, _ := strings.Cut(fx, "/")
		t.Run(fx, func(t *testing.T) {
			t.Parallel()
			src := defaults.GetDialect("telegram", source, string(domain.DialectTelegramMDV2))
			require.NotEqual(t, defaults.Get("telegram", source), src, "a MarkdownV2 variant exists")
			r := testReq(loadFixture(t, source, name), src)
			r.Dialect = domain.DialectTelegramMDV2
			res, err := e.Render(t.Context(), r)
			require.NoError(t, err)
			assert.False(t, res.Fallback)
			assert.LessOrEqual(t, res.VisibleLen, 4000)
			require.NoError(t, mdv2Valid(res.Text))
		})
	}
}

func TestMDV2_SummarisedAndFallbackAreValid(t *testing.T) {
	t.Parallel()
	e := testEngine()
	for _, source := range []string{"alertmanager", "grafana"} {
		src := defaults.GetDialect("telegram", source, string(domain.DialectTelegramMDV2))
		r := testReq(bigGroup(500), src)
		r.Dialect = domain.DialectTelegramMDV2
		res, err := e.Render(t.Context(), r)
		require.NoError(t, err)
		assert.LessOrEqual(t, res.VisibleLen, 4000)
		assert.Positive(t, res.Hidden)
		require.NoError(t, mdv2Valid(res.Text))
	}
	// hard truncation of a huge alert keeps entities balanced
	g := bigGroup(1)
	g.Alerts[0].Labels["big"] = strings.Repeat("a.b-c_d ", 2000)
	r := testReq(g, "{{ bold .Title }}\n{{ range .Alerts }}{{ italic .Labels.big }} {{ link \"https://e.com/a_b\" .Name }}{{ end }}")
	r.Dialect = domain.DialectTelegramMDV2
	res, err := e.Render(t.Context(), r)
	require.NoError(t, err)
	assert.True(t, res.Truncated)
	assert.LessOrEqual(t, res.VisibleLen, 4000)
	require.NoError(t, mdv2Valid(res.Text))
	// the fallback template is escaped for the dialect
	r = testReq(bigGroup(40), `{{ .Nope }}`)
	r.Dialect = domain.DialectTelegramMDV2
	fb, err := e.RenderOrFallback(t.Context(), r)
	require.NoError(t, err)
	assert.True(t, fb.Fallback)
	require.NoError(t, mdv2Valid(fb.Text))
}

func TestMDV2_HTMLDefaultsAreNotMarkdownSafe(t *testing.T) {
	t.Parallel()
	// Documents why GetDialect exists: the HTML defaults print literal
	// parentheses, which MarkdownV2 requires escaped.
	r := testReq(loadAM(t, "v4_firing"), defaults.Get("telegram", "alertmanager"))
	r.Dialect = domain.DialectTelegramMDV2
	res, err := testEngine().Render(t.Context(), r)
	require.NoError(t, err)
	assert.Error(t, mdv2Valid(res.Text))
}
