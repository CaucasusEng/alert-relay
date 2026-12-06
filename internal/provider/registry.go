package provider

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sync"
)

// ErrDuplicateProvider is returned by Register when the name is already taken.
var ErrDuplicateProvider = errors.New("provider already registered")

// ErrInvalidProvider is returned by Register for a nil provider or a name that
// is not a valid service name.
var ErrInvalidProvider = errors.New("invalid provider")

// providerNameRE is the shape of a service name: it appears in the URL
// /webhook/{service}/..., in DB rows and in metric labels.
var providerNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// memRegistry is the in-memory Registry. It is safe for concurrent use.
type memRegistry struct {
	mu    sync.RWMutex
	items map[string]entry
}

type entry struct {
	p Provider
	m Meta
}

// NewRegistry returns an empty Registry.
func NewRegistry() Registry {
	return &memRegistry{items: make(map[string]entry)}
}

// Register adds p under p.Name(). Names are lower-case identifiers
// ([a-z][a-z0-9_]*, at most 32 characters) and unique; Meta.Fields is copied so
// later mutation by the caller does not affect the registry.
func (r *memRegistry) Register(p Provider, m Meta) error {
	if p == nil {
		return fmt.Errorf("%w: nil provider", ErrInvalidProvider)
	}
	name := p.Name()
	if !providerNameRE.MatchString(name) {
		return fmt.Errorf("%w: name %q must match %s", ErrInvalidProvider, name, providerNameRE)
	}
	m.Fields = cloneFields(m.Fields)

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.items[name]; ok {
		return fmt.Errorf("%w: %s", ErrDuplicateProvider, name)
	}
	r.items[name] = entry{p: p, m: m}
	return nil
}

// Get returns the provider registered under name.
func (r *memRegistry) Get(name string) (Provider, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.items[name]
	if !ok {
		return nil, false
	}
	return e.p, true
}

// Meta returns the metadata registered with the provider called name. The
// returned Fields slice is a copy.
func (r *memRegistry) Meta(name string) (Meta, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.items[name]
	if !ok {
		return Meta{}, false
	}
	m := e.m
	m.Fields = cloneFields(m.Fields)
	return m, true
}

// Names returns the registered service names in ascending order.
func (r *memRegistry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.items))
	for n := range r.items {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

func cloneFields(in []FieldSpec) []FieldSpec {
	if in == nil {
		return nil
	}
	out := make([]FieldSpec, len(in))
	for i, f := range in {
		f.Enum = slices.Clone(f.Enum)
		out[i] = f
	}
	return out
}
