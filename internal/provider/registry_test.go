package provider_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
)

type fakeProvider struct{ name string }

func (f fakeProvider) Name() string                           { return f.name }
func (fakeProvider) ValidateConfig(json.RawMessage) error     { return nil }
func (fakeProvider) DefaultTemplate(domain.SourceKind) string { return "t" }
func (fakeProvider) MaxMessageLength() int                    { return 10 }
func (fakeProvider) Escape(s string) string                   { return s }
func (fakeProvider) Send(context.Context, provider.Destination, provider.Message) (provider.Result, error) {
	return provider.Result{}, nil
}

func TestRegistry(t *testing.T) {
	t.Parallel()
	r := provider.NewRegistry()
	fields := []provider.FieldSpec{{Key: "a", Enum: []string{"x"}}}
	require.NoError(t, r.Register(fakeProvider{"whatsapp"}, provider.Meta{DisplayName: "WA"}))
	require.NoError(t, r.Register(fakeProvider{"telegram"}, provider.Meta{DisplayName: "TG", NeedsConnection: true, Fields: fields}))

	t.Run("names sorted", func(t *testing.T) {
		assert.Equal(t, []string{"telegram", "whatsapp"}, r.Names())
	})
	t.Run("get", func(t *testing.T) {
		p, ok := r.Get("telegram")
		require.True(t, ok)
		assert.Equal(t, "telegram", p.Name())
		_, ok = r.Get("slack")
		assert.False(t, ok)
	})
	t.Run("meta and defensive copies", func(t *testing.T) {
		fields[0].Key = "mutated"
		m, ok := r.Meta("telegram")
		require.True(t, ok)
		assert.True(t, m.NeedsConnection)
		assert.Equal(t, "a", m.Fields[0].Key, "registry copied Fields at Register")
		m.Fields[0].Enum[0] = "changed"
		m2, _ := r.Meta("telegram")
		assert.Equal(t, "x", m2.Fields[0].Enum[0], "returned Fields are copies")
		_, ok = r.Meta("slack")
		assert.False(t, ok)
	})
	t.Run("duplicate", func(t *testing.T) {
		err := r.Register(fakeProvider{"telegram"}, provider.Meta{})
		assert.ErrorIs(t, err, provider.ErrDuplicateProvider)
	})
	t.Run("invalid", func(t *testing.T) {
		assert.ErrorIs(t, r.Register(nil, provider.Meta{}), provider.ErrInvalidProvider)
		for _, name := range []string{"", "Telegram", "a-b", "1abc", "a b", "has/slash", "waytoolongnamewaytoolongnamewaytoolong"} {
			assert.ErrorIs(t, r.Register(fakeProvider{name}, provider.Meta{}), provider.ErrInvalidProvider, name)
		}
	})
}

func TestRegistry_Concurrent(t *testing.T) {
	t.Parallel()
	r := provider.NewRegistry()
	var wg sync.WaitGroup
	for _, n := range []string{"a", "b", "c", "d"} {
		wg.Go(func() {
			_ = r.Register(fakeProvider{n}, provider.Meta{})
			_, _ = r.Get(n)
			_ = r.Names()
		})
	}
	wg.Wait()
	assert.Len(t, r.Names(), 4)
}
