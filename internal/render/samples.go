package render

import (
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// sampleNow is the clock of the Validate dry run.
var sampleNow = time.Date(2026, 12, 4, 9, 10, 0, 0, time.UTC)

// sampleGroups returns the built-in groups Validate dry-runs a template
// against: one Alertmanager-shaped and one Grafana-shaped group, both with a
// firing and a resolved alert and every optional field populated, so struct
// field typos fail at save time.
func sampleGroups() []domain.AlertGroup {
	start := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	am := domain.AlertGroup{
		Source:             domain.SourceAlertmanager,
		Format:             "alertmanager-v4",
		Receiver:           "team-ops-webhook",
		Status:             domain.StatusFiring,
		GroupKey:           `{}:{alertname="DiskSpaceLow"}`,
		GroupLabels:        map[string]string{"alertname": "DiskSpaceLow"},
		CommonLabels:       map[string]string{"alertname": "DiskSpaceLow", "job": "node"},
		CommonAnnotations:  map[string]string{"summary": "Less than 10% disk space left"},
		RouteLabels:        map[string]string{},
		ExternalURL:        "http://alertmanager.example.com:9093",
		Version:            "4",
		NotificationReason: "some alerts resolved",
		TruncatedAlerts:    1,
		ReceivedAt:         sampleNow,
		Alerts: []domain.Alert{
			{
				Status:       domain.StatusFiring,
				Labels:       map[string]string{"alertname": "DiskSpaceLow", "instance": "db-01:9100", "job": "node", "severity": "critical"},
				Annotations:  map[string]string{"summary": "Less than 10% disk space left", "description": "Filesystem on db-01:9100 is almost full."},
				StartsAt:     start,
				GeneratorURL: "http://prometheus.example.com:9090/graph?g0.expr=up&g0.tab=1",
				Fingerprint:  "4d8a2e6b10c93f57",
			},
			{
				Status:       domain.StatusResolved,
				Labels:       map[string]string{"alertname": "DiskSpaceLow", "instance": "db-03:9100", "job": "node", "severity": "warning"},
				Annotations:  map[string]string{"summary": "Less than 10% disk space left"},
				StartsAt:     start,
				EndsAt:       start.Add(7 * time.Minute),
				GeneratorURL: "http://prometheus.example.com:9090/graph?g0.expr=up&g0.tab=1",
				Fingerprint:  "6fac408d32eb5179",
			},
		},
	}
	grafana := domain.AlertGroup{
		Source:            domain.SourceGrafana,
		Format:            "grafana-unified",
		Receiver:          "grafana-webhook",
		Status:            domain.StatusFiring,
		GroupKey:          `{}:{alertname="HighCPU"}`,
		GroupLabels:       map[string]string{"alertname": "HighCPU"},
		CommonLabels:      map[string]string{"alertname": "HighCPU", "grafana_folder": "Infra"},
		CommonAnnotations: map[string]string{},
		ExternalURL:       "https://grafana.example.com/",
		Version:           "1",
		OrgID:             1,
		Title:             "[FIRING:1, RESOLVED:1] HighCPU",
		State:             "alerting",
		Message:           "**Firing**\n\nCPU is high.",
		ReceivedAt:        sampleNow,
		Alerts: []domain.Alert{
			{
				Status:       domain.StatusFiring,
				Labels:       map[string]string{"alertname": "HighCPU", "grafana_folder": "Infra", "severity": "error"},
				Annotations:  map[string]string{"summary": "CPU above 90%", "description": "Sustained CPU usage."},
				StartsAt:     start,
				GeneratorURL: "https://grafana.example.com/alerting/grafana/uid1/view?orgId=1",
				Fingerprint:  "aa11bb22cc33dd44",
				SilenceURL:   "https://grafana.example.com/alerting/silence/new?orgId=1",
				DashboardURL: "https://grafana.example.com/d/dash1",
				PanelURL:     "https://grafana.example.com/d/dash1?viewPanel=2",
				ImageURL:     "https://grafana.example.com/img/1.png",
				ValueString:  "[ var='B' labels={host=a} value=93.5 ]",
				RuleUID:      "uid1",
				Values:       map[string]float64{"B": 93.5},
				OrgID:        1,
			},
			{
				Status:      domain.StatusResolved,
				Labels:      map[string]string{"alertname": "HighCPU", "grafana_folder": "Infra"},
				Annotations: map[string]string{},
				StartsAt:    start,
				EndsAt:      start.Add(3 * time.Minute),
				Fingerprint: "ee55ff66aa77bb88",
				RuleUID:     "uid1",
			},
		},
	}
	return []domain.AlertGroup{am, grafana}
}
