package routing

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

func tagRule(field string, op domain.Op, value string, values ...string) domain.Rule {
	r := okRule()
	r.Match.Conditions = []domain.Condition{{Field: field, Op: op, Value: value, Values: values}}
	return r
}

func TestValidateRule_TagFields(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		rule      domain.Rule
		wantField string // "" = valid
	}{
		{"tag eq", tagRule("tag.env", domain.OpEq, "prod"), ""},
		{"tag underscore and digits", tagRule("tag.team_2", domain.OpEq, "db"), ""},
		{"tag in", tagRule("tag.env", domain.OpIn, "", "prod", "staging"), ""},
		{"tag re", tagRule("tag.env", domain.OpRe, "prod|staging"), ""},
		{"tag exists", tagRule("tag.env", domain.OpExists, ""), ""},
		{"tag not_exists", tagRule("tag.env", domain.OpNotExists, ""), ""},
		{"tag contains", tagRule("tag.env", domain.OpContains, "pro"), ""},
		{"tag name of 32 chars", tagRule("tag."+strings.Repeat("a", 32), domain.OpEq, "x"), ""},

		{"tag without name", tagRule("tag.", domain.OpEq, "x"), "match.conditions[0].field"},
		{"tag bare", tagRule("tag", domain.OpEq, "x"), "match.conditions[0].field"},
		{"tag upper case name", tagRule("tag.Env", domain.OpEq, "x"), "match.conditions[0].field"},
		{"tag name starting with digit", tagRule("tag.1x", domain.OpEq, "x"), "match.conditions[0].field"},
		{"tag name with dash", tagRule("tag.a-b", domain.OpEq, "x"), "match.conditions[0].field"},
		{"tag name with dot", tagRule("tag.a.b", domain.OpEq, "x"), "match.conditions[0].field"},
		{"tag name too long", tagRule("tag."+strings.Repeat("a", 33), domain.OpEq, "x"), "match.conditions[0].field"},
		{"tags plural is not a field", tagRule("tags.env", domain.OpEq, "x"), "match.conditions[0].field"},
		{"unknown op still errors", tagRule("tag.env", "glob", "x"), "match.conditions[0].op"},
		{"eq with values still errors", tagRule("tag.env", domain.OpEq, "x", "y"), "match.conditions[0].values"},
		{"in without values still errors", tagRule("tag.env", domain.OpIn, ""), "match.conditions[0].values"},
		{"bad regex still errors", tagRule("tag.env", domain.OpRe, "("), "match.conditions[0].value"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := ValidateRule(tc.rule)
			if tc.wantField == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			var ve *ValidationError
			require.ErrorAs(t, err, &ve)
			var got []string
			for _, f := range ve.Fields {
				got = append(got, f.Field)
			}
			assert.Contains(t, got, tc.wantField)
		})
	}
}

func TestCompiledRule_TagConditions(t *testing.T) {
	t.Parallel()
	g := domain.AlertGroup{
		Source: domain.SourceGrafana,
		Tags:   map[string]string{"env": "prod", "team": "db"},
	}
	alert := domain.Alert{Status: domain.StatusFiring, Labels: map[string]string{"env": "from-label"}}
	untagged := domain.AlertGroup{Source: domain.SourceGrafana}

	tests := []struct {
		name          string
		c             domain.Condition
		wantTagged    bool
		wantUntagged  bool
		wantUntaggedN string
	}{
		{name: "eq hit", c: domain.Condition{Field: "tag.env", Op: domain.OpEq, Value: "prod"}, wantTagged: true},
		{name: "eq miss", c: domain.Condition{Field: "tag.env", Op: domain.OpEq, Value: "staging"}},
		{name: "ne hit", c: domain.Condition{Field: "tag.env", Op: domain.OpNe, Value: "staging"}, wantTagged: true, wantUntagged: true},
		{name: "ne miss", c: domain.Condition{Field: "tag.env", Op: domain.OpNe, Value: "prod"}, wantUntagged: true},
		{name: "in hit", c: domain.Condition{Field: "tag.env", Op: domain.OpIn, Values: []string{"staging", "prod"}}, wantTagged: true},
		{name: "in miss", c: domain.Condition{Field: "tag.env", Op: domain.OpIn, Values: []string{"staging"}}},
		{name: "not_in", c: domain.Condition{Field: "tag.env", Op: domain.OpNotIn, Values: []string{"staging"}}, wantTagged: true, wantUntagged: true},
		{name: "re anchored", c: domain.Condition{Field: "tag.env", Op: domain.OpRe, Value: "pro"}},
		{name: "re full", c: domain.Condition{Field: "tag.env", Op: domain.OpRe, Value: "pr.*"}, wantTagged: true},
		{name: "not_re", c: domain.Condition{Field: "tag.env", Op: domain.OpNotRe, Value: "dev.*"}, wantTagged: true, wantUntagged: true},
		{name: "contains", c: domain.Condition{Field: "tag.team", Op: domain.OpContains, Value: "d"}, wantTagged: true},
		{name: "exists", c: domain.Condition{Field: "tag.env", Op: domain.OpExists}, wantTagged: true},
		{name: "exists missing tag", c: domain.Condition{Field: "tag.nope", Op: domain.OpExists}},
		{name: "not_exists missing tag", c: domain.Condition{Field: "tag.nope", Op: domain.OpNotExists}, wantTagged: true, wantUntagged: true},
		{name: "not_exists present tag", c: domain.Condition{Field: "tag.env", Op: domain.OpNotExists}, wantUntagged: true},
		{name: "missing tag is the empty string", c: domain.Condition{Field: "tag.nope", Op: domain.OpEq, Value: ""}, wantTagged: true, wantUntagged: true},
		// A tag is not a label: label.env reads the alert, tag.env reads the request.
		{name: "label.env is independent of tag.env", c: domain.Condition{Field: "label.env", Op: domain.OpEq, Value: "prod"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := compiled(t, domain.Rule{Action: domain.ActionDeliver, Match: domain.Match{Conditions: []domain.Condition{tc.c}}})
			assert.Equal(t, tc.wantTagged, c.MatchesGroup(g) && c.MatchesAlert(g, alert), "tagged request")
			assert.Equal(t, tc.wantUntagged, c.MatchesGroup(untagged) && c.MatchesAlert(untagged, alert), "request without tags")
		})
	}
}

func TestResolve_TagRouting(t *testing.T) {
	t.Parallel()
	prodOnly := rule("prod", 0, domain.ActionDeliver, cond("tag.env", domain.OpEq, "prod"))
	muteStaging := rule("mute", 1, domain.ActionMute, cond("tag.env", domain.OpEq, "staging"))

	t.Run("tag routes the whole request to the rule", func(t *testing.T) {
		t.Parallel()
		g := three()
		g.Tags = map[string]string{"env": "prod"}
		plans := New().Resolve(endpoint(), []domain.Rule{prodOnly}, g, now)
		require.Equal(t, []string{"rule-prod"}, planNames(plans))
		assert.Equal(t, map[string]string{"env": "prod"}, plans[0].Group.Tags, "tags travel with the plan")
	})

	t.Run("another tag value falls through to the default rule", func(t *testing.T) {
		t.Parallel()
		g := three()
		g.Tags = map[string]string{"env": "dev"}
		plans := New().Resolve(endpoint(), []domain.Rule{prodOnly}, g, now)
		require.Equal(t, []string{"default"}, planNames(plans))
		assert.Equal(t, map[string]string{"env": "dev"}, plans[0].Group.Tags)
	})

	t.Run("no tags falls through too", func(t *testing.T) {
		t.Parallel()
		plans := New().Resolve(endpoint(), []domain.Rule{prodOnly}, three(), now)
		require.Equal(t, []string{"default"}, planNames(plans))
	})

	t.Run("a tag-based mute rule mutes", func(t *testing.T) {
		t.Parallel()
		g := three()
		g.Tags = map[string]string{"env": "staging"}
		plans := New().Resolve(endpoint(), []domain.Rule{prodOnly, muteStaging}, g, now)
		require.Len(t, plans, 1)
		assert.Equal(t, domain.ActionMute, plans[0].Action)
	})

	t.Run("a partial split keeps the tags on every sub-group", func(t *testing.T) {
		t.Parallel()
		g := three()
		g.Tags = map[string]string{"env": "prod"}
		onlyWarning := rule("w", 0, domain.ActionDeliver, sev("warning"), cond("tag.env", domain.OpEq, "prod"))
		plans := New().Resolve(endpoint(), []domain.Rule{onlyWarning}, g, now)
		require.Len(t, plans, 2)
		for _, p := range plans {
			assert.Equal(t, map[string]string{"env": "prod"}, p.Group.Tags)
		}
	})
}
