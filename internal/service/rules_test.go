package service

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

func goodRule(name string) RuleInput {
	return RuleInput{
		Name: name, Action: "deliver",
		Match: domain.Match{
			Sources: []domain.SourceKind{"grafana", "alertmanager"}, Status: "firing",
			Conditions: []domain.Condition{{Field: "label.severity", Op: "eq", Value: "critical"}},
		},
		DestinationOverride: raw(`{"chat_id":"-1009876543210"}`),
	}
}

func TestRules_CreateListOrderReplaceDelete(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ep, _ := e.newEndpoint(t, "r")
	var ids []string
	for _, n := range []string{"a", "b", "c"} {
		v, err := e.svc.CreateRule(t.Context(), ep.ID, goodRule(n))
		require.NoError(t, err)
		ids = append(ids, v.ID)
		assert.True(t, v.Enabled, "rules are enabled by default")
	}
	list, err := e.svc.ListRules(t.Context(), ep.ID)
	require.NoError(t, err)
	require.Len(t, list, 3)
	for i, r := range list {
		assert.Equal(t, i, r.Position)
		assert.Equal(t, ids[i], r.ID)
	}

	re, err := e.svc.ReorderRules(t.Context(), ep.ID, []string{ids[2], ids[0], ids[1]})
	require.NoError(t, err)
	assert.Equal(t, []string{ids[2], ids[0], ids[1]}, []string{re[0].ID, re[1].ID, re[2].ID})

	in := goodRule("renamed")
	in.Enabled = new(false)
	in.DestinationOverride = nil
	rep, err := e.svc.ReplaceRule(t.Context(), ep.ID, ids[0], in)
	require.NoError(t, err)
	assert.Equal(t, "renamed", rep.Name)
	assert.False(t, rep.Enabled)
	assert.Equal(t, 1, rep.Position, "replace keeps the position")

	got, err := e.svc.GetRule(t.Context(), ep.ID, ids[0])
	require.NoError(t, err)
	assert.Equal(t, "renamed", got.Name)

	require.NoError(t, e.svc.DeleteRule(t.Context(), ep.ID, ids[0]))
	requireCode(t, e.svc.DeleteRule(t.Context(), ep.ID, ids[0]), CodeNotFound)
	_, err = e.svc.GetRule(t.Context(), ep.ID, ids[0])
	requireCode(t, err, CodeNotFound)
}

func TestRules_ValidationFieldPaths(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ep, _ := e.newEndpoint(t, "rv")
	future := e.clock.Now().Add(time.Hour).Format(time.RFC3339)
	past := e.clock.Now().Add(-time.Hour).Format(time.RFC3339)
	str := func(s string) *string { return &s }
	tests := []struct {
		name   string
		mutate func(*RuleInput)
		field  string
		code   Code
	}{
		{"empty name", func(r *RuleInput) { r.Name = "" }, "name", CodeValidation},
		{"bad action", func(r *RuleInput) { r.Action = "drop" }, "action", CodeValidation},
		{"bad op", func(r *RuleInput) { r.Match.Conditions[0].Op = "like" }, "match.conditions[0].op", CodeValidation},
		{"bad field", func(r *RuleInput) { r.Match.Conditions[0].Field = "nonsense" }, "match.conditions[0].field", CodeValidation},
		{"bad regex", func(r *RuleInput) {
			r.Match.Conditions[0] = domain.Condition{Field: "label.a", Op: "re", Value: "("}
		}, "match.conditions[0].value", CodeValidation},
		{"unregistered source", func(r *RuleInput) { r.Match.Sources = []domain.SourceKind{"grafana", "nagios"} }, "match.sources[1]", CodeValidation},
		{"mute with template", func(r *RuleInput) {
			r.Action, r.Template, r.DestinationOverride, r.MuteUntil = "mute", "x", nil, str(future)
		}, "template", CodeValidation},
		{"mute with override", func(r *RuleInput) { r.Action, r.MuteUntil = "mute", str(future) }, "destination_override", CodeValidation},
		{"mute until in the past", func(r *RuleInput) {
			r.Action, r.DestinationOverride, r.MuteUntil = "mute", nil, str(past)
		}, "mute_until", CodeValidation},
		{"mute until garbage", func(r *RuleInput) {
			r.Action, r.DestinationOverride, r.MuteUntil = "mute", nil, str("tomorrow")
		}, "mute_until", CodeValidation},
		{"override unknown key", func(r *RuleInput) { r.DestinationOverride = raw(`{"chat":"1"}`) }, "destination_override.chat", CodeValidation},
		{"override bad parse mode", func(r *RuleInput) { r.DestinationOverride = raw(`{"parse_mode":"Markdown"}`) }, "destination_override.parse_mode", CodeValidation},
		{"override not object", func(r *RuleInput) { r.DestinationOverride = raw(`"x"`) }, "destination_override", CodeValidation},
		{"override cannot swap provider", func(r *RuleInput) { r.DestinationOverride = raw(`{"service":"whatsapp"}`) }, "destination_override.service", CodeValidation},
		{"template error", func(r *RuleInput) { r.Template = "{{ .Statuss }}" }, "template", CodeTemplate},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := goodRule("r")
			in.Match.Conditions = append([]domain.Condition(nil), in.Match.Conditions...)
			tc.mutate(&in)
			_, err := e.svc.CreateRule(t.Context(), ep.ID, in)
			se := requireCode(t, err, tc.code)
			assert.Contains(t, se.Fields, tc.field, se.Error())
		})
	}
}

func TestRules_MuteRuleWithFutureUntil(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ep, _ := e.newEndpoint(t, "rm")
	until := e.clock.Now().Add(2 * time.Hour).Format(time.RFC3339)
	v, err := e.svc.CreateRule(t.Context(), ep.ID, RuleInput{Name: "quiet", Action: "mute", MuteUntil: &until})
	require.NoError(t, err)
	require.NotNil(t, v.MuteUntil)
	assert.Equal(t, until, *v.MuteUntil)
	assert.JSONEq(t, `{}`, string(v.DestinationOverride), "an empty override is stored and shown as {}")

	// Replacing an already stored (now past) mute_until unchanged is allowed.
	e.clock.Advance(3 * time.Hour)
	in := RuleInput{Name: "quiet2", Action: "mute", MuteUntil: &until}
	_, err = e.svc.ReplaceRule(t.Context(), ep.ID, v.ID, in)
	require.NoError(t, err)
}

func TestRules_EmptyOverrideIsNoOverride(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ep, _ := e.newEndpoint(t, "re")
	in := goodRule("x")
	in.DestinationOverride = raw(`{}`)
	_, err := e.svc.CreateRule(t.Context(), ep.ID, in)
	require.NoError(t, err)
	in.DestinationOverride = raw(`null`)
	_, err = e.svc.CreateRule(t.Context(), ep.ID, in)
	require.NoError(t, err)
}

func TestRules_MaxPerEndpoint(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ep, _ := e.newEndpoint(t, "rmax")
	for i := range MaxRulesPerEndpoint {
		_, err := e.svc.CreateRule(t.Context(), ep.ID, RuleInput{Name: fmt.Sprintf("r%d", i), Action: "deliver"})
		require.NoError(t, err)
	}
	_, err := e.svc.CreateRule(t.Context(), ep.ID, RuleInput{Name: "one-too-many", Action: "deliver"})
	se := requireCode(t, err, CodeConflict)
	assert.Contains(t, se.Message, "100")
}

func TestRules_ReorderValidation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ep, _ := e.newEndpoint(t, "ro")
	a, err := e.svc.CreateRule(t.Context(), ep.ID, goodRule("a"))
	require.NoError(t, err)
	b, err := e.svc.CreateRule(t.Context(), ep.ID, goodRule("b"))
	require.NoError(t, err)
	tests := []struct {
		name  string
		ids   []string
		field string
	}{
		{"missing one", []string{a.ID}, "rule_ids"},
		{"unknown id", []string{a.ID, "zzz"}, "rule_ids[1]"},
		{"duplicate", []string{a.ID, a.ID}, "rule_ids[1]"},
		{"empty", nil, "rule_ids"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.svc.ReorderRules(t.Context(), ep.ID, tc.ids)
			se := requireCode(t, err, CodeValidation)
			assert.Contains(t, se.Fields, tc.field)
		})
	}
	_, err = e.svc.ReorderRules(t.Context(), "missing", []string{a.ID, b.ID})
	requireCode(t, err, CodeNotFound)
}

func TestRules_RuleOfAnotherEndpointIsNotFound(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ep1, _ := e.newEndpoint(t, "e1")
	ep2, _ := e.newEndpoint(t, "e2")
	r, err := e.svc.CreateRule(t.Context(), ep1.ID, goodRule("a"))
	require.NoError(t, err)
	_, err = e.svc.GetRule(t.Context(), ep2.ID, r.ID)
	requireCode(t, err, CodeNotFound)
	_, err = e.svc.ReplaceRule(t.Context(), ep2.ID, r.ID, goodRule("a"))
	requireCode(t, err, CodeNotFound)
	requireCode(t, e.svc.DeleteRule(t.Context(), ep2.ID, r.ID), CodeNotFound)
	_, err = e.svc.ListRules(t.Context(), "missing")
	requireCode(t, err, CodeNotFound)
	_, err = e.svc.CreateRule(t.Context(), "missing", goodRule("a"))
	requireCode(t, err, CodeNotFound)
}

func TestRules_NameTooLong(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ep, _ := e.newEndpoint(t, "rn")
	in := goodRule(strings.Repeat("n", 101))
	_, err := e.svc.CreateRule(t.Context(), ep.ID, in)
	se := requireCode(t, err, CodeValidation)
	assert.Contains(t, se.Fields, "name")
}
