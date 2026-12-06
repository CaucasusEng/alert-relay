package source_test

import (
	"bytes"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/source"
)

func TestRegistry_RegisterGetNames(t *testing.T) {
	t.Parallel()
	r := source.NewRegistry()
	assert.Empty(t, r.Names())
	_, ok := r.Get("grafana")
	assert.False(t, ok)

	require.NoError(t, r.Register(fixedSource{name: "zabbix"}))
	require.NoError(t, r.Register(fixedSource{name: "alertmanager"}))
	require.NoError(t, r.Register(fixedSource{name: "grafana"}))
	assert.Equal(t, []domain.SourceKind{"alertmanager", "grafana", "zabbix"}, r.Names(), "sorted")

	s, ok := r.Get("grafana")
	require.True(t, ok)
	assert.Equal(t, domain.SourceKind("grafana"), s.Name())

	require.ErrorIs(t, r.Register(fixedSource{name: "grafana"}), source.ErrDuplicateSource)
	require.Error(t, r.Register(fixedSource{name: ""}))
	require.Error(t, r.Register(fixedSource{name: domain.SourceAuto}), "auto is not a source")
	require.Error(t, r.Register(nil))
	assert.Len(t, r.Names(), 3)

	assert.Panics(t, func() { r.MustRegister(fixedSource{name: "grafana"}) })
	assert.NotPanics(t, func() { r.MustRegister(fixedSource{name: "extra"}) })
}

func TestRegistry_ImplementsResolver(t *testing.T) {
	t.Parallel()
	var r source.Resolver = source.NewRegistry()
	assert.NotNil(t, r)
}

func TestRegistry_RecoversParsePanic(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	r := source.NewRegistry(source.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	require.NoError(t, r.Register(fixedSource{name: "bad", panicParse: true}))
	s, ok := r.Get("bad")
	require.True(t, ok)

	g, err := s.Parse([]byte(`{}`), nil)
	require.ErrorIs(t, err, source.ErrInvalidPayload)
	assert.Equal(t, domain.AlertGroup{}, g)
	assert.NotContains(t, err.Error(), "secret-body-text", "the panic value never reaches the caller")
	assert.Contains(t, logs.String(), "level=ERROR")
	assert.Contains(t, logs.String(), "stage=parse")
	assert.NotContains(t, logs.String(), "secret-body-text", "the panic value is not logged")
}

func TestRegistry_DetectScoreIsClamped(t *testing.T) {
	t.Parallel()
	r := source.NewRegistry()
	require.NoError(t, r.Register(fixedSource{name: "wild", score: 500}))
	s, _ := r.Get("wild")
	score, ok := s.Detect(source.NewRequest(nil, []byte(`{}`)))
	assert.True(t, ok)
	assert.Equal(t, source.Confidence(100), score)
}

func TestRegistry_GuidedSurvivesWrapping(t *testing.T) {
	t.Parallel()
	r := source.NewRegistry()
	require.NoError(t, r.Register(guidedSource{fixedSource{name: "guided"}}))
	require.NoError(t, r.Register(fixedSource{name: "plain"}))

	g, _ := r.Get("guided")
	guided, ok := g.(source.Guided)
	require.True(t, ok, "the Guided capability must be visible through Get")
	assert.Equal(t, "guide for http://x", guided.SetupGuide("http://x", domain.EndpointAuth{}).Title)

	p, _ := r.Get("plain")
	_, ok = p.(source.Guided)
	assert.False(t, ok, "a source without Guided must not gain it")
}
