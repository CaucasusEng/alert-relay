package render

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/render/defaults"
)

var _ Engine = (*engine)(nil)

func TestNewEngine_AppliesDefaults(t *testing.T) {
	t.Parallel()
	e := newEngine(Options{})
	assert.Equal(t, 500*time.Millisecond, e.opts.Timeout)
	assert.Equal(t, 16384, e.opts.MaxTemplateBytes)
	assert.Equal(t, 65536, e.opts.MaxOutputBytes)
	assert.Equal(t, 200000, e.opts.MaxSteps)
	assert.Equal(t, 8, e.opts.MaxConcurrency)
	assert.Equal(t, 256, e.opts.CacheSize)
	assert.Equal(t, time.UTC, e.opts.Location)
	assert.NotNil(t, NewEngine(Options{}))
}

func TestEngine_ParseCache(t *testing.T) {
	t.Parallel()
	e := testEngine(func(o *Options) { o.CacheSize = 2 })
	a1, err := e.compile(`{{ .Title }}a`)
	require.NoError(t, err)
	a2, err := e.compile(`{{ .Title }}a`)
	require.NoError(t, err)
	assert.Same(t, a1, a2, "second compile is a cache hit")

	_, err = e.compile(`b`)
	require.NoError(t, err)
	_, err = e.compile(`c`)
	require.NoError(t, err)
	assert.Equal(t, 2, e.cache.len(), "bounded")
	a3, err := e.compile(`{{ .Title }}a`)
	require.NoError(t, err)
	assert.NotSame(t, a1, a3, "the least recently used entry was evicted")

	// A recently used entry survives an insertion.
	b1, _ := e.compile(`b`)
	_, _ = e.compile(`d`)
	b2, _ := e.compile(`b`)
	assert.Same(t, b1, b2)
}

func TestEngine_ParseCacheKeepsFailures(t *testing.T) {
	t.Parallel()
	e := testEngine()
	_, err1 := e.compile(`{{ nope }}`)
	_, err2 := e.compile(`{{ nope }}`)
	require.ErrorIs(t, err1, ErrParse)
	assert.Same(t, err1, err2, "a bad template is parsed once")
}

func TestEngine_SameTemplateSameBytes(t *testing.T) {
	t.Parallel()
	e := testEngine()
	g := loadAM(t, "grouped")
	r := testReq(g, defaultTelegram())
	a, err := e.Render(t.Context(), r)
	require.NoError(t, err)
	b, err := newEngine(Options{}).Render(t.Context(), r)
	require.NoError(t, err)
	assert.Equal(t, a.Text, b.Text)
}

func TestEngine_ConcurrentUse(t *testing.T) {
	t.Parallel()
	e := testEngine()
	groups := map[string]domain.AlertGroup{"grouped": loadAM(t, "grouped"), "big": bigGroup(300)}
	dialects := []domain.Dialect{domain.DialectTelegramHTML, domain.DialectWhatsApp, domain.DialectPlain}
	want := map[string]string{}
	for gn, g := range groups {
		for _, d := range dialects {
			r := testReq(g, defaultTelegram())
			r.Dialect = d
			res, err := e.Render(t.Context(), r)
			require.NoError(t, err)
			want[gn+string(d)] = res.Text
		}
	}
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Go(func() {
			gn := []string{"grouped", "big"}[i%2]
			d := dialects[i%3]
			r := testReq(groups[gn], defaultTelegram())
			r.Dialect = d
			// a unique template per goroutine exercises the cache concurrently too
			if i%4 == 0 {
				r.Template += fmt.Sprintf("{{/* %d */}}", i)
			}
			res, err := e.Render(t.Context(), r)
			if assert.NoError(t, err) {
				assert.Equal(t, want[gn+string(d)], res.Text)
			}
		})
	}
	wg.Wait()
}

func TestEngine_RenderOrFallback(t *testing.T) {
	t.Parallel()
	g := loadAM(t, "grouped")
	const wantFallback = "🔥 [FIRING:2, RESOLVED:1] DiskSpaceLow\n" +
		"- firing: DiskSpaceLow\n- firing: DiskSpaceLow\n- resolved: DiskSpaceLow\n" +
		"(custom template failed; default message used)"
	e := testEngine(func(o *Options) { o.Timeout = 100 * time.Millisecond; o.MaxOutputBytes = 4096 })
	tests := []struct {
		name string
		tmpl string
		kind error
	}{
		{"unknown field", `{{ .Statuss }}`, ErrExec},
		{"parse error", `{{ if }}`, ErrParse},
		{"forbidden", `{{ define "x" }}{{ end }}`, ErrForbidden},
		{"output cap", `{{ range $i := 5000 }}0123456789{{ end }}`, ErrOutputTooLarge},
		{"printf bomb", `{{ printf "%99999d" 1 }}`, ErrExec},
		{"step budget", `{{ range $i := 100000000 }}{{ end }}`, ErrTimeout},
		{"struct output", `{{ .Counts }}`, ErrExec},
		{"empty template", ``, ErrParse},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := testReq(g, tt.tmpl)
			r.Dialect = domain.DialectPlain
			_, err := e.Render(t.Context(), r)
			require.ErrorIs(t, err, tt.kind, "Render surfaces the error")

			res, err := e.RenderOrFallback(t.Context(), r)
			require.NoError(t, err)
			assert.True(t, res.Fallback)
			assert.Equal(t, wantFallback, res.Text)
			assert.Equal(t, 3, res.Shown)
			assert.Contains(t, codes(res.Warnings), "fallback_template")
		})
	}

	t.Run("success is not a fallback", func(t *testing.T) {
		t.Parallel()
		res, err := e.RenderOrFallback(t.Context(), testReq(g, defaultTelegram()))
		require.NoError(t, err)
		assert.False(t, res.Fallback)
	})

	t.Run("fallback is fitted too", func(t *testing.T) {
		t.Parallel()
		r := testReq(bigGroup(500), `{{ .Nope }}`)
		res, err := testEngine().RenderOrFallback(t.Context(), r)
		require.NoError(t, err)
		assert.True(t, res.Fallback)
		assert.LessOrEqual(t, res.VisibleLen, 4000)
		assert.Contains(t, res.Text, "... and ")
		assert.NotContains(t, res.Text, "\n\n… and", "the template prints .More, so no extra footer")
	})

	t.Run("fallback is escaped for the dialect", func(t *testing.T) {
		t.Parallel()
		r := testReq(g, `{{ .Nope }}`)
		r.Dialect = domain.DialectTelegramMDV2
		res, err := e.RenderOrFallback(t.Context(), r)
		require.NoError(t, err)
		assert.Contains(t, res.Text, `\- firing`)
		assert.Contains(t, res.Text, `\(custom template failed; default message used\)`)
	})
}

func TestEngine_RenderErrorLeavesResultZero(t *testing.T) {
	t.Parallel()
	res, err := testEngine().Render(t.Context(), testReq(labelGroup(), `{{ .Nope }}`))
	require.Error(t, err)
	assert.Equal(t, Result{}, res)
}

func TestEngine_RenderOrFallbackWithoutDeadlineLeftForFallback(t *testing.T) {
	t.Parallel()
	// An already expired caller deadline: nothing to fall back to.
	ctx, cancel := context.WithTimeout(t.Context(), time.Nanosecond)
	defer cancel()
	<-ctx.Done()
	_, err := testEngine().RenderOrFallback(ctx, testReq(labelGroup(), `{{ .Nope }}`))
	assert.Error(t, err)
}

func TestValidate(t *testing.T) {
	t.Parallel()
	e := testEngine()
	tests := []struct {
		name string
		tmpl string
		kind error
		line int
	}{
		{"typo on data", "a\n{{ .Statuss }}", ErrExec, 2},
		{"typo on alert", `{{ range .Alerts }}{{ .Nme }}{{ end }}`, ErrExec, 1},
		{"typo only in compact branch", `{{ if .Compact }}{{ .Foo }}{{ end }}{{ .Title }}`, ErrExec, 1},
		{"typo only when more alerts exist", "{{ .Title }}\n{{ if .More }}{{ .Typo }}{{ end }}", ErrExec, 2},
		{"typo only when no alerts shown", `{{ range .Alerts }}{{ else }}{{ .Typo }}{{ end }}`, ErrExec, 1},
		{"typo in grafana only field name", `{{ range .Alerts }}{{ .DashbordURL }}{{ end }}`, ErrExec, 1},
		{"struct printed (line unknown: the escaper node is a copy)", `{{ .Counts }}`, ErrExec, 0},
		{"parse error", `{{ nope }}`, ErrParse, 1},
		{"forbidden", `{{ call .Title }}`, ErrForbidden, 1},
		{"too large", strings.Repeat("a", 16385), ErrForbidden, 0},
		{"empty", ``, ErrParse, 0},
		{"slow loop hits the 200ms dry-run deadline", `{{ range $i := 100000000 }}{{ end }}`, ErrTimeout, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ws, err := e.Validate(tt.tmpl)
			require.ErrorIs(t, err, tt.kind)
			assert.Nil(t, ws)
			if tt.line > 0 {
				var te *TemplateError
				require.ErrorAs(t, err, &te)
				assert.Equal(t, tt.line, te.Line)
			}
		})
	}
}

func TestValidate_Warnings(t *testing.T) {
	t.Parallel()
	e := testEngine()
	tests := []struct {
		name string
		tmpl string
		want []string
	}{
		{"clean", `{{ .Title }}{{ if .Compact }}c{{ end }}{{ .More }}`, nil},
		{"no_more_ref and unused_compact", `{{ .Title }}`, []string{"no_more_ref", "unused_compact"}},
		{"Hidden counts as a reference", `{{ .Hidden }}{{ .Compact }}`, nil},
		{"Truncated counts as a reference", `{{ .Truncated }}{{ .Compact }}`, nil},
		{"dollar reference", `{{ range .Alerts }}{{ $.More }}{{ $.Compact }}{{ end }}`, nil},
		{"raw on data", `{{ raw .Title }}{{ .More }}{{ .Compact }}`, []string{"raw_on_data"}},
		{"raw on data via pipeline value", `{{ raw (printf "%s" .Title) }}{{ .More }}{{ .Compact }}`, []string{"raw_on_data"}},
		{"raw literal is fine", `{{ raw "<b>" }}{{ .More }}{{ .Compact }}`, nil},
		{"nesting three", `{{ .More }}{{ .Compact }}{{ range .Alerts }}{{ range $.Alerts }}{{ range $.Alerts }}{{ end }}{{ end }}{{ end }}`, []string{"nesting_deep"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ws, err := e.Validate(tt.tmpl)
			require.NoError(t, err)
			assert.ElementsMatch(t, tt.want, codes(ws))
			for _, w := range ws {
				assert.NotEmpty(t, w.Message)
			}
		})
	}
}

func TestValidate_RawWarningCarriesLine(t *testing.T) {
	t.Parallel()
	ws, err := testEngine().Validate("{{ .More }}{{ .Compact }}\n\n{{ raw .Title }}")
	require.NoError(t, err)
	require.Len(t, ws, 1)
	assert.Equal(t, 3, ws[0].Line)
}

func TestDefaults_ValidateAndRender(t *testing.T) {
	t.Parallel()
	e := testEngine()
	for _, p := range []string{"telegram", "whatsapp"} {
		for _, s := range []string{"alertmanager", "grafana", "generic", "unknown"} {
			src := defaults.Get(p, s)
			t.Run(p+"/"+s, func(t *testing.T) {
				t.Parallel()
				require.NotEmpty(t, src)
				ws, err := e.Validate(src)
				require.NoError(t, err)
				assert.Empty(t, ws, "default templates lint clean")
				for _, g := range append(sampleGroups(), bigGroup(300), loadAM(t, "v4_resolved"), loadAM(t, "truncated")) {
					for _, d := range []domain.Dialect{domain.DialectTelegramHTML, domain.DialectWhatsApp, domain.DialectPlain, domain.DialectTelegramMDV2} {
						r := testReq(g, src)
						r.Dialect = d
						res, err := e.Render(t.Context(), r)
						require.NoError(t, err)
						assert.False(t, res.Fallback)
						assert.LessOrEqual(t, res.VisibleLen, 4000)
					}
				}
			})
		}
	}
	t.Run("plain", func(t *testing.T) {
		t.Parallel()
		ws, err := e.Validate(defaults.Get("", ""))
		require.NoError(t, err)
		assert.Empty(t, ws)
	})
}

func TestDefaults_Get(t *testing.T) {
	t.Parallel()
	am := defaults.Get("telegram", "alertmanager")
	assert.Equal(t, strings.Replace(am, "telegram / alertmanager", "telegram / generic", 1), defaults.Get("telegram", "generic"))
	assert.Equal(t, defaults.Get("telegram", "generic"), defaults.Get("telegram", "zabbix"), "unknown source falls back to generic")
	assert.NotEqual(t, am, defaults.Get("telegram", "grafana"))
	assert.Equal(t, defaults.Get("", ""), defaults.Get("slack", "grafana"), "unknown provider gets plain.tmpl")
	assert.Equal(t, defaults.Get("", ""), defaults.Get("../telegram", "alertmanager"), "no path tricks")
	assert.Equal(t, defaults.Get("", ""), defaults.Get("telegram/", ""))
	for _, p := range []string{"telegram", "whatsapp", ""} {
		for _, s := range []string{"alertmanager", "grafana", "generic", ""} {
			got := defaults.Get(p, s)
			assert.NotContains(t, got, "\r")
			assert.False(t, strings.HasSuffix(got, "\n"), "%s/%s", p, s)
			assert.True(t, strings.HasPrefix(got, "{{- /*"), "%s/%s", p, s)
		}
	}
}
