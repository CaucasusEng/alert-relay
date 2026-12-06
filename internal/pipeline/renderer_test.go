package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/render"
)

func plan(tmpl string, dest string) domain.DeliveryPlan {
	return domain.DeliveryPlan{
		RuleName:    "default",
		Action:      domain.ActionDeliver,
		Template:    tmpl,
		Destination: json.RawMessage(dest),
		Group:       domain.AlertGroup{Source: domain.SourceAlertmanager, Alerts: []domain.Alert{{Status: domain.StatusFiring}}},
	}
}

func TestRenderer_TemplateResolutionOrder(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		planTmpl     string
		endpointTmpl string
		want         string
	}{
		{"plan wins", "plan-tmpl", "ep-tmpl", "plan-tmpl"},
		{"endpoint when the plan has none", "", "ep-tmpl", "ep-tmpl"},
		{"provider default for the source otherwise", "", "", "default-for-alertmanager"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			eng := &fakeEngine{}
			r := NewRenderer(RendererConfig{Engine: eng, Providers: registry(t, fakeProvider{"telegram"})})
			ep := testEndpoint()
			ep.Template = tc.endpointTmpl
			got, err := r.Render(context.Background(), ep, plan(tc.planTmpl, `{}`))
			require.NoError(t, err)
			assert.Equal(t, tc.want, eng.last(t).Template)
			assert.Equal(t, "rendered:"+tc.want, got.Result.Text)
		})
	}
}

func TestRenderer_RequestFields(t *testing.T) {
	t.Parallel()
	eng := &fakeEngine{}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	def := time.FixedZone("Def", 3600)
	r := NewRenderer(RendererConfig{
		Engine: eng, Providers: registry(t, fakeProvider{"telegram"}),
		DefaultLocation: def, Now: func() time.Time { return now },
	})
	ep := testEndpoint()
	ep.Timezone = "Europe/Berlin"

	_, err := r.Render(context.Background(), ep, plan("t", `{}`))
	require.NoError(t, err)
	req := eng.last(t)
	assert.Equal(t, render.EndpointInfo{ID: "ep1", Name: "Ops"}, req.Endpoint)
	assert.Equal(t, 4096, req.MaxLen)
	assert.Equal(t, now, req.Now)
	assert.Equal(t, domain.DialectCustom, req.Dialect, "no DialectResolver: custom dialect with the provider's Escape")
	assert.Equal(t, "esc(x)", req.Escape("x"))
	require.NotNil(t, req.Location)
	assert.Equal(t, "Europe/Berlin", req.Location.String())

	t.Run("blank or invalid timezone falls back to the default", func(t *testing.T) {
		for _, tz := range []string{"", "Not/AZone"} {
			ep := testEndpoint()
			ep.Timezone = tz
			_, err := r.Render(context.Background(), ep, plan("t", `{}`))
			require.NoError(t, err)
			assert.Same(t, def, eng.last(t).Location, "timezone %q", tz)
		}
	})
}

func TestRenderer_DialectResolver(t *testing.T) {
	t.Parallel()
	eng := &fakeEngine{}
	r := NewRenderer(RendererConfig{Engine: eng, Providers: registry(t, dialectProvider{fakeProvider{"telegram"}})})
	for dest, want := range map[string]domain.Dialect{
		`{"parse_mode":"HTML"}`: domain.DialectTelegramHTML,
		`{}`:                    domain.DialectPlain,
	} {
		got, err := r.Render(context.Background(), testEndpoint(), plan("t", dest))
		require.NoError(t, err)
		assert.Equal(t, want, eng.last(t).Dialect)
		assert.Equal(t, want, got.Result.Dialect)
	}
}

func TestRenderer_FallbackResultIsPassedThrough(t *testing.T) {
	t.Parallel()
	eng := &fakeEngine{result: render.Result{Text: "minimal plain", Dialect: domain.DialectPlain, Fallback: true}}
	r := NewRenderer(RendererConfig{Engine: eng, Providers: registry(t, fakeProvider{"telegram"})})
	got, err := r.Render(context.Background(), testEndpoint(), plan("{{ broken", `{}`))
	require.NoError(t, err, "a template failure never fails the request")
	assert.True(t, got.Result.Fallback)
	assert.Equal(t, "minimal plain", got.Result.Text)
}

func TestRenderer_Errors(t *testing.T) {
	t.Parallel()

	t.Run("unregistered provider", func(t *testing.T) {
		t.Parallel()
		r := NewRenderer(RendererConfig{Engine: &fakeEngine{}, Providers: registry(t)})
		_, err := r.Render(context.Background(), testEndpoint(), plan("t", `{}`))
		require.Error(t, err)
	})

	t.Run("engine failure even in the fallback", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("fallback failed")
		r := NewRenderer(RendererConfig{Engine: &fakeEngine{err: boom}, Providers: registry(t, fakeProvider{"telegram"})})
		_, err := r.Render(context.Background(), testEndpoint(), plan("t", `{}`))
		require.ErrorIs(t, err, boom)
	})
}
