package render

import (
	"maps"
	"sort"
	"strings"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// Data is the root object of every template ("."). Template safety rests on
// one rule: every type reachable from Data is plain data. Only string, bool,
// integer and float fields, slices, string-keyed maps and nested structs are
// allowed. No methods, no pointers, no interfaces, no funcs, no time.Time.
// TestDataIsPlain walks the type graph with reflect and fails otherwise.
type Data struct {
	Source             string // "grafana" | "alertmanager"
	Format             string // "grafana-unified" | "grafana-legacy" | "alertmanager-v4" | "generic-am"
	Status             string // "firing" if any alert of this (sub)group fires, else "resolved"
	Title              string // sender title (Grafana) or the computed default (see 6.2)
	Message            string // Grafana message, "" otherwise
	State              string // Grafana state, "" otherwise
	Receiver           string
	GroupKey           string
	ExternalURL        string
	Version            string
	NotificationReason string // Alertmanager >= 0.32, else ""
	OrgID              int64  // Grafana, 0 otherwise

	GroupLabels       map[string]string
	CommonLabels      map[string]string
	CommonAnnotations map[string]string
	RouteLabels       map[string]string // Alertmanager >= 0.34, else empty
	// Tags are the webhook tags of this request ({{ .Tags.env }}): endpoint
	// defaults, URL args and X-Alert-Relay-Tag-* headers. Untrusted like
	// labels (escaped by the dialect); a missing tag renders as "".
	Tags map[string]string

	Counts Counts // over ALL alerts of the (sub)group, not only the shown ones

	Alerts   []AlertData // shown alerts, sorted: firing first, then severity, stable
	Firing   []AlertData // shown alerts with Status == "firing"
	Resolved []AlertData // shown alerts with Status == "resolved"

	Hidden    int  // alerts omitted by length fitting
	Truncated int  // alerts dropped by the sender (max_alerts/maxAlerts) or by ingest.max_alerts
	More      int  // Hidden + Truncated: the "and N more" number
	Compact   bool // true during the compact fitting pass: drop optional sections

	Endpoint EndpointData
	Now      string // RFC 3339 UTC
	NowUnix  int64
	Timezone string // effective IANA zone name used by date helpers
}

// Counts are the alert counts of the whole (sub)group.
type Counts struct {
	Firing   int
	Resolved int
	Total    int
}

// EndpointData is the only endpoint information exposed to templates.
type EndpointData struct {
	ID   string
	Name string
}

// AlertData is one alert as templates see it. Optional source-specific
// fields are "" / 0 / empty map when absent.
type AlertData struct {
	Index       int // 1-based position among the shown alerts
	Status      string
	Name        string // labels.alertname, else annotations.summary, else "alert"
	Labels      map[string]string
	Annotations map[string]string

	StartsAt        string // RFC 3339 UTC, "" if unknown
	StartsAtUnix    int64  // 0 if unknown
	EndsAt          string // "" while not ended
	EndsAtUnix      int64  // 0 while not ended
	Ended           bool
	DurationSeconds int64 // ended: EndsAt-StartsAt; firing: Now-StartsAt; 0 if StartsAt unknown

	GeneratorURL string
	Fingerprint  string

	// Grafana only.
	SilenceURL   string
	DashboardURL string
	PanelURL     string
	ImageURL     string
	ValueString  string
	RuleUID      string
	Values       map[string]float64
}

// KV is one sorted label entry returned by the sorted helper.
type KV struct {
	Key   string
	Value string
}

// Markup is text that is already valid in the target dialect. It is the only
// type the automatic output escaper passes through unchanged. It has no methods.
type Markup string

// maxExposedAlerts is the most alerts one render pass exposes to a template.
const maxExposedAlerts = 200

// severityRank orders alerts for "and N more" hiding: critical first.
func severityRank(sev string) int {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "critical":
		return 0
	case "error":
		return 1
	case "warning":
		return 2
	case "info":
		return 3
	default:
		return 4
	}
}

func orEmpty(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func rfc3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// alertName implements labels.alertname, else annotations.summary, else "alert".
func alertName(a domain.Alert) string {
	if v := a.Labels["alertname"]; v != "" {
		return v
	}
	if v := a.Annotations["summary"]; v != "" {
		return v
	}
	return "alert"
}

func toAlertData(a domain.Alert, now time.Time) AlertData {
	status := string(domain.StatusFiring)
	if a.Status == domain.StatusResolved {
		status = string(domain.StatusResolved)
	}
	ad := AlertData{
		Status:       status,
		Name:         alertName(a),
		Labels:       orEmpty(a.Labels),
		Annotations:  orEmpty(a.Annotations),
		StartsAt:     rfc3339(a.StartsAt),
		StartsAtUnix: unixOrZero(a.StartsAt),
		EndsAt:       rfc3339(a.EndsAt),
		EndsAtUnix:   unixOrZero(a.EndsAt),
		Ended:        a.Ended(),
		GeneratorURL: a.GeneratorURL,
		Fingerprint:  a.Fingerprint,
		SilenceURL:   a.SilenceURL,
		DashboardURL: a.DashboardURL,
		PanelURL:     a.PanelURL,
		ImageURL:     a.ImageURL,
		ValueString:  a.ValueString,
		RuleUID:      a.RuleUID,
		Values:       map[string]float64{},
	}
	maps.Copy(ad.Values, a.Values)
	if !a.StartsAt.IsZero() {
		end := now
		if a.Ended() {
			end = a.EndsAt
		}
		if d := int64(end.Sub(a.StartsAt) / time.Second); d > 0 {
			ad.DurationSeconds = d
		}
	}
	return ad
}

// sortAlerts orders alerts: firing before resolved, then by severity rank,
// then sender order (stable).
func sortAlerts(alerts []AlertData) {
	sort.SliceStable(alerts, func(i, j int) bool {
		fi, fj := alerts[i].Status == string(domain.StatusFiring), alerts[j].Status == string(domain.StatusFiring)
		if fi != fj {
			return fi
		}
		return severityRank(alerts[i].Labels["severity"]) < severityRank(alerts[j].Labels["severity"])
	})
}

// defaultTitle computes the Alertmanager-style title: [FIRING:N],
// [RESOLVED:M] or [FIRING:N, RESOLVED:M], then the group-label values (sorted
// by label name) joined by a space, or the first alert's name when the group
// has no labels.
func defaultTitle(c Counts, groupLabels map[string]string, alerts []AlertData) string {
	var head string
	switch {
	case c.Firing > 0 && c.Resolved > 0:
		head = "[FIRING:" + itoa(c.Firing) + ", RESOLVED:" + itoa(c.Resolved) + "]"
	case c.Resolved > 0:
		head = "[RESOLVED:" + itoa(c.Resolved) + "]"
	default:
		head = "[FIRING:" + itoa(c.Firing) + "]"
	}
	keys := make([]string, 0, len(groupLabels))
	for k := range groupLabels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	vals := make([]string, 0, len(keys))
	for _, k := range keys {
		vals = append(vals, groupLabels[k])
	}
	tail := strings.Join(vals, " ")
	if tail == "" {
		if len(alerts) > 0 {
			tail = alerts[0].Name
		} else {
			tail = "alert"
		}
	}
	return head + " " + tail
}

func itoa(n int) string {
	return formatInt(int64(n))
}

// prepared holds everything of a group that does not change between fitting
// passes.
type prepared struct {
	base   Data        // Alerts, Firing, Resolved, Hidden, More, Compact unset
	alerts []AlertData // all alerts, sorted
}

// prepare converts a group into template data. now and loc must be resolved.
func prepare(r Request, now time.Time, loc *time.Location) prepared {
	g := r.Group
	all := make([]AlertData, len(g.Alerts))
	for i, a := range g.Alerts {
		all[i] = toAlertData(a, now)
	}
	sortAlerts(all)
	for i := range all {
		all[i].Index = i + 1
	}
	firing, resolved := g.Counts()
	counts := Counts{Firing: firing, Resolved: resolved, Total: len(all)}

	status := string(domain.StatusResolved)
	switch {
	case firing > 0:
		status = string(domain.StatusFiring)
	case len(all) == 0 && g.Status == domain.StatusFiring:
		status = string(domain.StatusFiring)
	}

	title := g.Title
	if strings.TrimSpace(title) == "" {
		title = defaultTitle(counts, g.GroupLabels, all)
	}

	return prepared{
		alerts: all,
		base: Data{
			Source:             string(g.Source),
			Format:             g.Format,
			Status:             status,
			Title:              title,
			Message:            g.Message,
			State:              g.State,
			Receiver:           g.Receiver,
			GroupKey:           g.GroupKey,
			ExternalURL:        g.ExternalURL,
			Version:            g.Version,
			NotificationReason: g.NotificationReason,
			OrgID:              g.OrgID,
			GroupLabels:        orEmpty(g.GroupLabels),
			CommonLabels:       orEmpty(g.CommonLabels),
			CommonAnnotations:  orEmpty(g.CommonAnnotations),
			RouteLabels:        orEmpty(g.RouteLabels),
			Tags:               cloneTags(g.Tags),
			Counts:             counts,
			Truncated:          max(g.TruncatedAlerts, 0),
			Endpoint:           EndpointData{ID: r.Endpoint.ID, Name: r.Endpoint.Name},
			Now:                now.UTC().Format(time.RFC3339),
			NowUnix:            now.Unix(),
			Timezone:           loc.String(),
		},
	}
}

// pass returns the Data of one render pass showing the first k alerts.
func (p prepared) pass(k int, compact bool) Data {
	d := p.base
	d.Alerts = p.alerts[:k:k]
	for _, a := range d.Alerts {
		if a.Status == string(domain.StatusResolved) {
			d.Resolved = append(d.Resolved, a)
		} else {
			d.Firing = append(d.Firing, a)
		}
	}
	d.Hidden = len(p.alerts) - k
	d.More = d.Hidden + d.Truncated
	d.Compact = compact
	return d
}

// cloneTags copies the request tags so a template (or a helper) can never
// change the group's map. The result is never nil.
func cloneTags(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	maps.Copy(out, m)
	return out
}
