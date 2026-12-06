package pipeline

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/render"
)

// RendererConfig configures the render stage.
type RendererConfig struct {
	// Engine renders the template (required).
	Engine render.Engine
	// Providers resolves the endpoint's provider (required).
	Providers provider.Registry
	// DefaultLocation is used when the endpoint has no (or an invalid)
	// timezone; nil means UTC.
	DefaultLocation *time.Location
	// Now is the clock handed to the template (default time.Now).
	Now func() time.Time
}

type renderStage struct {
	cfg     RendererConfig
	mu      sync.Mutex
	locs    map[string]*time.Location // guarded by mu
	invalid map[string]struct{}       // guarded by mu
}

// NewRenderer returns the render stage (stage 4). It resolves the effective
// template (plan, then endpoint, then the provider default for the source),
// the dialect (the provider's DialectResolver, else DialectCustom with the
// provider's Escape), the length budget and the endpoint location, and renders
// with RenderOrFallback so a template error never loses an alert.
func NewRenderer(cfg RendererConfig) Renderer {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	r := &renderStage{
		cfg:     cfg,
		locs:    map[string]*time.Location{},
		invalid: map[string]struct{}{},
	}
	return r
}

// Render implements Renderer.
func (r *renderStage) Render(ctx context.Context, ep domain.Endpoint, plan domain.DeliveryPlan) (Rendered, error) {
	p, ok := r.cfg.Providers.Get(ep.Service)
	if !ok {
		return Rendered{}, fmt.Errorf("pipeline: provider %q is not registered", ep.Service)
	}
	tmpl := plan.Template
	if tmpl == "" {
		tmpl = ep.Template
	}
	if tmpl == "" {
		tmpl = p.DefaultTemplate(plan.Group.Source)
	}
	dialect := domain.DialectCustom
	if dr, ok := p.(provider.DialectResolver); ok {
		dialect = dr.Dialect(plan.Destination)
	}

	res, err := r.cfg.Engine.RenderOrFallback(ctx, render.Request{
		Template: tmpl,
		Group:    plan.Group,
		Endpoint: render.EndpointInfo{ID: ep.ID, Name: ep.Name},
		Dialect:  dialect,
		Escape:   p.Escape,
		MaxLen:   p.MaxMessageLength(),
		Location: r.location(ep.Timezone),
		Now:      r.cfg.Now(),
	})
	if err != nil {
		return Rendered{}, fmt.Errorf("pipeline: render: %w", err)
	}
	if res.Text == "" {
		return Rendered{}, errors.New("pipeline: render produced an empty message")
	}
	return Rendered{Plan: plan, Result: res}, nil
}

// location resolves an IANA name once and caches the answer (time.LoadLocation
// reads the zone database). An invalid name falls back to the default.
func (r *renderStage) location(name string) *time.Location {
	if name == "" {
		return r.cfg.DefaultLocation
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if loc, ok := r.locs[name]; ok {
		return loc
	}
	if _, bad := r.invalid[name]; bad {
		return r.cfg.DefaultLocation
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		r.invalid[name] = struct{}{}
		return r.cfg.DefaultLocation
	}
	r.locs[name] = loc
	return loc
}
