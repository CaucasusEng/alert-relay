package source

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"sync"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// Registry errors (in addition to ErrInvalidPayload and ErrUnrecognized).
var (
	// ErrUnknownSource: Resolve was asked for a source name that is not registered.
	ErrUnknownSource = errors.New("source: unknown source")
	// ErrDuplicateSource: Register was called twice for the same name.
	ErrDuplicateSource = errors.New("source: duplicate source")
)

// FallbackProvider is an optional capability of a Source: it supplies the
// lenient parser that the registry runs when detection finds no clear winner
// (: "Alertmanager-compatible parser", Format "generic-am"). The
// registry asks the source registered as domain.SourceAlertmanager. The
// returned source must report the same Name as its provider.
type FallbackProvider interface {
	Fallback() Source
}

// OutcomeNamer is an optional capability of a Source: when it wins detection,
// DetectOutcome may refine the Detection.Outcome beyond the plain source name
// (for example "grafana-legacy" for the legacy Grafana shape). An empty result
// keeps the source name.
type OutcomeNamer interface {
	DetectOutcome(req Request) string
}

// Registry holds the registered sources and implements Resolver. Register
// during start-up; afterwards it is safe for concurrent use.
type Registry struct {
	log    *slog.Logger
	margin Confidence

	mu          sync.RWMutex
	entries     map[domain.SourceKind]*entry
	fallbackOpt Source // WithFallback as given
	fallback    Source // fallbackOpt, wrapped (set by NewRegistry)
}

// entry pairs a source as registered with its panic-safe wrapper.
type entry struct {
	orig     Source
	safe     Source
	fallback Source // wrapped; nil when the source has no FallbackProvider
}

var _ Resolver = (*Registry)(nil)

// Option configures a Registry.
type Option func(*Registry)

// WithLogger sets the logger for detection outcomes and recovered panics
// (default: discard).
func WithLogger(l *slog.Logger) Option {
	return func(r *Registry) {
		if l != nil {
			r.log = l
		}
	}
}

// WithAmbiguityMargin overrides the minimum score lead the best candidate
// needs over the runner-up (default DefaultAmbiguityMargin).
func WithAmbiguityMargin(m Confidence) Option {
	return func(r *Registry) { r.margin = m }
}

// WithFallback sets the parser used for the "fallback" and "ambiguous"
// outcomes, overriding any FallbackProvider.
func WithFallback(s Source) Option {
	return func(r *Registry) {
		r.fallbackOpt = s
	}
}

// NewRegistry returns an empty registry.
func NewRegistry(opts ...Option) *Registry {
	r := &Registry{
		log:     slog.New(slog.DiscardHandler),
		margin:  DefaultAmbiguityMargin,
		entries: map[domain.SourceKind]*entry{},
	}
	for _, o := range opts {
		o(r)
	}
	if r.fallbackOpt != nil {
		r.fallback = &safeSource{inner: r.fallbackOpt, log: r.log}
	}
	return r
}

// Register adds s. It wraps s so that a panic in Detect or Parse is recovered
// (Parse then returns ErrInvalidPayload and an error is logged), while
// preserving the optional Guided capability. A source named "auto" or "", or a
// duplicate name, is rejected.
func (r *Registry) Register(s Source) error {
	if s == nil {
		return fmt.Errorf("%w: nil source", ErrUnknownSource)
	}
	name := s.Name()
	if name == "" || name == domain.SourceAuto {
		return fmt.Errorf("source: invalid source name %q", name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.entries[name]; dup {
		return fmt.Errorf("%w: %s", ErrDuplicateSource, name)
	}
	e := &entry{orig: s, safe: r.wrap(s)}
	if fp, ok := s.(FallbackProvider); ok {
		if fb := fp.Fallback(); fb != nil {
			e.fallback = &safeSource{inner: fb, log: r.log}
		}
	}
	r.entries[name] = e
	return nil
}

// MustRegister is Register for start-up wiring: it panics on error, which is
// a programmer error (duplicate or invalid name).
func (r *Registry) MustRegister(s Source) {
	if err := r.Register(s); err != nil {
		panic(err)
	}
}

// Get returns the (panic-safe) source registered under name.
func (r *Registry) Get(name domain.SourceKind) (Source, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.entries[name]
	if !ok {
		return nil, false
	}
	return e.safe, true
}

// Names returns the registered source names, sorted.
func (r *Registry) Names() []domain.SourceKind {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]domain.SourceKind, 0, len(r.entries))
	for n := range r.entries {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// snapshot returns the entries sorted by name, so scoring and tie-breaking are
// deterministic.
func (r *Registry) snapshot() []*entry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]domain.SourceKind, 0, len(r.entries))
	for n := range r.entries {
		names = append(names, n)
	}
	slices.Sort(names)
	out := make([]*entry, 0, len(names))
	for _, n := range names {
		out = append(out, r.entries[n])
	}
	return out
}

// fallbackSource picks the parser for the fallback and ambiguous outcomes:
// the explicit option, else the Alertmanager source's FallbackProvider, else
// the Alertmanager source itself. It is nil when none is registered.
func (r *Registry) fallbackSource() Source {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.fallback != nil {
		return r.fallback
	}
	e, ok := r.entries[domain.SourceAlertmanager]
	if !ok {
		return nil
	}
	if e.fallback != nil {
		return e.fallback
	}
	return e.safe
}

func (r *Registry) wrap(s Source) Source {
	base := &safeSource{inner: s, log: r.log}
	if g, ok := s.(Guided); ok {
		return &safeGuidedSource{safeSource: base, guided: g}
	}
	return base
}

// safeSource recovers panics from the wrapped source (: a recovered
// panic becomes ErrInvalidPayload and an error log; Detect scores 0).
type safeSource struct {
	inner Source
	log   *slog.Logger
}

func (s *safeSource) Name() domain.SourceKind { return s.inner.Name() }

func (s *safeSource) Detect(req Request) (score Confidence, ok bool) {
	defer func() {
		if rec := recover(); rec != nil {
			s.logPanic("detect", rec)
			score, ok = 0, false
		}
	}()
	score, ok = s.inner.Detect(req)
	score = min(max(score, 0), 100)
	return score, ok && score >= MinConfidence
}

func (s *safeSource) Parse(body []byte, h http.Header) (g domain.AlertGroup, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			s.logPanic("parse", rec)
			g, err = domain.AlertGroup{}, fmt.Errorf("%w: parser failure", ErrInvalidPayload)
		}
	}()
	return s.inner.Parse(body, h)
}

func (s *safeSource) SampleFixtures() []Fixture { return s.inner.SampleFixtures() }

// logPanic records a recovered panic without the panic value (it could echo
// payload text); the type and the stack identify the bug.
func (s *safeSource) logPanic(stage string, rec any) {
	s.log.Error("source panic recovered",
		"source", string(s.inner.Name()),
		"stage", stage,
		"panic_type", fmt.Sprintf("%T", rec),
		"stack", string(debug.Stack()))
}

// safeGuidedSource keeps the Guided capability visible through the wrapper.
type safeGuidedSource struct {
	*safeSource
	guided Guided
}

func (s *safeGuidedSource) SetupGuide(url string, auth domain.EndpointAuth) Guide {
	return s.guided.SetupGuide(url, auth)
}
