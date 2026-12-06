package source_test

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/source"
	"github.com/NoobforAl/alert-relay/internal/source/alertmanager"
	"github.com/NoobforAl/alert-relay/internal/source/grafana"
	"github.com/NoobforAl/alert-relay/internal/source/sourcetest"
)

// FuzzDetect asserts that the Probe and the registry's decision procedure
// never panic, that the Detection is deterministic and self-consistent, and
// that whatever parser Resolve returns also never breaks the output
// invariants. The seeds are every fixture under testdata/.
func FuzzDetect(f *testing.F) {
	root := sourcetest.ModuleRoot(f)
	for _, dir := range []string{"alertmanager", "grafana"} {
		files, err := filepath.Glob(filepath.Join(root, "testdata", dir, "*.json"))
		if err != nil {
			f.Fatal(err)
		}
		for _, file := range files {
			b, err := os.ReadFile(file) //nolint:gosec // repository fixture path
			if err != nil {
				f.Fatal(err)
			}
			f.Add(b, "", false, "")
			f.Add(b, "Alertmanager/0.35.1", false, "auto")
			f.Add(b, "Grafana", true, "grafana")
		}
	}
	for _, s := range []string{
		``, `null`, `[]`, `{}`, `{"alerts":[]}`, `{"alerts":[{}]}`, `{"alerts":{}}`, `{"alerts":[1,null,"x"]}`,
		`{"orgId":1,"state":"ok","title":"t","alerts":[{"ruleUID":"u"}],"version":"1"}`,
		`{"ruleId":1,"ruleName":"r","state":"ok"}`, `{"version":"4","alerts":[]}`,
		`{"version":4,"alerts":[],"notification_reason":null}`, "\xEF\xBB\xBF{}", `{"a":`,
	} {
		f.Add([]byte(s), "Grafana", true, "unknown")
	}

	reg := source.NewRegistry()
	reg.MustRegister(alertmanager.New())
	reg.MustRegister(grafana.New())

	f.Fuzz(func(t *testing.T, body []byte, userAgent string, signature bool, requested string) {
		h := http.Header{}
		if userAgent != "" {
			h.Set("User-Agent", userAgent)
		}
		if signature {
			h["X-Grafana-Alerting-Signature"] = []string{"deadbeef"}
		}
		kind := domain.SourceKind(requested)

		// Probe: the zero answer on invalid input, never a panic.
		p := source.NewProbe(body)
		_ = p.Valid()
		_ = p.Has("alerts")
		_ = p.IsNumber("orgId")
		_ = p.IsArray("alerts")
		_ = p.AnyAlertHasKey("ruleUID", "values")
		if !p.Valid() && (p.Has("alerts") || p.IsArray("alerts") || p.AnyAlertHasKey("ruleUID")) {
			t.Fatal("an invalid probe must answer with zero values")
		}

		src1, det1, err1 := reg.Resolve(kind, source.Request{Header: h, Body: body})
		src2, det2, err2 := reg.Resolve(kind, source.Request{Header: h, Body: body})

		// Deterministic Detection (and error class).
		if (err1 == nil) != (err2 == nil) || (err1 != nil && errClass(err1) != errClass(err2)) {
			t.Fatalf("non-deterministic error: %v vs %v", err1, err2)
		}
		if det1.Source != det2.Source || det1.Outcome != det2.Outcome || det1.Score != det2.Score ||
			!slices.Equal(det1.Candidates, det2.Candidates) {
			t.Fatalf("non-deterministic detection: %+v vs %+v", det1, det2)
		}

		if err1 != nil {
			if !errors.Is(err1, source.ErrInvalidPayload) && !errors.Is(err1, source.ErrUnknownSource) &&
				!errors.Is(err1, source.ErrUnrecognized) {
				t.Fatalf("unexpected error class: %v", err1)
			}
			return
		}
		if src1 == nil || src2 == nil || src1.Name() != det1.Source || det1.Source == "" || det1.Outcome == "" {
			t.Fatalf("inconsistent detection: %+v", det1)
		}
		if det1.Score < 0 || det1.Score > 100 {
			t.Fatalf("score out of range: %d", det1.Score)
		}
		for i, c := range det1.Candidates {
			if c.Score < source.MinConfidence {
				t.Fatalf("candidate below the threshold: %+v", c)
			}
			if i > 0 && det1.Candidates[i-1].Score < c.Score {
				t.Fatalf("candidates not descending: %+v", det1.Candidates)
			}
		}

		// Whatever parser was chosen must hold the output invariants.
		if g, err := src1.Parse(body, h); err == nil {
			sourcetest.CheckInvariants(t, g, body)
		} else if !errors.Is(err, source.ErrInvalidPayload) && !errors.Is(err, source.ErrUnrecognized) {
			t.Fatalf("parse error does not wrap a source sentinel: %v", err)
		}
	})
}

// errClass maps err to a stable name of its sentinel class so two errors can
// be compared by class.
func errClass(err error) string {
	for _, s := range []error{source.ErrInvalidPayload, source.ErrUnknownSource, source.ErrUnrecognized} {
		if errors.Is(err, s) {
			return s.Error()
		}
	}
	return "other"
}
