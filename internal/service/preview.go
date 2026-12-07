package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/render"
	"github.com/NoobforAl/alert-relay/internal/source"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// PreviewRequest is the body of POST /api/v1/preview. Template is a
// pointer so that null/absent (use the effective default) differs from "".
type PreviewRequest struct {
	Service     string          `json:"service"`
	Destination json.RawMessage `json:"destination"`
	Source      string          `json:"source"`
	Template    *string         `json:"template"`
	Payload     json.RawMessage `json:"payload"`
	Sample      string          `json:"sample"`
	RequestID   string          `json:"request_id"`
	EndpointID  string          `json:"endpoint_id"`
	UseRules    bool            `json:"use_rules"`
}

// WarningView is one render warning.
type WarningView struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Line    int    `json:"line"`
	// Column, Key and Suggest are set by the label, annotation and tag key
	// warnings (unknown_label, unknown_annotation, unknown_tag).
	Column  int    `json:"column,omitempty"`
	Key     string `json:"key,omitempty"`
	Suggest string `json:"suggest,omitempty"`
}

// DetectedView reports the source detection of the preview input.
type DetectedView struct {
	Source  string `json:"source"`
	Outcome string `json:"outcome"`
	Score   int    `json:"score"`
	Format  string `json:"format"`
}

// PreviewMessage is one rendered message (one per delivery plan).
type PreviewMessage struct {
	RuleName       string        `json:"rule_name"`
	Action         string        `json:"action"`
	TemplateOrigin string        `json:"template_origin"`
	Dialect        string        `json:"dialect"`
	Text           string        `json:"text"`
	VisibleLen     int           `json:"visible_len"`
	MaxLen         int           `json:"max_len"`
	Shown          int           `json:"shown"`
	Hidden         int           `json:"hidden"`
	Truncated      bool          `json:"truncated"`
	Fallback       bool          `json:"fallback"`
	Warnings       []WarningView `json:"warnings"`
	DurationMS     int64         `json:"duration_ms"`
}

// PreviewResponse is the body of a successful preview.
type PreviewResponse struct {
	Detected       DetectedView     `json:"detected"`
	TemplateOrigin string           `json:"template_origin"`
	Messages       []PreviewMessage `json:"messages"`
}

// Template origins reported by preview.
const (
	originRequest  = "request"
	originRule     = "rule"
	originEndpoint = "endpoint"
	originDefault  = "provider_default"
)

// TemplateCheck is the response of POST /api/v1/templates/validate.
type TemplateCheck struct {
	OK       bool          `json:"ok"`
	Warnings []WarningView `json:"warnings"`
}

func warningViews(ws []render.Warning) []WarningView {
	out := make([]WarningView, 0, len(ws))
	for _, w := range ws {
		out = append(out, WarningView{Code: w.Code, Message: w.Message, Line: w.Line, Column: w.Column, Key: w.Key, Suggest: w.Suggest})
	}
	return out
}

// ValidateTemplate runs the save-time template check (size, parse, static
// checks, dry run) without storing anything. A bad template is a template_error.
func (s *Service) ValidateTemplate(ctx context.Context, tmpl string) (TemplateCheck, error) {
	return s.ValidateTemplateFor(ctx, tmpl, "", "")
}

// ValidateTemplateFor is ValidateTemplate that also compares the label,
// annotation and tag names with the keys of the endpoint (or, without one, of
// the source) and reports unknown ones as warnings.
func (s *Service) ValidateTemplateFor(ctx context.Context, tmpl, endpointID, src string) (TemplateCheck, error) {
	if tmpl == "" {
		return TemplateCheck{}, ValidationError(map[string]string{"template": "must not be empty"})
	}
	var known render.KnownKeys
	if endpointID != "" {
		ep, err := s.endpoint(ctx, endpointID)
		if err != nil {
			return TemplateCheck{}, err
		}
		known = s.KnownKeysFor(ctx, ep)
	} else {
		known = s.KnownKeysForSource(domain.SourceKind(src))
	}
	ws, err := render.ValidateWithKnown(s.d.Engine, tmpl, known)
	if err != nil {
		return TemplateCheck{}, &Error{Code: CodeTemplate, Message: "template is invalid",
			Fields: map[string]string{"template": templateMessage(err)}}
	}
	return TemplateCheck{OK: true, Warnings: warningViews(ws)}, nil
}

// previewInput is the parsed alert payload of a preview or test send.
type previewInput struct {
	body   []byte
	header http.Header
}

// resolveInput picks the single input of a preview: payload, sample or request id.
func (s *Service) resolveInput(ctx context.Context, payload json.RawMessage, sample, requestID string) (previewInput, *Error) {
	n := 0
	hasPayload := len(bytes.TrimSpace(payload)) > 0 && string(bytes.TrimSpace(payload)) != "null"
	for _, set := range []bool{hasPayload, sample != "", requestID != ""} {
		if set {
			n++
		}
	}
	if n != 1 {
		return previewInput{}, ValidationError(map[string]string{
			"payload": "exactly one of payload, sample and request_id is required"})
	}
	switch {
	case hasPayload:
		t := bytes.TrimSpace(payload)
		if t[0] != '{' {
			return previewInput{}, ValidationError(map[string]string{"payload": "must be a JSON object"})
		}
		return previewInput{body: t, header: jsonHeader()}, nil
	case sample != "":
		fx, ok := s.fixture(sample)
		if !ok {
			return previewInput{}, ValidationError(map[string]string{"sample": "unknown sample"})
		}
		h := fx.Header.Clone()
		if h == nil {
			h = jsonHeader()
		}
		return previewInput{body: fx.Body, header: h}, nil
	}
	rl, err := s.d.Store.Requests().Get(ctx, requestID)
	if errors.Is(err, store.ErrNotFound) {
		return previewInput{}, ValidationError(map[string]string{"request_id": "request not found"})
	}
	if err != nil {
		return previewInput{}, Unavailable(err)
	}
	if rl.Payload == "" {
		return previewInput{}, ValidationError(map[string]string{"request_id": "the payload of this request is no longer retained"})
	}
	return previewInput{body: []byte(rl.Payload), header: jsonHeader()}, nil
}

func jsonHeader() http.Header {
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	return h
}

// fixture finds a shipped sample by its "<source>/<name>" id.
func (s *Service) fixture(name string) (source.Fixture, bool) {
	for _, sn := range s.d.Sources.Names() {
		src, ok := s.d.Sources.Get(sn)
		if !ok {
			continue
		}
		for _, f := range src.SampleFixtures() {
			if f.Name == name {
				return f, true
			}
		}
	}
	return source.Fixture{}, false
}

// parseInput runs the real source resolution and parser.
func (s *Service) parseInput(requested domain.SourceKind, in previewInput) (domain.AlertGroup, source.Detection, *Error) {
	src, det, err := s.d.Sources.Resolve(requested, source.Request{Header: in.header, Body: in.body})
	if err != nil {
		return domain.AlertGroup{}, det, parseError(err)
	}
	g, err := src.Parse(in.body, in.header)
	if err != nil {
		return domain.AlertGroup{}, det, parseError(err)
	}
	return g, det, nil
}

func parseError(err error) *Error {
	if errors.Is(err, source.ErrUnrecognized) {
		return &Error{Code: CodeUnrecognized, Message: "the payload matches no known source",
			Fields: map[string]string{"payload": "unrecognized payload"}}
	}
	return ValidationError(map[string]string{"payload": "not a valid alert payload"})
}

// previewDestination validates dest for preview. Required provider fields the
// caller omitted (they do not influence rendering) get a placeholder first, so
// a preview of "parse_mode only" works.
func (s *Service) previewDestination(p provider.Provider, meta provider.Meta, dest json.RawMessage, fe fieldErrors) json.RawMessage {
	obj := map[string]json.RawMessage{}
	if t := bytes.TrimSpace(dest); len(t) > 0 && string(t) != "null" {
		if err := json.Unmarshal(t, &obj); err != nil || obj == nil {
			fe.add("destination", "must be a JSON object")
			return nil
		}
	}
	for _, f := range meta.Fields {
		if _, ok := obj[f.Key]; !ok && f.Required {
			switch f.Type {
			case "int":
				obj[f.Key] = json.RawMessage("1")
			default:
				obj[f.Key] = json.RawMessage(`"1"`)
			}
		}
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		fe.add("destination", "must be a JSON object")
		return nil
	}
	s.validateDestination(p, raw, "destination", fe)
	return raw
}

// Preview renders a template against a payload without sending anything and
// without touching the outbox, request log, or suppression state.
func (s *Service) Preview(ctx context.Context, req PreviewRequest) (PreviewResponse, error) {
	fe := fieldErrors{}
	var ep domain.Endpoint
	haveEP := req.EndpointID != ""
	if haveEP {
		var err error
		ep, err = s.endpoint(ctx, req.EndpointID)
		if err != nil {
			if se, ok := AsError(err); ok && se.Code == CodeNotFound {
				return PreviewResponse{}, ValidationError(map[string]string{"endpoint_id": "endpoint not found"})
			}
			return PreviewResponse{}, err
		}
	}
	svcName := req.Service
	if svcName == "" && haveEP {
		svcName = ep.Service
	}
	prov, meta, provOK := s.providerFor(svcName)
	if !provOK {
		fe.add("service", "provider disabled or unknown")
	}
	srcKind := domain.SourceKind(req.Source)
	if srcKind == "" {
		srcKind = domain.SourceAuto
		if haveEP {
			srcKind = ep.Source
		}
	}
	if srcKind != domain.SourceAuto {
		if _, ok := s.d.Sources.Get(srcKind); !ok {
			fe.add("source", "must be grafana, alertmanager or auto")
		}
	}
	if req.UseRules && !haveEP {
		fe.add("use_rules", "requires endpoint_id")
	}
	if req.Template != nil && *req.Template == "" {
		fe.add("template", "must not be empty; omit it or send null for the default")
	}
	input, ierr := s.resolveInput(ctx, req.Payload, req.Sample, req.RequestID)
	if ierr != nil {
		if ierr.Code != CodeValidation {
			return PreviewResponse{}, ierr
		}
		for k, v := range ierr.Fields {
			fe.add(k, "%s", v)
		}
	}
	var dest json.RawMessage
	if provOK && prov != nil {
		switch {
		case len(bytes.TrimSpace(req.Destination)) > 0:
			dest = s.previewDestination(prov, meta, req.Destination, fe)
		case haveEP:
			dest = ep.Destination
		default:
			dest = s.previewDestination(prov, meta, nil, fe)
		}
	}
	if verr := fe.err(); verr != nil {
		return PreviewResponse{}, verr
	}
	if prov == nil {
		return PreviewResponse{}, unknownProviderError()
	}
	if req.Template != nil {
		if _, err := s.d.Engine.Validate(*req.Template); err != nil {
			return PreviewResponse{}, &Error{Code: CodeTemplate, Message: "template is invalid",
				Fields: map[string]string{"template": templateMessage(err)}}
		}
	}
	group, det, perr := s.parseInput(srcKind, input)
	if perr != nil {
		return PreviewResponse{}, perr
	}

	now := s.now()
	plans := []domain.DeliveryPlan{{RuleName: "default", Action: domain.ActionDeliver, Group: group, Destination: dest}}
	if req.UseRules {
		rules, err := s.d.Store.Rules().List(ctx, ep.ID)
		if err != nil {
			return PreviewResponse{}, Unavailable(err)
		}
		plans = s.d.Router.Resolve(ep, rules, group, now)
	}

	loc := s.location(ep.Timezone)
	info := render.EndpointInfo{ID: "preview", Name: "preview"}
	if haveEP {
		info = render.EndpointInfo{ID: ep.ID, Name: ep.Name}
	}
	resp := PreviewResponse{
		Detected: DetectedView{Source: string(det.Source), Outcome: det.Outcome, Score: int(det.Score), Format: group.Format},
		Messages: make([]PreviewMessage, 0, len(plans)),
	}
	// Unknown label, annotation and tag names are checked against what the
	// endpoint (or, in a form that is not saved yet, its source) is known to carry.
	var known render.KnownKeys
	if haveEP {
		known = s.KnownKeysFor(ctx, ep)
	} else {
		known = s.KnownKeysForSource(srcKind)
	}
	for _, plan := range plans {
		msg := PreviewMessage{RuleName: plan.RuleName, Action: string(plan.Action), Warnings: []WarningView{}}
		if plan.Action == domain.ActionMute {
			msg.TemplateOrigin = originRule
			resp.Messages = append(resp.Messages, msg)
			continue
		}
		dialect := domain.DialectCustom
		if dr, ok := prov.(provider.DialectResolver); ok {
			dialect = dr.Dialect(plan.Destination)
		}
		tmpl, origin := s.effectiveTemplate(req.Template, plan, ep, prov, group.Source, dialect)
		msg.TemplateOrigin = origin
		rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		res, err := s.d.Engine.Render(rctx, render.Request{
			Template: tmpl, Group: plan.Group, Endpoint: info, Dialect: dialect, Escape: prov.Escape,
			MaxLen: prov.MaxMessageLength(), Location: loc, Now: now,
		})
		cancel()
		if err != nil {
			return PreviewResponse{}, &Error{Code: CodeTemplate, Message: "template is invalid",
				Fields: map[string]string{"template": templateMessage(err)}}
		}
		msg.Dialect = string(res.Dialect)
		msg.Text = res.Text
		msg.VisibleLen = res.VisibleLen
		msg.MaxLen = prov.MaxMessageLength()
		msg.Shown, msg.Hidden, msg.Truncated, msg.Fallback = res.Shown, res.Hidden, res.Truncated, res.Fallback
		// The built-in templates are not the user's text: no key check for them.
		var keys *render.KnownKeys
		if origin != originDefault {
			keys = &known
		}
		msg.Warnings = s.mergeWarnings(tmpl, res.Warnings, keys)
		msg.DurationMS = res.Duration.Milliseconds()
		resp.Messages = append(resp.Messages, msg)
	}
	if len(resp.Messages) > 0 {
		resp.TemplateOrigin = resp.Messages[0].TemplateOrigin
	} else {
		resp.TemplateOrigin = originDefault
	}
	return resp, nil
}

// mergeWarnings returns the save-time lint warnings of tmpl followed by the
// render-time notes of the preview, without duplicates. A template that fails
// the lint here (a stored template that predates a stricter rule) adds none.
func (s *Service) mergeWarnings(tmpl string, rendered []render.Warning, known *render.KnownKeys) []WarningView {
	var lint []render.Warning
	var err error
	if known != nil {
		lint, err = render.ValidateWithKnown(s.d.Engine, tmpl, *known)
	} else {
		lint, err = s.d.Engine.Validate(tmpl)
	}
	if err != nil {
		lint = nil
	}
	out := make([]WarningView, 0, len(lint)+len(rendered))
	seen := map[string]struct{}{}
	for _, w := range append(append([]render.Warning(nil), lint...), rendered...) {
		key := w.Code + "\x00" + w.Message
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, WarningView{Code: w.Code, Message: w.Message, Line: w.Line, Column: w.Column, Key: w.Key, Suggest: w.Suggest})
	}
	return out
}

// effectiveTemplate resolves request > rule > endpoint > provider default.
func (s *Service) effectiveTemplate(req *string, plan domain.DeliveryPlan, ep domain.Endpoint, p provider.Provider, src domain.SourceKind, dialect domain.Dialect) (tmpl, origin string) {
	switch {
	case req != nil:
		return *req, originRequest
	case plan.Template != "":
		return plan.Template, originRule
	case ep.Template != "":
		return ep.Template, originEndpoint
	}
	return defaultTemplateFor(p, src, dialect), originDefault
}

// dialectTemplates is implemented by providers whose built-in template depends
// on the destination dialect (Telegram: HTML versus MarkdownV2).
type dialectTemplates interface {
	DefaultTemplateFor(source domain.SourceKind, dialect domain.Dialect) string
}

// defaultTemplateFor returns the provider default for the source, dialect aware
// when the provider supports it.
func defaultTemplateFor(p provider.Provider, src domain.SourceKind, dialect domain.Dialect) string {
	if dt, ok := p.(dialectTemplates); ok {
		return dt.DefaultTemplateFor(src, dialect)
	}
	return p.DefaultTemplate(src)
}

func (s *Service) location(name string) *time.Location {
	if name != "" {
		if loc, err := time.LoadLocation(name); err == nil {
			return loc
		}
	}
	return s.d.DefaultLocation
}

// DefaultTemplate returns the built-in template of a provider for a source.
func (s *Service) DefaultTemplate(service, sourceName string) (string, error) {
	fe := fieldErrors{}
	p, _, ok := s.providerFor(service)
	if !ok {
		fe.add("service", "provider disabled or unknown")
	}
	sk := domain.SourceKind(sourceName)
	if sourceName == "" {
		fe.add("source", "is required")
	} else if sk != domain.SourceAuto {
		if _, found := s.d.Sources.Get(sk); !found {
			fe.add("source", "must be grafana, alertmanager or auto")
		}
	}
	if verr := fe.err(); verr != nil {
		return "", verr
	}
	if p == nil {
		return "", unknownProviderError()
	}
	return p.DefaultTemplate(sk), nil
}

// unknownProviderError is the validation error for a service that has no enabled provider.
func unknownProviderError() *Error {
	return ValidationError(fieldErrors{"service": "provider disabled or unknown"})
}

// trimOneLine shortens s to at most n runes for list views.
func trimOneLine(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n])
}
