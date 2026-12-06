package render

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var knownSet = KnownKeys{
	Labels:      []string{"alertname", "severity", "instance", "job"},
	Annotations: []string{"summary", "description"},
	Tags:        []string{"env", "team"},
	Observed:    true,
}

func keyCodes(ws []Warning) []string {
	var out []string
	for _, w := range ws {
		switch w.Code {
		case CodeUnknownLabel, CodeUnknownAnnotation, CodeUnknownTag, CodeKeysUnchecked:
			out = append(out, w.Code+":"+w.Key)
		}
	}
	return out
}

func TestValidateWithKnown_ChainForms(t *testing.T) {
	t.Parallel()
	e := testEngine()
	cases := []struct {
		name, tmpl string
		want       []string
	}{
		{"known keys are silent", `{{ .CommonLabels.severity }} {{ index .CommonAnnotations "summary" }} {{ .Tags.env }}`, nil},
		{"field chain on common labels", `{{ .CommonLabels.sevrity }}`, []string{"unknown_label:sevrity"}},
		{"group labels", `{{ .GroupLabels.nope }}`, []string{"unknown_label:nope"}},
		{"route labels", `{{ .RouteLabels.nope }}`, []string{"unknown_label:nope"}},
		{"common annotations", `{{ .CommonAnnotations.sumary }}`, []string{"unknown_annotation:sumary"}}, //nolint:misspell // a deliberate typo
		{"index on labels", `{{ index .CommonLabels "sevrity" }}`, []string{"unknown_label:sevrity"}},
		{"index inside parens", `{{ if eq (index .CommonLabels "sevrity") "x" }}y{{ end }}`, []string{"unknown_label:sevrity"}},
		{"range alerts dot", `{{ range .Alerts }}{{ .Labels.sevrity }}{{ end }}`, []string{"unknown_label:sevrity"}},
		{"range alerts annotations", `{{ range .Alerts }}{{ .Annotations.sumary }}{{ end }}`, []string{"unknown_annotation:sumary"}}, //nolint:misspell // a deliberate typo
		{"range firing", `{{ range .Firing }}{{ index .Labels "nope" }}{{ end }}`, []string{"unknown_label:nope"}},
		{"range resolved", `{{ range .Resolved }}{{ .Labels.nope }}{{ end }}`, []string{"unknown_label:nope"}},
		{"nested range", `{{ range .Alerts }}{{ range .Labels }}x{{ end }}{{ range $.Alerts }}{{ .Labels.nope }}{{ end }}{{ end }}`, []string{"unknown_label:nope"}},
		{"with labels", `{{ with .Alerts }}{{ range . }}{{ .Labels.nope }}{{ end }}{{ end }}`, []string{"unknown_label:nope"}},
		{"with index alert", `{{ if .Alerts }}{{ with index .Alerts 0 }}{{ .Labels.nope }}{{ end }}{{ end }}`, []string{"unknown_label:nope"}},
		{"variable holds labels", `{{ $l := .CommonLabels }}{{ $l.nope }}`, []string{"unknown_label:nope"}},
		{"range variable", `{{ range $i, $a := .Alerts }}{{ $a.Labels.nope }}{{ end }}`, []string{"unknown_label:nope"}},
		{"range single variable", `{{ range $a := .Alerts }}{{ $a.Annotations.nope }}{{ end }}`, []string{"unknown_annotation:nope"}},
		{"root variable", `{{ range .Alerts }}{{ $.CommonLabels.nope }}{{ end }}`, []string{"unknown_label:nope"}},
		{"chain on index result", `{{ if .Alerts }}{{ (index .Alerts 0).Labels.nope }}{{ end }}`, []string{"unknown_label:nope"}},
		{"label helper", `{{ label .CommonLabels "nope" }}`, []string{"unknown_label:nope"}},
		{"labelOr helper", `{{ labelOr .CommonLabels "nope" "x" }}`, []string{"unknown_label:nope"}},
		{"hasLabel helper", `{{ if hasLabel .CommonLabels "nope" }}x{{ end }}`, []string{"unknown_label:nope"}},
		{"unknown tag", `{{ .Tags.region }}`, []string{"unknown_tag:region"}},
		{"index tags", `{{ index .Tags "region" }}`, []string{"unknown_tag:region"}},
		{"in a pipeline", `{{ .CommonLabels.nope | upper }}`, []string{"unknown_label:nope"}},
		{"in an else branch", `{{ if .Firing }}a{{ else }}{{ .CommonLabels.nope }}{{ end }}`, []string{"unknown_label:nope"}},
		{"reported once", `{{ .CommonLabels.nope }}{{ .CommonLabels.nope }}`, []string{"unknown_label:nope"}},
		{"label and annotation of the same name are separate", `{{ .CommonLabels.summary }}{{ .CommonAnnotations.summary }}`, []string{"unknown_label:summary"}},
		{"alert fields are not keys", `{{ range .Alerts }}{{ .Status }}{{ .Name }}{{ end }}`, nil},
		{"ranging a map is not a key use", `{{ range $k, $v := .CommonLabels }}{{ $k }}{{ end }}`, nil},
		{"computed key is not checked", `{{ index .CommonLabels (print "a" "b") }}`, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ws, err := e.ValidateWithKnown(c.tmpl, knownSet)
			require.NoError(t, err)
			assert.Equal(t, c.want, keyCodes(ws))
		})
	}
}

func TestValidateWithKnown_SuggestionsAndPositions(t *testing.T) {
	t.Parallel()
	e := testEngine()
	src := "Line one\n  {{ .CommonLabels.sevrity }}\n{{ index .CommonAnnotations \"sumary\" }}" //nolint:misspell // a deliberate typo
	ws, err := e.ValidateWithKnown(src, knownSet)
	require.NoError(t, err)
	var got []Warning
	for _, w := range ws {
		if w.Key != "" {
			got = append(got, w)
		}
	}
	require.Len(t, got, 2)
	assert.Equal(t, "unknown_label", got[0].Code)
	assert.Equal(t, "severity", got[0].Suggest)
	assert.Equal(t, 2, got[0].Line)
	assert.Equal(t, 20, got[0].Column, "column of the key after the dot")
	assert.Equal(t, `The label "sevrity" has not appeared in any alert received by this endpoint. Did you mean "severity"? If it is missing, nothing is shown.`, got[0].Message)
	assert.Equal(t, "unknown_annotation", got[1].Code)
	assert.Equal(t, "summary", got[1].Suggest)
	assert.Equal(t, 3, got[1].Line)
	assert.Equal(t, 30, got[1].Column, "column of the key inside the quotes")

	ws, err = e.ValidateWithKnown(`{{ .CommonLabels.completelydifferent }}`, knownSet)
	require.NoError(t, err)
	for _, w := range ws {
		if w.Key != "" {
			assert.Empty(t, w.Suggest)
			assert.NotContains(t, w.Message, "Did you mean")
		}
	}
}

func TestValidateWithKnown_ObservedFalse(t *testing.T) {
	t.Parallel()
	e := testEngine()
	ws, err := e.ValidateWithKnown(`{{ .CommonLabels.anything }} {{ .CommonAnnotations.x }}`, KnownKeys{})
	require.NoError(t, err)
	assert.Equal(t, []string{"keys_unchecked:"}, keyCodes(ws), "one neutral note, no per-label warning")
	for _, w := range ws {
		if w.Code == CodeKeysUnchecked {
			assert.Equal(t, "We have not received alerts on this endpoint yet, so label names cannot be checked.", w.Message)
		}
	}
	ws, err = e.ValidateWithKnown(`{{ .Status }}`, KnownKeys{})
	require.NoError(t, err)
	assert.Empty(t, keyCodes(ws), "no note when the template reads no labels")
	// Known tags are still checked before any alert arrived.
	ws, err = e.ValidateWithKnown(`{{ .Tags.region }}`, KnownKeys{Tags: []string{"env"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"unknown_tag:region"}, keyCodes(ws))
}

func TestValidateWithKnown_ErrorsStayErrors(t *testing.T) {
	t.Parallel()
	e := testEngine()
	_, err := e.ValidateWithKnown(`{{ .Titel }}`, knownSet)
	require.Error(t, err)
	var te *TemplateError
	require.True(t, errors.As(err, &te))
	assert.True(t, errors.Is(err, ErrExec))
	assert.Contains(t, te.Detail, "Did you mean .Title?")
	_, err = e.ValidateWithKnown(`{{ .Labels }}`, knownSet) // Labels is not a field of Data
	require.Error(t, err)
	_, err = e.ValidateWithKnown(`{{ range .Alerts }}{{ .Staus }}{{ end }}`, knownSet)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Did you mean .Status?")
	_, err = e.ValidateWithKnown(`{{ .Zzzzzzzz }}`, knownSet)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "Did you mean")
	_, err = e.ValidateWithKnown(`{{ if }}`, knownSet)
	require.Error(t, err)
}

func TestValidateWithKnown_KeepsLintWarnings(t *testing.T) {
	t.Parallel()
	e := testEngine()
	plain, err := e.Validate(`{{ .Status }}`)
	require.NoError(t, err)
	with, err := e.ValidateWithKnown(`{{ .Status }}`, knownSet)
	require.NoError(t, err)
	assert.Equal(t, plain, with)
	var codes []string
	for _, w := range with {
		codes = append(codes, w.Code)
	}
	assert.Contains(t, codes, "no_more_ref")
}

func TestValidateWithKnown_Helper(t *testing.T) {
	t.Parallel()
	ws, err := ValidateWithKnown(testEngine(), `{{ .Tags.region }}`, knownSet)
	require.NoError(t, err)
	assert.Equal(t, []string{"unknown_tag:region"}, keyCodes(ws))
}

func TestClosest(t *testing.T) {
	t.Parallel()
	cands := []string{"severity", "alertname", "instance", "grafana_folder", "namespace"}
	for in, want := range map[string]string{
		"sevrity": "severity", "Severity": "severity", "alert_name": "alertname", "alertnam": "alertname",
		"instanse": "instance", "grafana-folder": "grafana_folder", "grafanafolder": "grafana_folder", "sev": "severity", //nolint:misspell // a deliberate typo
		"zzz": "", "completelydifferent": "", "": "",
	} {
		assert.Equal(t, want, closest(in, cands), in)
	}
	assert.Equal(t, "", closest("x", nil))
}

func TestValidateWithKnown_Fast(t *testing.T) {
	t.Parallel()
	e := testEngine()
	src := `{{ range .Alerts }}{{ .Labels.severity }} {{ index .Annotations "summary" }}{{ end }} {{ .Tags.env }}`
	_, err := e.ValidateWithKnown(src, knownSet) // warm the cache
	require.NoError(t, err)
	start := time.Now()
	for range 200 {
		_, err = e.ValidateWithKnown(src, knownSet)
		require.NoError(t, err)
	}
	per := time.Since(start) / 200
	// The bound is loose on purpose: it catches an accidental slowdown, not CPU contention
	// from the rest of the suite running in parallel.
	assert.Less(t, per, 50*time.Millisecond, "a cached check should be fast, took %s", per)
}

func TestFieldHint(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "Did you mean .Title?", fieldHint("can't evaluate field Titel in type render.Data"))
	assert.Equal(t, "Did you mean .StartsAt?", fieldHint("can't evaluate field StartAt in type render.AlertData"))
	assert.Equal(t, "", fieldHint("can't evaluate field Titel in type render.Nope"))
	assert.Equal(t, "", fieldHint("something else"))
}

// FuzzValidateWithKnown feeds random template text to the checker: it must
// never panic and never report a position outside the source.
func FuzzValidateWithKnown(f *testing.F) {
	for _, s := range []string{
		"", "{{ .CommonLabels.a }}", `{{ index .CommonLabels "a" }}`, "{{ range .Alerts }}{{ .Labels.x }}{{ end }}",
		"{{ $a := .Tags }}{{ $a.x }}", "{{ with index .Alerts 0 }}{{ .Annotations.s }}{{ end }}", "{{ if }}", "{{",
		"{{ range $i, $a := .Alerts }}{{ $a.Labels.x }}{{ end }}", "{{ (index .Alerts 0).Labels.z }}", "{{ .Titel }}",
		"line\n{{ label .CommonLabels \"k\" }}éé{{ .Tags.t }}", "{{ pick .CommonLabels \"a\" \"b\" }}",
	} {
		f.Add(s)
	}
	e := testEngine()
	f.Fuzz(func(t *testing.T, src string) {
		if !utf8.ValidString(src) {
			return
		}
		ws, err := e.ValidateWithKnown(src, knownSet)
		if err != nil {
			return
		}
		lines := strings.Count(src, "\n") + 1
		for _, w := range ws {
			if w.Line < 0 || w.Line > lines || w.Column < 0 {
				t.Fatalf("bad position %d:%d in %q", w.Line, w.Column, src)
			}
		}
	})
}

func ExampleValidateWithKnown() {
	e := NewEngine(Options{})
	ws, _ := ValidateWithKnown(e, `{{ .CommonLabels.sevrity }}`, KnownKeys{Labels: []string{"severity"}, Observed: true})
	for _, w := range ws {
		if w.Key != "" {
			fmt.Println(w.Code, w.Suggest)
		}
	}
	// Output: unknown_label severity
}
