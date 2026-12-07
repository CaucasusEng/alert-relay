package app

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// demoFS holds small copies of the repository fixtures (testdata/ is not part of
// the binary). They are the bases of every demo payload: the real parsers read
// what these functions produce, exactly as they read a Grafana or Alertmanager
// request.
//
//go:embed demodata/*.json
var demoFS embed.FS

// demoFixtureBase is the base time of the fixtures (testdata/README.md); shifted
// fixtures move their timestamps by event time minus this.
var demoFixtureBase = time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

// zeroTime is the "not resolved" marker both senders use in endsAt.
const zeroTime = "0001-01-01T00:00:00Z"

// demoAlert describes one alert of a generated payload.
type demoAlert struct {
	Name, Instance, Job, Severity string
	Summary, Description, Folder  string
	Value                         float64
	Start                         time.Time
	// End is the zero time while the alert fires.
	End time.Time
}

func (a demoAlert) resolved() bool { return !a.End.IsZero() }

func loadDemoFixture(name string) map[string]any {
	raw, err := demoFS.ReadFile("demodata/" + name)
	if err != nil {
		panic("app: missing embedded demo fixture " + name) // a build-time invariant: the file is embedded
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		panic("app: invalid embedded demo fixture " + name)
	}
	return m
}

func marshalDemo(v any) []byte {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		panic("app: cannot encode demo payload") // maps of strings and numbers always encode
	}
	return b
}

// cloneJSON deep-copies a decoded JSON object. It never returns nil.
func cloneJSON(m map[string]any) map[string]any {
	var out map[string]any
	if b, err := json.Marshal(m); err == nil {
		_ = json.Unmarshal(b, &out)
	}
	if out == nil {
		out = map[string]any{}
	}
	return out
}

func rfc(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func fingerprintOf(labels map[string]any) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		_, _ = fmt.Fprintf(h, "%s=%v\n", k, labels[k]) // a hash.Hash write never returns an error
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// intersect keeps the entries every map agrees on (commonLabels, commonAnnotations).
func intersect(maps []map[string]any) map[string]any {
	out := map[string]any{}
	if len(maps) == 0 {
		return out
	}
	for k, v := range maps[0] {
		same := true
		for _, m := range maps[1:] {
			if m[k] != v {
				same = false
				break
			}
		}
		if same {
			out[k] = v
		}
	}
	return out
}

// demoPayload builds a Grafana or Alertmanager webhook body for the alerts,
// starting from the embedded firing fixture of that source so every field the
// real sender includes is present.
func demoPayload(kind domain.SourceKind, alerts ...demoAlert) []byte {
	if kind == domain.SourceGrafana {
		return buildGrafana(alerts)
	}
	return buildAlertmanager(alerts)
}

func buildAlertmanager(in []demoAlert) []byte {
	if len(in) == 0 {
		return nil
	}
	m := loadDemoFixture("alertmanager_firing.json")
	tpl, _ := m["alerts"].([]any)[0].(map[string]any)
	var alerts []any
	var labelSets, annSets []map[string]any
	anyFiring := false
	for _, a := range in {
		al := cloneJSON(tpl)
		labels := map[string]any{"alertname": a.Name, "instance": a.Instance, "job": a.Job, "severity": a.Severity}
		ann := map[string]any{"summary": a.Summary, "description": a.Description}
		al["labels"], al["annotations"] = labels, ann
		al["fingerprint"] = fingerprintOf(labels)
		al["startsAt"] = rfc(a.Start)
		if a.resolved() {
			al["status"], al["endsAt"] = string(domain.StatusResolved), rfc(a.End)
		} else {
			al["status"], al["endsAt"] = string(domain.StatusFiring), zeroTime
			anyFiring = true
		}
		al["generatorURL"] = "http://prometheus.example.com:9090/graph?g0.expr=" + url.QueryEscape(a.Name) + "&g0.tab=1"
		alerts = append(alerts, al)
		labelSets = append(labelSets, labels)
		annSets = append(annSets, ann)
	}
	names := map[string]bool{}
	for _, a := range in {
		names[a.Name] = true
	}
	mixed := len(names) > 1
	if mixed { // grouped by cluster instead of alertname
		for _, al := range alerts {
			al.(map[string]any)["labels"].(map[string]any)["cluster"] = "prod-eu"
		}
		for _, l := range labelSets {
			l["cluster"] = "prod-eu"
		}
	}
	status, reason := string(domain.StatusResolved), "all alerts resolved"
	if anyFiring {
		status, reason = string(domain.StatusFiring), "first notification"
	}
	common := intersect(labelSets)
	m["alerts"], m["status"], m["notification_reason"] = alerts, status, reason
	m["commonLabels"], m["commonAnnotations"] = common, intersect(annSets)
	name := in[0].Name
	m["groupLabels"] = map[string]any{"alertname": name}
	m["groupKey"] = fmt.Sprintf(`{}:{alertname=%q}`, name)
	if mixed {
		m["commonLabels"] = intersect(labelSets)
		m["groupLabels"] = map[string]any{"cluster": "prod-eu"}
		m["groupKey"] = `{}:{cluster="prod-eu"}`
	}
	return marshalDemo(m)
}

func buildGrafana(in []demoAlert) []byte {
	if len(in) == 0 {
		return nil
	}
	m := loadDemoFixture("grafana_firing.json")
	tpl, _ := m["alerts"].([]any)[0].(map[string]any)
	var alerts []any
	var labelSets, annSets []map[string]any
	var msg strings.Builder
	firing := 0
	for _, a := range in {
		al := cloneJSON(tpl)
		labels := map[string]any{"alertname": a.Name, "grafana_folder": a.Folder, "instance": a.Instance, "severity": a.Severity}
		ann := map[string]any{"summary": a.Summary, "description": a.Description}
		uid := "demo" + fingerprintOf(map[string]any{"alertname": a.Name})[:10]
		al["labels"], al["annotations"] = labels, ann
		al["fingerprint"] = fingerprintOf(labels)
		al["startsAt"] = rfc(a.Start)
		state := "Firing"
		if a.resolved() {
			al["status"], al["endsAt"] = string(domain.StatusResolved), rfc(a.End)
			state = "Resolved"
		} else {
			al["status"], al["endsAt"] = string(domain.StatusFiring), zeroTime
			firing++
		}
		al["ruleUID"] = uid
		al["generatorURL"] = "https://grafana.example.com/alerting/grafana/" + uid + "/view?orgId=1"
		al["silenceURL"] = "https://grafana.example.com/alerting/silence/new?alertmanager=grafana&matcher=__alert_rule_uid__%3D" + uid + "&orgId=1"
		al["values"] = map[string]any{"B": a.Value, "C": 1}
		al["valueString"] = fmt.Sprintf("[ var='B' labels={instance=%s} value=%v ], [ var='C' labels={instance=%s} value=1 ]", a.Instance, a.Value, a.Instance)
		alerts = append(alerts, al)
		labelSets = append(labelSets, labels)
		annSets = append(annSets, ann)
		fmt.Fprintf(&msg, "**%s**\n\nValue: B=%v, C=1\nLabels:\n - alertname = %s\n - grafana_folder = %s\n - instance = %s\n - severity = %s\nAnnotations:\n - description = %s\n - summary = %s\nSource: %s\n\n",
			state, a.Value, a.Name, a.Folder, a.Instance, a.Severity, a.Description, a.Summary, al["generatorURL"])
	}
	name, folder := in[0].Name, in[0].Folder
	title := fmt.Sprintf("[FIRING:%d] %s (%s %s %s)", firing, name, folder, in[0].Instance, in[0].Severity)
	status, st := string(domain.StatusFiring), "alerting"
	if firing == 0 {
		status, st = string(domain.StatusResolved), "ok"
		title = fmt.Sprintf("[RESOLVED] %s (%s %s %s)", name, folder, in[0].Instance, in[0].Severity)
	}
	m["alerts"], m["status"], m["state"] = alerts, status, st
	m["commonLabels"], m["commonAnnotations"] = intersect(labelSets), intersect(annSets)
	m["groupLabels"] = map[string]any{"alertname": name}
	m["groupKey"] = fmt.Sprintf(`{}:{alertname=%q}`, name)
	m["title"], m["message"] = title, msg.String()
	return marshalDemo(m)
}

// shiftedFixture returns an embedded fixture with its timestamps moved so the
// fixture's base time becomes at (a real sender would have sent it then).
func shiftedFixture(name string, at time.Time) []byte {
	delta := at.UTC().Sub(demoFixtureBase)
	var v any = loadDemoFixture(name)
	shiftTimes(v, delta)
	return marshalDemo(v)
}

func shiftTimes(v any, d time.Duration) {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if s, ok := val.(string); ok && (k == "startsAt" || k == "endsAt") {
				if t, err := time.Parse(time.RFC3339, s); err == nil && t.Year() > 1 {
					x[k] = rfc(t.Add(d))
				}
				continue
			}
			shiftTimes(val, d)
		}
	case []any:
		for _, e := range x {
			shiftTimes(e, d)
		}
	}
}

// Malformed bodies for the invalid (400) and unrecognized (422) request outcomes.
var (
	demoBodyInvalid      = []byte(`{"receiver": "team-ops-webhook", "status": "firing", "alerts": [{"status": "firing", "labels": {"alertname": "HighCPU"`)
	demoBodyUnrecognized = []byte(`{"event": "deploy_finished", "service": "web", "version": "2026.12.3", "ok": true}`)
)
