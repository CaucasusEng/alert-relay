package storetest

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// appTables are the tables created by the goose migrations.
var appTables = []string{
	"users", "connections", "endpoints", "endpoint_secrets", "rules", "settings",
	"requests", "deliveries", "delivery_attempts", "repeat_state", "admin_sessions", "whatsapp_sessions",
}

func infraCases() []testCase {
	return []testCase{
		{"LockerSemantics", lockerSemantics},
		{"LockerConcurrentTryLockAcquiresOnce", lockerConcurrent},
		{"MigrationsApplyOnEmptyDatabase", migrationsApplied},
		{"MigrationsAreIdempotent", migrationsIdempotent},
		{"MigrationsDownForDevelopment", migrationsDown},
		{"DialectAndWhatsmeowHandle", dialectAndHandle},
		{"WhatsmeowUpgradeSmoke", whatsmeowSmoke},
	}
}

func lockerSemantics(t *testing.T, e *env) {
	l := e.s.Locker()
	name := "lock-" + shortID()
	other := "lock-" + shortID()

	release, ok, err := l.TryLock(e.ctx, name)
	require.NoError(t, err)
	require.True(t, ok, "the first TryLock acquires")
	require.NotNil(t, release)

	_, ok2, err := l.TryLock(e.ctx, name)
	require.NoError(t, err)
	assert.False(t, ok2, "a second TryLock of the same name fails until release")

	relOther, okOther, err := l.TryLock(e.ctx, other)
	require.NoError(t, err)
	assert.True(t, okOther, "different names are independent")
	relOther()

	release()
	rel3, ok3, err := l.TryLock(e.ctx, name)
	require.NoError(t, err)
	assert.True(t, ok3, "the lock can be taken again after release")
	rel3()
}

func lockerConcurrent(t *testing.T, e *env) {
	l := e.s.Locker()
	name := "lock-" + shortID()
	const n = 8
	var acquired atomic.Int32
	var wg sync.WaitGroup
	var start sync.WaitGroup
	start.Add(1)
	releases := make(chan func(), n)
	for range n {
		wg.Go(func() {
			start.Wait()
			rel, ok, err := l.TryLock(e.ctx, name)
			assert.NoError(t, err)
			if ok {
				acquired.Add(1)
				releases <- rel
			}
		})
	}
	start.Done()
	wg.Wait()
	close(releases)
	assert.Equal(t, int32(1), acquired.Load(), "exactly one of %d concurrent TryLock calls wins", n)
	for rel := range releases {
		rel()
	}
}

func migrationsApplied(t *testing.T, e *env) {
	db, dialect := e.s.WhatsmeowDB()
	require.NotNil(t, db)
	sc, err := Introspect(e.ctx, db, e.s.Dialect())
	require.NoError(t, err, "dialect %s", dialect)
	for _, tb := range appTables {
		assert.Contains(t, sc, tb, "table %s exists on a freshly migrated database", tb)
	}
	var version int64
	require.NoError(t, db.QueryRowContext(e.ctx, "SELECT max(version_id) FROM goose_db_version").Scan(&version))
	assert.GreaterOrEqual(t, version, int64(3), "migrations 00001-00003 are applied")

	u, err := e.s.Users().EnsureDefault(e.ctx, "admin")
	require.NoError(t, err, "migration 00001 seeds the default user")
	assert.Equal(t, domain.DefaultOwnerID, u.ID)
}

func migrationsIdempotent(t *testing.T, e *env) {
	if e.x.Reopen == nil {
		t.Skip("Extras.Reopen not supplied: cannot reopen the same database")
	}
	ep := e.endpoint()
	db, _ := e.s.WhatsmeowDB()
	before, err := Introspect(e.ctx, db, e.s.Dialect())
	require.NoError(t, err)

	again := e.x.Reopen(t, e.s)
	require.NotNil(t, again)
	got, err := again.Endpoints().Get(e.ctx, ep.ID)
	require.NoError(t, err, "re-running the migrations keeps existing data")
	assert.Equal(t, ep.Name, got.Name)

	db2, _ := again.WhatsmeowDB()
	after, err := Introspect(e.ctx, db2, again.Dialect())
	require.NoError(t, err)
	assert.Empty(t, CompareSchemas(before, after, "first", "reopened"), "the schema is unchanged by a second migrate")
	_, err = again.Users().EnsureDefault(e.ctx, "admin")
	require.NoError(t, err)
}

func migrationsDown(t *testing.T, e *env) {
	if e.x.MigrateDown == nil {
		t.Skip("Extras.MigrateDown not supplied")
	}
	require.NoError(t, e.x.MigrateDown(e.ctx, e.s))
	db, _ := e.s.WhatsmeowDB()
	sc, err := Introspect(e.ctx, db, e.s.Dialect())
	require.NoError(t, err)
	assert.Empty(t, sc, "after Down no application table remains")
}

func dialectAndHandle(t *testing.T, e *env) {
	d := e.s.Dialect()
	require.Contains(t, []string{"postgres", "sqlite"}, d)
	db, wmDialect := e.s.WhatsmeowDB()
	require.NotNil(t, db)
	require.NoError(t, e.s.Ping(e.ctx))
	require.NoError(t, db.PingContext(e.ctx))

	switch d {
	case "postgres":
		assert.Equal(t, "pgx", wmDialect, "sqlstore.NewWithDB takes \"pgx\" for Postgres")
		var one int
		require.NoError(t, db.QueryRowContext(e.ctx, "SELECT 1").Scan(&one))
	case "sqlite":
		assert.Equal(t, "sqlite", wmDialect)
		// The whatsmeow pool needs foreign keys and WAL on every connection.
		const conns = 4
		var held []interface{ Close() error }
		defer func() {
			for _, c := range held {
				_ = c.Close()
			}
		}()
		for range conns {
			c, err := db.Conn(e.ctx)
			require.NoError(t, err)
			held = append(held, c)
			var fk int
			require.NoError(t, c.QueryRowContext(e.ctx, "PRAGMA foreign_keys").Scan(&fk))
			assert.Equal(t, 1, fk, "PRAGMA foreign_keys on a whatsmeow pool connection")
			var mode string
			require.NoError(t, c.QueryRowContext(e.ctx, "PRAGMA journal_mode").Scan(&mode))
			assert.Equal(t, "wal", mode, "PRAGMA journal_mode on a whatsmeow pool connection")
		}
	}
}

func whatsmeowSmoke(t *testing.T, e *env) {
	if e.x.WhatsmeowUpgrade == nil {
		t.Skip("Extras.WhatsmeowUpgrade not supplied: cannot run sqlstore.Upgrade")
	}
	db, wmDialect := e.s.WhatsmeowDB()
	require.NoError(t, e.x.WhatsmeowUpgrade(e.ctx, db, wmDialect), "whatsmeow Upgrade on an empty schema")
	require.NoError(t, e.x.WhatsmeowUpgrade(e.ctx, db, wmDialect), "whatsmeow Upgrade is idempotent")

	var n int64
	q := "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name LIKE 'whatsmeow%'"
	if e.s.Dialect() == "postgres" {
		q = "SELECT count(*) FROM information_schema.tables WHERE table_schema = current_schema() AND table_name LIKE 'whatsmeow%'"
	}
	require.NoError(t, db.QueryRowContext(e.ctx, q).Scan(&n))
	assert.Positive(t, n, "whatsmeow created its own tables")

	// The application keeps working next to the whatsmeow tables, FKs included.
	ep := e.endpoint()
	d := newDelivery(ep.ID, base)
	e.enqueueAt(base, ep.ID, d)
	require.NoError(t, e.s.Endpoints().Delete(e.ctx, ep.ID))
	_, _, err := e.s.Outbox().Get(e.ctx, d.ID)
	require.ErrorIs(t, err, store.ErrNotFound, "cascade still works after the whatsmeow upgrade")
	require.NoError(t, e.s.Ping(e.ctx))
}
