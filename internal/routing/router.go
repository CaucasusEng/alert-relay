package routing

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// maxCachedRules bounds the compiled-rule cache; it is cleared when exceeded
// (rule sets are small, this only guards against unbounded churn).
const maxCachedRules = 4096

// DestinationValidator validates a merged destination for a provider. It is
// the provider's ValidateConfig looked up by service name; the composition root
// supplies it because routing must not import provider.
type DestinationValidator func(service string, cfg json.RawMessage) error

// Option configures a Router.
type Option func(*Router)

// WithLogger sets the logger for rule and override warnings (default: discard).
func WithLogger(l *slog.Logger) Option {
	return func(r *Router) {
		if l != nil {
			r.log = l.With("component", "routing")
		}
	}
}

// WithDestinationValidator makes the router validate every merged destination
// override; an invalid result falls back to the endpoint destination.
func WithDestinationValidator(v DestinationValidator) Option {
	return func(r *Router) { r.validate = v }
}

// Router implements Compiled: ordered, per-alert rule matching. It
// caches compiled rules by rule id and updated_at, and is safe for concurrent
// use.
type Router struct {
	log      *slog.Logger
	validate DestinationValidator

	mu    sync.Mutex
	cache map[string]cacheEntry
}

type cacheEntry struct {
	updatedAt time.Time
	rule      *CompiledRule // nil when the rule is invalid
}

var _ Compiled = (*Router)(nil)

// New returns a Router.
func New(opts ...Option) *Router {
	r := &Router{
		log:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		cache: map[string]cacheEntry{},
	}
	for _, o := range opts {
		o(r)
	}
	return r
}

// compiled returns the compiled form of rule, or nil (with a warning) when the
// stored rule no longer validates (for example after a grammar change); such a
// rule is skipped instead of failing the request.
func (r *Router) compiled(rule domain.Rule) *CompiledRule {
	if rule.ID == "" {
		c, err := CompileRule(rule)
		if err != nil {
			r.log.Warn("skipping invalid rule", "rule_name", rule.Name, "err", err)
			return nil
		}
		return c
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.cache[rule.ID]; ok && e.updatedAt.Equal(rule.UpdatedAt) {
		return e.rule
	}
	if len(r.cache) >= maxCachedRules {
		clear(r.cache)
	}
	c, err := CompileRule(rule)
	if err != nil {
		r.log.Warn("skipping invalid rule", "rule_id", rule.ID, "rule_name", rule.Name, "err", err)
		c = nil
	}
	r.cache[rule.ID] = cacheEntry{updatedAt: rule.UpdatedAt, rule: c}
	return c
}

// active returns the usable rules in evaluation order: enabled, valid, not an
// expired mute, ascending by Position (input order breaks ties).
func (r *Router) active(rules []domain.Rule, now time.Time) []*CompiledRule {
	var out []*CompiledRule
	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		if rule.Action == domain.ActionMute && !rule.MuteUntil.IsZero() && !rule.MuteUntil.After(now) {
			continue
		}
		if c := r.compiled(rule); c != nil {
			out = append(out, c)
		}
	}
	slices.SortStableFunc(out, func(a, b *CompiledRule) int { return a.Rule.Position - b.Rule.Position })
	return out
}

// bucket collects the alerts one rule claimed.
type bucket struct {
	rule   *CompiledRule // nil = the implicit default rule
	alerts []domain.Alert
}

// Resolve partitions the group into delivery plans, one per non-empty bucket,
// ordered by rule position with the default rule last. Each alert is offered to
// the rules in order; the first match claims it unless the rule has Continue,
// in which case later rules see it too. An alert no rule matched goes to the
// default rule. A group without alerts yields one default plan.
func (r *Router) Resolve(ep domain.Endpoint, rules []domain.Rule, g domain.AlertGroup, now time.Time) []domain.DeliveryPlan {
	active := r.active(rules, now)
	buckets := make([]bucket, len(active)+1)
	for i, c := range active {
		buckets[i].rule = c
	}
	def := len(active)

	groupOK := make([]bool, len(active))
	for i, c := range active {
		groupOK[i] = c.MatchesGroup(g)
	}
	for _, a := range g.Alerts {
		matched := false
		for i, c := range active {
			if !groupOK[i] || !c.MatchesAlert(g, a) {
				continue
			}
			buckets[i].alerts = append(buckets[i].alerts, a)
			matched = true
			if !c.Rule.Continue {
				break
			}
		}
		if !matched {
			buckets[def].alerts = append(buckets[def].alerts, a)
		}
	}
	if len(g.Alerts) == 0 {
		buckets[def].alerts = g.Alerts
	}

	// TruncatedAlerts goes to the plan with the most alerts (ties: the first).
	biggest, most := -1, -1
	for i, b := range buckets {
		if (len(b.alerts) > 0 || (len(g.Alerts) == 0 && i == def)) && len(b.alerts) > most {
			biggest, most = i, len(b.alerts)
		}
	}

	var plans []domain.DeliveryPlan
	for i, b := range buckets {
		if len(b.alerts) == 0 && len(g.Alerts) > 0 {
			continue
		}
		if len(g.Alerts) == 0 && i != def {
			continue
		}
		sub := Subgroup(g, b.alerts)
		if i != biggest {
			sub.TruncatedAlerts = 0
		}
		plans = append(plans, r.plan(ep, b.rule, sub))
	}
	return plans
}

// plan builds the plan of one bucket with its effective template and destination.
func (r *Router) plan(ep domain.Endpoint, c *CompiledRule, sub domain.AlertGroup) domain.DeliveryPlan {
	if c == nil {
		return domain.DeliveryPlan{
			RuleName:    "default",
			Action:      domain.ActionDeliver,
			Group:       sub,
			Template:    ep.Template,
			Destination: ep.Destination,
		}
	}
	rule := c.Rule
	p := domain.DeliveryPlan{
		RuleID:      rule.ID,
		RuleName:    rule.Name,
		Action:      rule.Action,
		Group:       sub,
		Template:    ep.Template,
		Destination: ep.Destination,
	}
	if rule.Action == domain.ActionMute {
		return p
	}
	if rule.Template != "" {
		p.Template = rule.Template
	}
	p.Destination = r.destination(ep, rule)
	return p
}

// destination merges the rule's override over the endpoint destination (RFC 7386,
// null deletes a key). Anything wrong (malformed JSON, not an object, rejected by
// the provider) falls back to the endpoint destination with a warning.
func (r *Router) destination(ep domain.Endpoint, rule domain.Rule) json.RawMessage {
	if !hasJSON(rule.DestinationOverride) {
		return ep.Destination
	}
	fallback := func(err error) json.RawMessage {
		r.log.Warn("destination override ignored, using the endpoint destination",
			"endpoint_id", ep.ID, "rule_id", rule.ID, "rule_name", rule.Name, "err", err)
		return ep.Destination
	}
	if !isJSONObject(rule.DestinationOverride) {
		return fallback(ErrNotObject)
	}
	merged, err := MergePatch(ep.Destination, rule.DestinationOverride)
	if err != nil {
		return fallback(err)
	}
	if r.validate != nil {
		if err := r.validate(ep.Service, merged); err != nil {
			return fallback(fmt.Errorf("provider rejected the merged destination: %w", err))
		}
	}
	return merged
}
