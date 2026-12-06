package grafana_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/source"
	"github.com/NoobforAl/alert-relay/internal/source/grafana"
	"github.com/NoobforAl/alert-relay/internal/source/sourcetest"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata/golden")

// receivedAt is the fixed parser clock: 30 minutes after the fixture base time.
var receivedAt = time.Date(2026, 12, 4, 9, 30, 0, 0, time.UTC)

func newParser(opts ...grafana.ParserOption) *grafana.Parser {
	return grafana.New(append([]grafana.ParserOption{
		grafana.WithClock(func() time.Time { return receivedAt }),
	}, opts...)...)
}

func ts(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t.UTC()
}

var allFixtures = []string{"firing", "resolved", "grouped", "multi_alert", "truncated", "full", "minimal", "legacy"}

func TestSource_Contract(t *testing.T) {
	t.Parallel()
	sourcetest.RunSourceContract(t, newParser())
}

func TestParse_FixtureGoldens(t *testing.T) {
	t.Parallel()
	for _, name := range allFixtures {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body := sourcetest.Testdata(t, "grafana/"+name)
			g, err := newParser().Parse(body, nil)
			require.NoError(t, err)
			sourcetest.CheckInvariants(t, g, body)

			got, err := json.MarshalIndent(g, "", "  ")
			require.NoError(t, err)
			got = append(got, '\n')

			golden := filepath.Join("testdata", "golden", name+".json")
			if *update {
				require.NoError(t, os.MkdirAll(filepath.Dir(golden), 0o750))
				require.NoError(t, os.WriteFile(golden, got, 0o600))
			}
			want, err := os.ReadFile(golden)
			require.NoError(t, err, "run: go test ./internal/source/grafana -update")
			// Tolerate CRLF checkouts (git autocrlf on Windows).
			assert.Equal(t, strings.ReplaceAll(string(want), "\r\n", "\n"), string(got))
		})
	}
}

// TestParse_Fixtures asserts the rows for the Grafana fixtures
// independently of the goldens.
func TestParse_Fixtures(t *testing.T) {
	t.Parallel()
	parse := func(t *testing.T, name string) domain.AlertGroup {
		t.Helper()
		g, err := newParser().Parse(sourcetest.Testdata(t, "grafana/"+name), nil)
		require.NoError(t, err)
		assert.Equal(t, domain.SourceGrafana, g.Source)
		assert.Equal(t, receivedAt, g.ReceivedAt)
		assert.NotNil(t, g.GroupLabels)
		assert.NotNil(t, g.CommonLabels)
		assert.NotNil(t, g.CommonAnnotations)
		// Alertmanager-only fields stay empty.
		assert.Empty(t, g.NotificationReason)
		assert.Nil(t, g.RouteLabels)
		return g
	}
	unified := func(t *testing.T, name string) domain.AlertGroup {
		t.Helper()
		g := parse(t, name)
		assert.Equal(t, "grafana-unified", g.Format)
		assert.Equal(t, "1", g.Version)
		assert.Equal(t, int64(1), g.OrgID)
		assert.Equal(t, "https://grafana.example.com", g.ExternalURL)
		return g
	}

	t.Run("firing", func(t *testing.T) {
		t.Parallel()
		g := unified(t, "firing")
		require.Len(t, g.Alerts, 1)
		assert.Equal(t, domain.StatusFiring, g.Status)
		assert.Equal(t, "alerting", g.State)
		assert.Equal(t, "[FIRING:1] HighCPU (Infrastructure web-01 critical)", g.Title)
		assert.True(t, strings.HasPrefix(g.Message, "**Firing**"))
		assert.Equal(t, "webhook-ops", g.Receiver)
		assert.Equal(t, `{}:{alertname="HighCPU"}`, g.GroupKey)
		a := g.Alerts[0]
		assert.Equal(t, domain.StatusFiring, a.Status)
		assert.True(t, a.EndsAt.IsZero())
		assert.Equal(t, ts("2026-12-04T09:00:00Z"), a.StartsAt)
		assert.Equal(t, "ce3k9xm1p4b7ka", a.RuleUID)
		assert.Equal(t, int64(1), a.OrgID)
		assert.Equal(t, map[string]float64{"B": 94.2, "C": 1}, a.Values)
		assert.Equal(t, "3f1a9c6d2b8e4a70", a.Fingerprint)
		assert.Empty(t, a.DashboardURL)
		assert.Empty(t, a.PanelURL)
		assert.Contains(t, a.SilenceURL, "/alerting/silence/new?")
		assert.Contains(t, a.GeneratorURL, "/alerting/grafana/ce3k9xm1p4b7ka/view")
		assert.Contains(t, a.ValueString, "var='B'")
	})

	t.Run("resolved", func(t *testing.T) {
		t.Parallel()
		g := unified(t, "resolved")
		require.Len(t, g.Alerts, 1)
		assert.Equal(t, domain.StatusResolved, g.Status)
		assert.Equal(t, "ok", g.State)
		a := g.Alerts[0]
		assert.Equal(t, domain.StatusResolved, a.Status)
		assert.Equal(t, ts("2026-12-04T09:08:00Z"), a.EndsAt)
		assert.True(t, a.Ended())
		assert.Equal(t, "ce3k9xm1p4b7ka", a.RuleUID)
		assert.Equal(t, int64(1), a.OrgID)
		assert.Equal(t, map[string]float64{"B": 41.7, "C": 0}, a.Values, "zero values are kept")
	})

	t.Run("grouped", func(t *testing.T) {
		t.Parallel()
		g := unified(t, "grouped")
		require.Len(t, g.Alerts, 3)
		assert.Equal(t, "[FIRING:2, RESOLVED:1] DiskSpaceLow (Infrastructure critical)", g.Title)
		assert.Equal(t, domain.StatusFiring, g.Status)
		firing, resolved := g.Counts()
		assert.Equal(t, 2, firing)
		assert.Equal(t, 1, resolved)
		assert.True(t, g.Alerts[0].EndsAt.IsZero())
		assert.Equal(t, ts("2026-12-04T09:06:00Z"), g.Alerts[2].EndsAt)
	})

	t.Run("multi_alert", func(t *testing.T) {
		t.Parallel()
		g := unified(t, "multi_alert")
		require.Len(t, g.Alerts, 3)
		assert.Equal(t, map[string]string{"grafana_folder": "Infrastructure"}, g.CommonLabels)
		assert.Equal(t, map[string]string{"grafana_folder": "Infrastructure"}, g.GroupLabels)
		assert.Equal(t, "[FIRING:3] Infrastructure ", g.Title, "the trailing space is the sender's rendering and is kept")
		uids := map[string]bool{}
		for _, a := range g.Alerts {
			uids[a.RuleUID] = true
		}
		assert.Len(t, uids, 3, "three different rules")
		assert.Equal(t, 0.0, g.Alerts[2].Values["B"])
		assert.Contains(t, g.Alerts[2].Values, "B")
	})

	t.Run("truncated", func(t *testing.T) {
		t.Parallel()
		g := unified(t, "truncated")
		assert.Len(t, g.Alerts, 2)
		assert.Equal(t, 3, g.TruncatedAlerts)
	})

	t.Run("full", func(t *testing.T) {
		t.Parallel()
		g := unified(t, "full")
		require.Len(t, g.Alerts, 1)
		a := g.Alerts[0]
		assert.Equal(t, "https://grafana.example.com/d/dd4Zk8Qnz?from=1796371200000&orgId=1&to=1796375400000", a.DashboardURL)
		assert.Equal(t, a.DashboardURL+"&viewPanel=2", a.PanelURL)
		assert.True(t, strings.HasPrefix(a.SilenceURL, "https://grafana.example.com/alerting/silence/new?alertmanager=grafana"))
		assert.Equal(t, map[string]float64{"B": 94.2, "C": 1}, a.Values)
		assert.Equal(t, "[ var='B' labels={instance=web-01} value=94.2 ], [ var='C' labels={instance=web-01} value=1 ]", a.ValueString)
	})

	t.Run("minimal", func(t *testing.T) {
		t.Parallel()
		g := unified(t, "minimal")
		require.Len(t, g.Alerts, 1)
		a := g.Alerts[0]
		assert.Nil(t, a.Values, "values: null -> nil")
		assert.Empty(t, a.DashboardURL+a.PanelURL+a.GeneratorURL+a.ValueString+a.ImageURL)
		assert.Empty(t, a.RuleUID)
		assert.Zero(t, a.OrgID, "no per-alert orgId on the wire")
		assert.Contains(t, a.SilenceURL, "alertname%3DTestAlert")
		assert.Empty(t, g.GroupLabels)
		assert.NotNil(t, g.GroupLabels)
	})

	t.Run("legacy", func(t *testing.T) {
		t.Parallel()
		g := parse(t, "legacy")
		assert.Equal(t, "grafana-legacy", g.Format)
		assert.Equal(t, domain.StatusFiring, g.Status)
		assert.Equal(t, "alerting", g.State)
		assert.Equal(t, "[Alerting] High CPU on web-01", g.Title)
		assert.Equal(t, "CPU usage on web-01 is above 90%.", g.Message)
		assert.Equal(t, int64(1), g.OrgID)
		assert.Empty(t, g.GroupKey)
		assert.Empty(t, g.Version)
		require.Len(t, g.Alerts, 1)
		a := g.Alerts[0]
		assert.Equal(t, domain.StatusFiring, a.Status)
		assert.Equal(t, map[string]string{
			"severity":             "critical",
			"team":                 "ops",
			"alertname":            "High CPU on web-01",
			"grafana_rule_id":      "7",
			"grafana_dashboard_id": "12",
			"grafana_panel_id":     "2",
		}, a.Labels)
		assert.Equal(t, map[string]string{"summary": "CPU usage on web-01 is above 90%."}, a.Annotations)
		assert.Equal(t, map[string]float64{"cpu_usage_percent": 94.2}, a.Values)
		assert.Equal(t, "cpu_usage_percent=94.2", a.ValueString)
		assert.Equal(t, "https://grafana.example.com/d/dd4Zk8Qnz/web-overview?tab=alert&viewPanel=2&orgId=1", a.GeneratorURL)
		assert.Equal(t, "https://grafana.example.com/public/img/attachments/ab12cd34ef56.png", a.ImageURL)
		assert.Equal(t, int64(1), a.OrgID)
		assert.True(t, a.StartsAt.IsZero())
		assert.True(t, a.EndsAt.IsZero())
		assert.Empty(t, a.Fingerprint)
		assert.Equal(t, map[string]string{"alertname": "High CPU on web-01"}, g.GroupLabels)
		assert.Equal(t, a.Labels, g.CommonLabels)
	})
}

func TestParse_Errors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		body string
		want error
	}{
		{"empty", ``, source.ErrInvalidPayload},
		{"whitespace", "  \n", source.ErrInvalidPayload},
		{"not json", `<html>`, source.ErrInvalidPayload},
		{"cut off", `{"alerts":[{"status":"fir`, source.ErrInvalidPayload},
		{"array", `[]`, source.ErrInvalidPayload},
		{"null", `null`, source.ErrInvalidPayload},
		{"scalar", `7`, source.ErrInvalidPayload},
		{"custom payload", `{"text":"disk full on db-01","severity":"critical"}`, source.ErrUnrecognized},
		{"empty object", `{}`, source.ErrUnrecognized},
		{"alerts null", `{"alerts":null}`, source.ErrUnrecognized},
		{"alerts object", `{"alerts":{"a":1},"ruleId":1,"ruleName":"x"}`, source.ErrUnrecognized},
		{"alerts string", `{"alerts":"none"}`, source.ErrUnrecognized},
		{"ruleId as string is not the legacy shape", `{"ruleId":"7","ruleName":"x","state":"ok"}`, source.ErrUnrecognized},
		{"legacy without evalMatches or ruleName", `{"ruleId":7,"state":"ok"}`, source.ErrUnrecognized},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g, err := newParser().Parse([]byte(tc.body), nil)
			require.Error(t, err)
			assert.True(t, errors.Is(err, tc.want), "got %v, want %v", err, tc.want)
			assert.Equal(t, domain.AlertGroup{}, g, "no partially filled group with an error")
			assert.NotContains(t, err.Error(), "disk full", "errors never echo the payload")
		})
	}
}

func TestParse_Lenient(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		body  string
		check func(t *testing.T, g domain.AlertGroup)
	}{
		{
			name: "minimal: empty alerts array",
			body: `{"alerts":[]}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Empty(t, g.Alerts)
				assert.NotNil(t, g.Alerts)
				assert.Equal(t, domain.StatusResolved, g.Status, "no alert fires")
				assert.Equal(t, "grafana-unified", g.Format)
			},
		},
		{
			name: "version and orgId as numbers or strings",
			body: `{"alerts":[],"version":1,"orgId":"7","truncatedAlerts":"2"}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, "1", g.Version)
				assert.Equal(t, int64(7), g.OrgID)
				assert.Equal(t, 2, g.TruncatedAlerts)
			},
		},
		{
			name: "null and wrong-typed fields are zero values",
			body: `{"receiver":null,"status":null,"title":{"a":1},"state":[],"message":null,"orgId":null,"groupLabels":null,
				"alerts":[{"status":null,"labels":null,"annotations":7,"startsAt":null,"endsAt":false,"silenceURL":null,
				"dashboardURL":5,"panelURL":[],"ruleUID":null,"valueString":null,"values":"x","orgId":"abc","imageURL":null}]}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Empty(t, g.Receiver+g.Title+g.State+g.Message)
				assert.Zero(t, g.OrgID)
				require.Len(t, g.Alerts, 1)
				a := g.Alerts[0]
				assert.Equal(t, domain.StatusFiring, a.Status)
				assert.Equal(t, "5", a.DashboardURL, "a number is stringified")
				assert.Empty(t, a.SilenceURL+a.PanelURL+a.RuleUID+a.ValueString+a.ImageURL)
				assert.Nil(t, a.Values)
				assert.Zero(t, a.OrgID)
				assert.NotNil(t, a.Labels)
				assert.NotNil(t, a.Annotations)
			},
		},
		{
			name: "values: numeric entries kept, others skipped",
			body: `{"alerts":[{"values":{"A":1,"B":"2.5","C":null,"D":true,"E":"x","F":{"k":1},"G":[1],"H":-0.5,"I":1e400,"J":""}},
				{"values":{}},{"values":{"A":"x"}},{"values":null},{"values":[1,2]},{}]}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				require.Len(t, g.Alerts, 6)
				assert.Equal(t, map[string]float64{"A": 1, "B": 2.5, "H": -0.5}, g.Alerts[0].Values)
				for i := 1; i < 6; i++ {
					assert.Nil(t, g.Alerts[i].Values, "alert %d", i)
				}
			},
		},
		{
			name: "imageURL and per-alert orgId carried",
			body: `{"orgId":3,"alerts":[{"imageURL":"https://g.example.com/i.png","orgId":9}]}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, "https://g.example.com/i.png", g.Alerts[0].ImageURL)
				assert.Equal(t, int64(9), g.Alerts[0].OrgID)
				assert.Equal(t, int64(3), g.OrgID)
			},
		},
		{
			name: "appVersion, embeddedImage and enrichments are ignored",
			body: `{"appVersion":"13.3.0","alerts":[{"embeddedImage":"AAAA","enrichments":{"x":[1,2]},"labels":{"a":"b"}}]}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				require.Len(t, g.Alerts, 1)
				assert.Equal(t, map[string]string{"a": "b"}, g.Alerts[0].Labels)
			},
		},
		{
			name: "timestamps: zero marker, offsets, garbage",
			body: `{"alerts":[
				{"status":"firing","startsAt":"2026-12-04T12:30:00+03:30","endsAt":"0001-01-01T00:00:00Z"},
				{"status":"resolved","startsAt":"2026-12-04T04:00:00-05:00","endsAt":"2026-12-04T09:10:00.5+00:00"},
				{"status":"firing","startsAt":"yesterday","endsAt":1733302800}]}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				require.Len(t, g.Alerts, 3)
				assert.Equal(t, time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC), g.Alerts[0].StartsAt)
				assert.True(t, g.Alerts[0].EndsAt.IsZero())
				assert.Equal(t, time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC), g.Alerts[1].StartsAt)
				assert.Equal(t, time.Date(2026, 12, 4, 9, 10, 0, 500_000_000, time.UTC), g.Alerts[1].EndsAt)
				assert.Equal(t, time.UTC, g.Alerts[1].EndsAt.Location())
				assert.True(t, g.Alerts[2].StartsAt.IsZero())
				assert.True(t, g.Alerts[2].EndsAt.IsZero())
			},
		},
		{
			name: "status derivation",
			body: `{"status":"firing","alerts":[
				{"labels":{"i":"0"},"endsAt":"2026-12-04T09:10:00Z"},
				{"labels":{"i":"1"},"endsAt":"2026-12-04T10:00:00Z"},
				{"labels":{"i":"2"}},
				{"status":"bogus","labels":{"i":"3"},"endsAt":"2026-12-04T09:30:00Z"},
				{"status":"RESOLVED","labels":{"i":"4"}}]}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				got := make([]domain.AlertStatus, len(g.Alerts))
				for i, a := range g.Alerts {
					got[i] = a.Status
				}
				assert.Equal(t, []domain.AlertStatus{
					domain.StatusResolved, domain.StatusFiring, domain.StatusFiring, domain.StatusResolved, domain.StatusResolved,
				}, got)
			},
		},
		{
			name: "group status recomputed when missing or invalid",
			body: `{"status":"weird","alerts":[{"status":"resolved"},{"status":"firing"}]}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, domain.StatusFiring, g.Status)
			},
		},
		{
			name: "per-alert status is authoritative over the group status",
			body: `{"status":"resolved","alerts":[{"status":"firing"}]}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, domain.StatusResolved, g.Status)
				assert.Equal(t, domain.StatusFiring, g.Alerts[0].Status)
			},
		},
		{
			name: "unknown fields ignored, duplicate keys last wins, non-object alerts skipped",
			body: `{"extra":{"deep":[1,2,3]},"receiver":"first","receiver":"second","alerts":[null,1,"x",[],{"labels":{"a":"1","a":"2"}}]}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, "second", g.Receiver)
				require.Len(t, g.Alerts, 1)
				assert.Equal(t, "2", g.Alerts[0].Labels["a"])
			},
		},
		{
			name: "title and message are never parsed for structure",
			body: `{"alerts":[],"title":"[FIRING:99] ??? (((","message":"**Resolved**\n\n{not json"}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, "[FIRING:99] ??? (((", g.Title)
				assert.Equal(t, "**Resolved**\n\n{not json", g.Message)
				assert.Equal(t, domain.StatusResolved, g.Status)
			},
		},
		{
			name: "invalid UTF-8 repaired",
			body: "{\"receiver\":\"a\xffb\",\"alerts\":[{\"labels\":{\"k\xfe\":\"v\xc3\"},\"values\":{\"x\xff\":1}}]}",
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, "a�b", g.Receiver)
				assert.Equal(t, map[string]string{"k�": "v�"}, g.Alerts[0].Labels)
				assert.Equal(t, map[string]float64{"x�": 1}, g.Alerts[0].Values)
			},
		},
		{
			name: "UTF-8 byte order mark tolerated",
			body: "\xEF\xBB\xBF" + `{"alerts":[],"receiver":"bom"}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, "bom", g.Receiver)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := []byte(tc.body)
			g, err := newParser().Parse(body, nil)
			require.NoError(t, err)
			sourcetest.CheckInvariants(t, g, body)
			tc.check(t, g)
		})
	}
}

func TestParse_Legacy(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		body  string
		check func(t *testing.T, g domain.AlertGroup)
	}{
		{
			name: "state ok is resolved",
			body: `{"ruleId":3,"ruleName":"R","state":"ok","title":"[OK] R","message":"fine","orgId":2}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, domain.StatusResolved, g.Status)
				assert.Equal(t, domain.StatusResolved, g.Alerts[0].Status)
				assert.Equal(t, "ok", g.State)
				assert.Equal(t, int64(2), g.OrgID)
			},
		},
		{
			name: "every other state fires",
			body: `{"ruleId":3,"ruleName":"R","state":"no_data"}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, domain.StatusFiring, g.Status)
				assert.Equal(t, "no_data", g.State)
			},
		},
		{
			name: "missing state fires",
			body: `{"ruleId":3,"evalMatches":null}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, domain.StatusFiring, g.Status)
				assert.Equal(t, map[string]string{"grafana_rule_id": "3"}, g.Alerts[0].Labels)
				assert.Empty(t, g.GroupLabels)
				assert.Empty(t, g.Alerts[0].Annotations)
				assert.NotNil(t, g.Alerts[0].Annotations)
			},
		},
		{
			name: "summary falls back to the title",
			body: `{"ruleId":3,"ruleName":"R","title":"[Alerting] R"}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, map[string]string{"summary": "[Alerting] R"}, g.Alerts[0].Annotations)
				assert.Equal(t, g.Alerts[0].Annotations, g.CommonAnnotations)
			},
		},
		{
			name: "dashboard and panel ids only when non-zero; the rule id wins over a tag of that name",
			body: `{"ruleId":3,"ruleName":"R","dashboardId":0,"panelId":0,"tags":{"grafana_rule_id":"x","alertname":"tag"}}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, map[string]string{"grafana_rule_id": "3", "alertname": "R"}, g.Alerts[0].Labels)
			},
		},
		{
			name: "evalMatches: null values skipped, order kept, last duplicate wins",
			body: `{"ruleId":3,"ruleName":"R","evalMatches":[
				{"metric":"a","value":1.5},{"metric":"b","value":null},{"metric":"c","value":"x"},
				{"metric":"","value":3},{"metric":"d","value":2},"junk",null,{"metric":"a","value":4}]}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, map[string]float64{"a": 4, "d": 2}, g.Alerts[0].Values)
				assert.Equal(t, "a=1.5, d=2, a=4", g.Alerts[0].ValueString)
			},
		},
		{
			name: "evalMatches empty or null: no values",
			body: `{"ruleId":3,"ruleName":"R","evalMatches":[]}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Nil(t, g.Alerts[0].Values)
				assert.Empty(t, g.Alerts[0].ValueString)
			},
		},
		{
			name: "tags with non-string values",
			body: `{"ruleId":3,"ruleName":"R","tags":{"n":1,"b":true,"x":null}}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, "1", g.Alerts[0].Labels["n"])
				assert.Equal(t, "true", g.Alerts[0].Labels["b"])
				assert.Equal(t, "", g.Alerts[0].Labels["x"])
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := []byte(tc.body)
			g, err := newParser().Parse(body, nil)
			require.NoError(t, err)
			sourcetest.CheckInvariants(t, g, body)
			assert.Equal(t, "grafana-legacy", g.Format)
			require.Len(t, g.Alerts, 1)
			tc.check(t, g)
		})
	}
}

func TestParse_RelayTruncation(t *testing.T) {
	t.Parallel()
	build := func(n int, truncated string) []byte {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = fmt.Sprintf(`{"status":"firing","labels":{"i":"%d"}}`, i)
		}
		return []byte(`{"truncatedAlerts":` + truncated + `,"alerts":[` + strings.Join(parts, ",") + `]}`)
	}

	t.Run("excess added to sender truncation", func(t *testing.T) {
		t.Parallel()
		var logs bytes.Buffer
		p := newParser(grafana.WithMaxAlerts(3), grafana.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
		body := build(10, "4")
		g, err := p.Parse(body, nil)
		require.NoError(t, err)
		sourcetest.CheckInvariants(t, g, body)
		require.Len(t, g.Alerts, 3)
		assert.Equal(t, "0", g.Alerts[0].Labels["i"])
		assert.Equal(t, "2", g.Alerts[2].Labels["i"])
		assert.Equal(t, 4+7, g.TruncatedAlerts)
		assert.Contains(t, logs.String(), "level=WARN")
		assert.Contains(t, logs.String(), "dropped=7")
	})

	t.Run("default cap is 500", func(t *testing.T) {
		t.Parallel()
		g, err := newParser().Parse(build(620, "0"), nil)
		require.NoError(t, err)
		assert.Len(t, g.Alerts, grafana.DefaultMaxAlerts)
		assert.Equal(t, 120, g.TruncatedAlerts)
	})

	t.Run("invalid option values keep the defaults", func(t *testing.T) {
		t.Parallel()
		g, err := newParser(grafana.WithMaxAlerts(0), grafana.WithClock(nil)).Parse(build(2, "0"), nil)
		require.NoError(t, err)
		assert.Len(t, g.Alerts, 2)
	})
}

func TestParse_DefaultClock(t *testing.T) {
	t.Parallel()
	before := time.Now().UTC()
	for _, body := range []string{`{"alerts":[]}`, `{"ruleId":1,"ruleName":"r"}`} {
		g, err := grafana.New().Parse([]byte(body), http.Header{})
		require.NoError(t, err)
		assert.False(t, g.ReceivedAt.Before(before.Add(-time.Second)))
		assert.Equal(t, time.UTC, g.ReceivedAt.Location())
	}
}

func TestSampleFixtures_EqualTestdata(t *testing.T) {
	t.Parallel()
	fixtures := newParser().SampleFixtures()
	require.GreaterOrEqual(t, len(fixtures), 3)
	for _, f := range fixtures {
		t.Run(f.Name, func(t *testing.T) {
			t.Parallel()
			want := sourcetest.Testdata(t, f.Name)
			assert.True(t, bytes.Equal(want, f.Body),
				"samples/ differs from testdata/%s.json: run `make sync-samples`", f.Name)
			assert.Equal(t, "application/json", f.Header.Get("Content-Type"))
			if f.Name == "grafana/legacy" {
				assert.Empty(t, f.Header.Get("User-Agent"))
			} else {
				assert.Equal(t, "Grafana", f.Header.Get("User-Agent"))
			}
		})
	}
	entries, err := os.ReadDir("samples")
	require.NoError(t, err)
	assert.Len(t, fixtures, len(entries), "a file in samples/ is not listed by SampleFixtures")
	files, err := filepath.Glob(filepath.Join(sourcetest.ModuleRoot(t), "testdata", "grafana", "*.json"))
	require.NoError(t, err)
	assert.Len(t, fixtures, len(files), "a testdata/grafana fixture has no curated sample")
}

func TestSampleFixtures_AreIsolatedCopies(t *testing.T) {
	t.Parallel()
	p := newParser()
	a := p.SampleFixtures()
	a[0].Body[0] = 'X'
	a[0].Header.Set("User-Agent", "mutated")
	b := p.SampleFixtures()
	assert.Equal(t, byte('{'), b[0].Body[0])
	assert.Equal(t, "Grafana", b[0].Header.Get("User-Agent"))
}
