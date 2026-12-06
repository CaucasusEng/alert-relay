package pipeline

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/source"
	"github.com/NoobforAl/alert-relay/internal/source/alertmanager"
)

func amRegistry(t *testing.T) *source.Registry {
	t.Helper()
	r := source.NewRegistry()
	require.NoError(t, r.Register(alertmanager.New()))
	return r
}

func TestParser_RealAlertmanager(t *testing.T) {
	t.Parallel()
	p := NewParser(amRegistry(t))

	t.Run("firing fixture", func(t *testing.T) {
		t.Parallel()
		req := testRequest(fixture(t, "alertmanager/v4_firing.json"))
		got, err := p.Parse(context.Background(), req)
		require.NoError(t, err)
		assert.Equal(t, domain.SourceAlertmanager, got.Group.Source)
		assert.NotEmpty(t, got.Group.Alerts)
		assert.Equal(t, "explicit", got.Detection.Outcome)
		assert.Equal(t, testNow, got.Group.ReceivedAt, "set from the request time")
	})

	t.Run("zero endsAt fixture keeps the zero time", func(t *testing.T) {
		t.Parallel()
		got, err := p.Parse(context.Background(), testRequest(fixture(t, "alertmanager/v4_zero_endsat.json")))
		require.NoError(t, err)
		for _, a := range got.Group.Alerts {
			if a.Status == domain.StatusFiring {
				assert.True(t, a.EndsAt.IsZero())
			}
		}
	})

	t.Run("not JSON is an invalid payload", func(t *testing.T) {
		t.Parallel()
		_, err := p.Parse(context.Background(), testRequest([]byte("not json")))
		require.ErrorIs(t, err, ErrInvalidPayload)
		require.ErrorIs(t, err, source.ErrInvalidPayload, "the source error stays in the chain")
		assert.NotErrorIs(t, err, ErrUnrecognized)
	})

	t.Run("empty body is an invalid payload", func(t *testing.T) {
		t.Parallel()
		_, err := p.Parse(context.Background(), testRequest(nil))
		require.ErrorIs(t, err, ErrInvalidPayload)
	})

	t.Run("object without alerts is unrecognized", func(t *testing.T) {
		t.Parallel()
		_, err := p.Parse(context.Background(), testRequest([]byte(`{"hello":"world"}`)))
		require.ErrorIs(t, err, ErrUnrecognized)
		require.ErrorIs(t, err, source.ErrUnrecognized)
	})

	t.Run("empty alerts array is unrecognized", func(t *testing.T) {
		t.Parallel()
		_, err := p.Parse(context.Background(), testRequest([]byte(`{"version":"4","status":"firing","alerts":[]}`)))
		require.ErrorIs(t, err, ErrUnrecognized)
	})

	t.Run("auto detection reports the outcome", func(t *testing.T) {
		t.Parallel()
		req := testRequest(fixture(t, "alertmanager/v4_firing.json"))
		req.Endpoint.Source = domain.SourceAuto
		got, err := p.Parse(context.Background(), req)
		require.NoError(t, err)
		assert.Equal(t, domain.SourceAlertmanager, got.Detection.Source)
		assert.NotEqual(t, "explicit", got.Detection.Outcome)
	})

	t.Run("unknown explicit source is not a typed client error", func(t *testing.T) {
		t.Parallel()
		req := testRequest(fixture(t, "alertmanager/v4_firing.json"))
		req.Endpoint.Source = "zabbix"
		_, err := p.Parse(context.Background(), req)
		require.Error(t, err)
		assert.NotErrorIs(t, err, ErrInvalidPayload)
		assert.NotErrorIs(t, err, ErrUnrecognized)
		assert.ErrorIs(t, err, source.ErrUnknownSource)
	})
}

type stubResolver struct {
	src source.Source
	det source.Detection
	err error
}

func (r stubResolver) Resolve(domain.SourceKind, source.Request) (source.Source, source.Detection, error) {
	return r.src, r.det, r.err
}
func (stubResolver) Get(domain.SourceKind) (source.Source, bool) { return nil, false }
func (stubResolver) Names() []domain.SourceKind                  { return nil }

type stubSource struct {
	g   domain.AlertGroup
	err error
}

func (stubSource) Name() domain.SourceKind                         { return domain.SourceAlertmanager }
func (stubSource) Detect(source.Request) (source.Confidence, bool) { return 0, false }
func (s stubSource) Parse([]byte, http.Header) (domain.AlertGroup, error) {
	return s.g, s.err
}
func (stubSource) SampleFixtures() []source.Fixture { return nil }

func TestParser_ErrorMapping(t *testing.T) {
	t.Parallel()
	g := domain.AlertGroup{Source: domain.SourceAlertmanager, Alerts: []domain.Alert{{Status: domain.StatusFiring}}}

	tests := []struct {
		name    string
		r       stubResolver
		wantIs  error
		wantNot []error
	}{
		{"resolve invalid", stubResolver{err: source.ErrInvalidPayload}, ErrInvalidPayload, []error{ErrUnrecognized}},
		{"resolve unrecognized", stubResolver{err: source.ErrUnrecognized}, ErrUnrecognized, []error{ErrInvalidPayload}},
		{"parse invalid", stubResolver{src: stubSource{err: source.ErrInvalidPayload}}, ErrInvalidPayload, nil},
		{"parse unrecognized", stubResolver{src: stubSource{err: source.ErrUnrecognized}}, ErrUnrecognized, nil},
		{"parse unexpected", stubResolver{src: stubSource{err: errors.New("bug")}}, nil, []error{ErrInvalidPayload, ErrUnrecognized}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := NewParser(tc.r).Parse(context.Background(), testRequest([]byte("{}")))
			require.Error(t, err)
			if tc.wantIs != nil {
				assert.ErrorIs(t, err, tc.wantIs)
			}
			for _, n := range tc.wantNot {
				assert.NotErrorIs(t, err, n)
			}
		})
	}

	t.Run("detection survives a parse error", func(t *testing.T) {
		t.Parallel()
		det := source.Detection{Source: domain.SourceAlertmanager, Outcome: "fallback"}
		got, err := NewParser(stubResolver{src: stubSource{err: source.ErrInvalidPayload}, det: det}).Parse(context.Background(), testRequest(nil))
		require.Error(t, err)
		assert.Equal(t, det, got.Detection)
	})

	t.Run("the request time overrides the parser clock", func(t *testing.T) {
		t.Parallel()
		g2 := g
		g2.ReceivedAt = testNow.Add(-1)
		got, err := NewParser(stubResolver{src: stubSource{g: g2}}).Parse(context.Background(), testRequest([]byte("{}")))
		require.NoError(t, err)
		assert.Equal(t, testNow, got.Group.ReceivedAt)
	})
}
