package render

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/render/defaults"
)

func defaultTelegram() string { return defaults.Get("telegram", "alertmanager") }

func warningCodes(r Result) []string {
	var out []string
	for _, w := range r.Warnings {
		out = append(out, w.Code)
	}
	return out
}

func TestFit_LargeGroupSummarisedToBudget(t *testing.T) {
	t.Parallel()
	e := testEngine()
	g := bigGroup(500)
	res, err := e.Render(t.Context(), testReq(g, defaultTelegram()))
	require.NoError(t, err)

	assert.LessOrEqual(t, res.VisibleLen, 4000)
	assert.Equal(t, FormatterFor(domain.DialectTelegramHTML, nil).VisibleLen(res.Text), res.VisibleLen)
	assert.False(t, res.Truncated)
	assert.False(t, res.Fallback)
	assert.GreaterOrEqual(t, res.Shown, 3)
	assert.Equal(t, 500-res.Shown, res.Hidden)
	assert.Contains(t, res.Text, fmt.Sprintf("… and %d more alerts", res.Hidden))
	assert.True(t, markupBalanced(res.Text))
	assert.Contains(t, warningCodes(res), "summarized")
	assert.NotContains(t, warningCodes(res), "truncated")
	// the most severe alerts are the ones shown
	assert.NotContains(t, res.Text, "info")
}

func TestFit_BinarySearchFindsTheLargestK(t *testing.T) {
	t.Parallel()
	e := testEngine()
	g := bigGroup(300)
	tmpl := `{{ range .Alerts }}{{ .Index }}:{{ .Labels.instance }} {{ .Annotations.description }}
{{ end }}`
	res, err := e.Render(t.Context(), testReq(g, tmpl))
	require.NoError(t, err)
	// One more alert would not have fit.
	r2 := testReq(g, tmpl)
	r2.MaxLen = 0
	full, err := e.Render(t.Context(), r2)
	require.NoError(t, err)
	assert.Equal(t, 200, full.Shown, "at most 200 alerts per pass")
	assert.Equal(t, 100, full.Hidden)
	assert.LessOrEqual(t, res.VisibleLen, 4000)
	next := testReq(g, tmpl)
	next.MaxLen = 0
	next.Group.Alerts = next.Group.Alerts[:res.Shown+1]
	nextRes, err := e.Render(t.Context(), next)
	require.NoError(t, err)
	assert.Greater(t, nextRes.VisibleLen+24, 4000, "k+1 alerts (plus a footer) overflow")
}

func TestFit_EverythingFits(t *testing.T) {
	t.Parallel()
	e := testEngine()
	res, err := e.Render(t.Context(), testReq(loadAM(t, "grouped"), defaultTelegram()))
	require.NoError(t, err)
	assert.Equal(t, 3, res.Shown)
	assert.Equal(t, 0, res.Hidden)
	assert.False(t, res.Truncated)
	assert.NotContains(t, warningCodes(res), "summarized")
	assert.NotContains(t, res.Text, "more alert")
	assert.Equal(t, domain.DialectTelegramHTML, res.Dialect)
	assert.GreaterOrEqual(t, int64(res.Duration), int64(0))
}

func TestFit_UnlimitedBudget(t *testing.T) {
	t.Parallel()
	e := testEngine()
	r := testReq(bigGroup(30), defaultTelegram())
	r.MaxLen = 0
	res, err := e.Render(t.Context(), r)
	require.NoError(t, err)
	assert.Equal(t, 30, res.Shown)
	assert.Greater(t, res.VisibleLen, 4000)
}

func TestFit_SenderTruncationShowsInMore(t *testing.T) {
	t.Parallel()
	e := testEngine()
	res, err := e.Render(t.Context(), testReq(loadAM(t, "truncated"), defaultTelegram()))
	require.NoError(t, err)
	assert.Equal(t, 2, res.Shown)
	assert.Equal(t, 0, res.Hidden, "sender-dropped alerts are not engine-hidden")
	assert.Contains(t, res.Text, "<i>… and 3 more alerts</i>")
}

func TestFit_CompactPassShowsMoreAlerts(t *testing.T) {
	t.Parallel()
	e := testEngine()
	// Full pass: ~600 units per alert, compact: ~12 units per alert.
	tmpl := `{{ .Title }}{{ range .Alerts }}
{{ .Name }}{{ if not $.Compact }} {{ printf "%600s" "x" }}{{ end }}{{ end }}{{ if .More }}
more {{ .More }}{{ end }}`
	g := bigGroup(150)
	g.GroupLabels = map[string]string{"a": "b"}
	r := testReq(g, tmpl)
	r.MaxLen = 1000
	res, err := e.Render(t.Context(), r)
	require.NoError(t, err)
	assert.LessOrEqual(t, res.VisibleLen, 1000)
	assert.Greater(t, res.Shown, 3, "full pass would show one alert, compact shows many")
	assert.NotContains(t, res.Text, "xxxx", "compact output has no padding")
	assert.Contains(t, res.Text, fmt.Sprintf("more %d", res.Hidden))
}

func TestFit_FullPassPreferredWhenItShowsEnough(t *testing.T) {
	t.Parallel()
	e := testEngine()
	tmpl := `{{ range .Alerts }}{{ .Name }}{{ if not $.Compact }}+{{ printf "%100s" "" }}{{ end }}
{{ end }}{{ if .More }}more {{ .More }}{{ end }}`
	r := testReq(bigGroup(10), tmpl)
	r.MaxLen = 400 // full: 3 alerts fit (3*~112), compact would show all
	res, err := e.Render(t.Context(), r)
	require.NoError(t, err)
	assert.Equal(t, 3, res.Shown)
	assert.Contains(t, res.Text, "+")
}

func TestFit_HardTruncateWhenOneAlertIsTooBig(t *testing.T) {
	t.Parallel()
	e := testEngine()
	g := bigGroup(5)
	for i := range g.Alerts {
		g.Alerts[i].Labels["big"] = strings.Repeat("<&>", 3000)
	}
	r := testReq(g, `<b>{{ .Title }}</b>{{ range .Alerts }}
{{ .Labels.big }}{{ end }}`)
	res, err := e.Render(t.Context(), r)
	require.NoError(t, err)
	assert.True(t, res.Truncated)
	assert.LessOrEqual(t, res.VisibleLen, 4000)
	assert.Equal(t, 1, res.Shown)
	assert.Equal(t, 4, res.Hidden)
	assert.True(t, markupBalanced(res.Text))
	assert.True(t, noDanglingAmp(res.Text))
	assert.Contains(t, res.Text, "…")
	assert.Contains(t, warningCodes(res), "truncated")
	assert.Contains(t, res.Text, "… and 4 more alerts", "the footer survives hard truncation")
	assert.True(t, strings.HasPrefix(res.Text, "<b>"))
}

func TestFit_HardTruncateWithOnlyAHugeHeader(t *testing.T) {
	t.Parallel()
	e := testEngine()
	g := bigGroup(2)
	g.Title = strings.Repeat("T", 9000)
	res, err := e.Render(t.Context(), testReq(g, `{{ .Title }}{{ range .Alerts }}{{ .Name }}{{ end }}`))
	require.NoError(t, err)
	assert.True(t, res.Truncated)
	assert.Equal(t, 1, res.Shown, "the hard-truncated pass renders one alert")
	assert.LessOrEqual(t, res.VisibleLen, 4000)
}

func TestFit_FooterAppendedWhenTemplateIgnoresMore(t *testing.T) {
	t.Parallel()
	e := testEngine()
	tmpl := `{{ range .Alerts }}{{ .Name }}{{ printf "%900s" "" }}
{{ end }}`
	res, err := e.Render(t.Context(), testReq(bigGroup(10), tmpl))
	require.NoError(t, err)
	assert.LessOrEqual(t, res.VisibleLen, 4000, "the footer length is reserved")
	assert.Equal(t, 4, res.Shown)
	assert.True(t, strings.HasSuffix(res.Text, "\n\n… and 6 more alerts"), res.Text[len(res.Text)-40:])
	ws, err := e.Validate(tmpl)
	require.NoError(t, err)
	assert.Contains(t, codes(ws), "no_more_ref")
}

func TestFit_FooterSingular(t *testing.T) {
	t.Parallel()
	e := testEngine()
	r := testReq(bigGroup(3), `{{ range .Alerts }}{{ .Name }}{{ printf "%999s%850s" "" "" }}{{ end }}`)
	res, err := e.Render(t.Context(), r)
	require.NoError(t, err)
	assert.Equal(t, 2, res.Shown)
	assert.True(t, strings.HasSuffix(res.Text, "… and 1 more alert"))
}

func TestFit_FooterIsEscapedForTheDialect(t *testing.T) {
	t.Parallel()
	e := testEngine()
	r := testReq(bigGroup(10), `{{ range .Alerts }}{{ .Name }}{{ printf "%900s" "" }}
{{ end }}`)
	r.Dialect = domain.DialectTelegramMDV2
	res, err := e.Render(t.Context(), r)
	require.NoError(t, err)
	assert.LessOrEqual(t, res.VisibleLen, 4000)
	assert.NotEmpty(t, res.Text)
}

func TestFit_TemplatePrintingMoreGetsNoFooter(t *testing.T) {
	t.Parallel()
	e := testEngine()
	for name, tmpl := range map[string]string{
		"More":      `{{ range .Alerts }}{{ .Name }}{{ printf "%900s" "" }}{{ end }}[{{ .More }}]`,
		"Hidden":    `{{ range .Alerts }}{{ .Name }}{{ printf "%900s" "" }}{{ end }}[{{ .Hidden }}]`,
		"Truncated": `{{ range .Alerts }}{{ .Name }}{{ printf "%900s" "" }}{{ end }}[{{ .Truncated }}]`,
		"via $":     `{{ range .Alerts }}{{ .Name }}{{ printf "%900s" "" }}{{ if $.More }}{{ end }}{{ end }}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res, err := e.Render(t.Context(), testReq(bigGroup(10), tmpl))
			require.NoError(t, err)
			assert.NotContains(t, res.Text, "more alert")
			assert.Positive(t, res.Hidden)
		})
	}
}

func TestFit_EmptyGroup(t *testing.T) {
	t.Parallel()
	e := testEngine()
	res, err := e.Render(t.Context(), testReq(domain.AlertGroup{Source: domain.SourceAlertmanager}, defaultTelegram()))
	require.NoError(t, err)
	assert.Equal(t, 0, res.Shown)
	assert.Contains(t, res.Text, "[FIRING:0]")
}

func TestFit_Deterministic(t *testing.T) {
	t.Parallel()
	e := testEngine()
	r := testReq(bigGroup(120), defaultTelegram())
	first, err := e.Render(t.Context(), r)
	require.NoError(t, err)
	for range 5 {
		again, err := e.Render(t.Context(), r)
		require.NoError(t, err)
		assert.Equal(t, first.Text, again.Text)
	}
}

func TestFit_WhatsAppAndPlain(t *testing.T) {
	t.Parallel()
	e := testEngine()
	for _, d := range []domain.Dialect{domain.DialectWhatsApp, domain.DialectPlain, domain.DialectCustom} {
		r := testReq(bigGroup(300), defaults.Get("whatsapp", "alertmanager"))
		r.Dialect, r.MaxLen = d, 4096
		res, err := e.Render(t.Context(), r)
		require.NoError(t, err, d)
		assert.LessOrEqual(t, res.VisibleLen, 4096, d)
		assert.Positive(t, res.Hidden, d)
	}
}

func TestFit_AlertsOverTwoHundredAreHidden(t *testing.T) {
	t.Parallel()
	e := testEngine()
	r := testReq(bigGroup(250), `{{ len .Alerts }}/{{ .Hidden }}/{{ .Counts.Total }}`)
	r.MaxLen = 0
	res, err := e.Render(t.Context(), r)
	require.NoError(t, err)
	assert.Equal(t, "200/50/250", res.Text)
}

func codes(ws []Warning) []string {
	var out []string
	for _, w := range ws {
		out = append(out, w.Code)
	}
	return out
}
