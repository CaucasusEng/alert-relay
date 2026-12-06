package sqlite

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow/store/sqlstore"

	"github.com/NoobforAl/alert-relay/internal/store"
	"github.com/NoobforAl/alert-relay/internal/store/storetest"
)

func contractStore(t *testing.T) store.Store {
	t.Helper()
	s, err := Open(t.Context(), Options{Path: filepath.Join(tempDir(t), "contract.db"), Migrate: true})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// TestStore runs the shared contract suite against the SQLite store.
func TestStore(t *testing.T) {
	storetest.RunWith(t, contractStore, storetest.Extras{
		Reopen: func(t *testing.T, s store.Store) store.Store {
			t.Helper()
			s2, err := Open(t.Context(), Options{Path: s.(*Store).path, Migrate: true})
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
