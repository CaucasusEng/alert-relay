package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/routing"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// RuleInput is the body of rule create (POST) and replace (PUT).
type RuleInput struct {
	Name                string          `json:"name"`
	Enabled             *bool           `json:"enabled"`
	Match               domain.Match    `json:"match"`
	Action              string          `json:"action"`
	Template            string          `json:"template"`
	DestinationOverride json.RawMessage `json:"destination_override"`
	Continue            bool            `json:"continue"`
	MuteUntil           *string         `json:"mute_until"`
}

// RuleView is the rule object of the API.
type RuleView struct {
	ID                  string          `json:"id"`
	EndpointID          string          `json:"endpoint_id"`
	Position            int             `json:"position"`
	Name                string          `json:"name"`
	Enabled             bool            `json:"enabled"`
	Match               domain.Match    `json:"match"`
	Action              string          `json:"action"`
	Template            string          `json:"template"`
	DestinationOverride json.RawMessage `json:"destination_override"`
	Continue            bool            `json:"continue"`
	MuteUntil           *string         `json:"mute_until"`
	CreatedAt           string          `json:"created_at"`
	UpdatedAt           string          `json:"updated_at"`
	// Warnings are the template warnings of a rule just saved (unknown label
	// names and lint); always an array, empty outside create and replace.
	Warnings []WarningView `json:"warnings"`
}

func ruleView(r domain.Rule) RuleView {
	m := r.Match
	if m.Conditions == nil {
		m.Conditions = []domain.Condition{}
	}
	if m.Sources == nil {
		m.Sources = []domain.SourceKind{}
	}
	return RuleView{
		ID: r.ID, EndpointID: r.EndpointID, Position: r.Position, Name: r.Name, Enabled: r.Enabled, Match: m,
		Action: string(r.Action), Template: r.Template, DestinationOverride: destinationOrEmpty(r.DestinationOverride),
		Continue: r.Continue, MuteUntil: rfc3339Ptr(r.MuteUntil),
		CreatedAt: rfc3339(r.CreatedAt), UpdatedAt: rfc3339(r.UpdatedAt),
		Warnings: []WarningView{},
	}
}

// ListRules returns the rules of an endpoint in evaluation order.
func (s *Service) ListRules(ctx context.Context, endpointID string) ([]RuleView, error) {
	if _, err := s.endpoint(ctx, endpointID); err != nil {
		return nil, err
	}
	rules, err := s.d.Store.Rules().List(ctx, endpointID)
	if err != nil {
		return nil, Unavailable(err)
	}
	out := make([]RuleView, 0, len(rules))
	for _, r := range rules {
		out = append(out, ruleView(r))
	}
	return out, nil
}

func (s *Service) rule(ctx context.Context, endpointID, ruleID string) (domain.Rule, error) {
	r, err := s.d.Store.Rules().Get(ctx, ruleID)
	if errors.Is(err, store.ErrNotFound) {
		return domain.Rule{}, NotFound("rule")
	}
	if err != nil {
		return domain.Rule{}, Unavailable(err)
	}
	if r.EndpointID != endpointID {
		return domain.Rule{}, NotFound("rule")
	}
	return r, nil
}

// GetRule returns one rule.
func (s *Service) GetRule(ctx context.Context, endpointID, ruleID string) (RuleView, error) {
	if _, err := s.endpoint(ctx, endpointID); err != nil {
		return RuleView{}, err
	}
	r, err := s.rule(ctx, endpointID, ruleID)
	if err != nil {
		return RuleView{}, err
	}
	return ruleView(r), nil
}

// hasOverride reports whether raw is a real override: empty, null and {} all mean none.
func hasOverride(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || string(t) == "null" {
		return false
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(t, &obj) == nil && len(obj) == 0 {
		return false
	}
	return true
}

// CreateRule validates and appends a rule (position = last).
func (s *Service) CreateRule(ctx context.Context, endpointID string, in RuleInput) (RuleView, error) {
	ep, err := s.endpoint(ctx, endpointID)
	if err != nil {
		return RuleView{}, err
	}
	existing, lerr := s.d.Store.Rules().List(ctx, endpointID)
	if lerr != nil {
		return RuleView{}, Unavailable(lerr)
	}
	if len(existing) >= MaxRulesPerEndpoint {
		return RuleView{}, Conflict(fmt.Sprintf("an endpoint can have at most %d rules", MaxRulesPerEndpoint), nil)
	}
	now := s.now()
	r, verr := s.buildRule(ep, in, domain.Rule{}, now)
	if verr != nil {
		return RuleView{}, verr
	}
	r.ID, r.EndpointID, r.Position, r.CreatedAt, r.UpdatedAt = domain.NewID(), endpointID, -1, now, now
	if err := s.d.Store.Rules().Create(ctx, r); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return RuleView{}, NotFound("endpoint")
		}
		return RuleView{}, Unavailable(err)
	}
	stored, err := s.d.Store.Rules().Get(ctx, r.ID)
	if err != nil {
		return RuleView{}, Unavailable(err)
	}
	s.log.Info("rule created", "endpoint_id", endpointID, "rule_id", r.ID)
	return s.ruleWithWarnings(ctx, ep, ruleView(stored)), nil
}

// ReplaceRule replaces every field of a rule except its id and position.
func (s *Service) ReplaceRule(ctx context.Context, endpointID, ruleID string, in RuleInput) (RuleView, error) {
	ep, err := s.endpoint(ctx, endpointID)
	if err != nil {
		return RuleView{}, err
	}
	old, err := s.rule(ctx, endpointID, ruleID)
	if err != nil {
		return RuleView{}, err
	}
	now := s.now()
	r, verr := s.buildRule(ep, in, old, now)
	if verr != nil {
		return RuleView{}, verr
	}
	r.ID, r.EndpointID, r.Position, r.CreatedAt, r.UpdatedAt = old.ID, old.EndpointID, old.Position, old.CreatedAt, now
	if err := s.d.Store.Rules().Update(ctx, r); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return RuleView{}, NotFound("rule")
		}
		return RuleView{}, Unavailable(err)
	}
	return s.ruleWithWarnings(ctx, ep, ruleView(r)), nil
}

// DeleteRule removes a rule.
func (s *Service) DeleteRule(ctx context.Context, endpointID, ruleID string) error {
	if _, err := s.endpoint(ctx, endpointID); err != nil {
		return err
	}
	if _, err := s.rule(ctx, endpointID, ruleID); err != nil {
		return err
	}
	if err := s.d.Store.Rules().Delete(ctx, ruleID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return NotFound("rule")
		}
		return Unavailable(err)
	}
	return nil
}

// ReorderRules sets the evaluation order; ids must list every rule exactly once.
func (s *Service) ReorderRules(ctx context.Context, endpointID string, ids []string) ([]RuleView, error) {
	if _, err := s.endpoint(ctx, endpointID); err != nil {
		return nil, err
	}
	rules, err := s.d.Store.Rules().List(ctx, endpointID)
	if err != nil {
		return nil, Unavailable(err)
	}
	have := make(map[string]struct{}, len(rules))
	for _, r := range rules {
		have[r.ID] = struct{}{}
	}
	seen := make(map[string]struct{}, len(ids))
	fe := fieldErrors{}
	for i, id := range ids {
		if _, ok := have[id]; !ok {
			fe.add(fmt.Sprintf("rule_ids[%d]", i), "is not a rule of this endpoint")
			continue
		}
		if _, dup := seen[id]; dup {
			fe.add(fmt.Sprintf("rule_ids[%d]", i), "is listed more than once")
		}
		seen[id] = struct{}{}
	}
	if len(fe) == 0 && len(seen) != len(have) {
		fe.add("rule_ids", "must list every rule of the endpoint exactly once")
	}
	if verr := fe.err(); verr != nil {
		return nil, verr
	}
	if err := s.d.Store.Rules().Reorder(ctx, endpointID, ids); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, NotFound("endpoint")
		}
		return nil, Unavailable(err)
	}
	return s.ListRules(ctx, endpointID)
}

// buildRule validates in against ep and returns the domain rule (without
// identity fields). old is the stored rule on replace (zero on create).
func (s *Service) buildRule(ep domain.Endpoint, in RuleInput, old domain.Rule, now time.Time) (domain.Rule, *Error) {
	fe := fieldErrors{}
	r := domain.Rule{
		Name: in.Name, Enabled: true, Match: in.Match, Action: domain.RuleAction(in.Action),
		Template: in.Template, Continue: in.Continue,
	}
	if in.Enabled != nil {
		r.Enabled = *in.Enabled
	}
	if hasOverride(in.DestinationOverride) {
		r.DestinationOverride = normalizeDest(in.DestinationOverride)
	}
	if in.MuteUntil != nil && *in.MuteUntil != "" {
		t, err := time.Parse(time.RFC3339, *in.MuteUntil)
		if err != nil {
			fe.add("mute_until", "must be an RFC 3339 timestamp")
		} else {
			r.MuteUntil = t.UTC()
			if !r.MuteUntil.After(now) && !r.MuteUntil.Equal(old.MuteUntil) {
				fe.add("mute_until", "must be in the future")
			}
		}
	}
	if err := routing.ValidateRule(r); err != nil {
		if ve, ok := errors.AsType[*routing.ValidationError](err); ok {
			for _, f := range ve.Fields {
				fe.add(f.Field, "%s", f.Message)
			}
		} else {
			fe.add("rule", "%s", err.Error())
		}
	}
	for i, src := range r.Match.Sources {
		if _, ok := s.d.Sources.Get(src); !ok {
			fe.add(fmt.Sprintf("match.sources[%d]", i), "is not a registered source")
		}
	}
	if r.Action == domain.ActionMute {
		if r.Template != "" {
			fe.add("template", "must be empty for mute rules")
		}
		if r.DestinationOverride != nil {
			fe.add("destination_override", "must be empty for mute rules")
		}
	}
	// A destination override is validated as merged over the endpoint destination.
	if r.DestinationOverride != nil {
		if prov, _, ok := s.providerFor(ep.Service); ok {
			merged, err := routing.MergePatch(ep.Destination, r.DestinationOverride)
			if err != nil {
				fe.add("destination_override", "must be a JSON object")
			} else {
				sub := fieldErrors{}
				s.validateDestination(prov, merged, "destination_override", sub)
				for k, v := range sub {
					fe.add(k, "%s", v)
				}
			}
		}
	}
	onlyTemplate := len(fe) == 0
	if r.Template != "" {
		if _, err := s.d.Engine.Validate(r.Template); err != nil {
			fe.add("template", "%s", templateMessage(err))
			if onlyTemplate {
				return domain.Rule{}, &Error{Code: CodeTemplate, Message: "template is invalid", Fields: fe}
			}
		}
	}
	return r, fe.err()
}
