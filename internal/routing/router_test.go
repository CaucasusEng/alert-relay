package routing

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

var now = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

func al(status domain.AlertStatus, labels, annotations map[string]string) domain.Alert {
	return domain.Alert{Status: status, Labels: labels, Annotations: annotations}
}

func lbl(kv ...string) map[string]string {
	m := map[string]string{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

func grp(alerts ...domain.Alert) domain.AlertGroup {
	return domain.AlertGroup{
		Source:            domain.SourceAlertmanager,
		Receiver:          "hook",
		Status:            domain.StatusFiring,
		GroupLabels:       lbl("alertname", "A"),
		CommonLabels:      lbl("sender", "common"),
		CommonAnnotations: lbl("sender", "common"),
		Title:             "sender title",
		Message:           "sender message",
		TruncatedAlerts:   5,
		Alerts:            alerts,
	}
}

func cond(field string, op domain.Op, value string) domain.Condition {
	return domain.Condition{Field: field, Op: op, Value: value}
}

func rule(id string, pos int, action domain.RuleAction, conds ...domain.Condition) domain.Rule {
	return domain.Rule{
		ID: id, Name: "rule-" + id, Position: pos, Enabled: true, Action: action,
		Match: domain.Match{Conditions: conds},
	}
}

func sev(v string) domain.Condition { return cond("label.severity", domain.OpEq, v) }

func endpoint() domain.Endpoint {
	return domain.Endpoint{
		ID: "ep1", Service: "telegram", Template: "ep-template",
		Destination: json.RawMessage(`{"chat_id":"100","parse_mode":"HTML"}`),
	}
}

func planNames(ps []domain.DeliveryPlan) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.RuleName
	}
	return out
}

func alertNames(p domain.DeliveryPlan) []string {
	var out []string
	for _, a := range p.Group.Alerts {
		out = append(out, a.Labels["n"])
	}
	return out
}

func three() domain.AlertGroup {
	return grp(
		al(domain.StatusFiring, lbl("n", "1", "severity", "critical", "team", "db", "env", "prod"), lbl("runbook", "x")),
		al(domain.StatusFiring, lbl("n", "2", "severity", "warning", "team", "db", "env", "prod"), lbl("runbook", "x")),
		al(domain.StatusResolved, lbl("n", "3", "severity", "critical", "team", "web", "env", "prod"), lbl("runbook", "y")),
	)
}

func TestResolve_DefaultRuleOnly(t *testing.T) {
	t.Parallel()
	g := three()
	plans := New().Resolve(endpoint(), nil, g, now)

	require.Len(t, plans, 1)
	p := plans[0]
	assert.Equal(t, "", p.RuleID)
	assert.Equal(t, "default", p.RuleName)
	assert.Equal(t, domain.ActionDeliver, p.Action)
	assert.Equal(t, "ep-template", p.Template)
	assert.JSONEq(t, `{"chat_id":"100","parse_mode":"HTML"}`, string(p.Destination))
	assert.Equal(t, g, p.Group, "the whole group is untouched: sender values stay")
}

func TestResolve_EmptyGroupStillYieldsOneDefaultPlan(t *testing.T) {
	t.Parallel()
	plans := New().Resolve(endpoint(), []domain.Rule{rule("r1", 0, domain.ActionMute)}, grp(), now)
	require.Len(t, plans, 1)
	assert.Equal(t, "default", plans[0].RuleName)
	assert.Empty(t, plans[0].Group.Alerts)
}

func TestResolve_FirstMatchWinsAndPartitions(t *testing.T) {
	t.Parallel()
	rules := []domain.Rule{
		rule("crit", 0, domain.ActionDeliver, sev("critical")),
		rule("any", 1, domain.ActionDeliver), // matches everything left
	}
	plans := New().Resolve(endpoint(), rules, three(), now)

	require.Equal(t, []string{"rule-crit", "rule-any"}, planNames(plans), "no default plan: nothing falls through")
	assert.Equal(t, []string{"1", "3"}, alertNames(plans[0]))
	assert.Equal(t, []string{"2"}, alertNames(plans[1]))
}

func TestResolve_UnmatchedFallsToDefaultWhichIsLast(t *testing.T) {
	t.Parallel()
	rules := []domain.Rule{
		rule("warn", 5, domain.ActionDeliver, sev("warning")),
		rule("crit", 1, domain.ActionDeliver, sev("critical")),
	}
	g := three()
	g.Alerts = append(g.Alerts, al(domain.StatusFiring, lbl("n", "4", "severity", "info"), nil))
	plans := New().Resolve(endpoint(), rules, g, now)

	require.Equal(t, []string{"rule-crit", "rule-warn", "default"}, planNames(plans), "position order, default last")
	assert.Equal(t, []string{"1", "3"}, alertNames(plans[0]))
	assert.Equal(t, []string{"2"}, alertNames(plans[1]))
	assert.Equal(t, []string{"4"}, alertNames(plans[2]))
	assert.Equal(t, "", plans[2].RuleID)
}

func TestResolve_PositionOrderIgnoresSliceOrderAndIsStable(t *testing.T) {
	t.Parallel()
	a := rule("a", 2, domain.ActionDeliver)
	b := rule("b", 1, domain.ActionDeliver, sev("critical"))
	c := rule("c", 1, domain.ActionDeliver, sev("critical")) // same position as b: input order decides
	plans := New().Resolve(endpoint(), []domain.Rule{a, c, b}, three(), now)
	assert.Equal(t, []string{"rule-c", "rule-a"}, planNames(plans), "c precedes b in the input and claims critical")
}

func TestResolve_Continue(t *testing.T) {
	t.Parallel()
	fan := rule("a", 0, domain.ActionDeliver, sev("critical"))
	fan.Continue = true
	fan.DestinationOverride = json.RawMessage(`{"chat_id":"A"}`)
	second := rule("b", 1, domain.ActionDeliver, sev("critical"))
	second.DestinationOverride = json.RawMessage(`{"chat_id":"B"}`)

	plans := New().Resolve(endpoint(), []domain.Rule{fan, second}, three(), now)

	require.Equal(t, []string{"rule-a", "rule-b", "default"}, planNames(plans))
	assert.Equal(t, []string{"1", "3"}, alertNames(plans[0]))
	assert.Equal(t, []string{"1", "3"}, alertNames(plans[1]), "fan-out: the same alerts reach the second rule")
	assert.Equal(t, []string{"2"}, alertNames(plans[2]), "matched-with-continue alerts do not also reach default")
	assert.JSONEq(t, `{"chat_id":"A","parse_mode":"HTML"}`, string(plans[0].Destination))
	assert.JSONEq(t, `{"chat_id":"B","parse_mode":"HTML"}`, string(plans[1].Destination))
}

func TestResolve_ContinueWithoutLaterMatchStillCountsAsMatched(t *testing.T) {
	t.Parallel()
	r := rule("a", 0, domain.ActionDeliver, sev("critical"))
	r.Continue = true
	plans := New().Resolve(endpoint(), []domain.Rule{r}, three(), now)
	require.Equal(t, []string{"rule-a", "default"}, planNames(plans))
	assert.Equal(t, []string{"1", "3"}, alertNames(plans[0]))
	assert.Equal(t, []string{"2"}, alertNames(plans[1]))
}

func TestResolve_DisabledAndInvalidRulesAreSkipped(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	r := New(WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))

	disabled := rule("off", 0, domain.ActionMute)
	disabled.Enabled = false
	invalid := rule("bad", 1, domain.ActionDeliver, cond("label.a", domain.OpRe, "("))
	plans := r.Resolve(endpoint(), []domain.Rule{disabled, invalid}, three(), now)

	require.Len(t, plans, 1)
	assert.Equal(t, "default", plans[0].RuleName)
	assert.Contains(t, logs.String(), "skipping invalid rule")
	assert.Contains(t, logs.String(), "rule_id=bad")
	assert.NotContains(t, logs.String(), `"("`, "the regex text itself is not logged")
}

func TestResolve_Mute(t *testing.T) {
	t.Parallel()
	future, past := now.Add(time.Hour), now.Add(-time.Hour)

	tests := []struct {
		name      string
		muteUntil time.Time
		wantMuted bool
	}{
		{"until changed (zero)", time.Time{}, true},
		{"active expiry", future, true},
		{"expired", past, false},
		{"expires exactly now", now, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := rule("m", 0, domain.ActionMute, cond("label.alertname", domain.OpExists, ""), sev("critical"))
			m.MuteUntil = tc.muteUntil
			g := grp(al(domain.StatusFiring, lbl("alertname", "A", "severity", "critical"), nil))
			plans := New().Resolve(endpoint(), []domain.Rule{m}, g, now)
			require.Len(t, plans, 1)
			if tc.wantMuted {
				assert.Equal(t, domain.ActionMute, plans[0].Action)
				assert.Equal(t, "m", plans[0].RuleID)
				assert.Equal(t, "rule-m", plans[0].RuleName)
			} else {
				assert.Equal(t, domain.ActionDeliver, plans[0].Action)
				assert.Equal(t, "default", plans[0].RuleName)
			}
		})
	}
}

func TestResolve_MuteSplitsTheRequest(t *testing.T) {
	t.Parallel()
	mute := rule("m", 0, domain.ActionMute, sev("warning"))
	plans := New().Resolve(endpoint(), []domain.Rule{mute}, three(), now)

	require.Equal(t, []string{"rule-m", "default"}, planNames(plans))
	assert.Equal(t, domain.ActionMute, plans[0].Action)
	assert.Equal(t, domain.ActionDeliver, plans[1].Action)
	assert.Equal(t, []string{"2"}, alertNames(plans[0]))
	assert.Equal(t, []string{"1", "3"}, alertNames(plans[1]))
}

func TestResolve_GroupAndAlertLevelMatching(t *testing.T) {
	t.Parallel()
	g := three()
	g.Source = domain.SourceGrafana
	g.GroupLabels = lbl("team", "db")
	g.CommonLabels = lbl("env", "prod")

	tests := []struct {
		name string
		rule func() domain.Rule
		want []string // alert names claimed by the rule; nil = rule does not match
	}{
		{"source match", func() domain.Rule {
			r := rule("r", 0, domain.ActionDeliver)
			r.Match.Sources = []domain.SourceKind{domain.SourceGrafana}
			return r
		}, []string{"1", "2", "3"}},
		{"source mismatch", func() domain.Rule {
			r := rule("r", 0, domain.ActionDeliver)
			r.Match.Sources = []domain.SourceKind{domain.SourceAlertmanager}
			return r
		}, nil},
		{"status filter", func() domain.Rule {
			r := rule("r", 0, domain.ActionDeliver)
			r.Match.Status = domain.StatusResolved
			return r
		}, []string{"3"}},
		{"receiver", func() domain.Rule { return rule("r", 0, domain.ActionDeliver, cond("receiver", domain.OpEq, "hook")) }, []string{"1", "2", "3"}},
		{"receiver mismatch", func() domain.Rule { return rule("r", 0, domain.ActionDeliver, cond("receiver", domain.OpEq, "other")) }, nil},
		{"group_label", func() domain.Rule {
			return rule("r", 0, domain.ActionDeliver, cond("group_label.team", domain.OpEq, "db"))
		}, []string{"1", "2", "3"}},
		{"group_label mismatch", func() domain.Rule {
			return rule("r", 0, domain.ActionDeliver, cond("group_label.team", domain.OpEq, "web"))
		}, nil},
		{"common_label", func() domain.Rule {
			return rule("r", 0, domain.ActionDeliver, cond("common_label.env", domain.OpEq, "prod"))
		}, []string{"1", "2", "3"}},
		{"alert status condition", func() domain.Rule { return rule("r", 0, domain.ActionDeliver, cond("status", domain.OpEq, "firing")) }, []string{"1", "2"}},
		{"annotation", func() domain.Rule {
			return rule("r", 0, domain.ActionDeliver, cond("annotation.runbook", domain.OpEq, "y"))
		}, []string{"3"}},
		{"group and alert conditions are ANDed", func() domain.Rule {
			return rule("r", 0, domain.ActionDeliver, cond("group_label.team", domain.OpEq, "db"), cond("label.team", domain.OpEq, "web"))
		}, []string{"3"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plans := New().Resolve(endpoint(), []domain.Rule{tc.rule()}, g, now)
			if tc.want == nil {
				require.Len(t, plans, 1)
				assert.Equal(t, "default", plans[0].RuleName)
				return
			}
			assert.Equal(t, "rule-r", plans[0].RuleName)
			assert.Equal(t, tc.want, alertNames(plans[0]))
		})
	}
}

func TestResolve_EveryOperatorEndToEnd(t *testing.T) {
	t.Parallel()
	g := grp(
		al(domain.StatusFiring, lbl("n", "1", "severity", "critical", "alertname", "HighCPU", "env", "prod"), lbl("summary", "cpu 99%")),
		al(domain.StatusFiring, lbl("n", "2", "severity", "warning", "alertname", "DiskFull"), nil),
		al(domain.StatusResolved, lbl("n", "3", "alertname", "HighMem", "env", "staging"), lbl("summary", "mem")),
	)
	tests := []struct {
		name string
		c    domain.Condition
		want []string
	}{
		{"eq", cond("label.severity", domain.OpEq, "critical"), []string{"1"}},
		{"ne includes missing", cond("label.severity", domain.OpNe, "critical"), []string{"2", "3"}},
		{"in", domain.Condition{Field: "label.severity", Op: domain.OpIn, Values: []string{"critical", "warning"}}, []string{"1", "2"}},
		{"not_in includes missing", domain.Condition{Field: "label.severity", Op: domain.OpNotIn, Values: []string{"critical", "warning"}}, []string{"3"}},
		{"re anchored", cond("label.alertname", domain.OpRe, "High.*"), []string{"1", "3"}},
		{"re not partial", cond("label.alertname", domain.OpRe, "High"), nil},
		{"not_re", cond("label.alertname", domain.OpNotRe, "High.*"), []string{"2"}},
		{"re case-insensitive flag", cond("label.alertname", domain.OpRe, "(?i)disk.*"), []string{"2"}},
		{"contains", cond("annotation.summary", domain.OpContains, "cpu"), []string{"1"}},
		{"exists", cond("label.env", domain.OpExists, ""), []string{"1", "3"}},
		{"not_exists", cond("label.env", domain.OpNotExists, ""), []string{"2"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plans := New().Resolve(endpoint(), []domain.Rule{rule("r", 0, domain.ActionDeliver, tc.c)}, g, now)
			var got []string
			for _, p := range plans {
				if p.RuleID == "r" {
					got = alertNames(p)
				}
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestSubgroup(t *testing.T) {
	t.Parallel()
	g := three()
	g.Source = domain.SourceGrafana
	g.State = "alerting"
	g.Title, g.Message = "T", "M"

	t.Run("whole group is returned unchanged", func(t *testing.T) {
		t.Parallel()
		got := Subgroup(g, g.Alerts)
		assert.Equal(t, g, got)
	})

	t.Run("strict subset recomputes status and common maps and clears title", func(t *testing.T) {
		t.Parallel()
		got := Subgroup(g, []domain.Alert{g.Alerts[0], g.Alerts[2]})
		assert.Equal(t, domain.StatusFiring, got.Status)
		assert.Equal(t, lbl("severity", "critical", "env", "prod"), got.CommonLabels)
		assert.Empty(t, got.CommonAnnotations)
		assert.NotNil(t, got.CommonAnnotations, "never nil")
		assert.Empty(t, got.Title)
		assert.Empty(t, got.Message)
		assert.Equal(t, "alerting", got.State)
		assert.Equal(t, g.Receiver, got.Receiver, "group-level fields are copied")
		assert.Equal(t, g.GroupLabels, got.GroupLabels)
	})

	t.Run("all-resolved subset is resolved and ok", func(t *testing.T) {
		t.Parallel()
		got := Subgroup(g, []domain.Alert{g.Alerts[2]})
		assert.Equal(t, domain.StatusResolved, got.Status)
		assert.Equal(t, "ok", got.State)
		assert.Equal(t, g.Alerts[2].Labels, got.CommonLabels)
		assert.Equal(t, g.Alerts[2].Annotations, got.CommonAnnotations)
	})

	t.Run("alertmanager state is untouched", func(t *testing.T) {
		t.Parallel()
		am := three()
		got := Subgroup(am, am.Alerts[:1])
		assert.Equal(t, am.State, got.State)
	})

	t.Run("source maps are not mutated", func(t *testing.T) {
		t.Parallel()
		before := lbl("sender", "common")
		Subgroup(g, g.Alerts[:1])
		assert.Equal(t, before, g.CommonLabels)
	})

	t.Run("empty subset", func(t *testing.T) {
		t.Parallel()
		got := Subgroup(g, nil)
		assert.Equal(t, domain.StatusResolved, got.Status)
		assert.NotNil(t, got.CommonLabels)
		assert.Empty(t, got.CommonLabels)
	})
}

func TestResolve_PartitionRecomputationAndTitle(t *testing.T) {
	t.Parallel()
	rules := []domain.Rule{rule("db", 0, domain.ActionDeliver, cond("label.team", domain.OpEq, "db"))}
	g := three()
	g.Source = domain.SourceGrafana
	g.State = "alerting"
	plans := New().Resolve(endpoint(), rules, g, now)

	require.Equal(t, []string{"rule-db", "default"}, planNames(plans))
	db, def := plans[0].Group, plans[1].Group
	assert.Equal(t, domain.StatusFiring, db.Status)
	assert.Equal(t, "db", db.CommonLabels["team"])
	assert.Equal(t, "prod", db.CommonLabels["env"])
	assert.NotContains(t, db.CommonLabels, "severity", "differs between alerts 1 and 2")
	assert.Equal(t, "x", db.CommonAnnotations["runbook"])
	assert.Empty(t, db.Title)
	assert.Empty(t, db.Message)

	assert.Equal(t, domain.StatusResolved, def.Status, "the default bucket only holds the resolved alert")
	assert.Equal(t, "ok", def.State)
	assert.Equal(t, g.Alerts[2].Labels, def.CommonLabels)
	assert.Empty(t, def.Title)
}

func TestResolve_SenderValuesKeptWhenABucketHoldsEverything(t *testing.T) {
	t.Parallel()
	g := three()
	plans := New().Resolve(endpoint(), []domain.Rule{rule("all", 0, domain.ActionDeliver)}, g, now)
	require.Len(t, plans, 1)
	assert.Equal(t, g.CommonLabels, plans[0].Group.CommonLabels)
	assert.Equal(t, "sender title", plans[0].Group.Title)
	assert.Equal(t, "sender message", plans[0].Group.Message)
	assert.Equal(t, 5, plans[0].Group.TruncatedAlerts)
}

func TestResolve_TruncatedAlertsGoToTheBiggestPlan(t *testing.T) {
	t.Parallel()
	crit := rule("crit", 0, domain.ActionDeliver, sev("critical"))

	t.Run("biggest bucket", func(t *testing.T) {
		t.Parallel()
		plans := New().Resolve(endpoint(), []domain.Rule{crit}, three(), now)
		require.Len(t, plans, 2)
		assert.Equal(t, 5, plans[0].Group.TruncatedAlerts, "2 critical alerts vs 1")
		assert.Zero(t, plans[1].Group.TruncatedAlerts)
	})

	t.Run("tie goes to the first plan", func(t *testing.T) {
		t.Parallel()
		g := three()
		g.Alerts = g.Alerts[:2] // 1 critical, 1 warning
		plans := New().Resolve(endpoint(), []domain.Rule{crit}, g, now)
		require.Len(t, plans, 2)
		assert.Equal(t, 5, plans[0].Group.TruncatedAlerts)
		assert.Zero(t, plans[1].Group.TruncatedAlerts)
	})

	t.Run("fan-out of the whole group counts once", func(t *testing.T) {
		t.Parallel()
		a := rule("a", 0, domain.ActionDeliver)
		a.Continue = true
		b := rule("b", 1, domain.ActionDeliver)
		plans := New().Resolve(endpoint(), []domain.Rule{a, b}, three(), now)
		require.Len(t, plans, 2)
		assert.Equal(t, 5, plans[0].Group.TruncatedAlerts)
		assert.Zero(t, plans[1].Group.TruncatedAlerts)
	})
}

func TestResolve_Template(t *testing.T) {
	t.Parallel()
	own := rule("own", 0, domain.ActionDeliver, sev("critical"))
	own.Template = "rule-template"
	inherit := rule("inh", 1, domain.ActionDeliver, sev("warning"))
	plans := New().Resolve(endpoint(), []domain.Rule{own, inherit}, three(), now)

	require.Equal(t, []string{"rule-own", "rule-inh"}, planNames(plans))
	assert.Equal(t, "rule-template", plans[0].Template)
	assert.Equal(t, "ep-template", plans[1].Template, "inherits the endpoint template")

	ep := endpoint()
	ep.Template = ""
	plans = New().Resolve(ep, []domain.Rule{inherit}, three(), now)
	assert.Equal(t, "", plans[0].Template, "empty means provider default")
}

func TestResolve_DestinationOverride(t *testing.T) {
	t.Parallel()
	withOverride := func(raw string) []domain.Rule {
		r := rule("o", 0, domain.ActionDeliver)
		r.DestinationOverride = json.RawMessage(raw)
		return []domain.Rule{r}
	}
	g := three()
	epDest := `{"chat_id":"100","parse_mode":"HTML"}`

	tests := []struct {
		name     string
		override string
		opts     []Option
		want     string
	}{
		{"no override", "", nil, epDest},
		{"null override means none", "null", nil, epDest},
		{"empty object override means none", "{}", nil, epDest},
		{"replace a key", `{"chat_id":"-77"}`, nil, `{"chat_id":"-77","parse_mode":"HTML"}`},
		{"add a key", `{"message_thread_id":9}`, nil, `{"chat_id":"100","parse_mode":"HTML","message_thread_id":9}`},
		{"null deletes a key", `{"parse_mode":null}`, nil, `{"chat_id":"100"}`},
		{"null for a missing key is a no-op", `{"nothing":null}`, nil, epDest},
		{"numbers stay verbatim", `{"big":12345678901234567890}`, nil, `{"chat_id":"100","parse_mode":"HTML","big":12345678901234567890}`},
		{"not an object falls back", `["x"]`, nil, epDest},
		{"malformed falls back", `{"chat_id":`, nil, epDest},
		{"provider rejects the merge: fallback", `{"chat_id":"-77"}`, []Option{WithDestinationValidator(func(string, json.RawMessage) error { return errors.New("unknown field") })}, epDest},
		{"provider accepts the merge", `{"chat_id":"-77"}`, []Option{WithDestinationValidator(func(string, json.RawMessage) error { return nil })}, `{"chat_id":"-77","parse_mode":"HTML"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			opts := append([]Option{WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))}, tc.opts...)
			plans := New(opts...).Resolve(endpoint(), withOverride(tc.override), g, now)
			require.Len(t, plans, 1)
			assert.JSONEq(t, tc.want, string(plans[0].Destination))
			if strings.Contains(tc.name, "falls back") || strings.Contains(tc.name, "fallback") {
				assert.Contains(t, logs.String(), "destination override ignored")
			}
		})
	}

	t.Run("validator receives the service and the merged config", func(t *testing.T) {
		t.Parallel()
		var gotService string
		var gotCfg json.RawMessage
		r := New(WithDestinationValidator(func(s string, c json.RawMessage) error { gotService, gotCfg = s, c; return nil }))
		r.Resolve(endpoint(), withOverride(`{"chat_id":"1"}`), g, now)
		assert.Equal(t, "telegram", gotService)
		assert.JSONEq(t, `{"chat_id":"1","parse_mode":"HTML"}`, string(gotCfg))
	})

	t.Run("mute plans keep the endpoint destination", func(t *testing.T) {
		t.Parallel()
		m := rule("m", 0, domain.ActionMute)
		plans := New().Resolve(endpoint(), []domain.Rule{m}, g, now)
		assert.JSONEq(t, epDest, string(plans[0].Destination))
	})

	t.Run("endpoint destination bytes are not modified", func(t *testing.T) {
		t.Parallel()
		ep := endpoint()
		before := string(ep.Destination)
		New().Resolve(ep, withOverride(`{"chat_id":"1"}`), g, now)
		assert.Equal(t, before, string(ep.Destination))
	})
}

func TestResolve_CompiledRuleCache(t *testing.T) {
	t.Parallel()
	r := New()
	rl := rule("r1", 0, domain.ActionDeliver, sev("critical"))
	rl.UpdatedAt = now
	g := three()

	plans := r.Resolve(endpoint(), []domain.Rule{rl}, g, now)
	assert.Equal(t, []string{"1", "3"}, alertNames(plans[0]))

	// Same id and updated_at: the cached compilation is reused.
	changed := rl
	changed.Match.Conditions = []domain.Condition{sev("warning")}
	plans = r.Resolve(endpoint(), []domain.Rule{changed}, g, now)
	assert.Equal(t, []string{"1", "3"}, alertNames(plans[0]), "cache keyed by id+updated_at")

	// A new updated_at recompiles.
	changed.UpdatedAt = now.Add(time.Second)
	plans = r.Resolve(endpoint(), []domain.Rule{changed}, g, now)
	assert.Equal(t, []string{"2"}, alertNames(plans[0]))
}

func TestResolve_ConcurrentUse(t *testing.T) {
	t.Parallel()
	r := New()
	rules := []domain.Rule{rule("a", 0, domain.ActionDeliver, sev("critical")), rule("b", 1, domain.ActionMute, sev("warning"))}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				plans := r.Resolve(endpoint(), rules, three(), now)
				if len(plans) != 2 {
					t.Error("unexpected plan count")
				}
			}
		})
	}
	wg.Wait()
}

func TestResolve_DoesNotMutateInputs(t *testing.T) {
	t.Parallel()
	g := three()
	snapshot, err := json.Marshal(g)
	require.NoError(t, err)
	rules := []domain.Rule{rule("db", 0, domain.ActionDeliver, cond("label.team", domain.OpEq, "db"))}
	New().Resolve(endpoint(), rules, g, now)
	after, err := json.Marshal(g)
	require.NoError(t, err)
	assert.JSONEq(t, string(snapshot), string(after))
}

func TestMergePatch_RFC7386Vectors(t *testing.T) {
	t.Parallel()
	tests := []struct{ target, patch, want string }{
		{`{"a":"b"}`, `{"a":"c"}`, `{"a":"c"}`},
		{`{"a":"b"}`, `{"b":"c"}`, `{"a":"b","b":"c"}`},
		{`{"a":"b"}`, `{"a":null}`, `{}`},
		{`{"a":"b","b":"c"}`, `{"a":null}`, `{"b":"c"}`},
		{`{"a":["b"]}`, `{"a":"c"}`, `{"a":"c"}`},
		{`{"a":"c"}`, `{"a":["b"]}`, `{"a":["b"]}`},
		{`{"a":{"b":"c"}}`, `{"a":{"b":"d","c":null}}`, `{"a":{"b":"d"}}`},
		{`{"a":[{"b":"c"}]}`, `{"a":[1]}`, `{"a":[1]}`},
		{`["a","b"]`, `["c","d"]`, `["c","d"]`},
		{`{"a":"b"}`, `["c"]`, `["c"]`},
		{`{"a":"foo"}`, `null`, `null`},
		{`{"a":"foo"}`, `"bar"`, `"bar"`},
		{`{"e":null}`, `{"a":1}`, `{"e":null,"a":1}`},
		{`[1,2]`, `{"a":"b","c":null}`, `{"a":"b"}`},
		{`{}`, `{"a":{"bb":{"ccc":null}}}`, `{"a":{"bb":{}}}`},
		{``, `{"a":1}`, `{"a":1}`},
		{`null`, `{"a":1}`, `{"a":1}`},
		{`{"a":{"x":1}}`, `{"a":{"y":2}}`, `{"a":{"x":1,"y":2}}`},
		{`{"a":1}`, `{"a":{"b":null}}`, `{"a":{}}`},
	}
	for _, tc := range tests {
		t.Run(tc.target+"+"+tc.patch, func(t *testing.T) {
			t.Parallel()
			got, err := MergePatch(json.RawMessage(tc.target), json.RawMessage(tc.patch))
			require.NoError(t, err)
			assert.JSONEq(t, tc.want, string(got))
		})
	}

	t.Run("output has sorted keys and no HTML escaping", func(t *testing.T) {
		t.Parallel()
		got, err := MergePatch(json.RawMessage(`{"z":1}`), json.RawMessage(`{"a":"<b>&"}`))
		require.NoError(t, err)
		assert.Equal(t, `{"a":"<b>&","z":1}`, string(got))
	})

	t.Run("malformed input is an error", func(t *testing.T) {
		t.Parallel()
		_, err := MergePatch(json.RawMessage(`{`), json.RawMessage(`{}`))
		require.Error(t, err)
		_, err = MergePatch(json.RawMessage(`{}`), json.RawMessage(`{"a":`))
		require.Error(t, err)
		_, err = MergePatch(json.RawMessage(`{}`), json.RawMessage(`{} {}`))
		require.Error(t, err)
	})
}
