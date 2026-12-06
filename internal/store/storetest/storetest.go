package storetest

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/store"
)

// Extras carries optional, implementation-specific hooks the dialect-neutral
// suite cannot provide itself. A nil hook makes the matching Infra case skip
// with an explicit message; supply every hook in the real driver test files.
type Extras struct {
	// Reopen opens a second handle on the SAME database as s (running the
	// migrations again). Used by the "migrations are idempotent" case. The
	// factory is responsible for closing it (t.Cleanup).
	Reopen func(t *testing.T, s store.Store) store.Store
	// MigrateDown rolls every migration back (development only). After it
	// returns, the schema must be gone; the case verifies that through the
	// whatsmeow handle.
	MigrateDown func(ctx context.Context, s store.Store) error
	// WhatsmeowUpgrade runs whatsmeow's sqlstore.Upgrade on the handle returned
	// by Store.WhatsmeowDB, for example
	// sqlstore.NewWithDB(db, dialect, nil).Upgrade(ctx). The suite calls it
	// twice (idempotent) and then checks the store still works.
	WhatsmeowUpgrade func(ctx context.Context, db *sql.DB, dialect string) error
}

// Run runs the whole store contract suite against stores created by newStore.
// newStore must return a fresh, empty, fully migrated store for every call and
// register its own cleanup (t.Cleanup(func(){ _ = s.Close() })) so the suite
// never closes it twice.
func Run(t *testing.T, newStore func(t *testing.T) store.Store) {
	t.Helper()
	RunWith(t, newStore, Extras{})
}

// RunWith is Run plus the optional implementation hooks of Extras.
func RunWith(t *testing.T, newStore func(t *testing.T) store.Store, x Extras) {
	t.Helper()
	groups := []struct {
		name  string
		cases []testCase
	}{
		{"CRUD", crudCases()},
		{"Secrets", secretCases()},
		{"Enqueue", enqueueCases()},
		{"Claim", claimCases()},
		{"Dispatch", dispatchCases()},
		{"Tags", tagCases()},
		{"Settle", settleCases()},
		{"Retention", retentionCases()},
		{"Queries", queryCases()},
		{"Counts", countCases()},
		{"Infra", infraCases()},
	}
	for _, g := range groups {
		t.Run(g.name, func(t *testing.T) {
			for _, c := range g.cases {
				t.Run(c.name, func(t *testing.T) {
					s := newStore(t)
					require.NotNil(t, s, "newStore returned nil")
					c.fn(t, &env{t: t, s: s, ctx: t.Context(), x: x})
				})
			}
		})
	}
}

// testCase is one independent case; it receives a fresh store.
type testCase struct {
	name string
	fn   func(t *testing.T, e *env)
}

// env is the per-case handle: the store under test plus a context.
type env struct {
	t   *testing.T
	s   store.Store
	ctx context.Context
	x   Extras
}

// base is the fixed clock origin of every case (the fixture base time).
var base = time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
