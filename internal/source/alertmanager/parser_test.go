package alertmanager_test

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
	"github.com/NoobforAl/alert-relay/internal/source/alertmanager"
	"github.com/NoobforAl/alert-relay/internal/source/sourcetest"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata/golden")

// receivedAt is the fixed parser clock: 30 minutes after the fixture base time.
var receivedAt = time.Date(2026, 12, 4, 9, 30, 0, 0, time.UTC)

func newParser(opts ...alertmanager.ParserOption) *alertmanager.Parser {
	return alertmanager.New(append([]alertmanager.ParserOption{
		alertmanager.WithClock(func() time.Time { return receivedAt }),
	}, opts...)...)
}

func ts(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t.UTC()
}

func TestSource_Contract(t *testing.T) {
	t.Parallel()
	sourcetest.RunSourceContract(t, newParser())
	sourcetest.RunSourceContract(t, newParser().Fallback())
}

func TestParse_FixtureGoldens(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"v4_firing", "v4_resolved", "v4_zero_endsat", "grouped", "truncated"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body := sourcetest.Testdata(t, "alertmanager/"+name)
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
			require.NoError(t, err, "run: go test ./internal/source/alertmanager -update")
			// Tolerate CRLF checkouts (git autocrlf on Windows).
			assert.Equal(t, strings.ReplaceAll(string(want), "\r\n", "\n"), string(got))
		})
	}
}

// TestParse_Fixtures asserts the rows for the Alertmanager fixtures
// independently of the goldens.
func TestParse_Fixtures(t *testing.T) {
	t.Parallel()
	parse := func(t *testing.T, name string) domain.AlertGroup {
		t.Helper()
		g, err := newParser().Parse(sourcetest.Testdata(t, "alertmanager/"+name), nil)
		require.NoError(t, err)
		assert.Equal(t, domain.SourceAlertmanager, g.Source)
		assert.Equal(t, "alertmanager-v4", g.Format)
		assert.Equal(t, "4", g.Version)
		assert.Equal(t, receivedAt, g.ReceivedAt)
		assert.NotNil(t, g.GroupLabels)
		assert.NotNil(t, g.CommonLabels)
		assert.NotNil(t, g.CommonAnnotations)
		// Grafana-only fields stay empty.
		assert.Zero(t, g.OrgID)
		assert.Empty(t, g.Title)
		assert.Empty(t, g.State)
		assert.Empty(t, g.Message)
		for _, a := range g.Alerts {
			assert.Empty(t, a.SilenceURL+a.DashboardURL+a.PanelURL+a.ImageURL+a.ValueString+a.RuleUID)
			assert.Nil(t, a.Values)
			assert.Zero(t, a.OrgID)
		}
		return g
	}

	t.Run("v4_firing", func(t *testing.T) {
		t.Parallel()
		g := parse(t, "v4_firing")
		require.Len(t, g.Alerts, 1)
		assert.Equal(t, domain.StatusFiring, g.Status)
		a := g.Alerts[0]
		assert.Equal(t, domain.StatusFiring, a.Status)
		assert.True(t, a.EndsAt.IsZero(), "0001-01-01 must normalise to the zero time")
		assert.False(t, a.Ended())
		assert.Equal(t, ts("2026-12-04T09:00:00Z"), a.StartsAt)
		assert.Equal(t, "7a3c91d5e02b48f6", a.Fingerprint)
		assert.Equal(t, "HighCPU", a.Labels["alertname"])
		assert.Equal(t, "CPU usage above 90%", a.Annotations["summary"])
		assert.True(t, strings.HasPrefix(a.GeneratorURL, "http://prometheus.example.com:9090/graph?"))
		assert.Equal(t, "first notification", g.NotificationReason)
		require.NotNil(t, g.RouteLabels, "routeLabels is present (empty object), so non-nil")
		assert.Empty(t, g.RouteLabels)
		assert.Equal(t, "team-ops-webhook", g.Receiver)
		assert.Equal(t, `{}:{alertname="HighCPU"}`, g.GroupKey)
		assert.Equal(t, "http://alertmanager.example.com:9093", g.ExternalURL)
		assert.Equal(t, map[string]string{"alertname": "HighCPU"}, g.GroupLabels)
		assert.Equal(t, 0, g.TruncatedAlerts)
	})

	t.Run("v4_resolved", func(t *testing.T) {
		t.Parallel()
		g := parse(t, "v4_resolved")
		require.Len(t, g.Alerts, 1)
		assert.Equal(t, domain.StatusResolved, g.Status)
		assert.Equal(t, domain.StatusResolved, g.Alerts[0].Status)
		assert.Equal(t, ts("2026-12-04T09:12:00Z"), g.Alerts[0].EndsAt)
		assert.True(t, g.Alerts[0].Ended())
		assert.Equal(t, "all alerts resolved", g.NotificationReason)
	})

	t.Run("v4_zero_endsat", func(t *testing.T) {
		t.Parallel()
		g := parse(t, "v4_zero_endsat")
		require.Len(t, g.Alerts, 2)
		assert.Equal(t, domain.StatusFiring, g.Status)
		for _, a := range g.Alerts {
			assert.Equal(t, domain.StatusFiring, a.Status)
			assert.True(t, a.EndsAt.IsZero())
		}
		assert.Equal(t, `{}/{severity="critical"}:{alertname="ServiceDown"}`, g.GroupKey)
		assert.Empty(t, g.NotificationReason, "pre-v0.32 payload has no notification_reason")
		assert.Nil(t, g.RouteLabels, "pre-v0.34 payload has no routeLabels")
	})

	t.Run("grouped", func(t *testing.T) {
		t.Parallel()
		g := parse(t, "grouped")
		require.Len(t, g.Alerts, 3)
		assert.Equal(t, domain.StatusFiring, g.Status)
		firing, resolved := g.Counts()
		assert.Equal(t, 2, firing)
		assert.Equal(t, 1, resolved)
		assert.Equal(t, []domain.AlertStatus{domain.StatusFiring, domain.StatusFiring, domain.StatusResolved},
			[]domain.AlertStatus{g.Alerts[0].Status, g.Alerts[1].Status, g.Alerts[2].Status})
		assert.True(t, g.Alerts[0].EndsAt.IsZero())
		assert.Equal(t, ts("2026-12-04T09:07:00Z"), g.Alerts[2].EndsAt)
		assert.Equal(t, "some alerts resolved", g.NotificationReason)
	})

	t.Run("truncated", func(t *testing.T) {
		t.Parallel()
		g := parse(t, "truncated")
		assert.Len(t, g.Alerts, 2)
		assert.Equal(t, 3, g.TruncatedAlerts)
		assert.Equal(t, "new alerts added", g.NotificationReason)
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
		{"alerts object", `{"alerts":{"a":1}}`, source.ErrUnrecognized},
		{"alerts string", `{"alerts":"none"}`, source.ErrUnrecognized},
		{"grafana legacy", `{"ruleId":1,"ruleName":"x","state":"alerting","evalMatches":[]}`, source.ErrUnrecognized},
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
				assert.Nil(t, g.RouteLabels)
			},
		},
		{
			name: "null and wrong-typed fields are zero values",
			body: `{"receiver":null,"status":null,"groupLabels":null,"commonLabels":[],"commonAnnotations":"x",
				"externalURL":{"a":1},"version":null,"groupKey":[1],"truncatedAlerts":null,"routeLabels":null,
				"alerts":[{"status":null,"labels":null,"annotations":7,"startsAt":null,"endsAt":false,"generatorURL":null,"fingerprint":null}]}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Empty(t, g.Receiver+g.ExternalURL+g.Version+g.GroupKey)
				assert.NotNil(t, g.GroupLabels)
				assert.NotNil(t, g.CommonLabels)
				assert.NotNil(t, g.CommonAnnotations)
				assert.Nil(t, g.RouteLabels)
				require.Len(t, g.Alerts, 1)
				assert.Equal(t, domain.StatusFiring, g.Alerts[0].Status)
				assert.Equal(t, domain.StatusFiring, g.Status)
				assert.NotNil(t, g.Alerts[0].Labels)
				assert.NotNil(t, g.Alerts[0].Annotations)
			},
		},
		{
			name: "numbers and bools stringified, nested values compacted",
			body: `{"version":4,"receiver":12,"groupKey":true,"truncatedAlerts":"7",
				"alerts":[{"labels":{"port":9100,"ok":true,"gone":null,"nested":{ "a": [1, 2] }},"fingerprint":123}]}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, "4", g.Version)
				assert.Equal(t, "12", g.Receiver)
				assert.Equal(t, "true", g.GroupKey)
				assert.Equal(t, 7, g.TruncatedAlerts)
				require.Len(t, g.Alerts, 1)
				assert.Equal(t, map[string]string{"port": "9100", "ok": "true", "gone": "", "nested": `{"a":[1,2]}`}, g.Alerts[0].Labels)
				assert.Equal(t, "123", g.Alerts[0].Fingerprint)
			},
		},
		{
			name: "timestamps: zero marker, offsets, missing zone, garbage",
			body: `{"status":"firing","alerts":[
				{"status":"firing","startsAt":"0001-01-01T00:00:00Z","endsAt":"0001-01-01T00:00:00Z"},
				{"status":"firing","startsAt":"2026-12-04T12:30:00+03:30","endsAt":"0001-01-01T03:30:00+03:30"},
				{"status":"resolved","startsAt":"2026-12-04T09:00:00.123456789","endsAt":"2026-12-04T09:10:00Z"},
				{"status":"firing","startsAt":"yesterday","endsAt":1733302800}]}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				require.Len(t, g.Alerts, 4)
				assert.True(t, g.Alerts[0].StartsAt.IsZero())
				assert.True(t, g.Alerts[0].EndsAt.IsZero())
				assert.Equal(t, time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC), g.Alerts[1].StartsAt, "offset converted to UTC")
				assert.True(t, g.Alerts[1].EndsAt.IsZero(), "year 1 in any zone is the zero marker")
				assert.Equal(t, time.Date(2026, 12, 4, 9, 0, 0, 123456789, time.UTC), g.Alerts[2].StartsAt, "missing zone is UTC")
				assert.Equal(t, time.UTC, g.Alerts[2].StartsAt.Location())
				assert.True(t, g.Alerts[3].StartsAt.IsZero())
				assert.True(t, g.Alerts[3].EndsAt.IsZero(), "a number is not a timestamp")
			},
		},
		{
			name: "status derivation",
			body: `{"status":"firing","alerts":[
				{"labels":{"i":"0"},"endsAt":"2026-12-04T09:10:00Z"},
				{"labels":{"i":"1"},"endsAt":"2026-12-04T10:00:00Z"},
				{"labels":{"i":"2"}},
				{"status":"bogus","labels":{"i":"3"},"endsAt":"2026-12-04T09:30:00Z"},
				{"status":"RESOLVED","labels":{"i":"4"}},
				{"status":" firing ","labels":{"i":"5"},"endsAt":"2026-12-04T09:10:00Z"}]}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				require.Len(t, g.Alerts, 6)
				got := make([]domain.AlertStatus, len(g.Alerts))
				for i, a := range g.Alerts {
					got[i] = a.Status
				}
				assert.Equal(t, []domain.AlertStatus{
					domain.StatusResolved, // ended in the past
					domain.StatusFiring,   // ends in the future: group status
					domain.StatusFiring,   // no data: group status
					domain.StatusResolved, // invalid status, endsAt == receivedAt (not in the future)
					domain.StatusResolved, // valid, case-insensitive
					domain.StatusFiring,   // valid status wins over endsAt
				}, got)
			},
		},
		{
			name: "status derivation without a valid group status",
			body: `{"status":"weird","alerts":[{"labels":{"a":"b"}},{"status":"resolved"}]}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, domain.StatusFiring, g.Alerts[0].Status)
				assert.Equal(t, domain.StatusFiring, g.Status, "any firing alert makes the group firing")
			},
		},
		{
			name: "group status recomputed when missing: all resolved",
			body: `{"alerts":[{"status":"resolved"},{"status":"resolved"}]}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, domain.StatusResolved, g.Status)
			},
		},
		{
			name: "valid group status is kept as sent",
			body: `{"status":"resolved","alerts":[{"status":"firing"}]}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, domain.StatusResolved, g.Status)
				assert.Equal(t, domain.StatusFiring, g.Alerts[0].Status, "per-alert status is authoritative")
			},
		},
		{
			name: "unknown fields ignored, duplicate keys last wins, non-object alerts skipped",
			body: `{"extra":{"deep":[1,2,3]},"receiver":"first","receiver":"second","alerts":[null,1,"x",[],{"labels":{"a":"1","a":"2"},"unknown":true}]}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, "second", g.Receiver)
				require.Len(t, g.Alerts, 1)
				assert.Equal(t, "2", g.Alerts[0].Labels["a"])
			},
		},
		{
			name: "routeLabels carried, empty object present",
			body: `{"alerts":[],"routeLabels":{"team":"ops","tier":2},"notification_reason":"  repeat interval elapsed "}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, map[string]string{"team": "ops", "tier": "2"}, g.RouteLabels)
				assert.Equal(t, "repeat interval elapsed", g.NotificationReason)
			},
		},
		{
			name: "invalid UTF-8 repaired",
			body: "{\"receiver\":\"a\xffb\",\"alerts\":[{\"labels\":{\"k\xfe\":\"v\xc3\"}}]}",
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, "a�b", g.Receiver)
				assert.Equal(t, map[string]string{"k�": "v�"}, g.Alerts[0].Labels)
			},
		},
		{
			name: "UTF-8 byte order mark tolerated",
			body: "\xEF\xBB\xBF" + `{"alerts":[],"receiver":"bom"}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, "bom", g.Receiver)
			},
		},
		{
			name: "truncatedAlerts: negative, fractional, huge",
			body: `{"alerts":[],"truncatedAlerts":-3}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, 0, g.TruncatedAlerts)
			},
		},
		{
			name: "truncatedAlerts huge value does not overflow",
			body: `{"alerts":[],"truncatedAlerts":1e30}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.GreaterOrEqual(t, g.TruncatedAlerts, 0)
			},
		},
		{
			name: "receiver arrives regex-escaped and is kept as is",
			body: `{"receiver":"team\\.a","alerts":[]}`,
			check: func(t *testing.T, g domain.AlertGroup) {
				assert.Equal(t, `team\.a`, g.Receiver)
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

func TestParse_RelayTruncation(t *testing.T) {
	t.Parallel()
	alert := func(i int) string { return fmt.Sprintf(`{"status":"firing","labels":{"i":"%d"}}`, i) }
	build := func(n int, truncated string) []byte {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = alert(i)
		}
		return []byte(`{"truncatedAlerts":` + truncated + `,"alerts":[` + strings.Join(parts, ",") + `]}`)
	}

	t.Run("excess added to sender truncation", func(t *testing.T) {
		t.Parallel()
		var logs bytes.Buffer
		p := newParser(alertmanager.WithMaxAlerts(3),
			alertmanager.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
		body := build(10, "4")
		g, err := p.Parse(body, nil)
		require.NoError(t, err)
		sourcetest.CheckInvariants(t, g, body)
		require.Len(t, g.Alerts, 3)
		assert.Equal(t, "0", g.Alerts[0].Labels["i"], "the first alerts are kept")
		assert.Equal(t, "2", g.Alerts[2].Labels["i"])
		assert.Equal(t, 4+7, g.TruncatedAlerts)
		assert.Contains(t, logs.String(), "level=WARN")
		assert.Contains(t, logs.String(), "dropped=7")
		assert.NotContains(t, logs.String(), "labels", "no payload content in the log")
	})

	t.Run("exactly at the limit is not truncated", func(t *testing.T) {
		t.Parallel()
		g, err := newParser(alertmanager.WithMaxAlerts(5)).Parse(build(5, "0"), nil)
		require.NoError(t, err)
		assert.Len(t, g.Alerts, 5)
		assert.Zero(t, g.TruncatedAlerts)
	})

	t.Run("default cap is 500", func(t *testing.T) {
		t.Parallel()
		g, err := newParser().Parse(build(620, "0"), nil)
		require.NoError(t, err)
		assert.Len(t, g.Alerts, alertmanager.DefaultMaxAlerts)
		assert.Equal(t, 120, g.TruncatedAlerts)
	})

	t.Run("invalid option values keep the default", func(t *testing.T) {
		t.Parallel()
		g, err := newParser(alertmanager.WithMaxAlerts(0), alertmanager.WithClock(nil)).Parse(build(2, "0"), nil)
		require.NoError(t, err)
		assert.Len(t, g.Alerts, 2)
	})
}

func TestParse_Format(t *testing.T) {
	t.Parallel()
	body := sourcetest.Testdata(t, "alertmanager/v4_firing")
	g, err := newParser().Fallback().Parse(body, nil)
	require.NoError(t, err)
	assert.Equal(t, "generic-am", g.Format)
	assert.Equal(t, domain.SourceAlertmanager, g.Source)
	assert.Equal(t, domain.SourceAlertmanager, newParser().Fallback().Name())

	// The fallback is a copy: the original keeps its format.
	g, err = newParser().Parse(body, nil)
	require.NoError(t, err)
	assert.Equal(t, "alertmanager-v4", g.Format)
}

func TestParse_DefaultClock(t *testing.T) {
	t.Parallel()
	before := time.Now().UTC()
	g, err := alertmanager.New().Parse([]byte(`{"alerts":[]}`), http.Header{})
	require.NoError(t, err)
	assert.False(t, g.ReceivedAt.Before(before.Add(-time.Second)))
	assert.Equal(t, time.UTC, g.ReceivedAt.Location())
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
			assert.Equal(t, "Alertmanager/0.35.1", f.Header.Get("User-Agent"))
			assert.Equal(t, "application/json", f.Header.Get("Content-Type"))
		})
	}
	// Every file in samples/ is exposed, and every curated name is unique.
	entries, err := os.ReadDir("samples")
	require.NoError(t, err)
	assert.Len(t, fixtures, len(entries), "a file in samples/ is not listed by SampleFixtures")
	seen := map[string]bool{}
	for _, f := range fixtures {
		assert.False(t, seen[f.Name], "duplicate fixture name %s", f.Name)
		seen[f.Name] = true
	}
}

func TestSampleFixtures_AreIsolatedCopies(t *testing.T) {
	t.Parallel()
	p := newParser()
	a := p.SampleFixtures()
	a[0].Body[0] = 'X'
	a[0].Header.Set("User-Agent", "mutated")
	b := p.SampleFixtures()
	assert.Equal(t, byte('{'), b[0].Body[0])
	assert.Equal(t, "Alertmanager/0.35.1", b[0].Header.Get("User-Agent"))
}
