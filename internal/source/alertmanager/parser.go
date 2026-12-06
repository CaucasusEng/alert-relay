package alertmanager

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/source"
)

// Wire formats reported in domain.AlertGroup.Format.
const (
	// FormatV4 is the Alertmanager webhook payload, version 4.
	FormatV4 = "alertmanager-v4"
	// FormatGeneric marks a body parsed through the registry's fallback path
	// (detection found no clear winner) as Alertmanager-shaped.
	FormatGeneric = "generic-am"
)

// DefaultMaxAlerts is the relay-side alert cap (ingest.max_alerts default).
const DefaultMaxAlerts = 500

// Parser parses Alertmanager webhook payloads. The zero value is not usable;
// call New. A Parser is immutable and safe for concurrent use.
type Parser struct {
	format    string
	maxAlerts int
	now       func() time.Time
	log       *slog.Logger
}

var (
	_ source.Source           = (*Parser)(nil)
	_ source.FallbackProvider = (*Parser)(nil)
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

// New returns an Alertmanager parser.
func New(opts ...ParserOption) *Parser {
	p := &Parser{format: FormatV4, maxAlerts: DefaultMaxAlerts, now: time.Now}
	for _, o := range opts {
		o(p)
	}
	return p
}

// Name returns domain.SourceAlertmanager.
func (p *Parser) Name() domain.SourceKind { return domain.SourceAlertmanager }

// Fallback returns the parser the registry runs for the "fallback" and
// "ambiguous" detection outcomes: identical parsing, Format "generic-am".
func (p *Parser) Fallback() source.Source {
	c := *p
	c.format = FormatGeneric
	return &c
}

// Parse converts an Alertmanager version 4 body into the normalized model.
// It returns source.ErrInvalidPayload (empty, not JSON, not an object) or
// source.ErrUnrecognized (an object without an "alerts" array, for example a
// custom payload template), both wrapped. The headers are not used.
func (p *Parser) Parse(body []byte, _ http.Header) (domain.AlertGroup, error) {
	obj, err := source.CheckObject(body)
	if err != nil {
		return domain.AlertGroup{}, err
	}
	var w wireGroup
	if err := json.Unmarshal(obj, &w); err != nil {
		// Unreachable: every wire field tolerates any JSON value. Kept so a
		// decoder change fails closed instead of yielding a half-filled group.
		return domain.AlertGroup{}, fmt.Errorf("%w: decode failed", source.ErrInvalidPayload)
	}
	raws, ok := source.ArrayElements(w.Alerts)
	if !ok {
		return domain.AlertGroup{}, fmt.Errorf("%w: no alerts array", source.ErrUnrecognized)
	}

	received := p.now().UTC()
	g := domain.AlertGroup{
		Source:             domain.SourceAlertmanager,
		Format:             p.format,
		Receiver:           w.Receiver.String(),
		GroupKey:           w.GroupKey.String(),
		GroupLabels:        w.GroupLabels.Map(),
		CommonLabels:       w.CommonLabels.Map(),
		CommonAnnotations:  w.CommonAnnotations.Map(),
		ExternalURL:        w.ExternalURL.String(),
		Version:            w.Version.String(),
		NotificationReason: strings.TrimSpace(w.NotificationReason.String()),
		ReceivedAt:         received,
	}
	if rl, present := source.ObjectOrNil(w.RouteLabels); present {
		g.RouteLabels = rl
	}
	truncated := source.ClampCount(w.TruncatedAlerts.Int64())

	groupStatus, groupStatusValid := source.NormalizeStatus(w.Status.String())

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
		g.Alerts = append(g.Alerts, p.normalizeAlert(wa, groupStatus, groupStatusValid, received))
	}
	if dropped > 0 && p.log != nil {
		p.log.Warn("alerts truncated at ingest limit",
			"source", string(domain.SourceAlertmanager),
			"kept", len(kept), "dropped", dropped)
	}
	g.TruncatedAlerts = int(min(int64(truncated)+int64(dropped), source.MaxCount))

	if groupStatusValid {
		g.Status = groupStatus
	} else {
		g.Status = source.GroupStatusFromAlerts(g.Alerts)
	}
	return g, nil
}

// normalizeAlert maps one wire alert. A missing or invalid status is derived:
// resolved when EndsAt is set and not after receivedAt, else the group status
// if valid, else firing.
func (p *Parser) normalizeAlert(w wireAlert, groupStatus domain.AlertStatus, groupValid bool, received time.Time) domain.Alert {
	a := domain.Alert{
		Labels:       w.Labels.Map(),
		Annotations:  w.Annotations.Map(),
		StartsAt:     w.StartsAt.Time(),
		EndsAt:       w.EndsAt.Time(),
		GeneratorURL: w.GeneratorURL.String(),
		Fingerprint:  w.Fingerprint.String(),
	}
	a.Status = source.DeriveAlertStatus(w.Status.String(), a.EndsAt, received, groupStatus, groupValid)
	return a
}
