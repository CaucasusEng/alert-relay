package postgres

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
	"github.com/NoobforAl/alert-relay/internal/store/storetest"
)

var t0 = time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

func TestOpen_RejectsEmptyAndInvalidDSNWithoutLeaking(t *testing.T) {
	_, err := Open(t.Context(), Options{DSN: " "})
	require.Error(t, err)

	const canary = "dsn-password-canary"
	_, err = Open(t.Context(), Options{DSN: "postgres://u:" + canary + "@h:notaport/db"})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), canary)
}

func TestOpen_UnreachableServerFailsFast(t *testing.T) {
	_, err := Open(t.Context(), Options{
		DSN: "postgres://u:p@127.0.0.1:1/db?sslmode=disable", ConnectTimeout: 2 * time.Second,
	})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), ":p@")
}

func TestStore_IdentityAndWhatsmeowHandle(t *testing.T) {
	s := contractStore(t).(*Store)
	db, dialect := s.WhatsmeowDB()
	assert.Equal(t, "pgx", dialect)
	assert.Equal(t, "postgres", s.Dialect())
	require.NoError(t, db.PingContext(t.Context()))
	require.NoError(t, s.Ping(t.Context()))
	v, err := s.SchemaVersion(t.Context())
	require.NoError(t, err)
	assert.EqualValues(t, 5, v)
	require.NoError(t, s.Close())
	require.NoError(t, s.Close()) // idempotent
}

// Two Store values on one database model two instances: the advisory lock is
// exclusive across them and claims never hand out a row twice.
func TestTwoInstances_LockAndClaimExclusivity(t *testing.T) {
	dsn := storetest.PostgresDSN(t)
	a, err := Open(t.Context(), Options{DSN: dsn, Migrate: true})
	require.NoError(t, err)
	t.Cleanup(func() { _ = a.Close() })
	b, err := Open(t.Context(), Options{DSN: dsn, Migrate: true}) // concurrent-safe, idempotent
	require.NoError(t, err)
	t.Cleanup(func() { _ = b.Close() })
	ctx := t.Context()

	rel, ok, err := a.Locker().TryLock(ctx, "whatsapp")
	require.NoError(t, err)
	require.True(t, ok)
	_, ok2, err := b.Locker().TryLock(ctx, "whatsapp")
	require.NoError(t, err)
	assert.False(t, ok2, "the lock is held by the other instance")
	_, ok3, err := a.Locker().TryLock(ctx, "whatsapp")
	require.NoError(t, err)
	assert.False(t, ok3, "and by the same instance")
	rel()
	rel()
	rel4, ok4, err := b.Locker().TryLock(ctx, "whatsapp")
	require.NoError(t, err)
	assert.True(t, ok4, "free after release")
	rel4()

	e := domain.Endpoint{
		ID: domain.NewID(), Name: "ep", Source: domain.SourceAuto, Service: "telegram",
		Auth: domain.EndpointAuth{Mode: domain.AuthBearer}, CreatedAt: t0, UpdatedAt: t0,
	}
	require.NoError(t, a.Endpoints().Create(ctx, e))
	const rows = 60
	items := make([]store.EnqueueItem, rows)
	for i := range items {
		items[i] = store.EnqueueItem{Delivery: domain.Delivery{
			ID: fmt.Sprintf("d%03d", i), EndpointID: e.ID, Provider: "telegram", Message: "m", Dialect: domain.DialectPlain,
			Source: domain.SourceAlertmanager, MaxAttempts: 5, NextAttemptAt: t0, CreatedAt: t0, ExpiresAt: t0.Add(time.Hour),
		}}
	}
	_, err = a.Outbox().Enqueue(ctx, store.EnqueueBatch{
		Request: domain.RequestLog{ID: "r", EndpointID: e.ID, Outcome: domain.RequestAccepted, HTTPStatus: 202},
		Items:   items, Now: t0,
	})
	require.NoError(t, err)

	var (
		mu   sync.Mutex
		seen = map[string]int{}
		wg   sync.WaitGroup
	)
	for w, st := range []*Store{a, b, a, b, a, b} {
		wg.Go(func() {
			for {
				got, err := st.Outbox().Claim(ctx, store.ClaimParams{
					Owner: fmt.Sprintf("w%d", w), Now: t0.Add(time.Second), Lease: time.Minute, Limit: 4,
				})
				assert.NoError(t, err)
				if err != nil || len(got) == 0 {
					return
				}
				mu.Lock()
				for _, d := range got {
					seen[d.ID]++
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	assert.Len(t, seen, rows)
	for id, n := range seen {
		assert.Equal(t, 1, n, id)
	}
}

func TestMergePatch(t *testing.T) {
	tests := []struct{ name, target, patch, want string }{
		{"add and replace", `{"a":1}`, `{"a":2,"b":3}`, `{"a":2,"b":3}`},
		{"null removes", `{"a":1,"b":2}`, `{"a":null}`, `{"b":2}`},
		{"nested", `{"a":{"x":1}}`, `{"a":{"y":2}}`, `{"a":{"x":1,"y":2}}`},
		{"big number kept", `{}`, `{"chat_id":9007199254740993}`, `{"chat_id":9007199254740993}`},
		{"non-object replaces", `{"a":1}`, `[1]`, `[1]`},
		{"object over scalar", `{"a":1}`, `{"a":{"b":1}}`, `{"a":{"b":1}}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := mergePatch([]byte(tc.target), []byte(tc.patch))
			require.NoError(t, err)
			assert.JSONEq(t, tc.want, string(got))
			if tc.name == "big number kept" {
				assert.Contains(t, string(got), "9007199254740993")
			}
		})
	}
}
