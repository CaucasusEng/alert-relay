package postgres

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow/store/sqlstore"

	"github.com/NoobforAl/alert-relay/internal/store"
	"github.com/NoobforAl/alert-relay/internal/store/sqlite"
	"github.com/NoobforAl/alert-relay/internal/store/storetest"
)

// dsns remembers the DSN each test store was opened with (for Reopen).
var dsns sync.Map // *Store -> string

func TestMain(m *testing.M) {
	code := m.Run()
	storetest.ShutdownPostgres()
	os.Exit(code)
}

// contractStore opens a fresh, migrated store on a throwaway schema. It skips
// without Postgres and fails with ALERT_RELAY_REQUIRE_PG=1.
func contractStore(t *testing.T) store.Store {
	t.Helper()
	dsn := storetest.PostgresDSN(t) // registers the schema drop first (runs last)
	s, err := Open(t.Context(), Options{DSN: dsn, Migrate: true})
	require.NoError(t, err)
	dsns.Store(s, dsn)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// TestStore runs the shared contract suite against the PostgreSQL store.
func TestStore(t *testing.T) {
	storetest.RunWith(t, contractStore, storetest.Extras{
		Reopen: func(t *testing.T, s store.Store) store.Store {
			t.Helper()
			dsn, ok := dsns.Load(s)
			require.True(t, ok)
			s2, err := Open(t.Context(), Options{DSN: dsn.(string), Migrate: true})
			require.NoError(t, err)
			t.Cleanup(func() { _ = s2.Close() })
			return s2
		},
		MigrateDown: func(ctx context.Context, s store.Store) error { return s.(*Store).MigrateDown(ctx) },
		WhatsmeowUpgrade: func(ctx context.Context, db *sql.DB, dialect string) error {
			return sqlstore.NewWithDB(db, dialect, nil).Upgrade(ctx)
		},
	})
}

// TestSchemaParity compares the SQLite and PostgreSQL schemas (tables, columns,
// keys, uniques, explicit indexes).
func TestSchemaParity(t *testing.T) {
	newSQLite := func(t *testing.T) store.Store {
		t.Helper()
		s, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(tempDir(t), "parity.db"), Migrate: true})
		require.NoError(t, err)
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	storetest.RunSchemaParity(t, newSQLite, contractStore)
}
