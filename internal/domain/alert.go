// Package domain holds the normalized model shared by every layer.
// It depends on the standard library only.
package domain

import "time"

// SourceKind names an input format. Values are lower-case, stable, and used in
// URLs, the database and metric labels.
type SourceKind string

// The supported alert sources.
const (
	SourceGrafana      SourceKind = "grafana"
	SourceAlertmanager SourceKind = "alertmanager"
	// SourceAuto is valid only as an Endpoint setting. A parsed AlertGroup never
	// carries it: the parser that handled the request is always recorded.
	SourceAuto SourceKind = "auto"
)

// AlertStatus is the per-alert (and per-group) state.
type AlertStatus string

// The alert states.
const (
	StatusFiring   AlertStatus = "firing"
	StatusResolved AlertStatus = "resolved"
)

// Alert is one normalized alert. Optional, source-specific fields are plain
// zero values when absent ("" / nil / 0 / zero time); templates never see
// pointers or nil-vs-empty distinctions.
type Alert struct {
	Status      AlertStatus
	Labels      map[string]string // never nil after parsing
	Annotations map[string]string // never nil after parsing
	StartsAt    time.Time         // zero if the sender omitted or sent garbage
	// EndsAt is the zero time.Time while the alert has not ended. The parsers
	// map "0001-01-01T00:00:00Z" (Alertmanager and Grafana "not resolved"
	// marker) and any year <= 1 to the zero value.
	EndsAt       time.Time
	GeneratorURL string
	Fingerprint  string // sender fingerprint; may be "" (dedupe.Fingerprint derives a stable one)

	// Grafana-only (empty for Alertmanager).
	SilenceURL   string
	DashboardURL string
	PanelURL     string
	ImageURL     string
	ValueString  string
	RuleUID      string
	Values       map[string]float64 // nil when absent
	OrgID        int64              // 0 when absent
}

// Ended reports whether the alert carries a real end time.
func (a Alert) Ended() bool { return !a.EndsAt.IsZero() }

// AlertGroup is one webhook request in normalized form.
type AlertGroup struct {
	Source SourceKind
	// Format is the concrete wire format the parser recognised:
	// "grafana-unified", "grafana-legacy", "alertmanager-v4", "generic-am"
	// (fallback parser for unrecognised-but-alertmanager-shaped bodies).
	Format string

	Receiver          string
	Status            AlertStatus
	GroupKey          string
	GroupLabels       map[string]string
	CommonLabels      map[string]string
	CommonAnnotations map[string]string
	ExternalURL       string
	Version           string
	// TruncatedAlerts is the number of alerts the sender dropped (max_alerts /
	// maxAlerts) plus any alerts the relay dropped at ingest.max_alerts.
	TruncatedAlerts int
	Alerts          []Alert

	// Alertmanager-only.
	NotificationReason string            // "" for old versions
	RouteLabels        map[string]string // nil when absent

	// Grafana-only.
	OrgID   int64  // 0 when absent
	Title   string // sender-rendered title; "" for Alertmanager
	State   string // "alerting" | "ok" | legacy states
	Message string // sender-rendered message

	ReceivedAt time.Time

	// Tags are the effective webhook tags of the request (endpoint defaults,
	// URL args and X-Alert-Relay-Tag-* headers, already validated). They are
	// set by the pipeline after parsing, not by a parser. nil when none.
	Tags map[string]string `json:",omitempty"`
}

// Counts returns the number of firing and resolved alerts in g.Alerts.
func (g AlertGroup) Counts() (firing, resolved int) {
	for _, a := range g.Alerts {
		if a.Status == StatusResolved {
			resolved++
		} else {
			firing++
		}
	}
	return firing, resolved
}
