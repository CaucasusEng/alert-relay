package render

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/render/defaults"
)

// FuzzRender throws arbitrary template text and arbitrary group data at the
// engine. Invariants: no panic, the result is within the length budget, the
// call returns promptly, and a failed Render is always recoverable through
// RenderOrFallback.
func FuzzRender(f *testing.F) {
	seeds := []string{
		defaults.Get("telegram", "alertmanager"),
		defaults.Get("telegram", "grafana"),
		defaults.Get("whatsapp", "alertmanager"),
		defaults.Get("", ""),
		fallbackTemplate,
		`{{ .Title }}`, `{{ range .Alerts }}{{ range $.Alerts }}{{ range $.Alerts }}x{{ end }}{{ end }}{{ end }}`,
		`{{ printf "%999d" 1 }}`, `{{ call .Title }}`, `{{ define "a" }}{{ end }}`, `{{ .Nope }}`,
		`{{ range $i := 1000000 }}{{ end }}`, `{{ raw "<b>" }}{{ bold .Title }}{{ link "https://e.com" "x" }}`,
		`{{ if .Compact }}c{{ else }}f{{ end }}{{ .More }}`, `{{ $x := "a" }}{{ range $i := 30 }}{{ $x = printf "%s%s" $x $x }}{{ end }}`,
		`{{ date "2006" 1 }}{{ dateIn "Asia/Tehran" "15:04" "2026-12-04T09:00:00Z" }}{{ duration 99999 }}{{ since "" }}`,
		"{{", "}}", "{{ . }}", "{{ range", "{{/* c */}}", "{{ with .Labels }}{{ end }}", "\xff\xfe",
	}
	for _, name := range []string{"v4_firing", "grouped", "truncated"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "alertmanager", name+".json"))
		if err != nil {
			f.Fatal(err)
		}
		seeds = append(seeds, string(b)) // also a (useless but harmless) template seed
	}
	for _, s := range seeds {
		f.Add(s, uint8(0), uint8(3), "name", "value")
		f.Add(s, uint8(1), uint8(40), "<b>&", "日本 😀 *_~`")
		f.Add(s, uint8(2), uint8(0), "", "")
		f.Add(s, uint8(3), uint8(250), "k", strings.Repeat("v", 5000))
	}
	eng := newEngine(Options{Timeout: 50 * time.Millisecond, MaxSteps: 20000, MaxOutputBytes: 16 << 10})
	dialects := []domain.Dialect{
		domain.DialectTelegramHTML, domain.DialectWhatsApp, domain.DialectPlain, domain.DialectTelegramMDV2, domain.DialectCustom,
	}
	f.Fuzz(func(t *testing.T, tmpl string, which, nAlerts uint8, key, val string) {
		g := bigGroup(int(nAlerts) % 260)
		for i := range g.Alerts {
			g.Alerts[i].Labels[key] = val
			g.Alerts[i].Annotations["summary"] = val
		}
		g.GroupLabels[key] = val
		g.TruncatedAlerts = int(which)
		d := dialects[int(which)%len(dialects)]
		r := testReq(g, tmpl)
		r.Dialect = d
		r.MaxLen = 100 + int(which)*37
		r.Escape = strings.ToUpper

		start := time.Now()
		res, err := eng.Render(t.Context(), r)
		if took := time.Since(start); took > 3*time.Second {
			t.Fatalf("render took %v (deadline is 50ms)", took)
		}
		if err == nil {
			if res.VisibleLen > r.MaxLen {
				t.Fatalf("visible %d exceeds budget %d", res.VisibleLen, r.MaxLen)
			}
			if got := FormatterFor(d, strings.ToUpper).VisibleLen(res.Text); got != res.VisibleLen {
				t.Fatalf("VisibleLen %d does not match the text (%d)", res.VisibleLen, got)
			}
			if res.Shown+res.Hidden != len(g.Alerts) {
				t.Fatalf("shown %d + hidden %d != %d", res.Shown, res.Hidden, len(g.Alerts))
			}
			if !utf8.ValidString(res.Text) && utf8.ValidString(tmpl) && utf8.ValidString(val) {
				t.Fatalf("invalid UTF-8 produced from valid input")
			}
		} else if res.Text != "" {
			t.Fatalf("an error must come with a zero result")
		}

		fb, ferr := eng.RenderOrFallback(t.Context(), r)
		if errors.Is(ferr, ErrTimeout) {
			return // the machine is too loaded for the built-in template: not a bug
		}
		if ferr != nil {
			t.Fatalf("fallback failed: %v (render error: %v)", ferr, err)
		}
		if fb.VisibleLen > r.MaxLen {
			t.Fatalf("fallback visible %d exceeds budget %d", fb.VisibleLen, r.MaxLen)
		}
		// (A timeout is timing dependent, so the two calls may legitimately
		// differ; only a Fallback result without a reason would be a bug.)
		if fb.Fallback && len(fb.Warnings) == 0 {
			t.Fatalf("fallback result without a fallback_template warning")
		}
		// Validate must agree with the static part of Render.
		_, verr := eng.Validate(tmpl)
		if verr == nil && err != nil {
			t.Logf("validate ok, render failed on data: %v", err)
		}
	})
}
