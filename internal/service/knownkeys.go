package service

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/render"
	"github.com/NoobforAl/alert-relay/internal/source"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// How the known keys of an endpoint are learned (see docs/webhook/README.md,
// "Template checks and warnings"):
//
//   - the standard keys of the endpoint's source and the keys of the shipped
//     sample alerts of that source,
//   - the label and annotation keys of the endpoint's most recent requests
//     that kept their payload, parsed with the real source parser,
//   - the keys its routing rules test,
//   - its default tags and the tags seen on those recent requests.
//
// Observed is true only when at least one recent payload was read: a new
// endpoint has no alert history, so its label names cannot be checked.
const (
	knownKeysTTL      = 30 * time.Second
	knownKeysRequests = 50
)

// standardKeys are labels and annotations senders commonly attach.
var standardKeys = map[domain.SourceKind]struct{ labels, annotations []string }{
	domain.SourceGrafana: {
		labels:      []string{"alertname", "grafana_folder"},
		annotations: []string{"summary", "description", "runbook_url"},
	},
	domain.SourceAlertmanager: {
		labels:      []string{"alertname", "severity", "instance", "job"},
		annotations: []string{"summary", "description", "runbook_url"},
	},
}

type knownEntry struct {
	at   time.Time
	keys render.KnownKeys
}

// knownKeysCache holds the learned keys per endpoint id for knownKeysTTL.
var knownKeysCache sync.Map

// fixtureKeysCache holds the keys of the shipped samples per source name; the
// samples never change while the process runs.
var fixtureKeysCache sync.Map

// keySet collects unique keys.
type keySet struct{ labels, annotations, tags map[string]struct{} }

func newKeySet() *keySet {
	return &keySet{labels: map[string]struct{}{}, annotations: map[string]struct{}{}, tags: map[string]struct{}{}}
}

func (k *keySet) addGroup(g domain.AlertGroup) {
	for _, m := range []map[string]string{g.GroupLabels, g.CommonLabels, g.RouteLabels} {
		addKeys(k.labels, m)
	}
	addKeys(k.annotations, g.CommonAnnotations)
	addKeys(k.tags, g.Tags)
	for _, a := range g.Alerts {
		addKeys(k.labels, a.Labels)
		addKeys(k.annotations, a.Annotations)
	}
}

func (k *keySet) merge(o *keySet) {
	for key := range o.labels {
		k.labels[key] = struct{}{}
	}
	for key := range o.annotations {
		k.annotations[key] = struct{}{}
	}
	for key := range o.tags {
		k.tags[key] = struct{}{}
	}
}

func addKeys(dst map[string]struct{}, m map[string]string) {
	for key := range m {
		dst[key] = struct{}{}
	}
}

func sortedSet(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (k *keySet) known(observed bool) render.KnownKeys {
	return render.KnownKeys{Labels: sortedSet(k.labels), Annotations: sortedSet(k.annotations), Tags: sortedSet(k.tags), Observed: observed}
}

// sourcesOf lists the sources an endpoint of kind k can receive.
func (s *Service) sourcesOf(k domain.SourceKind) []domain.SourceKind {
	if k == "" || k == domain.SourceAuto {
		return s.d.Sources.Names()
	}
	return []domain.SourceKind{k}
}

// sourceKeys returns the standard keys and the shipped-sample keys of the
// given sources.
func (s *Service) sourceKeys(kinds []domain.SourceKind) *keySet {
	out := newKeySet()
	for _, kind := range kinds {
		if v, ok := fixtureKeysCache.Load(kind); ok {
			if ks, ok := v.(*keySet); ok {
				out.merge(ks)
				continue
			}
		}
		ks := newKeySet()
		if std, ok := standardKeys[kind]; ok {
			for _, l := range std.labels {
				ks.labels[l] = struct{}{}
			}
			for _, a := range std.annotations {
				ks.annotations[a] = struct{}{}
			}
		}
		if src, ok := s.d.Sources.Get(kind); ok {
			for _, f := range src.SampleFixtures() {
				h := f.Header.Clone()
				if h == nil {
					h = jsonHeader()
				}
				if g, err := src.Parse(f.Body, h); err == nil {
					ks.addGroup(g)
				}
			}
		}
		fixtureKeysCache.Store(kind, ks)
		out.merge(ks)
	}
	return out
}

// KnownKeysForSource returns what is known without an endpoint (a form that is
// not saved yet): the standard and sample keys, with Observed false.
func (s *Service) KnownKeysForSource(kind domain.SourceKind) render.KnownKeys {
	return s.sourceKeys(s.sourcesOf(kind)).known(false)
}

// KnownKeysFor returns the keys the endpoint is known to carry (cached for 30
// seconds). A failure to read the history is not an error: the check just has
// less to go on.
func (s *Service) KnownKeysFor(ctx context.Context, ep domain.Endpoint) render.KnownKeys {
	if v, ok := knownKeysCache.Load(ep.ID); ok {
		if e, ok := v.(knownEntry); ok && time.Since(e.at) < knownKeysTTL {
			return e.keys
		}
	}
	ks := s.sourceKeys(s.sourcesOf(ep.Source))
	addKeys(ks.tags, ep.Tags)
	observed := false

	if page, err := s.d.Store.Requests().List(ctx, store.RequestFilter{EndpointID: ep.ID}, store.Page{Limit: knownKeysRequests}); err == nil {
		for _, rl := range page.Items {
			addKeys(ks.tags, rl.Tags)
			if rl.Payload == "" {
				continue
			}
			g, ok := s.parseStored(ep.Source, rl.Payload)
			if !ok {
				continue
			}
			observed = true
			ks.addGroup(g)
		}
	}
	if rules, err := s.d.Store.Rules().List(ctx, ep.ID); err == nil {
		for _, r := range rules {
			for _, c := range r.Match.Conditions {
				name, kind := conditionKey(c.Field)
				switch kind {
				case "label":
					ks.labels[name] = struct{}{}
				case "annotation":
					ks.annotations[name] = struct{}{}
				case "tag":
					ks.tags[name] = struct{}{}
				}
			}
		}
	}
	keys := ks.known(observed)
	knownKeysCache.Store(ep.ID, knownEntry{at: time.Now(), keys: keys})
	return keys
}

// conditionKey splits a rule condition field such as "label.severity".
func conditionKey(field string) (name, kind string) {
	prefix, rest, ok := strings.Cut(field, ".")
	if !ok || rest == "" {
		return "", ""
	}
	switch prefix {
	case "label", "group_label", "common_label":
		return rest, "label"
	case "annotation":
		return rest, "annotation"
	case "tag":
		return rest, "tag"
	}
	return "", ""
}

// parseStored parses a retained request payload with the real source parser.
func (s *Service) parseStored(requested domain.SourceKind, payload string) (domain.AlertGroup, bool) {
	body := []byte(payload)
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	src, _, err := s.d.Sources.Resolve(requested, source.Request{Header: h, Body: body})
	if err != nil {
		return domain.AlertGroup{}, false
	}
	g, err := src.Parse(body, h)
	if err != nil {
		return domain.AlertGroup{}, false
	}
	return g, true
}

// TemplateWarnings returns the lint and unknown-key warnings of tmpl for an
// endpoint. An invalid template adds none: its error is reported elsewhere.
func (s *Service) templateWarnings(ctx context.Context, tmpl string, ep *domain.Endpoint, kind domain.SourceKind) []WarningView {
	if tmpl == "" {
		return []WarningView{}
	}
	var known render.KnownKeys
	if ep != nil {
		known = s.KnownKeysFor(ctx, *ep)
	} else {
		known = s.KnownKeysForSource(kind)
	}
	ws, err := render.ValidateWithKnown(s.d.Engine, tmpl, known)
	if err != nil {
		return []WarningView{}
	}
	return warningViews(ws)
}

// withTemplateWarnings adds the template warnings of the endpoint's own
// template to the warnings of a save response. The cached keys of the endpoint
// are dropped first, so a rule or tag that was just saved counts.
func (s *Service) withTemplateWarnings(ctx context.Context, v EndpointView, ep domain.Endpoint) EndpointView {
	knownKeysCache.Delete(ep.ID)
	for _, w := range s.templateWarnings(ctx, ep.Template, &ep, ep.Source) {
		v.Warnings = append(v.Warnings, Warning(w))
	}
	return v
}

// ruleWithWarnings adds the template warnings of a rule's own template to a
// save response (a rule without a template inherits the endpoint's).
func (s *Service) ruleWithWarnings(ctx context.Context, ep domain.Endpoint, v RuleView) RuleView {
	knownKeysCache.Delete(ep.ID)
	if v.Template != "" {
		v.Warnings = s.templateWarnings(ctx, v.Template, &ep, ep.Source)
	}
	return v
}
