package alertmanager

import (
	"strings"

	"github.com/NoobforAl/alert-relay/internal/source"
)

// Detection signal weights.
const (
	scoreVersion4   source.Confidence = 50
	scoreAMOnlyKey  source.Confidence = 50
	scoreUserAgent  source.Confidence = 30
	scoreAlertsOnly source.Confidence = 10
	maxConfidence   source.Confidence = 100

	userAgentPrefix = "Alertmanager/"
	versionValue    = "4"
)

// grafanaAlertKeys are per-alert keys Alertmanager never emits.
var grafanaAlertKeys = []string{
	"silenceURL", "dashboardURL", "panelURL", "valueString", "values", "ruleUID", "imageURL",
}

// Detect scores req. It returns 0 when "alerts" is not an array
// or the body is Grafana-shaped; otherwise the sum of: version "4" (+50),
// top-level notification_reason or routeLabels (+50), User-Agent prefix
// "Alertmanager/" (+30), capped at 100. An alerts array with no other signal
// scores 10 (below source.MinConfidence). It is pure and cheap.
func (p *Parser) Detect(req source.Request) (source.Confidence, bool) {
	probe := req.Probe
	if probe == nil {
		probe = source.NewProbe(req.Body)
	}
	if !probe.Valid() || !probe.IsArray("alerts") || grafanaShaped(probe) {
		return 0, false
	}
	var score source.Confidence
	if v, ok := probe.String("version"); ok && v == versionValue {
		score += scoreVersion4
	}
	if probe.Has("notification_reason") || probe.Has("routeLabels") {
		score += scoreAMOnlyKey
	}
	if strings.HasPrefix(req.Header.Get("User-Agent"), userAgentPrefix) {
		score += scoreUserAgent
	}
	if score == 0 {
		score = scoreAlertsOnly
	}
	score = min(score, maxConfidence)
	return score, score >= source.MinConfidence
}

// grafanaShaped reports the two strong Grafana signals: the
// unified top-level triple (numeric orgId, state alerting|ok, title or
// message) or a Grafana-only per-alert key. Decision is by shape, never by
// labels (a Grafana alert forwarded to Alertmanager keeps AM shape).
func grafanaShaped(p source.Probe) bool {
	if p.IsNumber("orgId") {
		if state, ok := p.String("state"); ok && (state == "alerting" || state == "ok") &&
			(p.Has("title") || p.Has("message")) {
			return true
		}
	}
	return p.AnyAlertHasKey(grafanaAlertKeys...)
}
