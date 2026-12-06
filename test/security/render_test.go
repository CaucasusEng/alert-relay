package security

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/render"
)

// Template sandbox and per-dialect output escaping. Everything
// here drives the real render.Engine with hostile templates and hostile alert
// data. A passing test documents a property that holds (a "fine" item of the
// review), a test named Finding* proves a reported finding.

func group(n int, labels map[string]string) domain.AlertGroup {
	g := domain.AlertGroup{Source: domain.SourceAlertmanager, Status: "firing", Receiver: "r"}
	for i := range n {
		l := map[string]string{"alertname": fmt.Sprintf("A%d", i)}
		maps.Copy(l, labels)
		g.Alerts = append(g.Alerts, domain.Alert{
			Status: "firing", Labels: l, Annotations: map[string]string{}, StartsAt: time.Unix(1700000000, 0),
		})
	}
	return g
}

func renderWith(t *testing.T, e render.Engine, tmpl string, d domain.Dialect, g domain.AlertGroup) (render.Result, error) {
	t.Helper()
	return e.Render(t.Context(), render.Request{
		Template: tmpl, Group: g, Dialect: d, MaxLen: 4000,
		Endpoint: render.EndpointInfo{ID: "ep", Name: "ep"},
		Now:      time.Unix(1700000100, 0),
	})
}

func TestSandboxRejectsForbiddenConstructs(t *testing.T) {
	e := render.NewEngine(render.Options{})
	cases := map[string]string{
		"call":            `{{ call .Alerts }}`,
		"template":        `{{ template "x" . }}`,
		"define":          `{{ define "x" }}a{{ end }}{{ template "x" }}`,
		"block":           `{{ block "x" . }}a{{ end }}`,
		"reserved _out":   `{{ _out "x" }}`,
		"reserved _tick":  `{{ _tick }}`,
		"range depth 4":   `{{ range .Alerts }}{{ range .Alerts }}{{ range .Alerts }}{{ range .Alerts }}x{{ end }}{{ end }}{{ end }}{{ end }}`,
		"unknown func os": `{{ exec "id" }}`,
		"unknown func rd": `{{ readFile "/etc/passwd" }}`,
		"too many nodes":  strings.Repeat(`{{ "a" }}`, 2100),
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := renderWith(t, e, src, domain.DialectTelegramHTML, group(1, nil))
			require.Error(t, err, "template must not render")
			var te *render.TemplateError
			require.True(t, errors.As(err, &te), "got %T: %v", err, err)
		})
	}
}

func TestSandboxDataHasNoMethodsOrSecrets(t *testing.T) {
	e := render.NewEngine(render.Options{})
	g := group(1, map[string]string{"x": "y"})
	// Method calls and unexported/unknown fields on data must fail, never reach Go code.
	for _, src := range []string{
		`{{ .Alerts.Len }}`,
		`{{ .Endpoint.Name.Foo }}`,
		`{{ (index .Alerts 0).Labels.Delete "x" }}`,
		`{{ .Nope.Deeper }}`,
		`{{ .Alerts }}`,                // a slice is not printable by the escaper
		`{{ index .Alerts 0 }}`,        // nor is a struct
		`{{ .GroupLabels }}`,           // nor a map
		`{{ printf "%T" . }}`,          // type names are fine, but check no panic
		`{{ printf "%[1]*[2]d" 5 1 }}`, // indexed/star verbs rejected
		`{{ printf "%9999s" "x" }}`,    // width cap
		`{{ printf "%.9999f" 1.5 }}`,   // precision cap
		`{{ printf "%x" "secret" }}`,   // verb not allowed
	} {
		_, err := renderWith(t, e, src, domain.DialectTelegramHTML, g)
		assert.Error(t, err, src)
	}
}

func TestSandboxResourceBounds(t *testing.T) {
	e := render.NewEngine(render.Options{})
	g := group(200, nil)

	t.Run("cpu loop is stopped by the step budget or deadline", func(t *testing.T) {
		src := `{{ range $.Alerts }}{{ range $.Alerts }}{{ range $.Alerts }}{{ if $.Status }}{{ end }}{{ end }}{{ end }}{{ end }}x`
		start := time.Now()
		_, err := renderWith(t, e, src, domain.DialectTelegramHTML, g)
		require.Error(t, err)
		assert.ErrorIs(t, err, render.ErrTimeout)
		assert.Less(t, time.Since(start), 2*time.Second)
	})
	t.Run("string doubling is capped", func(t *testing.T) {
		src := `{{ $x := "aaaaaaaaaaaaaaaa" }}{{ range $.Alerts }}{{ $x = printf "%s%s" $x $x }}{{ end }}{{ $x }}`
		start := time.Now()
		_, err := renderWith(t, e, src, domain.DialectTelegramHTML, g)
		require.Error(t, err)
		assert.Less(t, time.Since(start), 2*time.Second)
	})
	t.Run("output is capped", func(t *testing.T) {
		src := `{{ range $.Alerts }}{{ printf "%999s" "x" }}{{ end }}`
		// The fitter drops alerts until the text fits MaxLen, so this succeeds
		// with a bounded message (no unbounded output either way).
		res, err := renderWith(t, e, src, domain.DialectTelegramHTML, g)
		if err == nil {
			assert.LessOrEqual(t, len(res.Text), 65536)
			assert.LessOrEqual(t, res.VisibleLen, 4000)
		} else {
			assert.ErrorIs(t, err, render.ErrOutputTooLarge)
		}
	})
	t.Run("template source size is capped", func(t *testing.T) {
		_, err := renderWith(t, e, strings.Repeat("a", 17000), domain.DialectTelegramHTML, g)
		require.Error(t, err)
	})
	t.Run("zone names cannot traverse the file system", func(t *testing.T) {
		for _, z := range []string{"../../etc/passwd", "/etc/passwd", `\windows\system32`, "A/../../B", "Local"} {
			src := fmt.Sprintf(`{{ dateIn %q "2006" "2020-01-01T00:00:00Z" }}ok`, z)
			res, err := renderWith(t, e, src, domain.DialectTelegramHTML, g)
			require.NoError(t, err, z)
			assert.Equal(t, "ok", res.Text, z)
		}
	})
}

func TestHTMLDialectEscapesAlertData(t *testing.T) {
	e := render.NewEngine(render.Options{})
	evil := `</b><a href="javascript:alert(1)">x</a><script>alert(1)</script>&amp;`
	g := group(1, map[string]string{"x": evil})
	res, err := renderWith(t, e, `{{ range .Alerts }}{{ index .Labels "x" }} {{ bold (index .Labels "x") }}{{ code (index .Labels "x") }}{{ end }}`,
		domain.DialectTelegramHTML, g)
	require.NoError(t, err)
	assert.NotContains(t, res.Text, "<script")
	assert.NotContains(t, res.Text, `<a href`)
	assert.NotContains(t, res.Text, "</b><a")
	assert.Contains(t, res.Text, "&lt;script&gt;")
	assert.Contains(t, res.Text, "&amp;amp;", "a literal entity in the data is escaped, not interpreted")
	// Only the tags our own helpers emit may appear.
	tags := regexp.MustCompile(`</?[a-zA-Z][^>]*>`).FindAllString(res.Text, -1)
	for _, tg := range tags {
		assert.Contains(t, []string{"<b>", "</b>", "<code>", "</code>"}, tg)
	}
}

func TestLinkHelperRejectsDangerousSchemes(t *testing.T) {
	e := render.NewEngine(render.Options{})
	for _, u := range []string{
		"javascript:alert(1)", "JaVaScRiPt:alert(1)", "data:text/html,<script>1</script>", "tg://resolve?domain=x",
		"file:///etc/passwd", "//evil.example/x", "http://", "https://a b/c", "https://a/\x00",
		"vbscript:x", " https://a.b/", "https://a.b/\nHost: x",
	} {
		g := group(1, map[string]string{"u": u})
		for _, d := range []domain.Dialect{domain.DialectTelegramHTML, domain.DialectTelegramMDV2, domain.DialectWhatsApp} {
			res, err := renderWith(t, e, `{{ range .Alerts }}{{ link (index .Labels "u") "click" }}{{ end }}`, d, g)
			require.NoError(t, err)
			assert.NotContains(t, res.Text, "href", "%q in %s", u, d)
			assert.NotContains(t, strings.ToLower(res.Text), "javascript:", "%q in %s", u, d)
			assert.NotContains(t, res.Text, "](", "%q in %s", u, d)
		}
	}
}

func TestHTMLLinkAttributeBreakout(t *testing.T) {
	e := render.NewEngine(render.Options{})
	u := `https://ok.example/"onmouseover="alert(1)`
	g := group(1, map[string]string{"u": u})
	res, err := renderWith(t, e, `{{ range .Alerts }}{{ link (index .Labels "u") "t" }}{{ end }}`, domain.DialectTelegramHTML, g)
	require.NoError(t, err)
	assert.Contains(t, res.Text, `href="https://ok.example/&quot;onmouseover=&quot;alert(1)"`)
	assert.NotContains(t, res.Text, `" onmouseover`)
}

func TestMarkdownV2EscapesEverySpecialCharacter(t *testing.T) {
	e := render.NewEngine(render.Options{})
	const special = "_*[]()~`>#+-=|{}.!\\"
	g := group(1, map[string]string{"x": special + "[click](https://evil.example)*b*_i_||s||`c`"})
	res, err := renderWith(t, e, `{{ range .Alerts }}{{ index .Labels "x" }}{{ end }}`, domain.DialectTelegramMDV2, g)
	require.NoError(t, err)
	// Remove every escaped pair; whatever special character is left is an injection.
	rest := regexp.MustCompile(`\\.`).ReplaceAllString(res.Text, "")
	assert.False(t, strings.ContainsAny(rest, special), "unescaped markdown in %q (left over %q)", res.Text, rest)

	// code() / link() use different escape sets; try to break out of each.
	g = group(1, map[string]string{"x": "a`b\\c", "u": "https://a.example/x)y](https://evil.example)"})
	res, err = renderWith(t, e, `{{ range .Alerts }}{{ code (index .Labels "x") }} {{ link (index .Labels "u") "t" }}{{ end }}`, domain.DialectTelegramMDV2, g)
	require.NoError(t, err)
	assert.Contains(t, res.Text, "`a\\`b\\\\c`")
	assert.Contains(t, res.Text, `(https://a.example/x\)y](https://evil.example\))`, "a ) in the URL must be escaped")
}

// TestWhatsAppEscaperOutputIsPinned pins the fix: every formatting marker
// that can act as one (not inside a word, not in a URL) has U+200B on BOTH
// sides, so a client cannot see "*" next to the text on either side. Whether a
// real WhatsApp client still renders it cannot be verified without one.
func TestWhatsAppEscaperOutputIsPinned(t *testing.T) {
	e := render0(t)
	g := group(1, map[string]string{"x": "*bold* _it_ ~s~ `c` snake_case_name a*b*c"})
	res, err := renderWith(t, e, `{{ range .Alerts }}{{ index .Labels "x" }}{{ end }}`, domain.DialectWhatsApp, g)
	require.NoError(t, err)
	t.Logf("whatsapp output: %q", res.Text)
	assert.Contains(t, res.Text, "snake_case_name", "intra-word markers are left alone")
	zw := string(rune(0x200b))
	for m, word := range map[string]string{"*": "bold", "_": "it", "~": "s", "`": "c"} {
		assert.Contains(t, res.Text, zw+m+zw+word, "marker "+m+" is wrapped in U+200B")
	}
	assert.Contains(t, res.Text, zw+"*"+zw+"bold"+zw+"*"+zw, "bold markers neutralised on both sides")
	assert.Contains(t, res.Text, "a*b*c", "intra-word markers are left alone")
}

func render0(t *testing.T) render.Engine { return render.NewEngine(render.Options{}) }
