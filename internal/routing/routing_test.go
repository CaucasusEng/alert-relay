package routing

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

func okRule() domain.Rule {
	return domain.Rule{
		Name:    "r",
		Enabled: true,
		Action:  domain.ActionDeliver,
		Match: domain.Match{Conditions: []domain.Condition{
			{Field: "label.severity", Op: domain.OpEq, Value: "critical"},
		}},
	}
}

func TestValidateRule(t *testing.T) {
	t.Parallel()

	future := time.Now().Add(time.Hour)
	cond := func(field string, op domain.Op, value string, values ...string) domain.Condition {
		return domain.Condition{Field: field, Op: op, Value: value, Values: values}
	}
	withConds := func(cs ...domain.Condition) domain.Rule {
		r := okRule()
		r.Match.Conditions = cs
		return r
	}
	many := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "v"
		}
		return out
	}

	tests := []struct {
		name      string
		rule      domain.Rule
		wantField string // "" = valid
	}{
		{"valid eq", okRule(), ""},
		{"empty match is valid (matches all)", domain.Rule{Name: "all", Action: domain.ActionDeliver}, ""},
		{"valid mute with expiry", domain.Rule{Name: "m", Action: domain.ActionMute, MuteUntil: future}, ""},
		{"valid all fields", withConds(
			cond("label.alertname", domain.OpRe, "High.*"),
			cond("annotation.summary", domain.OpContains, "disk"),
			cond("status", domain.OpEq, "firing"),
			cond("group_label.team", domain.OpIn, "", "a", "b"),
			cond("common_label.env", domain.OpNotIn, "", "dev"),
			cond("receiver", domain.OpNe, "x"),
			cond("label.instance", domain.OpExists, ""),
			cond("label.job", domain.OpNotExists, ""),
			cond("label.team", domain.OpNotRe, "(?i)dev.*"),
		), ""},
		{"dotted annotation key", withConds(cond("annotation.runbook_url.v1-x", domain.OpExists, "")), ""},

		{"bad action", domain.Rule{Action: "pause"}, "action"},
		{"empty action", domain.Rule{Name: "x"}, "action"},
		{"mute with continue", domain.Rule{Action: domain.ActionMute, Continue: true}, "continue"},
		{"mute with template", domain.Rule{Action: domain.ActionMute, Template: "x"}, "template"},
		{"mute with override", domain.Rule{Action: domain.ActionMute, DestinationOverride: json.RawMessage(`{"a":1}`)}, "destination_override"},
		{"mute with null override is fine", domain.Rule{Name: "m", Action: domain.ActionMute, DestinationOverride: json.RawMessage(`null`)}, ""},
		{"mute with empty object override is fine (store default)", domain.Rule{Name: "m", Action: domain.ActionMute, DestinationOverride: json.RawMessage(` {} `)}, ""},
		{"empty name", domain.Rule{Action: domain.ActionDeliver}, "name"},
		{"blank name", domain.Rule{Name: "   ", Action: domain.ActionDeliver}, "name"},
		{"name too long", domain.Rule{Name: strings.Repeat("n", 101), Action: domain.ActionDeliver}, "name"},
		{"name of 100 runes is fine", domain.Rule{Name: strings.Repeat("ä", 100), Action: domain.ActionDeliver}, ""},
		{"override must be an object", domain.Rule{Name: "x", Action: domain.ActionDeliver, DestinationOverride: json.RawMessage(`["a"]`)}, "destination_override"},
		{"override object is fine", domain.Rule{Name: "x", Action: domain.ActionDeliver, DestinationOverride: json.RawMessage(`{"chat_id":null}`)}, ""},
		{"deliver with mute_until", domain.Rule{Action: domain.ActionDeliver, MuteUntil: future}, "mute_until"},
		{"bad match status", domain.Rule{Action: domain.ActionDeliver, Match: domain.Match{Status: "weird"}}, "match.status"},
		{"unknown field", withConds(cond("labels.x", domain.OpEq, "v")), "match.conditions[0].field"},
		{"missing label name", withConds(cond("label.", domain.OpEq, "v")), "match.conditions[0].field"},
		{"bad label name", withConds(cond("label.9x", domain.OpEq, "v")), "match.conditions[0].field"},
		{"status with suffix", withConds(cond("status.x", domain.OpEq, "firing")), "match.conditions[0].field"},
		{"receiver with suffix", withConds(cond("receiver.x", domain.OpEq, "a")), "match.conditions[0].field"},
		{"unknown op", withConds(cond("label.a", "glob", "v")), "match.conditions[0].op"},
		{"empty op", withConds(cond("label.a", "", "v")), "match.conditions[0].op"},
		{"second condition reported by index", withConds(
			cond("label.a", domain.OpEq, "v"), cond("label.b", "nope", "v")), "match.conditions[1].op"},
		{"eq with values", withConds(cond("label.a", domain.OpEq, "v", "x")), "match.conditions[0].values"},
		{"contains empty", withConds(cond("label.a", domain.OpContains, "")), "match.conditions[0].value"},
		{"regex does not compile", withConds(cond("label.a", domain.OpRe, "(")), "match.conditions[0].value"},
		{"regex too long", withConds(cond("label.a", domain.OpRe, strings.Repeat("a", 257))), "match.conditions[0].value"},
		{"regex exactly 256 ok", withConds(cond("label.a", domain.OpRe, strings.Repeat("a", 256))), ""},
		{"regex with backreference is not RE2", withConds(cond("label.a", domain.OpRe, `(a)\1`)), "match.conditions[0].value"},
		{"in without values", withConds(cond("label.a", domain.OpIn, "")), "match.conditions[0].values"},
		{"in with value", withConds(cond("label.a", domain.OpIn, "x", "y")), "match.conditions[0].value"},
		{"in too many values", withConds(cond("label.a", domain.OpIn, "", many(51)...)), "match.conditions[0].values"},
		{"in 50 values ok", withConds(cond("label.a", domain.OpIn, "", many(50)...)), ""},
		{"in empty member", withConds(cond("label.a", domain.OpIn, "", "x", "")), "match.conditions[0].values[1]"},
		{"exists with value", withConds(cond("label.a", domain.OpExists, "v")), "match.conditions[0].value"},
		{"exists with values", withConds(cond("label.a", domain.OpNotExists, "", "v")), "match.conditions[0].values"},
		{"status eq garbage", withConds(cond("status", domain.OpEq, "pending")), "match.conditions[0].value"},
		{"status in garbage", withConds(cond("status", domain.OpIn, "", "firing", "x")), "match.conditions[0].values[1]"},
		{"too many conditions", func() domain.Rule {
			r := okRule()
			r.Match.Conditions = nil
			for range MaxConditions + 1 {
				r.Match.Conditions = append(r.Match.Conditions, cond("label.a", domain.OpExists, ""))
			}
			return r
		}(), "match.conditions"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := ValidateRule(tc.rule)
			if tc.wantField == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			var ve *ValidationError
			require.ErrorAs(t, err, &ve)
			var fields []string
			for _, f := range ve.Fields {
				fields = append(fields, f.Field)
			}
			assert.Contains(t, fields, tc.wantField)
		})
	}

	t.Run("all problems are reported", func(t *testing.T) {
		t.Parallel()
		r := domain.Rule{Action: domain.ActionMute, Continue: true, Template: "x"}
		var ve *ValidationError
		require.ErrorAs(t, ValidateRule(r), &ve)
		assert.GreaterOrEqual(t, len(ve.Fields), 2)
		assert.Contains(t, ve.Error(), "continue")
	})

	t.Run("regex text is not echoed", func(t *testing.T) {
		t.Parallel()
		err := ValidateRule(withConds(cond("label.a", domain.OpRe, "(secret-value")))
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "secret-value")
	})
}

func compiled(t *testing.T, r domain.Rule) *CompiledRule {
	t.Helper()
	if r.Name == "" {
		r.Name = "t"
	}
	c, err := CompileRule(r)
	require.NoError(t, err)
	return c
}

func TestCompiledRule_Operators(t *testing.T) {
	t.Parallel()

	alert := domain.Alert{
		Status:      domain.StatusFiring,
		Labels:      map[string]string{"alertname": "HighCPU", "severity": "critical", "empty": ""},
		Annotations: map[string]string{"summary": "CPU is at 99% on db-1"},
	}
	g := domain.AlertGroup{
		Source:       domain.SourceAlertmanager,
		Receiver:     "oncall",
		GroupLabels:  map[string]string{"team": "db"},
		CommonLabels: map[string]string{"env": "prod"},
	}

	tests := []struct {
		name string
		c    domain.Condition
		want bool
	}{
		{"eq hit", domain.Condition{Field: "label.severity", Op: domain.OpEq, Value: "critical"}, true},
		{"eq miss", domain.Condition{Field: "label.severity", Op: domain.OpEq, Value: "warning"}, false},
		{"eq missing label vs empty", domain.Condition{Field: "label.nope", Op: domain.OpEq, Value: ""}, true},
		{"ne hit", domain.Condition{Field: "label.severity", Op: domain.OpNe, Value: "warning"}, true},
		{"ne on missing label is true", domain.Condition{Field: "label.nope", Op: domain.OpNe, Value: "x"}, true},
		{"in hit", domain.Condition{Field: "label.severity", Op: domain.OpIn, Values: []string{"warning", "critical"}}, true},
		{"in miss", domain.Condition{Field: "label.severity", Op: domain.OpIn, Values: []string{"warning"}}, false},
		{"not_in hit", domain.Condition{Field: "label.severity", Op: domain.OpNotIn, Values: []string{"warning"}}, true},
		{"not_in miss", domain.Condition{Field: "label.severity", Op: domain.OpNotIn, Values: []string{"critical"}}, false},
		{"re anchored full match", domain.Condition{Field: "label.alertname", Op: domain.OpRe, Value: "High.*"}, true},
		{"re anchored no partial", domain.Condition{Field: "label.alertname", Op: domain.OpRe, Value: "High"}, false},
		{"re alternation stays anchored", domain.Condition{Field: "label.alertname", Op: domain.OpRe, Value: "Low|HighCPU"}, true},
		{"re alternation partial no", domain.Condition{Field: "label.alertname", Op: domain.OpRe, Value: "High|CPU"}, false},
		{"re case sensitive", domain.Condition{Field: "label.alertname", Op: domain.OpRe, Value: "highcpu"}, false},
		{"re case insensitive flag", domain.Condition{Field: "label.alertname", Op: domain.OpRe, Value: "(?i)highcpu"}, true},
		{"re on missing label matches empty", domain.Condition{Field: "label.nope", Op: domain.OpRe, Value: ".*"}, true},
		{"not_re hit", domain.Condition{Field: "label.alertname", Op: domain.OpNotRe, Value: "Disk.*"}, true},
		{"not_re miss", domain.Condition{Field: "label.alertname", Op: domain.OpNotRe, Value: "High.*"}, false},
		{"contains hit", domain.Condition{Field: "annotation.summary", Op: domain.OpContains, Value: "db-1"}, true},
		{"contains case sensitive", domain.Condition{Field: "annotation.summary", Op: domain.OpContains, Value: "DB-1"}, false},
		{"exists non-empty", domain.Condition{Field: "label.severity", Op: domain.OpExists}, true},
		{"exists empty value is absent", domain.Condition{Field: "label.empty", Op: domain.OpExists}, false},
		{"exists missing", domain.Condition{Field: "label.nope", Op: domain.OpExists}, false},
		{"not_exists missing", domain.Condition{Field: "label.nope", Op: domain.OpNotExists}, true},
		{"not_exists empty value", domain.Condition{Field: "label.empty", Op: domain.OpNotExists}, true},
		{"status eq", domain.Condition{Field: "status", Op: domain.OpEq, Value: "firing"}, true},
		{"status ne", domain.Condition{Field: "status", Op: domain.OpNe, Value: "firing"}, false},
		{"receiver eq (group scope)", domain.Condition{Field: "receiver", Op: domain.OpEq, Value: "oncall"}, true},
		{"group_label eq", domain.Condition{Field: "group_label.team", Op: domain.OpEq, Value: "db"}, true},
		{"group_label miss", domain.Condition{Field: "group_label.team", Op: domain.OpEq, Value: "web"}, false},
		{"common_label eq", domain.Condition{Field: "common_label.env", Op: domain.OpEq, Value: "prod"}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := compiled(t, domain.Rule{Action: domain.ActionDeliver, Match: domain.Match{Conditions: []domain.Condition{tc.c}}})
			got := c.MatchesGroup(g) && c.MatchesAlert(g, alert)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestCompiledRule_SourceAndStatusFilters(t *testing.T) {
	t.Parallel()

	g := domain.AlertGroup{Source: domain.SourceGrafana}
	firing := domain.Alert{Status: domain.StatusFiring}
	resolved := domain.Alert{Status: domain.StatusResolved}

	t.Run("empty sources match any", func(t *testing.T) {
		t.Parallel()
		assert.True(t, compiled(t, domain.Rule{Action: domain.ActionDeliver}).MatchesGroup(g))
	})
	t.Run("source list", func(t *testing.T) {
		t.Parallel()
		c := compiled(t, domain.Rule{Action: domain.ActionDeliver, Match: domain.Match{Sources: []domain.SourceKind{domain.SourceAlertmanager}}})
		assert.False(t, c.MatchesGroup(g))
		assert.True(t, c.MatchesGroup(domain.AlertGroup{Source: domain.SourceAlertmanager}))
	})
	t.Run("status filter", func(t *testing.T) {
		t.Parallel()
		c := compiled(t, domain.Rule{Action: domain.ActionDeliver, Match: domain.Match{Status: domain.StatusResolved}})
		assert.False(t, c.MatchesAlert(g, firing))
		assert.True(t, c.MatchesAlert(g, resolved))
	})
	t.Run("conditions are ANDed", func(t *testing.T) {
		t.Parallel()
		c := compiled(t, domain.Rule{Action: domain.ActionDeliver, Match: domain.Match{Conditions: []domain.Condition{
			{Field: "label.a", Op: domain.OpEq, Value: "1"},
			{Field: "label.b", Op: domain.OpEq, Value: "2"},
		}}})
		assert.True(t, c.MatchesAlert(g, domain.Alert{Labels: map[string]string{"a": "1", "b": "2"}}))
		assert.False(t, c.MatchesAlert(g, domain.Alert{Labels: map[string]string{"a": "1", "b": "3"}}))
	})
}

func FuzzRuleRegex(f *testing.F) {
	for _, s := range []string{"", "a", "(", "a|b", "(?i)x", `\d+`, "[", "a{1,1000}", strings.Repeat("(", 300)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, pattern string) {
		r := okRule()
		r.Match.Conditions = []domain.Condition{{Field: "label.a", Op: domain.OpRe, Value: pattern}}
		c, err := CompileRule(r)
		if err == nil {
			_ = c.MatchesAlert(domain.AlertGroup{}, domain.Alert{Labels: map[string]string{"a": "abc"}})
		}
	})
}
