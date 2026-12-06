package alertmanager_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/NoobforAl/alert-relay/internal/source"
	"github.com/NoobforAl/alert-relay/internal/source/sourcetest"
)

func hdr(ua string) http.Header {
	h := http.Header{}
	if ua != "" {
		h.Set("User-Agent", ua)
	}
	return h
}

func TestDetect_Fixtures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		fixture string
		ua      string
		score   source.Confidence
		ok      bool
	}{
		// version "4" alone reaches the threshold: v4_zero_endsat has no
		// notification_reason and is still detected.
		{"alertmanager/v4_zero_endsat", "", 50, true},
		{"alertmanager/v4_zero_endsat", "Alertmanager/0.35.1", 80, true},
		// version "4" + notification_reason/routeLabels.
		{"alertmanager/v4_firing", "", 100, true},
		{"alertmanager/v4_firing", "Alertmanager/0.35.1", 100, true},
		{"alertmanager/v4_resolved", "", 100, true},
		{"alertmanager/grouped", "", 100, true},
		{"alertmanager/truncated", "", 100, true},
	}
	p := newParser()
	for _, tc := range tests {
		t.Run(tc.fixture+"/"+tc.ua, func(t *testing.T) {
			t.Parallel()
			score, ok := p.Detect(source.NewRequest(hdr(tc.ua), sourcetest.Testdata(t, tc.fixture)))
			assert.Equal(t, tc.score, score)
			assert.Equal(t, tc.ok, ok)
		})
	}
}

func TestDetect_Scoring(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		ua    string
		body  string
		score source.Confidence
		ok    bool
	}{
		{"not an object", "", `[]`, 0, false},
		{"invalid json", "", `{`, 0, false},
		{"no alerts key", "Alertmanager/0.35.1", `{"version":"4"}`, 0, false},
		{"alerts is an object", "", `{"alerts":{},"version":"4"}`, 0, false},
		{"alerts is null", "", `{"alerts":null,"version":"4"}`, 0, false},
		{"alerts only", "", `{"alerts":[]}`, 10, false},
		{"version 4", "", `{"alerts":[],"version":"4"}`, 50, true},
		{"version number is not the string 4", "", `{"alerts":[],"version":4}`, 10, false},
		{"version 5", "", `{"alerts":[],"version":"5"}`, 10, false},
		{"notification_reason", "", `{"alerts":[],"notification_reason":"x"}`, 50, true},
		{"notification_reason null counts (presence)", "", `{"alerts":[],"notification_reason":null}`, 50, true},
		{"routeLabels", "", `{"alerts":[],"routeLabels":{}}`, 50, true},
		{"user agent alone", "Alertmanager/0.35.1", `{"alerts":[]}`, 30, false},
		{"user agent is not a prefix match elsewhere", "x Alertmanager/0.35.1", `{"alerts":[]}`, 10, false},
		{"user agent + version", "Alertmanager/0.35.1", `{"alerts":[],"version":"4"}`, 80, true},
		{"everything is capped at 100", "Alertmanager/0.35.1",
			`{"alerts":[],"version":"4","notification_reason":"x","routeLabels":{}}`, 100, true},

		// Grafana-shaped bodies are never Alertmanager (decided by shape).
		{"grafana top-level triple", "", `{"alerts":[],"version":"4","orgId":1,"state":"alerting","title":"t"}`, 0, false},
		{"grafana triple state ok message", "", `{"alerts":[],"version":"4","orgId":1,"state":"ok","message":"m"}`, 0, false},
		{"orgId as string is not the triple", "", `{"alerts":[],"version":"4","orgId":"1","state":"alerting","title":"t"}`, 50, true},
		{"state other than alerting|ok is not the triple", "", `{"alerts":[],"version":"4","orgId":1,"state":"firing","title":"t"}`, 50, true},
		{"triple needs title or message", "", `{"alerts":[],"version":"4","orgId":1,"state":"ok"}`, 50, true},
		{"grafana-only alert key", "", `{"alerts":[{"ruleUID":"x"}],"version":"4"}`, 0, false},
		{"grafana-only alert key null", "", `{"alerts":[{"values":null}],"version":"4"}`, 0, false},
		{"grafana-only alert key empty", "", `{"alerts":[{"imageURL":""}],"version":"4"}`, 0, false},
		{"grafana-only key in the 5th alert", "", `{"alerts":[{},{},{},{},{"panelURL":"p"}],"version":"4"}`, 0, false},
		{"grafana-only key past the 5th alert is not looked at", "", `{"alerts":[{},{},{},{},{},{"panelURL":"p"}],"version":"4"}`, 50, true},

		// Grafana forwarded to Alertmanager: AM shape with grafana_folder labels.
		{"forwarded grafana alerts keep AM shape", "Alertmanager/0.35.1",
			`{"version":"4","alerts":[{"labels":{"grafana_folder":"Infra","alertname":"HighCPU"}}],"notification_reason":"x"}`, 100, true},
	}
	p := newParser()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			score, ok := p.Detect(source.NewRequest(hdr(tc.ua), []byte(tc.body)))
			assert.Equal(t, tc.score, score)
			assert.Equal(t, tc.ok, ok)
		})
	}
}

func TestDetect_BuildsMissingProbe(t *testing.T) {
	t.Parallel()
	score, ok := newParser().Detect(source.Request{Body: []byte(`{"alerts":[],"version":"4"}`)})
	assert.Equal(t, source.Confidence(50), score)
	assert.True(t, ok)
	_, ok = newParser().Detect(source.Request{})
	assert.False(t, ok)
}
