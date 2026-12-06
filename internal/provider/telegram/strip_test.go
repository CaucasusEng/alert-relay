package telegram

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestStripMarkup(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, mode, in, want string
	}{
		{"html tags and entities", ParseModeHTML, `<b>5 &lt; 6</b> &amp; <i>x</i> <code>a&quot;b</code>`, `5 < 6 & x a"b`},
		{"html link keeps url", ParseModeHTML, `see <a href="https://e.test/a?x=1&amp;y=2">log</a>.`, `see log (https://e.test/a?x=1&y=2).`},
		{"html link text equals url", ParseModeHTML, `<a href="https://e.test">https://e.test</a>`, `https://e.test`},
		{"html pre with nested code", ParseModeHTML, `<pre><code class="language-go">x := 1</code></pre>`, `x := 1`},
		{"html lone angle bracket", ParseModeHTML, `a < b`, `a < b`},
		{"html numeric entity", ParseModeHTML, `&#65;&#x42;`, `AB`},
		{"html empty", ParseModeHTML, ``, ``},
		{"mdv2 escapes", ParseModeMarkdownV2, `1\.5 \- a \_b\_ \(x\)`, `1.5 - a _b_ (x)`},
		{"mdv2 markers", ParseModeMarkdownV2, `*bold* _it_ ~s~ ` + "`code`", `bold it s code`},
		{"mdv2 link", ParseModeMarkdownV2, `[log](https://e.test/a\)b)`, `log (https://e.test/a)b)`},
		{"mdv2 unterminated link kept", ParseModeMarkdownV2, `[log](https://e.test`, `[log](https://e.test`},
		{"mdv2 blockquote and spoiler", ParseModeMarkdownV2, ">quote\n||secret||", "quote\nsecret"},
		{"mdv2 trailing backslash", ParseModeMarkdownV2, `x\`, `x`},
		{"unknown mode untouched", "", `<b>x</b>`, `<b>x</b>`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, stripMarkup(tc.in, tc.mode))
		})
	}
}

func FuzzStripMarkup(f *testing.F) {
	for _, s := range []string{`<b>x</b>`, `<a href="u">t</a>`, `[a](b)`, `\*`, `<`, `>`, `&#`, `[`, `<a href=`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		_ = stripMarkup(s, ParseModeHTML)
		_ = stripMarkup(s, ParseModeMarkdownV2)
	})
}

func TestRedactText(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, in, token, want string }{
		{"known token", "x " + canaryToken + " y", canaryToken, "x [REDACTED] y"},
		{"url escaped token", "tok=123456789%3Aabc", "123456789:abc", "tok=[REDACTED]"},
		{"bot path", `Post "https://api.telegram.org/bot987654321:AAH-short/sendMessage"`, "", `Post "https://api.telegram.org/bot[REDACTED]/sendMessage"`},
		{"token shaped", "leak 111111111:ABCDEFGHIJKLMNOPQRSTUVWXYZabcdef_-", "", "leak [REDACTED]"},
		{"nothing", "plain error", canaryToken, "plain error"},
	}
	for _, tc := range tests {
		assert.Equal(t, tc.want, redactText(tc.in, tc.token), tc.name)
	}
}
