package grafana

import (
	"encoding/json"

	"github.com/NoobforAl/alert-relay/internal/source"
)

// wireGroup is Grafana's webhookMessage (receivers/webhook/v1 plus
// templates.ExtendedData). Every field uses a tolerant type, so no wire value
// can fail decoding; unknown fields (appVersion,...) are ignored.
type wireGroup struct {
	Receiver          source.FlexString `json:"receiver"`
	Status            source.FlexString `json:"status"`
	Alerts            json.RawMessage   `json:"alerts"`
	GroupLabels       source.StringMap  `json:"groupLabels"`
	CommonLabels      source.StringMap  `json:"commonLabels"`
	CommonAnnotations source.StringMap  `json:"commonAnnotations"`
	ExternalURL       source.FlexString `json:"externalURL"`
	Version           source.FlexString `json:"version"`
	GroupKey          source.FlexString `json:"groupKey"`
	TruncatedAlerts   source.FlexInt64  `json:"truncatedAlerts"`
	OrgID             source.FlexInt64  `json:"orgId"`
	Title             source.FlexString `json:"title"`
	State             source.FlexString `json:"state"`
	Message           source.FlexString `json:"message"`
}

// wireAlert is Grafana's ExtendedAlert. embeddedImage and enrichments are
// deliberately not mapped.
type wireAlert struct {
	Status       source.FlexString `json:"status"`
	Labels       source.StringMap  `json:"labels"`
	Annotations  source.StringMap  `json:"annotations"`
	StartsAt     source.FlexTime   `json:"startsAt"`
	EndsAt       source.FlexTime   `json:"endsAt"`
	GeneratorURL source.FlexString `json:"generatorURL"`
	Fingerprint  source.FlexString `json:"fingerprint"`
	SilenceURL   source.FlexString `json:"silenceURL"`
	DashboardURL source.FlexString `json:"dashboardURL"`
	PanelURL     source.FlexString `json:"panelURL"`
	ImageURL     source.FlexString `json:"imageURL"`
	RuleUID      source.FlexString `json:"ruleUID"`
	ValueString  source.FlexString `json:"valueString"`
	Values       json.RawMessage   `json:"values"`
	OrgID        source.FlexInt64  `json:"orgId"`
}

// wireLegacy is the legacy dashboard-alerting body (Grafana <= 10.x).
type wireLegacy struct {
	Title       source.FlexString `json:"title"`
	RuleID      source.FlexInt64  `json:"ruleId"`
	RuleName    source.FlexString `json:"ruleName"`
	State       source.FlexString `json:"state"`
	EvalMatches json.RawMessage   `json:"evalMatches"`
	OrgID       source.FlexInt64  `json:"orgId"`
	DashboardID source.FlexInt64  `json:"dashboardId"`
	PanelID     source.FlexInt64  `json:"panelId"`
	Tags        source.StringMap  `json:"tags"`
	RuleURL     source.FlexString `json:"ruleUrl"`
	ImageURL    source.FlexString `json:"imageUrl"`
	Message     source.FlexString `json:"message"`
}

// wireMatch is one legacy evalMatches element. The value is nullable.
type wireMatch struct {
	Value  json.RawMessage   `json:"value"`
	Metric source.FlexString `json:"metric"`
}
