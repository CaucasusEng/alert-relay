package render

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // zone database for dateIn tests on hosts without one

	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/source/alertmanager"
	"github.com/NoobforAl/alert-relay/internal/source/grafana"
)

// fixedNow is the clock of every deterministic test.
var fixedNow = time.Date(2026, 12, 4, 9, 10, 0, 0, time.UTC)

func testEngine(opts ...func(*Options)) *engine {
	// A generous wall-clock budget keeps tests stable when the whole suite runs
	// in parallel; tests that exercise the timeout set their own value.
	o := Options{Timeout: 10 * time.Second}
	for _, f := range opts {
		f(&o)
	}
	return newEngine(o)
}

// testReq builds a Telegram HTML request with a 4000-unit budget.
func testReq(g domain.AlertGroup, tmpl string) Request {
	return Request{
		Template: tmpl,
		Group:    g,
		Endpoint: EndpointInfo{ID: "ep1", Name: "ops"},
		Dialect:  domain.DialectTelegramHTML,
		MaxLen:   4000,
		Now:      fixedNow,
	}
}

// renderText renders tmpl for g in dialect d without a length budget.
func renderText(t *testing.T, e *engine, d domain.Dialect, g domain.AlertGroup, tmpl string) (string, error) {
	t.Helper()
	r := testReq(g, tmpl)
	r.Dialect = d
	r.MaxLen = 0
	res, err := e.Render(t.Context(), r)
	return res.Text, err
}

func repoFile(parts ...string) string {
	return filepath.Join(append([]string{"..", ".."}, parts...)...)
}

// loadFixture parses testdata/<source>/<name>.json with the real source parser.
func loadFixture(t testing.TB, source, name string) domain.AlertGroup {
	t.Helper()
	b, err := os.ReadFile(repoFile("testdata", source, name+".json"))
	require.NoError(t, err)
	var g domain.AlertGroup
	switch source {
	case "alertmanager":
		g, err = alertmanager.New().Parse(b, nil)
	case "grafana":
		g, err = grafana.New().Parse(b, nil)
	default:
		t.Fatalf("unknown source %q", source)
	}
	require.NoError(t, err, "%s/%s", source, name)
	g.ReceivedAt = fixedNow
	return g
}

// loadAM parses testdata/alertmanager/<name>.json.
func loadAM(t testing.TB, name string) domain.AlertGroup { return loadFixture(t, "alertmanager", name) }

// fixtureNames lists the fixture stems of testdata/<source>.
func fixtureNames(t testing.TB, source string) []string {
	t.Helper()
	entries, err := os.ReadDir(repoFile("testdata", source))
	require.NoError(t, err)
	var out []string
	for _, e := range entries {
		if n, ok := strings.CutSuffix(e.Name(), ".json"); ok {
			out = append(out, n)
		}
	}
	require.NotEmpty(t, out)
	return out
}

// bigGroup builds n firing alerts with realistic annotations.
func bigGroup(n int) domain.AlertGroup {
	g := domain.AlertGroup{
		Source:      domain.SourceAlertmanager,
		Format:      "alertmanager-v4",
		Receiver:    "ops",
		Status:      domain.StatusFiring,
		GroupLabels: map[string]string{"alertname": "HighLatency"},
	}
	start := fixedNow.Add(-10 * time.Minute)
	for i := range n {
		sev := []string{"critical", "warning", "info"}[i%3]
		g.Alerts = append(g.Alerts, domain.Alert{
			Status: domain.StatusFiring,
			Labels: map[string]string{
				"alertname": "HighLatency", "severity": sev,
				"instance": fmt.Sprintf("api-%03d:8080", i), "job": "api",
			},
			Annotations: map[string]string{
				"summary":     "p95 latency above 500ms",
				"description": strings.Repeat("The 95th percentile latency is above the threshold. ", 3),
			},
			StartsAt:     start,
			GeneratorURL: "http://prometheus.example.com:9090/graph?g0.expr=up&g0.tab=1",
		})
	}
	return g
}

// labelGroup is a small group used by the helper tables.
func labelGroup() domain.AlertGroup {
	g := loadAMInline()
	g.CommonLabels = map[string]string{"a": "1", "b": "2", "c": "", "k8s.pod": "p-1"}
	g.GroupLabels = map[string]string{"z": "last", "a": "first"}
	return g
}

func loadAMInline() domain.AlertGroup {
	g := bigGroup(3)
	g.Alerts[0].Labels["alertname"] = "A0"
	g.Alerts[1].Labels["alertname"] = "A1"
	g.Alerts[2].Labels["alertname"] = "A2"
	return g
}
