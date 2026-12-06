package render

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

type helperCase struct {
	name string
	tmpl string
	want string
}

func runHelperCases(t *testing.T, e *engine, d domain.Dialect, tests []helperCase) {
	t.Helper()
	g := labelGroup()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := renderText(t, e, d, g, tt.tmpl)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

var unix20261204 = strconv.FormatInt(time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC).Unix(), 10)

func TestHelpers_Strings(t *testing.T) {
	t.Parallel()
	runHelperCases(t, testEngine(), domain.DialectPlain, []helperCase{
		{"upper", `{{ upper "abc é" }}`, "ABC É"},
		{"upper pipeline", `{{ "abc" | upper }}`, "ABC"},
		{"lower", `{{ lower "ABC É" }}`, "abc é"},
		{"capitalize", `{{ capitalize "élan" }}`, "Élan"},
		{"capitalize empty", `{{ capitalize "" }}`, ""},
		{"capitalize already", `{{ capitalize "Abc" }}`, "Abc"},
		{"trim", "{{ trim \"  a b \\n\\t\" }}", "a b"},
		{"trimPrefix", `{{ trimPrefix "foo" "foobar" }}`, "bar"},
		{"trimPrefix absent", `{{ trimPrefix "x" "foobar" }}`, "foobar"},
		{"trimSuffix", `{{ trimSuffix "bar" "foobar" }}`, "foo"},
		{"replace", `{{ replace "a" "b" "banana" }}`, "bbnbnb"},
		{"replace pipeline", `{{ "banana" | replace "an" "" }}`, "ba"},
		{"truncate cut", `{{ truncate 5 "abcdefgh" }}`, "abcd…"},
		{"truncate pipeline", `{{ "abcdefgh" | truncate 5 }}`, "abcd…"},
		{"truncate fits", `{{ truncate 5 "abc" }}`, "abc"},
		{"truncate exact", `{{ truncate 5 "abcde" }}`, "abcde"},
		{"truncate one over", `{{ truncate 5 "abcdef" }}`, "abcd…"},
		{"truncate clamps low", `{{ truncate 0 "abc" }}`, "…"},
		{"truncate unicode", `{{ truncate 3 "日本語テキスト" }}`, "日本…"},
		{"truncate empty", `{{ truncate 3 "" }}`, ""},
		{"oneline", "{{ oneline \"a \\n\\t b   c \" }}", "a b c"},
		{"oneline empty", `{{ oneline "  " }}`, ""},
		{"contains", `{{ contains "ell" "hello" }} {{ contains "x" "hello" }}`, "true false"},
		{"hasPrefix", `{{ hasPrefix "he" "hello" }} {{ hasPrefix "lo" "hello" }}`, "true false"},
		{"hasSuffix", `{{ hasSuffix "lo" "hello" }} {{ hasSuffix "he" "hello" }}`, "true false"},
		{"join", `{{ join ", " (split ";" "a;b;c") }}`, "a, b, c"},
		{"join empty", `{{ join "," (split ";" "") }}`, ""},
		{"split len", `{{ len (split "," "a,b,c") }}`, "3"},
		{"split range", `{{ range split "," "x,y" }}[{{ . }}]{{ end }}`, "[x][y]"},
		{"default empty", `{{ default "x" "" }}`, "x"},
		{"default set", `{{ default "x" "y" }}`, "y"},
		{"default pipeline", `{{ "" | default "x" }}`, "x"},
		{"coalesce", `{{ coalesce "" "" "z" "q" }}`, "z"},
		{"coalesce none", `{{ coalesce "" "" }}`, ""},
		{"optional present", `{{ optional "(" ")" "v" }}`, "(v)"},
		{"optional blank", `{{ optional "(" ")" "  " }}`, ""},
		{"optional pipeline", `{{ "v" | optional "[" "]" }}`, "[v]"},
		{"plural one", `{{ plural 1 "alert" "alerts" }}`, "alert"},
		{"plural zero", `{{ plural 0 "alert" "alerts" }}`, "alerts"},
		{"plural many", `{{ plural 2 "alert" "alerts" }}`, "alerts"},
		{"plural int field", `{{ plural .Counts.Total "alert" "alerts" }}`, "alerts"},
		{"add", `{{ add 2 3 }}`, "5"},
		{"sub", `{{ sub 2 3 }}`, "-1"},
		{"add int64 field", `{{ add .NowUnix 1 }}`, strconv.FormatInt(fixedNow.Unix()+1, 10)},
		{"add nested", `{{ add (add 1 1) 1 }}`, "3"},
		{"len and index builtins stay", `{{ len .Alerts }} {{ index .CommonLabels "a" }}`, "3 1"},
		{"html builtin", `{{ html "<a>" }}`, "&lt;a&gt;"},
		{"urlquery builtin", `{{ urlquery "a b" }}`, "a+b"},
		{"print builtin", `{{ print "a" 1 }}`, "a1"},
	})
}

func TestHelpers_Maps(t *testing.T) {
	t.Parallel()
	runHelperCases(t, testEngine(), domain.DialectPlain, []helperCase{
		{"hasLabel", `{{ hasLabel .CommonLabels "a" }} {{ hasLabel .CommonLabels "c" }} {{ hasLabel .CommonLabels "zz" }}`, "true false false"},
		{"label", `{{ label .CommonLabels "k8s.pod" }}|{{ label .CommonLabels "zz" }}`, "p-1|"},
		{"labelOr", `{{ labelOr .CommonLabels "a" "d" }} {{ labelOr .CommonLabels "c" "d" }} {{ labelOr .CommonLabels "zz" "d" }}`, "1 d d"},
		{"keys", `{{ join "," (keys .CommonLabels) }}`, "a,b,c,k8s.pod"},
		{"sorted", `{{ range sorted .CommonLabels }}{{ .Key }}={{ .Value }};{{ end }}`, "a=1;b=2;c=;k8s.pod=p-1;"},
		{"omit", `{{ join "," (keys (omit .CommonLabels "a" "b")) }}`, "c,k8s.pod"},
		{"omit none", `{{ join "," (keys (omit .CommonLabels)) }}`, "a,b,c,k8s.pod"},
		{"pick", `{{ join "," (keys (pick .CommonLabels "b" "a" "nope")) }}`, "a,b"},
		{"limit", `{{ range limit 2 .Alerts }}{{ .Name }},{{ end }}`, "A0,A1,"},
		{"limit larger than list", `{{ len (limit 10 .Alerts) }}`, "3"},
		{"limit zero", `{{ len (limit 0 .Alerts) }}`, "0"},
		{"limit negative", `{{ len (limit -4 .Alerts) }}`, "0"},
		{"limit strings", `{{ join "," (limit 1 (split "," "x,y")) }}`, "x"},
		{"map field access", `{{ .CommonLabels.a }}{{ .CommonLabels.missing }}.`, "1."},
	})
}

func TestHelpers_Printf(t *testing.T) {
	t.Parallel()
	runHelperCases(t, testEngine(), domain.DialectPlain, []helperCase{
		{"all verbs", `{{ printf "%s-%d-%v-%q-%.2f-%t-%%" "a" 3 true "q" 1.5 false }}`, `a-3-true-"q"-1.50-false-%`},
		{"width flags", `{{ printf "%5d|%-5d|%05d|%3s|%.3s" 42 42 42 "a" "abcdef" }}`, "   42|42   |00042|  a|abc"},
		{"missing arg stays text", `{{ printf "%d" }}`, "%!d(MISSING)"},
		{"in action pipeline", `{{ printf "%d items" .Counts.Total }}`, "3 items"},
		{"max width", `{{ printf "%999d" 1 | len }}`, "999"},
	})
}

func TestHelpers_PrintfRejects(t *testing.T) {
	t.Parallel()
	e := testEngine()
	for name, format := range map[string]string{
		"huge width":     "%999999999d",
		"four digits":    "%1000d",
		"huge precision": "%.1000f",
		"star width":     "%*d",
		"star precision": "%.*f",
		"arg index":      "%[1]d",
		"verb x":         "%x",
		"verb p":         "%p",
		"verb T":         "%T",
		"verb w":         "%w",
		"plus flag":      "%+d",
		"hash flag":      "%#v",
		"trailing %":     "100%",
		"space flag":     "% d",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := renderText(t, e, domain.DialectPlain, labelGroup(), `{{ printf "`+format+`" 1 }}`)
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrExec)
		})
	}
}

func TestHelpers_Dates(t *testing.T) {
	t.Parallel()
	e := testEngine()
	runHelperCases(t, e, domain.DialectPlain, []helperCase{
		{"date rfc3339", `{{ date "2006-01-02 15:04 MST" "2026-12-04T09:00:00Z" }}`, "2026-12-04 09:00 UTC"},
		{"date unix int", `{{ date "15:04" ` + unix20261204 + ` }}`, "09:00"},
		{"date empty string", `{{ date "15:04" "" }}`, ""},
		{"date zero", `{{ date "15:04" 0 }}`, ""},
		{"date garbage", `{{ date "15:04" "yesterday" }}`, ""},
		{"date pipeline", `{{ "2026-12-04T09:00:00Z" | date "Jan 2" }}`, "Dec 4"},
		{"date alert field", `{{ date "15:04" (index .Alerts 0).StartsAtUnix }}`, "09:00"},
		{"dateIn", `{{ dateIn "America/New_York" "15:04 MST" "2026-12-04T09:00:00Z" }}`, "04:00 EST"},
		{"dateIn unknown zone", `{{ dateIn "Nowhere/Land" "15:04" "2026-12-04T09:00:00Z" }}`, ""},
		{"dateIn path trick", `{{ dateIn "../etc/passwd" "15:04" "2026-12-04T09:00:00Z" }}`, ""},
		{"dateIn empty zone", `{{ dateIn "" "15:04" "2026-12-04T09:00:00Z" }}`, ""},
		{"dateIn Local rejected", `{{ dateIn "Local" "15:04" "2026-12-04T09:00:00Z" }}`, ""},
		{"unix string", `{{ unix "2026-12-04T09:00:00Z" }}`, unix20261204},
		{"unix int", `{{ unix 5 }}`, "5"},
		{"unix garbage", `{{ unix "x" }}`, "0"},
		{"unix empty", `{{ unix "" }}`, "0"},
		{"since", `{{ since "2026-12-04T09:00:00Z" }}`, "10m 0s"},
		{"since future clamps", `{{ since "2027-12-04T09:00:00Z" }}`, "0s"},
		{"since empty", `{{ since "" }}`, ""},
		{"duration literal", `{{ duration 312 }}`, "5m 12s"},
		{"duration field", `{{ duration (index .Alerts 0).DurationSeconds }}`, "10m 0s"},
	})

	t.Run("layout capped at 64 bytes", func(t *testing.T) {
		t.Parallel()
		layout := strings.Repeat("x", 100)
		got, err := renderText(t, e, domain.DialectPlain, labelGroup(), `{{ date "`+layout+`" 1 }}`)
		require.NoError(t, err)
		assert.Len(t, got, 64)
	})

	t.Run("request location", func(t *testing.T) {
		t.Parallel()
		r := testReq(labelGroup(), `{{ date "15:04 MST" "2026-12-04T09:00:00Z" }}|{{ .Timezone }}`)
		r.Location = time.FixedZone("TEST", 3*3600+1800)
		r.MaxLen = 0
		res, err := e.Render(t.Context(), r)
		require.NoError(t, err)
		assert.Equal(t, "12:30 TEST|TEST", res.Text)
	})

	t.Run("engine default location", func(t *testing.T) {
		t.Parallel()
		e2 := testEngine(func(o *Options) { o.Location = time.FixedZone("DEF", 3600) })
		got, err := renderText(t, e2, domain.DialectPlain, labelGroup(), `{{ date "15:04 MST" "2026-12-04T09:00:00Z" }}`)
		require.NoError(t, err)
		assert.Equal(t, "10:00 DEF", got)
	})
}

func TestDuration(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   any
		want string
	}{
		{0, "0s"}, {42, "42s"}, {59, "59s"}, {60, "1m 0s"}, {312, "5m 12s"}, {3599, "59m 59s"},
		{3600, "1h 0m"}, {11040, "3h 4m"}, {86399, "23h 59m"}, {86400, "1d 0h"},
		{2*86400 + 5*3600 + 7, "2d 5h"}, {int64(90), "1m 30s"}, {-5, "0s"}, {"nope", "0s"}, {2.9, "2s"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, duration(tt.in), "%v", tt.in)
	}
}

func TestHelpers_Emoji(t *testing.T) {
	t.Parallel()
	on := testEngine()
	off := testEngine(func(o *Options) { o.DisableEmoji = true })
	tests := []struct {
		name string
		tmpl string
		want string
	}{
		{"status firing", `{{ statusEmoji "firing" }}`, "🔥"},
		{"status resolved", `{{ statusEmoji "resolved" }}`, "✅"},
		{"status other", `{{ statusEmoji "weird" }}`, "❔"},
		{"status empty", `{{ statusEmoji "" }}`, "❔"},
		{"sev critical", `{{ severityEmoji "critical" }}`, "🔴"},
		{"sev fatal", `{{ severityEmoji "FATAL" }}`, "🔴"},
		{"sev emergency", `{{ severityEmoji "emergency" }}`, "🔴"},
		{"sev page", `{{ severityEmoji "page" }}`, "🔴"},
		{"sev error", `{{ severityEmoji "error" }}`, "🟠"},
		{"sev major", `{{ severityEmoji "major" }}`, "🟠"},
		{"sev high", `{{ severityEmoji "high" }}`, "🟠"},
		{"sev warning", `{{ severityEmoji "warning" }}`, "🟡"},
		{"sev warn", `{{ severityEmoji "warn" }}`, "🟡"},
		{"sev medium", `{{ severityEmoji " Medium " }}`, "🟡"},
		{"sev info", `{{ severityEmoji "info" }}`, "🔵"},
		{"sev notice", `{{ severityEmoji "notice" }}`, "🔵"},
		{"sev low", `{{ severityEmoji "low" }}`, "🔵"},
		{"sev unknown", `{{ severityEmoji "zzz" }}`, "⚪"},
		{"sev empty", `{{ severityEmoji "" }}`, "⚪"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := renderText(t, on, domain.DialectPlain, labelGroup(), tt.tmpl)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			got, err = renderText(t, off, domain.DialectPlain, labelGroup(), tt.tmpl)
			require.NoError(t, err)
			assert.Empty(t, got, "render.emoji=false")
		})
	}
}

func TestHelpers_MarkupPerDialect(t *testing.T) {
	t.Parallel()
	e := testEngine()
	custom := func(s string) string { return strings.ReplaceAll(s, "x", "X") }
	tests := []struct {
		name string
		d    domain.Dialect
		tmpl string
		want string
	}{
		{"html bold", domain.DialectTelegramHTML, `{{ bold "a<b>&" }}`, "<b>a&lt;b&gt;&amp;</b>"},
		{"html italic", domain.DialectTelegramHTML, `{{ italic "i" }}`, "<i>i</i>"},
		{"html code", domain.DialectTelegramHTML, `{{ code "c" }}`, "<code>c</code>"},
		{"html pre", domain.DialectTelegramHTML, `{{ pre "p" }}`, "<pre>p</pre>"},
		{"html link", domain.DialectTelegramHTML, `{{ link "https://e.com/?a=1&b=2" "go \"x\"" }}`,
			`<a href="https://e.com/?a=1&amp;b=2">go &quot;x&quot;</a>`},
		{"html link empty text", domain.DialectTelegramHTML, `{{ link "https://e.com/x" "" }}`, `<a href="https://e.com/x">https://e.com/x</a>`},
		{"html bold empty", domain.DialectTelegramHTML, `[{{ bold "" }}]`, "[]"},
		{"mdv2 bold", domain.DialectTelegramMDV2, `{{ bold "a.b" }}`, `*a\.b*`},
		{"mdv2 italic", domain.DialectTelegramMDV2, `{{ italic "a_b" }}`, `_a\_b_`},
		{"mdv2 code", domain.DialectTelegramMDV2, "{{ code \"a.`b\\\\\" }}", "`a.\\`b\\\\`"},
		{"mdv2 pre", domain.DialectTelegramMDV2, `{{ pre "x.y" }}`, "```\nx.y\n```"},
		{"mdv2 link", domain.DialectTelegramMDV2, `{{ link "https://e.com/a_(b)" "t.x" }}`, `[t\.x](https://e.com/a_(b\))`},
		{"wa bold", domain.DialectWhatsApp, `{{ bold "x" }}`, "*x*"},
		{"wa bold escapes markers", domain.DialectWhatsApp, `{{ bold "a *b*" }}`, "*a \u200b*\u200bb\u200b*\u200b*"},
		{"wa italic", domain.DialectWhatsApp, `{{ italic "x" }}`, "_x_"},
		{"wa code", domain.DialectWhatsApp, `{{ code "x" }}`, "`x`"},
		{"wa pre", domain.DialectWhatsApp, `{{ pre "x" }}`, "```x```"},
		{"wa link", domain.DialectWhatsApp, `{{ link "https://e.com/a_b" "site" }}`, "site (https://e.com/a_b)"},
		{"wa link same text", domain.DialectWhatsApp, `{{ link "https://e.com" "https://e.com" }}`, "https://e.com"},
		{"wa link empty text", domain.DialectWhatsApp, `{{ link "https://e.com" "" }}`, "https://e.com"},
		{"plain bold", domain.DialectPlain, `{{ bold "a<b" }}`, "a<b"},
		{"plain italic", domain.DialectPlain, `{{ italic "x" }}`, "x"},
		{"plain code", domain.DialectPlain, `{{ code "x" }}`, "x"},
		{"plain pre", domain.DialectPlain, `{{ pre "x" }}`, "x"},
		{"plain link", domain.DialectPlain, `{{ link "http://e.com" "t" }}`, "t (http://e.com)"},
		{"custom bold uses provider escape", domain.DialectCustom, `{{ bold "xy" }}`, "Xy"},
		{"custom auto escape", domain.DialectCustom, `{{ "xy" }}`, "Xy"},
		{"link javascript scheme", domain.DialectTelegramHTML, `{{ link "javascript:alert(1)" "t<" }}`, "t&lt;"},
		{"link ftp scheme", domain.DialectPlain, `{{ link "ftp://e.com" "t" }}`, "t"},
		{"link no host", domain.DialectPlain, `{{ link "http://" "t" }}`, "t"},
		{"link whitespace", domain.DialectPlain, `{{ link "http://e.com/a b" "t" }}`, "t"},
		{"link relative", domain.DialectPlain, `{{ link "/x" "t" }}`, "t"},
		{"link invalid empty text", domain.DialectPlain, `[{{ link "x" "" }}]`, "[]"},
		{"raw passes markup", domain.DialectTelegramHTML, `{{ raw "<b>x</b>" }}`, "<b>x</b>"},
		{"literal text is the author's", domain.DialectTelegramHTML, `<b>lit</b> & {{ "<b>" }}`, "<b>lit</b> & &lt;b&gt;"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := testReq(labelGroup(), tt.tmpl)
			r.Dialect, r.MaxLen, r.Escape = tt.d, 0, custom
			res, err := e.Render(t.Context(), r)
			require.NoError(t, err)
			assert.Equal(t, tt.want, res.Text)
		})
	}
}

func TestOut_AutoEscaping(t *testing.T) {
	t.Parallel()
	e := testEngine()
	g := labelGroup()
	g.Title = `<script>alert("x") & more</script>`
	tests := []struct {
		name string
		d    domain.Dialect
		tmpl string
		want string
	}{
		{"html string", domain.DialectTelegramHTML, `{{ .Title }}`, `&lt;script&gt;alert(&quot;x&quot;) &amp; more&lt;/script&gt;`},
		{"html via helper", domain.DialectTelegramHTML, `{{ .Title | upper | oneline }}`, `&lt;SCRIPT&gt;ALERT(&quot;X&quot;) &amp; MORE&lt;/SCRIPT&gt;`},
		{"plain unchanged", domain.DialectPlain, `{{ .Title }}`, g.Title},
		{"int", domain.DialectTelegramHTML, `{{ .Counts.Total }}`, "3"},
		{"int mdv2 escaped number", domain.DialectTelegramMDV2, `{{ sub 0 5 }}`, `\-5`},
		{"bool", domain.DialectPlain, `{{ .Compact }} {{ not .Compact }}`, "false true"},
		{"float", domain.DialectPlain, `{{ 1.5 }}`, "1.5"},
		{"float mdv2", domain.DialectTelegramMDV2, `{{ 1.5 }}`, `1\.5`},
		{"int64", domain.DialectPlain, `{{ .OrgID }}`, "0"},
		{"markup passes through", domain.DialectTelegramHTML, `{{ bold .Title }}`, `<b>&lt;script&gt;alert(&quot;x&quot;) &amp; more&lt;/script&gt;</b>`},
		{"variable output escaped", domain.DialectTelegramHTML, `{{ $t := .Title }}{{ $t }}`, `&lt;script&gt;alert(&quot;x&quot;) &amp; more&lt;/script&gt;`},
		{"assignment prints nothing", domain.DialectPlain, `{{ $x := "a" }}{{ $x = "b" }}{{ $x }}`, "b"},
		{"with and range outputs escaped", domain.DialectTelegramHTML, `{{ with .CommonLabels.a }}<{{ . }}>{{ end }}{{ range split "," "<,&" }}{{ . }}{{ end }}`, "<1>&lt;&amp;"},
		{"wa label data", domain.DialectWhatsApp, `{{ "snake_case_name _x_ *y*" }}`, "snake_case_name \u200b_\u200bx\u200b_\u200b \u200b*\u200by\u200b*\u200b"},
		{"len prints int", domain.DialectPlain, `{{ len .Alerts }}`, "3"},
		{"missing map key is empty", domain.DialectPlain, `[{{ .CommonLabels.nope }}]`, "[]"},
		{"comparison", domain.DialectPlain, `{{ if eq .Source "alertmanager" }}am{{ else }}other{{ end }}`, "am"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := renderText(t, e, tt.d, g, tt.tmpl)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestOut_RefusesStructuredValues(t *testing.T) {
	t.Parallel()
	e := testEngine()
	for name, tmpl := range map[string]string{
		"map":          `{{ .CommonLabels }}`,
		"slice":        `{{ .Alerts }}`,
		"struct":       `{{ .Counts }}`,
		"alert struct": `{{ range .Alerts }}{{ . }}{{ end }}`,
		"root":         `{{ . }}`,
		"keys slice":   `{{ keys .CommonLabels }}`,
		"sorted":       `{{ sorted .CommonLabels }}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := renderText(t, e, domain.DialectPlain, labelGroup(), tmpl)
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrExec)
		})
	}
}

func TestHelpers_ErrorsAreExecErrors(t *testing.T) {
	t.Parallel()
	e := testEngine()
	for name, tmpl := range map[string]string{
		"limit non-slice":      `{{ limit 1 "abc" }}`,
		"limit wrong n":        `{{ limit "x" .Alerts }}`,
		"add wrong type":       `{{ add "a" 1 }}`,
		"plural wrong type":    `{{ plural "a" "x" "y" }}`,
		"truncate wrong type":  `{{ truncate "a" "y" }}`,
		"markup into string":   `{{ upper (bold "x") }}`,
		"missing field typo":   `{{ .Statuss }}`,
		"missing alert field":  `{{ range .Alerts }}{{ .Nme }}{{ end }}`,
		"index out of range":   `{{ index .Alerts 99 }}`,
		"nil deref":            `{{ .Nope.Deeper }}`,
		"bool as string param": `{{ upper true }}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := renderText(t, e, domain.DialectPlain, labelGroup(), tmpl)
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrExec)
		})
	}
}

func TestHelpers_GrowthIsCapped(t *testing.T) {
	t.Parallel()
	e := testEngine(func(o *Options) { o.MaxSteps = 100000 })
	g := labelGroup()
	g.Title = strings.Repeat("a", 60<<10)
	for name, tmpl := range map[string]string{
		"printf doubling": `{{ $x := "aaaaaaaa" }}{{ range $i := 64 }}{{ $x = printf "%s%s" $x $x }}{{ end }}`,
		"print doubling":  `{{ $x := "aaaaaaaa" }}{{ range $i := 64 }}{{ $x = print $x $x }}{{ end }}`,
		"js doubling":     `{{ $x := "<<<<<<<<" }}{{ range $i := 64 }}{{ $x = js $x }}{{ end }}`,
		"replace growth":  `{{ replace "a" "` + strings.Repeat("b", 4000) + `" .Title | len }}`,
		"replace empty":   `{{ replace "" "` + strings.Repeat("b", 4000) + `" .Title | len }}`,
		"optional growth": `{{ $x := "aaaaaaaa" }}{{ range $i := 64 }}{{ $x = optional $x $x $x }}{{ end }}`,
		"join sep growth": `{{ $x := "aaaaaaaa" }}{{ range $i := 64 }}{{ $x = join $x (split "," "a,b,c") }}{{ end }}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := renderText(t, e, domain.DialectPlain, g, tmpl)
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrExec)
		})
	}
}

func TestHelpers_SplitJoinLimits(t *testing.T) {
	t.Parallel()
	e := testEngine()
	items := strings.Repeat("x,", 1500)
	got, err := renderText(t, e, domain.DialectPlain, labelGroup(), `{{ len (split "," "`+items+`") }}`)
	require.NoError(t, err)
	assert.Equal(t, "1000", got)

	got, err = renderText(t, e, domain.DialectPlain, labelGroup(), `{{ len (join "" (split "," "`+items+`")) }}`)
	require.NoError(t, err)
	assert.Equal(t, "1000", got)
}

func TestToInt64(t *testing.T) {
	t.Parallel()
	for in, want := range map[any]int64{int(3): 3, int8(-3): -3, int64(9): 9, uint(4): 4, uint8(5): 5, float32(2.9): 2, 7.9: 7, -7.9: -7} {
		got, err := toInt64(in)
		require.NoError(t, err, "%v", in)
		assert.Equal(t, want, got)
	}
	for _, bad := range []any{"1", nil, true, []int{1}, uint64(1 << 63), 1e30} {
		_, err := toInt64(bad)
		assert.Error(t, err, "%v", bad)
	}
}
