package routing

import (
	"encoding/json"
	"errors"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/tags"
)

// Limits.
const (
	// MaxNameChars is the maximum length of a rule name.
	MaxNameChars = 100
	// MaxConditions is the maximum number of conditions of one rule.
	MaxConditions = 20
	// MaxRegexBytes is the maximum length of a regex operand.
	MaxRegexBytes = 256
	// MaxSetValues is the maximum number of values of an in / not_in operand.
	MaxSetValues = 50
)

// labelNameRE is the shape of a label or annotation name in a condition field.
// Real senders use dots and dashes in annotation keys, so both are allowed.
var labelNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

// scope says what a condition is evaluated on.
type scope int

const (
	scopeAlert scope = iota // label.*, annotation.*, status
	scopeGroup              // group_label.*, common_label.*, tag.*, receiver
)

// fieldKind enumerates the field families of the grammar.
type fieldKind int

const (
	fieldLabel fieldKind = iota
	fieldAnnotation
	fieldStatus
	fieldGroupLabel
	fieldCommonLabel
	fieldReceiver
	fieldTag
)

// condition is a validated, compiled domain.Condition.
type condition struct {
	kind  fieldKind
	scope scope
	name  string // label or annotation name, "" for status and receiver
	op    domain.Op
	value string
	set   map[string]struct{}
	re    *regexp.Regexp
}

// CompiledRule is one rule with its conditions validated and its regexes
// compiled. It is immutable and safe for concurrent use. The full router
// caches these by rule id and updated_at.
type CompiledRule struct {
	Rule domain.Rule

	conds []condition
}

// CompileRule validates r (see ValidateRule) and compiles its conditions. The
// error is a *ValidationError.
func CompileRule(r domain.Rule) (*CompiledRule, error) {
	var ve ValidationError

	switch r.Action {
	case domain.ActionDeliver:
		if !r.MuteUntil.IsZero() {
			ve.add("mute_until", "only allowed with action %q", domain.ActionMute)
		}
	case domain.ActionMute:
		if r.Continue {
			ve.add("continue", "must be false for a mute rule")
		}
		if r.Template != "" {
			ve.add("template", "must be empty for a mute rule")
		}
		if hasJSON(r.DestinationOverride) {
			ve.add("destination_override", "must be empty for a mute rule")
		}
	default:
		ve.add("action", "must be %q or %q", domain.ActionDeliver, domain.ActionMute)
	}

	switch r.Match.Status {
	case "", domain.StatusFiring, domain.StatusResolved:
	default:
		ve.add("match.status", "must be empty, %q or %q", domain.StatusFiring, domain.StatusResolved)
	}

	if len(r.Match.Conditions) > MaxConditions {
		ve.add("match.conditions", "at most %d conditions are allowed", MaxConditions)
	}

	conds := make([]condition, 0, len(r.Match.Conditions))
	for i, c := range r.Match.Conditions {
		if cond, ok := compileCondition(c, "match.conditions["+strconv.Itoa(i)+"]", &ve); ok {
			conds = append(conds, cond)
		}
	}
	if err := ve.orNil(); err != nil {
		return nil, err
	}
	return &CompiledRule{Rule: r, conds: conds}, nil
}

// hasJSON reports whether raw carries an override: a value other than nothing,
// null or the empty object. Stores persist "no override" as {}, which merges to
// a no-op and so counts as absent (a mute rule read back from the store must
// stay valid).
func hasJSON(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return false
	}
	if s[0] == '{' {
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) == nil && len(m) == 0 {
			return false
		}
	}
	return true
}

// parseField splits a field expression of the grammar.
func parseField(field string) (kind fieldKind, sc scope, name string, ok bool) {
	switch field {
	case "status":
		return fieldStatus, scopeAlert, "", true
	case "receiver":
		return fieldReceiver, scopeGroup, "", true
	}
	prefix, rest, found := strings.Cut(field, ".")
	if !found {
		return 0, 0, "", false
	}
	switch prefix {
	case "label":
		kind, sc = fieldLabel, scopeAlert
	case "annotation":
		kind, sc = fieldAnnotation, scopeAlert
	case "group_label":
		kind, sc = fieldGroupLabel, scopeGroup
	case "common_label":
		kind, sc = fieldCommonLabel, scopeGroup
	case "tag":
		// Webhook tags have a stricter name grammar than labels.
		if !tags.ValidName(rest) {
			return 0, 0, "", false
		}
		return fieldTag, scopeGroup, rest, true
	default:
		return 0, 0, "", false
	}
	if !labelNameRE.MatchString(rest) {
		return 0, 0, "", false
	}
	return kind, sc, rest, true
}

func compileCondition(c domain.Condition, path string, ve *ValidationError) (condition, bool) {
	before := len(ve.Fields)
	out := condition{op: c.Op, value: c.Value}

	kind, sc, name, ok := parseField(c.Field)
	if !ok {
		ve.add(path+".field", "unknown field %q (use label.<name>, annotation.<name>, status, group_label.<name>, common_label.<name>, tag.<name> or receiver; a tag name is [a-z][a-z0-9_]{0,31})", c.Field)
	}
	out.kind, out.scope, out.name = kind, sc, name

	switch c.Op {
	case domain.OpEq, domain.OpNe:
		noValues(c, path, ve)
	case domain.OpContains:
		noValues(c, path, ve)
		if c.Value == "" {
			ve.add(path+".value", "must not be empty for %q", c.Op)
		}
	case domain.OpRe, domain.OpNotRe:
		noValues(c, path, ve)
		if len(c.Value) > MaxRegexBytes {
			ve.add(path+".value", "regex longer than %d bytes", MaxRegexBytes)
		} else if re, err := regexp.Compile("^(?:" + c.Value + ")$"); err != nil {
			ve.add(path+".value", "invalid regex: %v", regexSyntax(err))
		} else {
			out.re = re
		}
	case domain.OpIn, domain.OpNotIn:
		if c.Value != "" {
			ve.add(path+".value", "must be empty for %q (use values)", c.Op)
		}
		switch n := len(c.Values); {
		case n < 1 || n > MaxSetValues:
			ve.add(path+".values", "needs 1 to %d values, got %d", MaxSetValues, n)
		default:
			out.set = make(map[string]struct{}, n)
			for j, v := range c.Values {
				if v == "" {
					ve.add(path+".values["+strconv.Itoa(j)+"]", "must not be empty")
				}
				out.set[v] = struct{}{}
			}
		}
	case domain.OpExists, domain.OpNotExists:
		if c.Value != "" {
			ve.add(path+".value", "must be empty for %q", c.Op)
		}
		if len(c.Values) != 0 {
			ve.add(path+".values", "must be empty for %q", c.Op)
		}
	default:
		ve.add(path+".op", "unknown operator %q", c.Op)
	}

	if ok && kind == fieldStatus {
		checkStatusOperand(c, path, ve)
	}
	return out, len(ve.Fields) == before
}

func noValues(c domain.Condition, path string, ve *ValidationError) {
	if len(c.Values) != 0 {
		ve.add(path+".values", "must be empty for %q (use value)", c.Op)
	}
}

// checkStatusOperand rejects status conditions that can never match a real
// status for the exact-value operators.
func checkStatusOperand(c domain.Condition, path string, ve *ValidationError) {
	valid := func(s string) bool {
		return s == string(domain.StatusFiring) || s == string(domain.StatusResolved)
	}
	switch c.Op {
	case domain.OpEq, domain.OpNe:
		if !valid(c.Value) {
			ve.add(path+".value", "status must be %q or %q", domain.StatusFiring, domain.StatusResolved)
		}
	case domain.OpIn, domain.OpNotIn:
		for j, v := range c.Values {
			if v != "" && !valid(v) {
				ve.add(path+".values["+strconv.Itoa(j)+"]", "status must be %q or %q", domain.StatusFiring, domain.StatusResolved)
			}
		}
	}
}

// regexSyntax strips the package prefix from a regexp error so the message
// stays short; the regex text itself is not echoed back.
func regexSyntax(err error) string {
	if se, ok := errors.AsType[*syntax.Error](err); ok {
		return string(se.Code)
	}
	return "does not compile as RE2"
}

// MatchesGroup reports whether the group-level part of the rule matches: the
// source filter and the receiver, group_label and common_label conditions.
func (c *CompiledRule) MatchesGroup(g domain.AlertGroup) bool {
	if len(c.Rule.Match.Sources) > 0 && !slices.Contains(c.Rule.Match.Sources, g.Source) {
		return false
	}
	for i := range c.conds {
		cd := &c.conds[i]
		if cd.scope == scopeGroup && !cd.eval(fieldValue(cd, g, domain.Alert{})) {
			return false
		}
	}
	return true
}

// MatchesAlert reports whether the alert-level part of the rule matches: the
// status filter and the label, annotation and status conditions. g supplies
// nothing but context; group-level conditions are checked by MatchesGroup.
func (c *CompiledRule) MatchesAlert(g domain.AlertGroup, a domain.Alert) bool {
	if c.Rule.Match.Status != "" && a.Status != c.Rule.Match.Status {
		return false
	}
	for i := range c.conds {
		cd := &c.conds[i]
		if cd.scope == scopeAlert && !cd.eval(fieldValue(cd, g, a)) {
			return false
		}
	}
	return true
}

// fieldValue returns the value a condition reads. A missing label or
// annotation is "" (Prometheus semantics).
func fieldValue(cd *condition, g domain.AlertGroup, a domain.Alert) (string, bool) {
	var v string
	switch cd.kind {
	case fieldLabel:
		v = a.Labels[cd.name]
	case fieldAnnotation:
		v = a.Annotations[cd.name]
	case fieldStatus:
		v = string(a.Status)
	case fieldGroupLabel:
		v = g.GroupLabels[cd.name]
	case fieldCommonLabel:
		v = g.CommonLabels[cd.name]
	case fieldTag:
		v = g.Tags[cd.name]
	case fieldReceiver:
		v = g.Receiver
	}
	return v, v != ""
}

// eval applies the operator. present is "label exists with a non-empty value".
func (cd *condition) eval(v string, present bool) bool {
	switch cd.op {
	case domain.OpEq:
		return v == cd.value
	case domain.OpNe:
		return v != cd.value
	case domain.OpIn:
		_, ok := cd.set[v]
		return ok
	case domain.OpNotIn:
		_, ok := cd.set[v]
		return !ok
	case domain.OpRe:
		return cd.re.MatchString(v)
	case domain.OpNotRe:
		return !cd.re.MatchString(v)
	case domain.OpContains:
		return strings.Contains(v, cd.value)
	case domain.OpExists:
		return present
	case domain.OpNotExists:
		return !present
	}
	return false
}
