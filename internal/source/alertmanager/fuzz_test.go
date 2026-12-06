package alertmanager_test

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/NoobforAl/alert-relay/internal/source"
	"github.com/NoobforAl/alert-relay/internal/source/alertmanager"
	"github.com/NoobforAl/alert-relay/internal/source/sourcetest"
)

// FuzzParse asserts that Parse never panics and that every successful result
// satisfies the output invariants; errors must wrap a source sentinel.
func FuzzParse(f *testing.F) {
	root := sourcetest.ModuleRoot(f)
	files, err := filepath.Glob(filepath.Join(root, "testdata", "alertmanager", "*.json"))
	if err != nil || len(files) == 0 {
		f.Fatalf("no alertmanager fixtures found: %v", err)
	}
	for _, file := range files {
		b, err := os.ReadFile(file) //nolint:gosec // repository fixture path
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	// Malformed and hostile variants.
	for _, s := range []string{
		``, `null`, `[]`, `7`, `"x"`, `{`, `{}`, `{"alerts":`, `{"alerts":[`, `{"alerts":[{"status":"firing"`,
		`{"alerts":{}}`, `{"alerts":null}`, `{"alerts":[null,1,"x",[],{}]}`,
		`{"alerts":[{"labels":{"a":1,"b":null,"c":{"d":[1]}},"startsAt":"x","endsAt":0}]}`,
		`{"truncatedAlerts":-1,"alerts":[]}`, `{"truncatedAlerts":1e400,"alerts":[]}`,
		`{"status":"firing","status":"resolved","alerts":[]}`,
		"{\"receiver\":\"\xff\",\"alerts\":[{\"labels\":{\"\xfe\":\"\xc3\"}}]}",
		"\xEF\xBB\xBF{\"alerts\":[]}",
		`{"alerts":[{"endsAt":"0001-01-01T00:00:00Z"},{"endsAt":"0000-12-31T23:59:59Z"},{"endsAt":"9999-12-31T23:59:59.999999999Z"}]}`,
		`{"alerts":[{"startsAt":"2026-12-04T09:00:00+99:00"}]}`,
		`{"ruleId":1,"ruleName":"legacy","state":"alerting","evalMatches":[]}`,
		`{"receiver":"r","version":"1","orgId":1,"state":"ok","title":"t","alerts":[{"status":"resolved","values":{"B":1}}]}`,
	} {
		f.Add([]byte(s))
	}

	p := alertmanager.New()
	fb := p.Fallback()
	f.Fuzz(func(t *testing.T, body []byte) {
		for _, parser := range []source.Source{p, fb} {
			g, err := parser.Parse(body, http.Header{})
			if err != nil {
				if !errors.Is(err, source.ErrInvalidPayload) && !errors.Is(err, source.ErrUnrecognized) {
					t.Fatalf("error does not wrap a source sentinel: %v", err)
				}
				continue
			}
			sourcetest.CheckInvariants(t, g, body)
		}
		// Detect must not panic either, with or without a User-Agent.
		p.Detect(source.NewRequest(nil, body))
		p.Detect(source.NewRequest(http.Header{"User-Agent": {"Alertmanager/0.35.1"}}, body))
	})
}
