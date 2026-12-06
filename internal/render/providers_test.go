package render

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/render/defaults"
)

// grafanaGroup builds n firing Grafana alerts with every optional section
// populated; verbose alerts make the full pass expensive.
func grafanaGroup(n int, verbose bool) domain.AlertGroup {
	g := domain.AlertGroup{
		Source: domain.SourceGrafana, Format: "grafana-unified", Receiver: "grafana", Status: domain.StatusFiring,
		GroupLabels: map[string]string{"alertname": "HighCPU"}, Title: "[FIRING:" + fmt.Sprint(n) + "] HighCPU",
	}
	desc := "CPU usage has stayed above the threshold. "
	folder := "Infra"
	if verbose {
		desc = strings.Repeat(desc, 12)
		folder = strings.Repeat("Infra-", 90)
	}
	start := fixedNow.Add(-5 * time.Minute)
	for i := range n {
		g.Alerts = append(g.Alerts, domain.Alert{
			Status: domain.StatusFiring,
			Labels: map[string]string{
				"alertname": "HighCPU", "severity": []string{"critical", "warning", "info"}[i%3],
				"grafana_folder": folder, "instance": fmt.Sprintf("web-%03d", i),
			},
			Annotations:  map[string]string{"summary": strings.Repeat("CPU above 90% ", 25), "description": desc},
			StartsAt:     start,
			GeneratorURL: "https://grafana.example.com/alerting/grafana/uid/view?orgId=1",
			SilenceURL:   "https://grafana.example.com/alerting/silence/new?alertmanager=grafana&matcher=alertname%3DHighCPU&orgId=1",
			DashboardURL: "https://grafana.example.com/d/dash1?orgId=1",
			PanelURL:     "https://grafana.example.com/d/dash1?orgId=1&viewPanel=2",
			ValueString:  strings.Repeat("[ var='B' labels={instance=web} value=94.2 ] ", 10),
		})
	}
	return g
}

func TestProviders_SummarisedLargeGroupsFit(t *testing.T) {
	t.Parallel()
	e := testEngine()
	groups := map[string]domain.AlertGroup{"alertmanager": bigGroup(500), "grafana": grafanaGroup(500, false)}
	for _, p := range goldenProviders {
		for source, g := range groups {
			t.Run(p.name+"/"+source, func(t *testing.T) {
				t.Parallel()
				r := testReq(g, defaults.Get(p.name, source))
				r.Dialect, r.MaxLen = p.dialect, p.maxLen
				res, err := e.Render(t.Context(), r)
				require.NoError(t, err)
				assert.False(t, res.Fallback)
				assert.False(t, res.Truncated)
				assert.LessOrEqual(t, res.VisibleLen, p.maxLen)
				assert.Positive(t, res.Shown)
				assert.Equal(t, 500-res.Shown, res.Hidden)
				assert.Contains(t, res.Text, fmt.Sprintf("… and %d more alerts", res.Hidden))
				assert.Contains(t, codes(res.Warnings), "summarized")
				// the template printed .More itself: exactly one footer
				assert.Equal(t, 1, strings.Count(res.Text, "more alerts"))
				// most severe first
				assert.Contains(t, res.Text, "critical")
			})
		}
	}
}

// TestProviders_CompactPassWinsWhenFullShowsTooFew uses alerts so verbose that
// the full pass shows fewer than three, so the compact pass (no descriptions,
// no links) must be chosen and show more alerts.
func TestProviders_CompactPassWinsWhenFullShowsTooFew(t *testing.T) {
	t.Parallel()
	e := testEngine()
	long := func(source string) domain.AlertGroup {
		if source == "grafana" {
			return grafanaGroup(60, true)
		}
		g := bigGroup(60)
		for i := range g.Alerts {
			g.Alerts[i].Annotations["description"] = strings.Repeat("The latency stayed above the threshold. ", 20)
			g.Alerts[i].Annotations["summary"] = strings.Repeat("p95 latency above 500ms ", 20)
			g.Alerts[i].Labels["instance"] = strings.Repeat("api-host-", 60)
		}
		return g
	}
	for _, p := range goldenProviders {
		for _, source := range []string{"alertmanager", "grafana"} {
			t.Run(p.name+"/"+source, func(t *testing.T) {
				t.Parallel()
				g := long(source)
				r := testReq(g, defaults.Get(p.name, source))
				r.Dialect, r.MaxLen = p.dialect, p.maxLen

				// What the full pass alone would show.
				ent, err := e.compile(r.Template)
				require.NoError(t, err)
				require.True(t, ent.refsCompact)
				full := newFitter(t, e, r, ent)
				kFull, _, err := full.largestFit(0, 59, false)
				require.NoError(t, err)
				require.Less(t, kFull, 3, "test data must be too verbose for the full pass")

				res, err := e.Render(t.Context(), r)
				require.NoError(t, err)
				assert.LessOrEqual(t, res.VisibleLen, p.maxLen)
				assert.Greater(t, res.Shown, kFull, "compact shows more alerts")
				assert.False(t, res.Truncated)
				assert.NotContains(t, res.Text, "threshold", "compact drops descriptions")
				assert.NotContains(t, res.Text, "viewPanel", "compact drops links")
				assert.Contains(t, res.Text, "more alerts")
			})
		}
	}
}

// newFitter builds a fitter the way renderSrc does, for white-box checks.
func newFitter(t *testing.T, e *engine, r Request, ent *entry) *fitter {
	t.Helper()
	ctx := t.Context()
	loc := e.opts.Location
	st := &execState{e: e, ctx: ctx, d: dialectFor(r.Dialect, r.Escape), loc: loc, now: fixedNow, emoji: true, maxSteps: e.opts.MaxSteps}
	tmpl, err := ent.bind(st)
	require.NoError(t, err)
	return &fitter{e: e, ctx: ctx, ent: ent, st: st, tmpl: tmpl, prep: prepare(r, fixedNow, loc), limit: r.MaxLen, memo: map[passKey]passResult{}}
}

func TestProviders_FullPassKeptWhenItShowsEnough(t *testing.T) {
	t.Parallel()
	e := testEngine()
	// 12 modest alerts: the full pass fits fewer than all, but at least three,
	// so details are kept.
	g := grafanaGroup(12, false)
	r := testReq(g, defaults.Get("telegram", "grafana"))
	res, err := e.Render(t.Context(), r)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, res.Shown, 3)
	assert.Contains(t, res.Text, "viewPanel", "full detail retained")
}

func TestFooter_NoMoreRefIsDialectEscaped(t *testing.T) {
	t.Parallel()
	e := testEngine()
	tmpl := `{{ range .Alerts }}{{ .Name }}{{ printf "%900s" "" }}
{{ end }}`
	tests := []struct {
		d      domain.Dialect
		escape func(string) string
		want   string
	}{
		{domain.DialectTelegramHTML, nil, "\n\n… and 6 more alerts"},
		{domain.DialectWhatsApp, nil, "\n\n… and 6 more alerts"},
		{domain.DialectPlain, nil, "\n\n… and 6 more alerts"},
		{domain.DialectTelegramMDV2, nil, "\n\n… and 6 more alerts"},
		{domain.DialectCustom, strings.ToUpper, "\n\n… AND 6 MORE ALERTS"},
	}
	for _, tt := range tests {
		t.Run(string(tt.d), func(t *testing.T) {
			t.Parallel()
			r := testReq(bigGroup(10), tmpl)
			r.Dialect, r.Escape = tt.d, tt.escape
			res, err := e.Render(t.Context(), r)
			require.NoError(t, err)
			assert.True(t, strings.HasSuffix(res.Text, tt.want), res.Text[max(0, len(res.Text)-40):])
			assert.LessOrEqual(t, res.VisibleLen, 4000, "the footer is reserved before fitting")
			assert.Equal(t, 6, res.Hidden)
		})
	}
	// A template that prints .More itself gets no extra footer; Validate warns
	// about the other kind.
	ws, err := e.Validate(tmpl)
	require.NoError(t, err)
	assert.Contains(t, codes(ws), "no_more_ref")
	for _, src := range []string{defaults.Get("telegram", "grafana"), defaults.Get("whatsapp", "grafana")} {
		ws, err := e.Validate(src)
		require.NoError(t, err)
		assert.NotContains(t, codes(ws), "no_more_ref")
	}
}

func TestFooter_SenderTruncationOnlyStillCountsAsMore(t *testing.T) {
	t.Parallel()
	g := loadFixture(t, "grafana", "truncated")
	r := testReq(g, `{{ range .Alerts }}{{ .Name }}
{{ end }}`)
	res, err := testEngine().Render(t.Context(), r)
	require.NoError(t, err)
	assert.Equal(t, 0, res.Hidden)
	assert.True(t, strings.HasSuffix(res.Text, "… and 3 more alerts"), res.Text)
}

// TestValidate_RejectsFieldTypes checks every field of the template data model:
// the exact name is accepted, a misspelling is rejected at Validate time.
func TestValidate_RejectsFieldTypos(t *testing.T) {
	t.Parallel()
	e := testEngine()
	scalar := func(k reflect.Kind) bool {
		switch k {
		case reflect.String, reflect.Bool, reflect.Int, reflect.Int64:
			return true
		}
		return false
	}
	check := func(t *testing.T, typ reflect.Type, prefix, suffix string) {
		t.Helper()
		for f := range typ.Fields() {
			ok := prefix + "." + f.Name + suffix
			bad := prefix + "." + f.Name + "x" + suffix
			typo := prefix + "." + strings.ToLower(f.Name[:1]) + f.Name[1:] + suffix // wrong case is a typo too
			if scalar(f.Type.Kind()) {
				_, err := e.Validate(ok)
				assert.NoError(t, err, ok)
			}
			for _, tmpl := range []string{bad, typo} {
				_, err := e.Validate(tmpl)
				assert.ErrorIs(t, err, ErrExec, tmpl)
			}
		}
	}
	t.Run("Data", func(t *testing.T) {
		t.Parallel()
		check(t, reflect.TypeFor[Data](), "{{ ", " }}")
	})
	t.Run("AlertData", func(t *testing.T) {
		t.Parallel()
		check(t, reflect.TypeFor[AlertData](), "{{ range .Alerts }}{{ ", " }}{{ end }}")
	})
	t.Run("Counts", func(t *testing.T) {
		t.Parallel()
		check(t, reflect.TypeFor[Counts](), "{{ .Counts", " }}")
	})
	t.Run("Endpoint", func(t *testing.T) {
		t.Parallel()
		check(t, reflect.TypeFor[EndpointData](), "{{ .Endpoint", " }}")
	})
	t.Run("typos in rarely taken branches", func(t *testing.T) {
		t.Parallel()
		for _, tmpl := range []string{
			`{{ if .Compact }}{{ .Compactt }}{{ end }}`,
			`{{ if .More }}{{ .Mre }}{{ end }}`,
			`{{ range .Alerts }}{{ else }}{{ .Alertz }}{{ end }}`,
			`{{ range .Alerts }}{{ if .Ended }}{{ .EndedAt }}{{ end }}{{ end }}`,
			`{{ range .Firing }}{{ .Nam }}{{ end }}`,
			`{{ range .Resolved }}{{ .Nam }}{{ end }}`,
			`{{ with .Counts }}{{ .Firng }}{{ end }}`,
			`{{ range .Alerts }}{{ with .PanelURL }}{{ link . "x" }}{{ end }}{{ .PanelUrl }}{{ end }}`,
			`{{ range sorted .CommonLabels }}{{ .Kee }}{{ end }}`,
			`{{ $x := .Titel }}{{ $x }}`,
		} {
			_, err := e.Validate(tmpl)
			assert.ErrorIs(t, err, ErrExec, tmpl)
		}
	})
	t.Run("grafana-only fields are populated in the dry run", func(t *testing.T) {
		t.Parallel()
		_, err := e.Validate(`{{ range .Alerts }}{{ range sorted .Annotations }}{{ end }}{{ index .Values "B" }}{{ with .ImageURL }}{{ . }}{{ end }}{{ end }}{{ .OrgID }}{{ .Message }}{{ .State }}`)
		require.NoError(t, err)
	})
}

func TestProviders_WhatsAppURLsAreNotBroken(t *testing.T) {
	t.Parallel()
	d := FormatterFor(domain.DialectWhatsApp, nil)
	url := "https://grafana.example.com/alerting/silence/new?matcher=__alert_rule_uid__%3Dabc&x=a_*_b"
	assert.Equal(t, url, d.Escape(url), "URLs are copied verbatim")
	assert.Equal(t, "see "+url+" now", d.Escape("see "+url+" now"))
	assert.Equal(t, "\u200b_\u200bx\u200b_\u200b "+url+" \u200b*\u200by\u200b*\u200b", d.Escape("_x_ "+url+" *y*"), "text around a URL is still escaped")
	assert.Equal(t, "http\u200b_\u200b://x", d.Escape("http_://x"), "not a URL")
	assert.Equal(t, "xhttp://a_b", d.Escape("xhttp://a_b"), "a URL must start a word; marker between alphanumerics is untouched anyway")
	assert.Equal(t, "HTTPS://A_", d.Escape("HTTPS://A_"), "the scheme is matched case-insensitively")
}

func TestGolden_NoStaleFiles(t *testing.T) {
	t.Parallel()
	known := map[string]bool{"_summarized_500": true}
	for _, source := range []string{"alertmanager", "grafana"} {
		for _, n := range fixtureNames(t, source) {
			known[source+"/"+n] = true
		}
	}
	for _, p := range goldenProviders {
		for _, source := range []string{"alertmanager", "grafana"} {
			dir := repoFile("testdata", "golden", p.name, source)
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			for _, ent := range entries {
				stem := strings.TrimSuffix(ent.Name(), filepath.Ext(ent.Name()))
				if stem == "_summarized_500" {
					continue
				}
				assert.True(t, known[source+"/"+stem], "stale golden %s/%s/%s", p.name, source, ent.Name())
			}
		}
	}
}

func TestDefaults_GetDialect(t *testing.T) {
	t.Parallel()
	md := string(domain.DialectTelegramMDV2)
	for _, s := range []string{"alertmanager", "grafana", "generic", "zabbix"} {
		got := defaults.GetDialect("telegram", s, md)
		assert.Contains(t, got, "markdownv2", s)
		assert.Equal(t, defaults.Get("telegram", s), defaults.GetDialect("telegram", s, string(domain.DialectTelegramHTML)))
		assert.Equal(t, defaults.Get("telegram", s), defaults.GetDialect("telegram", s, string(domain.DialectPlain)))
	}
	assert.Equal(t, defaults.GetDialect("telegram", "generic", md), defaults.GetDialect("telegram", "zabbix", md), "unknown source falls back to generic")
	assert.Equal(t, defaults.Get("whatsapp", "grafana"), defaults.GetDialect("whatsapp", "grafana", md), "no MarkdownV2 variant elsewhere")
	assert.Equal(t, defaults.Get("", ""), defaults.GetDialect("../x", "y", md))
	for _, s := range []string{"alertmanager", "grafana", "generic"} {
		got := defaults.GetDialect("telegram", s, md)
		assert.NotContains(t, got, "\r")
		assert.False(t, strings.HasSuffix(got, "\n"))
	}
	ws, err := testEngine().Validate(defaults.GetDialect("telegram", "grafana", md))
	require.NoError(t, err)
	assert.Empty(t, ws)
}
