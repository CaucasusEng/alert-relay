package grafana_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/NoobforAl/alert-relay/internal/source"
	"github.com/NoobforAl/alert-relay/internal/source/sourcetest"
)

func hdr(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i+1 < len(kv); i += 2 {
		h.Set(kv[i], kv[i+1])
	}
	return h
}

func TestDetect_Fixtures(t *testing.T) {
	t.Parallel()
	ua := hdr("User-Agent", "Grafana")
	tests := []struct {
		fixture string
		header  http.Header
		score   source.Confidence
	}{
		// orgId/state/title (+60) + Grafana-only alert keys (+50) + version 1 (+10).
		{"grafana/firing", nil, 100},
		{"grafana/resolved", nil, 100},
		{"grafana/grouped", nil, 100},
		{"grafana/multi_alert", nil, 100},
		{"grafana/truncated", nil, 100},
		{"grafana/full", nil, 100},
		{"grafana/minimal", nil, 100},
		{"grafana/firing", ua, 100},
		// Legacy shape returns 90 at once, whatever the headers.
		{"grafana/legacy", nil, 90},
		{"grafana/legacy", ua, 90},
		// Alertmanager fixtures are not Grafana: only the (weak) version/UA signals can apply.
		{"alertmanager/v4_firing", nil, 0},
		{"alertmanager/v4_zero_endsat", nil, 0},
		{"alertmanager/grouped", ua, 25},
	}
	p := newParser()
	for _, tc := range tests {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()
			score, ok := p.Detect(source.NewRequest(tc.header, sourcetest.Testdata(t, tc.fixture)))
			assert.Equal(t, tc.score, score)
			assert.Equal(t, tc.score >= source.MinConfidence, ok)
		})
	}
}

func TestDetect_Scoring(t *testing.T) {
	t.Parallel()
	ua := hdr("User-Agent", "Grafana")
	sig := http.Header{"X-Grafana-Alerting-Signature": {"abc123"}}
	both := hdr("User-Agent", "Grafana")
	both["X-Grafana-Alerting-Signature"] = []string{"abc123"}
	tests := []struct {
		name   string
		header http.Header
		body   string
		score  source.Confidence
	}{
		{"not an object", nil, `[]`, 0},
		{"invalid json", ua, `{`, 0},
		{"empty object", nil, `{}`, 0},
		{"empty object with UA", ua, `{}`, 25},

		// +60: numeric orgId AND state alerting|ok AND (title or message).
		{"top-level triple with title", nil, `{"orgId":1,"state":"alerting","title":"t"}`, 60},
		{"top-level triple with message", nil, `{"orgId":1,"state":"ok","message":"m"}`, 60},
		{"title present as null counts", nil, `{"orgId":1,"state":"ok","title":null}`, 60},
		{"orgId as string is no signal", nil, `{"orgId":"1","state":"alerting","title":"t"}`, 0},
		{"state firing is no signal", nil, `{"orgId":1,"state":"firing","title":"t"}`, 0},
		{"state no_data is no signal", nil, `{"orgId":1,"state":"no_data","title":"t"}`, 0},
		{"triple without title or message", nil, `{"orgId":1,"state":"ok"}`, 0},

		// +50: any of the first 5 alerts has a Grafana-only key.
		{"ruleUID", nil, `{"alerts":[{"ruleUID":"x"}]}`, 50},
		{"values null", nil, `{"alerts":[{"values":null}]}`, 50},
		{"imageURL empty", nil, `{"alerts":[{"imageURL":""}]}`, 50},
		{"silenceURL", nil, `{"alerts":[{"silenceURL":""}]}`, 50},
		{"dashboardURL", nil, `{"alerts":[{"dashboardURL":""}]}`, 50},
		{"panelURL", nil, `{"alerts":[{"panelURL":""}]}`, 50},
		{"valueString", nil, `{"alerts":[{"valueString":""}]}`, 50},
		{"5th alert", nil, `{"alerts":[{},{},{},{},{"ruleUID":"x"}]}`, 50},
		{"6th alert is not inspected", nil, `{"alerts":[{},{},{},{},{},{"ruleUID":"x"}]}`, 0},
		{"labels do not count", nil, `{"alerts":[{"labels":{"ruleUID":"x"}}]}`, 0},
		{"grafana_folder label does not count", nil, `{"alerts":[{"labels":{"grafana_folder":"F"}}]}`, 0},

		// +10: version "1" and alerts is an array.
		{"version 1", nil, `{"version":"1","alerts":[]}`, 10},
		{"version 1 without alerts array", nil, `{"version":"1"}`, 0},
		{"version number 1 is not the string", nil, `{"version":1,"alerts":[]}`, 0},

		// +25 and +15: headers.
		{"user agent", ua, `{"alerts":[]}`, 25},
		{"user agent must equal Grafana", hdr("User-Agent", "Grafana/13"), `{"alerts":[]}`, 0},
		{"signature header", sig, `{"alerts":[]}`, 15},
		{"signature and user agent", both, `{"alerts":[]}`, 40},
		{"signature header present but empty", http.Header{"X-Grafana-Alerting-Signature": {""}}, `{}`, 15},

		// Combinations and the cap.
		{"version 1 + UA + signature reaches the threshold", both, `{"version":"1","alerts":[]}`, 50},
		{"alert keys + UA", ua, `{"alerts":[{"ruleUID":"x"}]}`, 75},
		{"cap at 100", both, `{"orgId":1,"state":"ok","title":"t","version":"1","alerts":[{"values":null}]}`, 100},

		// Legacy: no alerts key, numeric ruleId, evalMatches or ruleName.
		{"legacy with ruleName", nil, `{"ruleId":1,"ruleName":"r"}`, 90},
		{"legacy with evalMatches null", nil, `{"ruleId":1,"evalMatches":null}`, 90},
		{"legacy ruleId 0", nil, `{"ruleId":0,"ruleName":"r"}`, 90},
		{"legacy with an alerts key is not legacy", nil, `{"ruleId":1,"ruleName":"r","alerts":[]}`, 0},
		{"legacy ruleId as string", nil, `{"ruleId":"1","ruleName":"r"}`, 0},
		{"legacy without evalMatches or ruleName", nil, `{"ruleId":1}`, 0},
	}
	p := newParser()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			score, ok := p.Detect(source.NewRequest(tc.header, []byte(tc.body)))
			assert.Equal(t, tc.score, score)
			assert.Equal(t, tc.score >= source.MinConfidence, ok)
		})
	}
}

func TestDetectOutcome(t *testing.T) {
	t.Parallel()
	p := newParser()
	legacy := sourcetest.Testdata(t, "grafana/legacy")
	assert.Equal(t, "grafana-legacy", p.DetectOutcome(source.NewRequest(nil, legacy)))
	assert.Equal(t, "grafana-legacy", p.DetectOutcome(source.Request{Body: legacy}), "builds a missing probe")
	for _, name := range []string{"grafana/firing", "grafana/minimal", "alertmanager/v4_firing"} {
		assert.Empty(t, p.DetectOutcome(source.NewRequest(nil, sourcetest.Testdata(t, name))), name)
	}
	assert.Empty(t, p.DetectOutcome(source.NewRequest(nil, []byte("nope"))))
}

func TestDetect_BuildsMissingProbe(t *testing.T) {
	t.Parallel()
	score, ok := newParser().Detect(source.Request{Body: sourcetest.Testdata(t, "grafana/firing")})
	assert.Equal(t, source.Confidence(100), score)
	assert.True(t, ok)
	_, ok = newParser().Detect(source.Request{})
	assert.False(t, ok)
}
