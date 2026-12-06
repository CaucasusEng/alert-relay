package grafana

import (
	"github.com/NoobforAl/alert-relay/internal/source"
)

// Detection signal weights.
const (
	scoreLegacy     source.Confidence = 90
	scoreTopLevel   source.Confidence = 60
	scoreAlertKeys  source.Confidence = 50
	scoreVersion1   source.Confidence = 10
	scoreUserAgent  source.Confidence = 25
	scoreSignature  source.Confidence = 15
	maxConfidence   source.Confidence = 100
	outcomeLegacy                     = "grafana-legacy"
	userAgentValue                    = "Grafana"
	signatureHeader                   = "X-Grafana-Alerting-Signature"
	versionValue                      = "1"
	stateAlerting                     = "alerting"
	stateOK                           = "ok"
)

// alertKeys are per-alert keys that only Grafana emits (presence counts, even
// null or empty).
var alertKeys = []string{
	"silenceURL", "dashboardURL", "panelURL", "valueString", "values", "ruleUID", "imageURL",
}

// Detect scores req (additive, capped at 100, ok iff >= 50):
// the legacy shape returns 90 at once; otherwise numeric orgId with state
// alerting|ok and a title or message (+60), a Grafana-only key in the first 5
// alerts (+50), version "1" with an alerts array (+10), User-Agent "Grafana"
// (+25) and the X-Grafana-Alerting-Signature header (+15). It is pure and cheap.
func (p *Parser) Detect(req source.Request) (source.Confidence, bool) {
	probe := req.Probe
	if probe == nil {
		probe = source.NewProbe(req.Body)
	}
	if !probe.Valid() {
		return 0, false
	}
	if isLegacy(probe) {
		return scoreLegacy, true
	}
	var score source.Confidence
	if state, ok := probe.String("state"); probe.IsNumber("orgId") && ok &&
		(state == stateAlerting || state == stateOK) && (probe.Has("title") || probe.Has("message")) {
		score += scoreTopLevel
	}
	if probe.AnyAlertHasKey(alertKeys...) {
		score += scoreAlertKeys
	}
	if v, ok := probe.String("version"); ok && v == versionValue && probe.IsArray("alerts") {
		score += scoreVersion1
	}
	if req.Header.Get("User-Agent") == userAgentValue {
		score += scoreUserAgent
	}
	if _, ok := req.Header[signatureHeader]; ok {
		score += scoreSignature
	}
	score = min(score, maxConfidence)
	return score, score >= source.MinConfidence
}

// DetectOutcome implements source.OutcomeNamer: a winning legacy-shaped body
// is reported as "grafana-legacy", everything else keeps the source name.
func (p *Parser) DetectOutcome(req source.Request) string {
	probe := req.Probe
	if probe == nil {
		probe = source.NewProbe(req.Body)
	}
	if probe.Valid() && isLegacy(probe) {
		return outcomeLegacy
	}
	return ""
}

// isLegacy is the legacy-alerting shape: no alerts key, a numeric
// ruleId, and evalMatches or ruleName present.
func isLegacy(p source.Probe) bool {
	return !p.Has("alerts") && p.IsNumber("ruleId") && (p.Has("evalMatches") || p.Has("ruleName"))
}
