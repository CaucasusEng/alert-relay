// Package routing implements ordered rule matching (section 7). Pure functions.
package routing

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// Compiled is a rule set with regexes compiled once (cache keyed by rule id+updated_at).
type Compiled interface {
	// Resolve implements pipeline.Router.
	Resolve(ep domain.Endpoint, rules []domain.Rule, g domain.AlertGroup, now time.Time) []domain.DeliveryPlan
}

// ValidateRule checks field grammar, operators, regex compilation (RE2, <= 256
// bytes, implicitly anchored), value counts and the action/continue/mute_until
// combination. It does not validate the template or destination override.
//
// On top of CompileRule it checks the name (1 to MaxNameChars characters) and
// that a destination override, when present, is a JSON object (its keys are
// validated by the provider, not here). The router does not require these two to
// route a stored rule, so a rule that predates a stricter check keeps working.
//
// On failure the returned error is a *ValidationError listing every problem
// with a dotted field path ("match.conditions[0].op"); errors.As recovers it.
func ValidateRule(r domain.Rule) error {
	ve := &ValidationError{}
	if _, err := CompileRule(r); err != nil {
		if !errors.As(err, &ve) {
			return err
		}
	}
	if utf8.RuneCountInString(r.Name) > MaxNameChars || strings.TrimSpace(r.Name) == "" {
		ve.add("name", "must be 1 to %d characters", MaxNameChars)
	}
	if hasJSON(r.DestinationOverride) && !isJSONObject(r.DestinationOverride) {
		ve.add("destination_override", "must be a JSON object")
	}
	return ve.orNil()
}
