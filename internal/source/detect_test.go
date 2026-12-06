package source_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/source"
	"github.com/NoobforAl/alert-relay/internal/source/alertmanager"
	"github.com/NoobforAl/alert-relay/internal/source/grafana"
	"github.com/NoobforAl/alert-relay/internal/source/sourcetest"
)

// newRealRegistry registers the real Alertmanager and Grafana parsers, exactly
// as the application wiring does.
func newRealRegistry(t *testing.T, opts ...source.Option) (*source.Registry, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	h := slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})
	r := source.NewRegistry(append([]source.Option{source.WithLogger(slog.New(h))}, opts...)...)
	require.NoError(t, r.Register(alertmanager.New()))
	require.NoError(t, r.Register(grafana.New()))
	return r, &logs
}

func grafanaFixtures(t *testing.T) map[string][]byte {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(sourcetest.ModuleRoot(t), "testdata", "grafana", "*.json"))
	require.NoError(t, err)
	require.NotEmpty(t, files)
	out := map[string][]byte{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		out["grafana/"+strings.TrimSuffix(filepath.Base(f), ".json")] = b
	}
	return out
}

// TestResolve_FixtureMatrix is the detection matrix: every
// shipped fixture detects as its own source, with and without sender headers.
func TestResolve_FixtureMatrix(t *testing.T) {
	t.Parallel()
	r, _ := newRealRegistry(t)

	type want struct {
		source  domain.SourceKind
		outcome string
	}
	cases := map[string]want{}
	for _, n := range []string{"v4_firing", "v4_resolved", "v4_zero_endsat", "grouped", "truncated"} {
		cases["alertmanager/"+n] = want{domain.SourceAlertmanager, "alertmanager"}
	}
	bodies := map[string][]byte{}
	for name := range cases {
		bodies[name] = sourcetest.Testdata(t, name)
	}
	for name, b := range grafanaFixtures(t) {
		bodies[name] = b
		cases[name] = want{domain.SourceGrafana, "grafana"}
	}
	cases["grafana/legacy"] = want{domain.SourceGrafana, "grafana-legacy"}

	headers := map[string]http.Header{
		"no headers":    nil,
		"AM user agent": {"User-Agent": {"Alertmanager/0.35.1"}},
		"grafana UA":    {"User-Agent": {"Grafana"}},
	}
	for name, w := range cases {
		for hname, h := range headers {
			// A sender's own User-Agent only helps; a foreign one must not flip
			// the decision for the same body.
			if (w.source == domain.SourceGrafana && hname == "AM user agent") ||
				(w.source == domain.SourceAlertmanager && hname == "grafana UA") {
				continue
			}
			t.Run(name+"/"+hname, func(t *testing.T) {
				t.Parallel()
				src, det, err := r.Resolve(domain.SourceAuto, source.Request{Header: h, Body: bodies[name]})
				require.NoError(t, err)
				assert.Equal(t, w.source, det.Source)
				assert.Equal(t, w.outcome, det.Outcome)
				assert.Equal(t, w.source, src.Name())
				require.NotEmpty(t, det.Candidates)
				assert.Equal(t, w.source, det.Candidates[0].Source)
				assert.Equal(t, det.Score, det.Candidates[0].Score)
				assert.GreaterOrEqual(t, det.Score, source.MinConfidence)
			})
		}
	}
}

func TestResolve_Scores(t *testing.T) {
	t.Parallel()
	r, _ := newRealRegistry(t)
	_, det, err := r.Resolve(domain.SourceAuto, source.Request{Body: sourcetest.Testdata(t, "alertmanager/v4_zero_endsat")})
	require.NoError(t, err)
	assert.Equal(t, domain.SourceAlertmanager, det.Source)
	assert.Equal(t, source.Confidence(50), det.Score, "version 4 alone: no notification_reason in this fixture")
	assert.Equal(t, []source.Candidate{{Source: domain.SourceAlertmanager, Score: 50}}, det.Candidates)

	_, det, err = r.Resolve(domain.SourceAuto, source.Request{Body: sourcetest.Testdata(t, "alertmanager/v4_firing")})
	require.NoError(t, err)
	assert.Equal(t, source.Confidence(100), det.Score)
}

func TestResolve_GrafanaForwardedToAlertmanager(t *testing.T) {
	t.Parallel()
	r, _ := newRealRegistry(t)
	body := []byte(`{"receiver":"am","status":"firing","version":"4","groupKey":"{}:{}",
		"notification_reason":"first notification","groupLabels":{},"commonLabels":{"grafana_folder":"Infra"},
		"commonAnnotations":{},"externalURL":"http://am.example.com","truncatedAlerts":0,
		"alerts":[{"status":"firing","labels":{"alertname":"HighCPU","grafana_folder":"Infra","__alert_rule_uid__":"abc"},
		"annotations":{},"startsAt":"2026-12-04T09:00:00Z","endsAt":"0001-01-01T00:00:00Z","generatorURL":"","fingerprint":"0123456789abcdef"}]}`)
	_, det, err := r.Resolve(domain.SourceAuto, source.Request{
		Header: http.Header{"User-Agent": {"Alertmanager/0.35.1"}},
		Body:   body,
	})
	require.NoError(t, err)
	assert.Equal(t, "alertmanager", det.Outcome, "decided by shape, never by labels")
}

func TestResolve_Explicit(t *testing.T) {
	t.Parallel()
	r, logs := newRealRegistry(t)

	// The explicit source wins even when detection would pick another one.
	body := sourcetest.Testdata(t, "alertmanager/v4_firing")
	src, det, err := r.Resolve(domain.SourceGrafana, source.Request{Body: body})
	require.NoError(t, err)
	assert.Equal(t, domain.SourceGrafana, src.Name())
	assert.Equal(t, source.Detection{Source: domain.SourceGrafana, Outcome: source.OutcomeExplicit}, det)
	assert.NotContains(t, logs.String(), "candidates", "no detection runs for an explicit source")

	// Not even the body is looked at: the parser reports invalid payloads.
	src, det, err = r.Resolve(domain.SourceAlertmanager, source.Request{Body: []byte("not json")})
	require.NoError(t, err)
	assert.Equal(t, "explicit", det.Outcome)
	_, perr := src.Parse([]byte("not json"), nil)
	require.ErrorIs(t, perr, source.ErrInvalidPayload)

	_, _, err = r.Resolve("zabbix", source.Request{Body: body})
	require.ErrorIs(t, err, source.ErrUnknownSource)
	assert.NotContains(t, err.Error(), "{", "no payload in errors")
}

func TestResolve_AutoInvalidPayload(t *testing.T) {
	t.Parallel()
	r, _ := newRealRegistry(t)
	for name, body := range map[string]string{
		"empty": "", "null": "null", "array": "[]", "scalar": "1", "cut off": `{"alerts":[`, "html": "<html>",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src, _, err := r.Resolve(domain.SourceAuto, source.Request{Body: []byte(body)})
			require.ErrorIs(t, err, source.ErrInvalidPayload)
			assert.Nil(t, src)
		})
	}
	// An invalid Probe supplied by the caller is honoured as is.
	_, _, err := r.Resolve(domain.SourceAuto, source.Request{Probe: source.NewProbe(nil), Body: []byte(`{"alerts":[]}`)})
	require.ErrorIs(t, err, source.ErrInvalidPayload)
}

func TestResolve_EmptyRequestedMeansAuto(t *testing.T) {
	t.Parallel()
	r, _ := newRealRegistry(t)
	_, det, err := r.Resolve("", source.Request{Body: sourcetest.Testdata(t, "alertmanager/v4_firing")})
	require.NoError(t, err)
	assert.Equal(t, "alertmanager", det.Outcome)
}

func TestResolve_Fallback(t *testing.T) {
	t.Parallel()
	r, logs := newRealRegistry(t)

	// A custom payload template: valid JSON, matches no source.
	custom := []byte(`{"text":"disk full on db-01","severity":"critical"}`)
	src, det, err := r.Resolve(domain.SourceAuto, source.Request{Body: custom})
	require.NoError(t, err)
	assert.Equal(t, source.OutcomeFallback, det.Outcome)
	assert.Equal(t, domain.SourceAlertmanager, det.Source)
	assert.Equal(t, source.Confidence(0), det.Score)
	assert.Empty(t, det.Candidates)
	assert.Contains(t, logs.String(), "level=WARN")
	assert.Contains(t, logs.String(), "outcome=fallback")
	assert.NotContains(t, logs.String(), "disk full", "payload text is never logged")

	// The fallback parser is the Alertmanager-compatible parser: it rejects the
	// custom payload (the 422 path)...
	_, perr := src.Parse(custom, nil)
	require.ErrorIs(t, perr, source.ErrUnrecognized)

	// ... and parses an Alertmanager-shaped body that scored below the
	// threshold, in "generic-am" format.
	shaped := []byte(`{"alerts":[{"status":"firing","labels":{"alertname":"X"}}]}`)
	src, det, err = r.Resolve(domain.SourceAuto, source.Request{Body: shaped})
	require.NoError(t, err)
	assert.Equal(t, source.OutcomeFallback, det.Outcome)
	g, err := src.Parse(shaped, nil)
	require.NoError(t, err)
	assert.Equal(t, "generic-am", g.Format)
	assert.Equal(t, domain.SourceAlertmanager, g.Source)
	sourcetest.CheckInvariants(t, g, shaped)

	// The normal parser of the same source keeps its own format.
	am, ok := r.Get(domain.SourceAlertmanager)
	require.True(t, ok)
	g, err = am.Parse(shaped, nil)
	require.NoError(t, err)
	assert.Equal(t, "alertmanager-v4", g.Format)
}

func TestResolve_FallbackWithoutFallbackSource(t *testing.T) {
	t.Parallel()
	r := source.NewRegistry()
	require.NoError(t, r.Register(grafana.New()))
	_, _, err := r.Resolve(domain.SourceAuto, source.Request{Body: []byte(`{"x":1}`)})
	require.ErrorIs(t, err, source.ErrUnrecognized)
}

func TestResolve_FallbackWithoutProviderUsesAlertmanagerAsIs(t *testing.T) {
	t.Parallel()
	r := source.NewRegistry()
	require.NoError(t, r.Register(fixedSource{name: domain.SourceAlertmanager, score: 0}))
	src, det, err := r.Resolve(domain.SourceAuto, source.Request{Body: []byte(`{"x":1}`)})
	require.NoError(t, err)
	assert.Equal(t, source.OutcomeFallback, det.Outcome)
	g, err := src.Parse([]byte(`{}`), nil)
	require.NoError(t, err)
	assert.Equal(t, "fixed", g.Format)
}

func TestResolve_WithFallbackOverrides(t *testing.T) {
	t.Parallel()
	r := source.NewRegistry(source.WithFallback(fixedSource{name: "custom"}))
	require.NoError(t, r.Register(alertmanager.New()))
	src, det, err := r.Resolve(domain.SourceAuto, source.Request{Body: []byte(`{"x":1}`)})
	require.NoError(t, err)
	assert.Equal(t, domain.SourceKind("custom"), src.Name())
	assert.Equal(t, domain.SourceKind("custom"), det.Source)
	assert.Equal(t, source.OutcomeFallback, det.Outcome)
	assert.Equal(t, []domain.SourceKind{domain.SourceAlertmanager}, r.Names(), "the fallback is not a selectable source")
}

func TestResolve_Ambiguous(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		a, b      source.Confidence
		margin    []source.Option
		ambiguous bool
		winner    domain.SourceKind
	}{
		{"equal scores", 80, 80, nil, true, ""},
		{"lead of 19", 79, 60, nil, true, ""},
		{"lead of exactly 20 wins", 80, 60, nil, false, "a-src"},
		{"larger lead wins", 100, 50, nil, false, "a-src"},
		{"order of registration does not matter", 60, 80, nil, false, "b-src"},
		{"wider margin", 80, 55, []source.Option{source.WithAmbiguityMargin(30)}, true, ""},
		{"zero margin: tie goes to the name order", 70, 70, []source.Option{source.WithAmbiguityMargin(0)}, false, "a-src"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			opts := append([]source.Option{
				source.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))),
			}, tc.margin...)
			r := source.NewRegistry(opts...)
			require.NoError(t, r.Register(fixedSource{name: "b-src", score: tc.b}))
			require.NoError(t, r.Register(fixedSource{name: "a-src", score: tc.a}))
			require.NoError(t, r.Register(alertmanager.New())) // scores 0 on the body below

			body := []byte(`{"x":1}`)
			src, det, err := r.Resolve(domain.SourceAuto, source.Request{Body: body})
			require.NoError(t, err)
			if tc.ambiguous {
				assert.Equal(t, source.OutcomeAmbiguous, det.Outcome)
				assert.Equal(t, domain.SourceAlertmanager, det.Source, "the Alertmanager-compatible parser runs")
				assert.Equal(t, domain.SourceAlertmanager, src.Name())
				assert.Equal(t, max(tc.a, tc.b), det.Score, "ambiguous reports the best score")
				assert.Contains(t, logs.String(), "level=WARN")
				assert.Contains(t, logs.String(), "outcome=ambiguous")
				assert.Contains(t, logs.String(), "a-src=")
				assert.Contains(t, logs.String(), "b-src=")
				g, perr := src.Parse([]byte(`{"alerts":[]}`), nil)
				require.NoError(t, perr)
				assert.Equal(t, "generic-am", g.Format)
			} else {
				assert.Equal(t, string(tc.winner), det.Outcome)
				assert.Equal(t, tc.winner, det.Source)
				assert.Equal(t, tc.winner, src.Name())
				assert.NotContains(t, logs.String(), "WARN")
			}
			require.Len(t, det.Candidates, 2)
			assert.GreaterOrEqual(t, det.Candidates[0].Score, det.Candidates[1].Score, "descending")
		})
	}
}

func TestResolve_CandidatesAreOnlyOKSources(t *testing.T) {
	t.Parallel()
	r := source.NewRegistry()
	require.NoError(t, r.Register(fixedSource{name: "low", score: 49}))
	require.NoError(t, r.Register(fixedSource{name: "high", score: 90}))
	require.NoError(t, r.Register(fixedSource{name: "mid", score: 50}))
	_, det, err := r.Resolve(domain.SourceAuto, source.Request{Body: []byte(`{}`)})
	require.NoError(t, err)
	assert.Equal(t, "high", det.Outcome)
	assert.Equal(t, []source.Candidate{{Source: "high", Score: 90}, {Source: "mid", Score: 50}}, det.Candidates)
}

func TestResolve_OutcomeNamer(t *testing.T) {
	t.Parallel()
	r := source.NewRegistry()
	require.NoError(t, r.Register(fixedSource{name: "x", score: 90, outcome: "x-variant"}))
	_, det, err := r.Resolve(domain.SourceAuto, source.Request{Body: []byte(`{}`)})
	require.NoError(t, err)
	assert.Equal(t, "x-variant", det.Outcome)
	assert.Equal(t, domain.SourceKind("x"), det.Source)
}

func TestResolve_CandidatesLoggedAtDebug(t *testing.T) {
	t.Parallel()
	r, logs := newRealRegistry(t)
	_, _, err := r.Resolve(domain.SourceAuto, source.Request{Body: sourcetest.Testdata(t, "alertmanager/v4_firing")})
	require.NoError(t, err)
	assert.Contains(t, logs.String(), "level=DEBUG")
	assert.Contains(t, logs.String(), "alertmanager=100")
	assert.NotContains(t, logs.String(), "level=WARN")
}

func TestResolve_PanickingDetectScoresZero(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	r := source.NewRegistry(source.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	require.NoError(t, r.Register(fixedSource{name: "bad", panicDetect: true}))
	require.NoError(t, r.Register(fixedSource{name: "good", score: 70}))
	_, det, err := r.Resolve(domain.SourceAuto, source.Request{Body: []byte(`{}`)})
	require.NoError(t, err)
	assert.Equal(t, "good", det.Outcome)
	assert.Contains(t, logs.String(), "level=ERROR")
	assert.Contains(t, logs.String(), "source=bad")
}

func TestResolve_Deterministic(t *testing.T) {
	t.Parallel()
	r, _ := newRealRegistry(t)
	body := sourcetest.Testdata(t, "alertmanager/grouped")
	_, first, err := r.Resolve(domain.SourceAuto, source.Request{Body: body})
	require.NoError(t, err)
	for range 20 {
		_, again, err := r.Resolve(domain.SourceAuto, source.Request{Body: body})
		require.NoError(t, err)
		assert.Equal(t, first, again)
	}
}

// TestRealAlertmanagerFixturesThroughRegistry resolves and parses every
// Alertmanager sample fixture end to end with its own headers.
func TestRealAlertmanagerFixturesThroughRegistry(t *testing.T) {
	t.Parallel()
	r, _ := newRealRegistry(t)
	am, ok := r.Get(domain.SourceAlertmanager)
	require.True(t, ok)
	for _, f := range am.SampleFixtures() {
		t.Run(f.Name, func(t *testing.T) {
			t.Parallel()
			src, det, err := r.Resolve(domain.SourceAuto, source.Request{Header: f.Header, Body: f.Body})
			require.NoError(t, err)
			assert.Equal(t, "alertmanager", det.Outcome)
			g, err := src.Parse(f.Body, f.Header)
			require.NoError(t, err)
			sourcetest.CheckInvariants(t, g, f.Body)
			assert.Equal(t, "alertmanager-v4", g.Format)
			out, err := json.Marshal(det)
			require.NoError(t, err)
			assert.NotEmpty(t, out)
		})
	}
}

// TestResolve_RealSourcesEdgeCases covers the situations that
// need both real parsers.
func TestResolve_RealSourcesEdgeCases(t *testing.T) {
	t.Parallel()
	r, logs := newRealRegistry(t)
	both := http.Header{
		"User-Agent":                   {"Grafana"},
		"X-Grafana-Alerting-Signature": {"deadbeef"},
	}

	t.Run("weak Grafana signals alone are enough: version 1, UA and signature", func(t *testing.T) {
		src, det, err := r.Resolve(domain.SourceAuto, source.Request{Header: both, Body: []byte(`{"version":"1","alerts":[]}`)})
		require.NoError(t, err)
		assert.Equal(t, "grafana", det.Outcome)
		assert.Equal(t, source.Confidence(50), det.Score)
		_, perr := src.Parse([]byte(`{"version":"1","alerts":[]}`), nil)
		require.NoError(t, perr)
	})

	t.Run("a tie of weak signals is ambiguous and falls back to generic-am", func(t *testing.T) {
		// Grafana: version 1 + UA + signature = 50. Alertmanager: notification_reason = 50.
		body := []byte(`{"version":"1","notification_reason":"x","alerts":[{"status":"firing","labels":{"alertname":"X"}}]}`)
		src, det, err := r.Resolve(domain.SourceAuto, source.Request{Header: both, Body: body})
		require.NoError(t, err)
		assert.Equal(t, source.OutcomeAmbiguous, det.Outcome)
		assert.Equal(t, domain.SourceAlertmanager, det.Source)
		assert.Equal(t, []source.Candidate{
			{Source: domain.SourceAlertmanager, Score: 50},
			{Source: domain.SourceGrafana, Score: 50},
		}, det.Candidates)
		g, perr := src.Parse(body, nil)
		require.NoError(t, perr)
		assert.Equal(t, "generic-am", g.Format)
		assert.Contains(t, logs.String(), "outcome=ambiguous")
	})

	t.Run("Grafana UA on an Alertmanager body does not flip the decision", func(t *testing.T) {
		_, det, err := r.Resolve(domain.SourceAuto, source.Request{
			Header: http.Header{"User-Agent": {"Grafana"}},
			Body:   sourcetest.Testdata(t, "alertmanager/v4_firing"),
		})
		require.NoError(t, err)
		assert.Equal(t, "alertmanager", det.Outcome)
		assert.Equal(t, []source.Candidate{{Source: domain.SourceAlertmanager, Score: 100}}, det.Candidates,
			"Grafana scores 25 (UA only): below the threshold, not a candidate")
	})

	t.Run("every Grafana fixture re-sent through an Alertmanager-looking proxy stays Grafana", func(t *testing.T) {
		for name, body := range grafanaFixtures(t) {
			_, det, err := r.Resolve(domain.SourceAuto, source.Request{
				Header: http.Header{"User-Agent": {"Alertmanager/0.35.1"}}, Body: body,
			})
			require.NoError(t, err, name)
			assert.Equal(t, domain.SourceGrafana, det.Source, name)
		}
	})

	t.Run("Grafana custom payload with no known shape is a fallback", func(t *testing.T) {
		src, det, err := r.Resolve(domain.SourceAuto, source.Request{
			Header: http.Header{"User-Agent": {"Grafana"}},
			Body:   []byte(`{"text":"custom","org":1}`),
		})
		require.NoError(t, err)
		assert.Equal(t, source.OutcomeFallback, det.Outcome)
		_, perr := src.Parse([]byte(`{"text":"custom","org":1}`), nil)
		require.ErrorIs(t, perr, source.ErrUnrecognized)
	})

	t.Run("every fixture sample of both sources round-trips through auto detection", func(t *testing.T) {
		for _, kind := range r.Names() {
			s, _ := r.Get(kind)
			for _, f := range s.SampleFixtures() {
				src, det, err := r.Resolve(domain.SourceAuto, source.Request{Header: f.Header, Body: f.Body})
				require.NoError(t, err, f.Name)
				assert.Equal(t, kind, src.Name(), f.Name)
				assert.NotEqual(t, source.OutcomeAmbiguous, det.Outcome, f.Name)
				assert.NotEqual(t, source.OutcomeFallback, det.Outcome, f.Name)
				g, err := src.Parse(f.Body, f.Header)
				require.NoError(t, err, f.Name)
				sourcetest.CheckInvariants(t, g, f.Body)
				assert.Equal(t, kind, g.Source, f.Name)
			}
		}
	})
}
