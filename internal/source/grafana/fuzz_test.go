package grafana_test

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/NoobforAl/alert-relay/internal/source"
	"github.com/NoobforAl/alert-relay/internal/source/grafana"
	"github.com/NoobforAl/alert-relay/internal/source/sourcetest"
)

// FuzzParse asserts that Parse never panics and that every successful result
// satisfies the output invariants; errors must wrap a source sentinel.
func FuzzParse(f *testing.F) {
	root := sourcetest.ModuleRoot(f)
	files, err := filepath.Glob(filepath.Join(root, "testdata", "grafana", "*.json"))
	if err != nil || len(files) == 0 {
		f.Fatalf("no grafana fixtures found: %v", err)
	}
	for _, file := range files {
		b, err := os.ReadFile(file) //nolint:gosec // repository fixture path
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	// Malformed and hostile variants, including the other source's shapes.
	for _, s := range []string{
		``, `null`, `[]`, `7`, `"x"`, `{`, `{}`, `{"alerts":`, `{"alerts":[`, `{"alerts":[{"status":"firing"`,
		`{"alerts":{}}`, `{"alerts":null}`, `{"alerts":[null,1,"x",[],{}]}`,
		`{"alerts":[{"values":{"A":1,"B":"x","C":null,"D":1e400,"E":{"k":1}},"orgId":"x","labels":{"a":1}}]}`,
		`{"alerts":[{"values":[1,2],"startsAt":"x","endsAt":0}],"orgId":1e30,"version":1}`,
		`{"ruleId":1,"ruleName":"r"}`, `{"ruleId":1,"evalMatches":[{"metric":"m","value":1e400},null,"x",{"value":1}]}`,
		`{"ruleId":-1,"ruleName":"r","tags":{"a":null,"b":{"c":1}},"dashboardId":"x","panelId":1e30,"state":"OK"}`,
		`{"ruleId":1,"ruleName":"r","alerts":[]}`, `{"ruleId":1.5,"ruleName":"r"}`,
		"{\"receiver\":\"\xff\",\"alerts\":[{\"labels\":{\"\xfe\":\"\xc3\"},\"values\":{\"\xff\":1}}]}",
		"\xEF\xBB\xBF{\"alerts\":[]}",
		`{"alerts":[{"endsAt":"0001-01-01T00:00:00Z"},{"endsAt":"0000-12-31T23:59:59Z"},{"endsAt":"9999-12-31T23:59:59.999999999Z"}]}`,
		`{"version":"4","notification_reason":"x","routeLabels":{},"alerts":[]}`,
	} {
		f.Add([]byte(s))
	}

	p := grafana.New()
	f.Fuzz(func(t *testing.T, body []byte) {
		g, err := p.Parse(body, http.Header{})
		if err != nil {
			if !errors.Is(err, source.ErrInvalidPayload) && !errors.Is(err, source.ErrUnrecognized) {
				t.Fatalf("error does not wrap a source sentinel: %v", err)
			}
		} else {
			sourcetest.CheckInvariants(t, g, body)
		}
		// Detect and DetectOutcome must not panic either.
		p.Detect(source.NewRequest(nil, body))
		p.Detect(source.NewRequest(http.Header{"User-Agent": {"Grafana"}, "X-Grafana-Alerting-Signature": {"x"}}, body))
		p.DetectOutcome(source.NewRequest(nil, body))
	})
}
