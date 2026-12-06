package grafana

import (
	"cmp"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/source"
)

// Wire formats reported in domain.AlertGroup.Format.
const (
	// FormatUnified is the unified alerting webhook payload (version "1").
	FormatUnified = "grafana-unified"
	// FormatLegacy is the legacy dashboard-alerting payload (single alert).
	FormatLegacy = "grafana-legacy"
)

// DefaultMaxAlerts is the relay-side alert cap (ingest.max_alerts default).
const DefaultMaxAlerts = 500

// Parser parses Grafana webhook payloads, unified and legacy. The zero value
// is not usable; call New. A Parser is immutable and safe for concurrent use.
type Parser struct {
	maxAlerts int
	now       func() time.Time
	log       *slog.Logger
}

var (
	_ source.Source       = (*Parser)(nil)
	_ source.OutcomeNamer = (*Parser)(nil)
	_ source.Guided       = (*Parser)(nil)
)

// ParserOption configures New.
type ParserOption func(*Parser)

// WithMaxAlerts sets the relay-side cap (ingest.max_alerts); values below 1
// keep DefaultMaxAlerts. Alerts beyond the cap are dropped and added to
// TruncatedAlerts.
func WithMaxAlerts(n int) ParserOption {
	return func(p *Parser) {
		if n >= 1 {
			p.maxAlerts = n
		}
	}
}

// WithClock sets the clock used for AlertGroup.ReceivedAt and for deriving a
// missing alert status (default time.Now).
func WithClock(now func() time.Time) ParserOption {
	return func(p *Parser) {
		if now != nil {
			p.now = now
		}
	}
}

// WithLogger sets the logger for the relay-truncation warning (default: none).
func WithLogger(l *slog.Logger) ParserOption {
	return func(p *Parser) { p.log = l }
}

// New returns a Grafana parser.
func New(opts ...ParserOption) *Parser {
	p := &Parser{maxAlerts: DefaultMaxAlerts, now: time.Now}
	for _, o := range opts {
		o(p)
	}
	return p
}

// Name returns domain.SourceGrafana.
func (p *Parser) Name() domain.SourceKind { return domain.SourceGrafana }

// Parse converts a Grafana webhook body into the normalized model. A body
// with an "alerts" array is the unified payload; a body of the legacy shape
// is the legacy payload. It returns source.ErrInvalidPayload
// (empty, not JSON, not an object) or source.ErrUnrecognized (an object that is
// neither, for example a custom payload template), both wrapped. The headers
// are not used.
func (p *Parser) Parse(body []byte, _ http.Header) (domain.AlertGroup, error) {
	obj, err := source.CheckObject(body)
	if err != nil {
		return domain.AlertGroup{}, err
	}
	probe := source.NewProbe(obj)
	switch {
	case probe.IsArray("alerts"):
		return p.parseUnified(obj)
	case isLegacy(probe):
		return p.parseLegacy(obj)
	}
	return domain.AlertGroup{}, fmt.Errorf("%w: neither an alerts array nor the legacy shape", source.ErrUnrecognized)
}

func (p *Parser) parseUnified(obj []byte) (domain.AlertGroup, error) {
	var w wireGroup
	if err := json.Unmarshal(obj, &w); err != nil {
		// Unreachable: every wire field tolerates any JSON value. Fails closed.
		return domain.AlertGroup{}, fmt.Errorf("%w: decode failed", source.ErrInvalidPayload)
	}
	raws, ok := source.ArrayElements(w.Alerts)
	if !ok {
		return domain.AlertGroup{}, fmt.Errorf("%w: no alerts array", source.ErrUnrecognized)
	}

	received := p.now().UTC()
	g := domain.AlertGroup{
		Source:            domain.SourceGrafana,
		Format:            FormatUnified,
		Receiver:          w.Receiver.String(),
		GroupKey:          w.GroupKey.String(),
		GroupLabels:       w.GroupLabels.Map(),
		CommonLabels:      w.CommonLabels.Map(),
		CommonAnnotations: w.CommonAnnotations.Map(),
		ExternalURL:       w.ExternalURL.String(),
		Version:           w.Version.String(),
		OrgID:             w.OrgID.Int64(),
		Title:             w.Title.String(),
		State:             w.State.String(),
		Message:           w.Message.String(),
		ReceivedAt:        received,
	}
	truncated := source.ClampCount(w.TruncatedAlerts.Int64())
	groupStatus, groupValid := source.NormalizeStatus(w.Status.String())

	kept := raws
	dropped := 0
	if len(raws) > p.maxAlerts {
		kept = raws[:p.maxAlerts]
		dropped = len(raws) - p.maxAlerts
	}
	g.Alerts = make([]domain.Alert, 0, len(kept))
	for _, raw := range kept {
		var wa wireAlert
		if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &wa) != nil {
			continue // not an alert object; nothing to normalise
		}
		g.Alerts = append(g.Alerts, normalizeAlert(wa, groupStatus, groupValid, received))
	}
	if dropped > 0 && p.log != nil {
		p.log.Warn("alerts truncated at ingest limit",
			"source", string(domain.SourceGrafana),
			"kept", len(kept), "dropped", dropped)
	}
	g.TruncatedAlerts = int(min(int64(truncated)+int64(dropped), source.MaxCount))

	if groupValid {
		g.Status = groupStatus
	} else {
		g.Status = source.GroupStatusFromAlerts(g.Alerts)
	}
	return g, nil
}

// normalizeAlert maps one unified alert. The per-alert orgId is
// taken as sent (0 when absent); the group value stays on AlertGroup.OrgID.
func normalizeAlert(w wireAlert, groupStatus domain.AlertStatus, groupValid bool, received time.Time) domain.Alert {
	a := domain.Alert{
		Labels:       w.Labels.Map(),
		Annotations:  w.Annotations.Map(),
		StartsAt:     w.StartsAt.Time(),
		EndsAt:       w.EndsAt.Time(),
		GeneratorURL: w.GeneratorURL.String(),
		Fingerprint:  w.Fingerprint.String(),
		SilenceURL:   w.SilenceURL.String(),
		DashboardURL: w.DashboardURL.String(),
		PanelURL:     w.PanelURL.String(),
		ImageURL:     w.ImageURL.String(),
		ValueString:  w.ValueString.String(),
		RuleUID:      w.RuleUID.String(),
		Values:       numericValues(w.Values),
		OrgID:        w.OrgID.Int64(),
	}
	a.Status = source.DeriveAlertStatus(w.Status.String(), a.EndsAt, received, groupStatus, groupValid)
	return a
}

// numericValues decodes the "values" object: numeric entries (numbers and
// numeric strings) are kept, everything else is skipped. null, a non-object
// and an object without numeric entries yield nil.
func numericValues(raw json.RawMessage) map[string]float64 {
	if len(raw) == 0 || raw[0] != '{' {
		return nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil
	}
	var out map[string]float64
	for k, v := range obj {
		f, ok := rawFloat(v)
		if !ok {
			continue
		}
		if out == nil {
			out = make(map[string]float64, len(obj))
		}
		out[source.SanitizeUTF8(k)] = f
	}
	return out
}

// rawFloat reads a finite float64 from a JSON number or numeric string.
func rawFloat(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var text string
	switch c := raw[0]; {
	case c == '"':
		if err := json.Unmarshal(raw, &text); err != nil {
			return 0, false
		}
		text = strings.TrimSpace(text)
	case c == '-' || (c >= '0' && c <= '9'):
		text = string(raw)
	default:
		return 0, false
	}
	f, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// parseLegacy maps the legacy dashboard-alerting payload: one
// alert, no timestamps, no group key and no fingerprint.
func (p *Parser) parseLegacy(obj []byte) (domain.AlertGroup, error) {
	var w wireLegacy
	if err := json.Unmarshal(obj, &w); err != nil {
		return domain.AlertGroup{}, fmt.Errorf("%w: decode failed", source.ErrInvalidPayload)
	}
	state := w.State.String()
	status := domain.StatusFiring
	if strings.EqualFold(strings.TrimSpace(state), stateOK) {
		status = domain.StatusResolved
	}
	title, message, ruleName := w.Title.String(), w.Message.String(), w.RuleName.String()

	labels := cloneMap(w.Tags.Map())
	if ruleName != "" {
		labels["alertname"] = ruleName
	}
	labels["grafana_rule_id"] = strconv.FormatInt(w.RuleID.Int64(), 10)
	if id := w.DashboardID.Int64(); id != 0 {
		labels["grafana_dashboard_id"] = strconv.FormatInt(id, 10)
	}
	if id := w.PanelID.Int64(); id != 0 {
		labels["grafana_panel_id"] = strconv.FormatInt(id, 10)
	}

	annotations := map[string]string{}
	if summary := cmp.Or(message, title); summary != "" {
		annotations["summary"] = summary
	}
	values, valueString := evalMatches(w.EvalMatches)

	alert := domain.Alert{
		Status:       status,
		Labels:       labels,
		Annotations:  annotations,
		GeneratorURL: w.RuleURL.String(),
		ImageURL:     w.ImageURL.String(),
		ValueString:  valueString,
		Values:       values,
		OrgID:        w.OrgID.Int64(),
	}

	groupLabels := map[string]string{}
	if ruleName != "" {
		groupLabels["alertname"] = ruleName
	}
	g := domain.AlertGroup{
		Source:            domain.SourceGrafana,
		Format:            FormatLegacy,
		Status:            status,
		GroupLabels:       groupLabels,
		CommonLabels:      cloneMap(labels),
		CommonAnnotations: cloneMap(annotations),
		OrgID:             alert.OrgID,
		Title:             title,
		State:             state,
		Message:           message,
		Alerts:            []domain.Alert{alert},
		ReceivedAt:        p.now().UTC(),
	}
	return g, nil
}

// evalMatches turns the legacy evalMatches array into Values (metric -> value;
// null and non-numeric values skipped) and a "metric=value, ..." string in
// array order.
func evalMatches(raw json.RawMessage) (values map[string]float64, valueString string) {
	els, ok := source.ArrayElements(raw)
	if !ok {
		return nil, ""
	}
	var parts []string
	for _, el := range els {
		if len(el) == 0 || el[0] != '{' {
			continue
		}
		var m wireMatch
		if json.Unmarshal(el, &m) != nil {
			continue
		}
		f, ok := rawFloat(m.Value)
		metric := m.Metric.String()
		if !ok || metric == "" {
			continue
		}
		if values == nil {
			values = map[string]float64{}
		}
		values[metric] = f
		parts = append(parts, metric+"="+strconv.FormatFloat(f, 'g', -1, 64))
	}
	return values, strings.Join(parts, ", ")
}

func cloneMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	maps.Copy(out, m)
	return out
}
