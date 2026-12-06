package render

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"text/template"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

func TestSandbox_Forbidden(t *testing.T) {
	t.Parallel()
	e := testEngine()
	tests := []struct {
		name string
		tmpl string
		line int
	}{
		{"define", `x{{ define "a" }}y{{ end }}`, 1},
		{"define on line 3", "a\nb\n{{- define \"a\" }}y{{ end }}", 3},
		{"template call", `{{ define "a" }}y{{ end }}{{ template "a" . }}`, 1},
		{"template of missing name", `{{ template "nope" }}`, 1},
		{"block", `{{ block "a" . }}y{{ end }}`, 1},
		{"call", `{{ call .Alerts }}`, 1},
		{"call in pipeline", "line1\n{{ .Title | call }}", 2},
		{"call inside range", `{{ range .Alerts }}{{ call . }}{{ end }}`, 1},
		{"user _out", `{{ _out "x" }}`, 1},
		{"user _tick", `{{ _tick }}`, 1},
		{"underscore helper in pipe", `{{ .Title | _out }}`, 1},
		{"nesting four", `{{ range .Alerts }}{{ range .Alerts }}{{ range .Alerts }}{{ range .Alerts }}x{{ end }}{{ end }}{{ end }}{{ end }}`, 1},
		{"nesting four via else", `{{ range .Alerts }}{{ range .Alerts }}{{ range .Alerts }}{{ else }}{{ range .Alerts }}x{{ end }}{{ end }}{{ end }}{{ end }}`, 1},
		{"too many nodes", strings.Repeat(`{{ .Title }}`, 1001), 1},
		{"too big", strings.Repeat("a", 16<<10+1), 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := renderText(t, e, domain.DialectPlain, labelGroup(), tt.tmpl)
			require.ErrorIs(t, err, ErrForbidden)
			var te *TemplateError
			require.ErrorAs(t, err, &te)
			assert.Equal(t, tt.line, te.Line)
			_, verr := e.Validate(tt.tmpl)
			assert.ErrorIs(t, verr, ErrForbidden)
		})
	}
}

func TestSandbox_NestingThreeIsAllowedWithWarning(t *testing.T) {
	t.Parallel()
	e := testEngine()
	tmpl := "{{ range .Alerts }}{{ range $.Alerts }}\n{{ range $.Alerts }}x{{ end }}{{ end }}{{ end }}"
	got, err := renderText(t, e, domain.DialectPlain, labelGroup(), tmpl)
	require.NoError(t, err)
	assert.Equal(t, 27, strings.Count(got, "x"))
	ws, err := e.Validate(tmpl)
	require.NoError(t, err)
	var found bool
	for _, w := range ws {
		if w.Code == "nesting_deep" {
			found = true
			assert.Equal(t, 2, w.Line)
		}
	}
	assert.True(t, found, "nesting_deep warning in %v", ws)
}

func TestSandbox_ParseErrors(t *testing.T) {
	t.Parallel()
	e := testEngine()
	for name, tt := range map[string]struct {
		tmpl string
		line int
	}{
		"unknown function":       {"a\n{{ nope 1 }}", 2},
		"unclosed action":        {`{{ .Title `, 1},
		"unterminated if":        {"{{ if .Title }}x", 1},
		"bad pipeline":           {`{{ | upper }}`, 1},
		"removed sprig helper":   {`{{ toJson . }}`, 1},
		"env helper absent":      {`{{ env "HOME" }}`, 1},
		"now helper absent":      {`{{ now }}`, 1},
		"random helper absent":   {`{{ randInt 1 2 }}`, 1},
		"exec helper absent":     {`{{ exec "ls" }}`, 1},
		"readfile helper":        {`{{ readFile "x" }}`, 1},
		"unknown variable":       {`{{ $x }}`, 1},
		"undefined func in pipe": {`{{ .Title | nope }}`, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := renderText(t, e, domain.DialectPlain, labelGroup(), tt.tmpl)
			require.ErrorIs(t, err, ErrParse)
			var te *TemplateError
			require.ErrorAs(t, err, &te)
			assert.Equal(t, tt.line, te.Line)
		})
	}
	_, err := e.Render(t.Context(), testReq(labelGroup(), ""))
	assert.ErrorIs(t, err, ErrParse, "empty template")
}

func TestSandbox_StepBudget(t *testing.T) {
	t.Parallel()
	e := testEngine(func(o *Options) { o.MaxSteps = 1000; o.Timeout = 5 * time.Second })
	tests := map[string]string{
		"range int":           `{{ range $i := 100000 }}{{ end }}`,
		"nested ranges":       `{{ range $i := 100 }}{{ range $j := 100 }}{{ end }}{{ end }}`,
		"triple nest no out":  `{{ range $i := 20 }}{{ range $j := 20 }}{{ range $k := 20 }}{{ end }}{{ end }}{{ end }}`,
		"if branches in loop": `{{ range $i := 100000 }}{{ if true }}{{ end }}{{ end }}`,
	}
	for name, tmpl := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := renderText(t, e, domain.DialectPlain, labelGroup(), tmpl)
			require.ErrorIs(t, err, ErrTimeout)
			assert.Contains(t, err.Error(), "step budget")
		})
	}
	// within budget
	got, err := renderText(t, e, domain.DialectPlain, labelGroup(), `{{ range $i := 100 }}x{{ end }}`)
	require.NoError(t, err)
	assert.Len(t, got, 100)
}

func TestSandbox_StepBudgetIsPerPass(t *testing.T) {
	t.Parallel()
	// Each fitting pass starts with a fresh budget: this render needs several
	// passes and each stays under 2000 steps although the sum does not.
	e := testEngine(func(o *Options) { o.MaxSteps = 2000 })
	g := bigGroup(200)
	res, err := e.Render(t.Context(), testReq(g, `{{ range .Alerts }}{{ .Name }}-{{ .Index }}
{{ end }}`))
	require.NoError(t, err)
	assert.LessOrEqual(t, res.VisibleLen, 4000)
}

func TestSandbox_Deadline(t *testing.T) {
	t.Parallel()
	// The step budget is huge, so only the deadline can stop the loop.
	e := testEngine(func(o *Options) { o.MaxSteps = 1 << 60; o.Timeout = 60 * time.Millisecond })
	start := time.Now()
	_, err := renderText(t, e, domain.DialectPlain, labelGroup(), `{{ range $i := 1000000000000 }}{{ end }}`)
	require.ErrorIs(t, err, ErrTimeout)
	assert.Less(t, time.Since(start), 2*time.Second)
	assert.Contains(t, err.Error(), "deadline")
}

func TestSandbox_DeadlineSharedAcrossPasses(t *testing.T) {
	t.Parallel()
	// A template whose passes are individually slow: the Render call as a whole
	// must still stop at the deadline.
	e := testEngine(func(o *Options) { o.MaxSteps = 1 << 40; o.Timeout = 80 * time.Millisecond })
	g := bigGroup(50)
	tmpl := `{{ range $i := 3000000 }}{{ end }}{{ range .Alerts }}{{ .Name }} {{ range $j := 40 }}{{ .Name }}{{ end }}
{{ end }}`
	start := time.Now()
	_, err := e.Render(t.Context(), testReq(g, tmpl))
	require.ErrorIs(t, err, ErrTimeout)
	assert.Less(t, time.Since(start), 2*time.Second)
}

func TestSandbox_ParentContextCancel(t *testing.T) {
	t.Parallel()
	e := testEngine(func(o *Options) { o.MaxSteps = 1 << 60; o.Timeout = 10 * time.Second })
	ctx, cancel := context.WithCancel(t.Context())
	go func() { time.Sleep(30 * time.Millisecond); cancel() }()
	r := testReq(labelGroup(), `{{ range $i := 1000000000000 }}{{ end }}`)
	_, err := e.Render(ctx, r)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)

	// RenderOrFallback does not mask the caller giving up.
	ctx2, cancel2 := context.WithCancel(t.Context())
	cancel2()
	_, err = e.RenderOrFallback(ctx2, testReq(labelGroup(), `{{ .Statuss }}`))
	assert.Error(t, err)
}

func TestSandbox_OutputCap(t *testing.T) {
	t.Parallel()
	e := testEngine(func(o *Options) { o.MaxOutputBytes = 1024 })
	for name, tmpl := range map[string]string{
		"loop":    `{{ range $i := 1000 }}0123456789{{ end }}`,
		"literal": strings.Repeat("0123456789", 110),
		"helper":  `{{ printf "%999s" "x" }}{{ printf "%999s" "x" }}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := renderText(t, e, domain.DialectPlain, labelGroup(), tmpl)
			assert.ErrorIs(t, err, ErrOutputTooLarge)
		})
	}
	got, err := renderText(t, e, domain.DialectPlain, labelGroup(), strings.Repeat("a", 1024))
	require.NoError(t, err)
	assert.Len(t, got, 1024, "exactly at the cap is fine")
}

func TestSandbox_PrintfBomb(t *testing.T) {
	t.Parallel()
	e := testEngine()
	start := time.Now()
	_, err := renderText(t, e, domain.DialectPlain, labelGroup(), `{{ printf "%999999999d" 1 }}`)
	require.ErrorIs(t, err, ErrExec)
	_, err = renderText(t, e, domain.DialectPlain, labelGroup(), `{{ printf "%99999999999999999999s" "a" }}`)
	require.ErrorIs(t, err, ErrExec)
	// builtin print/println/html cannot be used to bypass the cap either
	_, err = renderText(t, e, domain.DialectPlain, labelGroup(), `{{ $x := "a" }}{{ range $i := 40 }}{{ $x = println $x $x }}{{ end }}`)
	require.ErrorIs(t, err, ErrExec)
	assert.Less(t, time.Since(start), time.Second)
}

func TestSandbox_NoMethodCalls(t *testing.T) {
	t.Parallel()
	e := testEngine()
	// Data has no methods; anything that looks like a method call fails.
	for name, tmpl := range map[string]string{
		"method on data":  `{{ .String }}`,
		"method on alert": `{{ range .Alerts }}{{ .Ended.String }}{{ end }}`,
		"call of field":   `{{ .Title.Foo }}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := renderText(t, e, domain.DialectPlain, labelGroup(), tmpl)
			assert.ErrorIs(t, err, ErrExec)
		})
	}
}

func TestSandbox_RecoversPanics(t *testing.T) {
	t.Parallel()
	e := testEngine()
	tmpl := template.Must(template.New("t").Funcs(template.FuncMap{
		"boom": func() string { panic("kaboom") },
	}).Parse(`{{ boom }}`))
	_, err := e.run(t.Context(), tmpl, Data{})
	require.ErrorIs(t, err, ErrExec)
	assert.Contains(t, err.Error(), "kaboom")
	// The slot was released.
	assert.Equal(t, 0, len(e.sem))
}

func TestSandbox_AbandonedExecutionKeepsItsSlot(t *testing.T) {
	t.Parallel()
	e := testEngine(func(o *Options) { o.MaxConcurrency = 1; o.Timeout = 40 * time.Millisecond })
	release := make(chan struct{})
	started := make(chan struct{})
	var once sync.Once
	blocked := template.Must(template.New("t").Funcs(template.FuncMap{
		"stuck": func() string { once.Do(func() { close(started) }); <-release; return "" },
	}).Parse(`{{ stuck }}`))

	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer cancel()
	_, err := e.run(ctx, blocked, Data{})
	require.ErrorIs(t, err, ErrTimeout, "layer 3: the stuck execution is abandoned at the deadline")
	<-started

	// The abandoned goroutine still holds the only slot, so the next render
	// cannot start and times out waiting for it.
	assert.Equal(t, 1, len(e.sem))
	_, err = renderText(t, e, domain.DialectPlain, labelGroup(), `x`)
	require.ErrorIs(t, err, ErrTimeout)

	close(release)
	require.Eventually(t, func() bool { return len(e.sem) == 0 }, 2*time.Second, 5*time.Millisecond)
	// The slot is free again; retry because the short 40ms budget can still be
	// overrun by scheduler delay when the whole suite runs in parallel.
	var got string
	require.Eventually(t, func() bool {
		var rerr error
		got, rerr = renderText(t, e, domain.DialectPlain, labelGroup(), `x`)
		return rerr == nil
	}, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, "x", got)
}

func TestSandbox_ConcurrencyLimitIsHonoured(t *testing.T) {
	t.Parallel()
	const limit = 3
	e := testEngine(func(o *Options) { o.MaxConcurrency = limit; o.Timeout = 5 * time.Second })
	var mu sync.Mutex
	cur, peak := 0, 0
	gate := template.Must(template.New("t").Funcs(template.FuncMap{
		"enter": func() string {
			mu.Lock()
			cur++
			peak = max(peak, cur)
			mu.Unlock()
			time.Sleep(10 * time.Millisecond)
			mu.Lock()
			cur--
			mu.Unlock()
			return ""
		},
	}).Parse(`{{ enter }}`))
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			_, err := e.run(t.Context(), gate, Data{})
			assert.NoError(t, err)
		})
	}
	wg.Wait()
	assert.LessOrEqual(t, peak, limit)
	assert.Equal(t, limit, peak, "the semaphore is actually used")
}

func TestSandbox_ErrorKindsAreDistinct(t *testing.T) {
	t.Parallel()
	kinds := []error{ErrParse, ErrForbidden, ErrTimeout, ErrOutputTooLarge, ErrExec}
	for i, err := range kinds {
		for j, other := range kinds {
			assert.Equal(t, i == j, errors.Is(err, other))
		}
	}
}

func TestSandbox_RewriteAddsEscaperAndTicks(t *testing.T) {
	t.Parallel()
	// An {{ if }} whose body prints nothing still ticks: with a budget of 3 the
	// fourth branch entry fails.
	e := testEngine(func(o *Options) { o.MaxSteps = 3 })
	_, err := renderText(t, e, domain.DialectPlain, labelGroup(), `{{ if true }}{{ end }}{{ if true }}{{ end }}{{ if true }}{{ end }}`)
	require.NoError(t, err)
	_, err = renderText(t, e, domain.DialectPlain, labelGroup(), `{{ if true }}{{ end }}{{ if true }}{{ end }}{{ if true }}{{ end }}{{ if true }}{{ end }}`)
	require.ErrorIs(t, err, ErrTimeout)
	// else bodies, with bodies and range else bodies tick too.
	_, err = renderText(t, e, domain.DialectPlain, labelGroup(), `{{ if false }}{{ else }}{{ end }}{{ with 1 }}{{ end }}{{ range split "," "" }}{{ else }}{{ end }}{{ with 0 }}{{ else }}{{ end }}`)
	require.ErrorIs(t, err, ErrTimeout)
	// else-if chains
	_, err = renderText(t, e, domain.DialectPlain, labelGroup(), `{{ if false }}{{ else if false }}{{ else if true }}{{ end }}{{ if true }}{{ end }}`)
	require.ErrorIs(t, err, ErrTimeout)
	// declarations are left alone and every output action is escaped
	e2 := testEngine()
	got, err := renderText(t, e2, domain.DialectTelegramHTML, labelGroup(), `{{ $a := "<" }}{{ $a }}{{ $a | printf "%s" }}`)
	require.NoError(t, err)
	assert.Equal(t, "&lt;&lt;", got)
}

func TestSandbox_ParsedTemplateIsNeverMutatedByRenders(t *testing.T) {
	t.Parallel()
	e := testEngine()
	tmpl := `{{ range .Alerts }}{{ .Name }}{{ end }}`
	for range 5 {
		got, err := renderText(t, e, domain.DialectPlain, labelGroup(), tmpl)
		require.NoError(t, err)
		assert.Equal(t, "A0A1A2", got)
	}
	assert.Equal(t, 1, e.cache.len())
}
