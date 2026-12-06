package whatsapp

import (
	"context"
	"database/sql"
	"hash/fnv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow/types"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store/storetest"
)

// pgLocker is a test-only store.Locker with the production semantics:
// pg_try_advisory_lock on a dedicated connection held until release.
type pgLocker struct{ db *sql.DB }

//nolint:contextcheck // the release closure must work after the caller context ends
func (l pgLocker) TryLock(ctx context.Context, name string) (func(), bool, error) {
	conn, err := l.db.Conn(ctx)
	if err != nil {
		return nil, false, err
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(name))
	key := int64(h.Sum64() >> 1)
	var got bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&got); err != nil || !got {
		_ = conn.Close()
		return nil, false, err
	}
	return func() {
		_, _ = conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, key)
		_ = conn.Close()
	}, true, nil
}

// TestPGAdvisoryLock_SingleInstance runs two providers against one real
// Postgres advisory lock: only one owns the session, the other reports
// owned_by_other_instance until the first stops. It skips without Postgres
// (ALERT_RELAY_TEST_PG_DSN or Docker) and fails instead when
// ALERT_RELAY_REQUIRE_PG=1.
func TestPGAdvisoryLock_SingleInstance(t *testing.T) {
	dsn := storetest.PostgresDSN(t)
	db, err := sql.Open("pgx", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	locker := pgLocker{db: db}

	mk := func() *harness {
		h := newHarness(t, func(o *Options) { o.Locker = locker })
		lc := newLinkedFake()
		id := types.JID{User: "15550001111", Server: types.DefaultUserServer}
		lc.id = &id
		h.factory.linked = lc
		return h
	}
	a, b := mk(), mk()

	a.start()
	require.Equal(t, string(domain.WADisconnected), a.p.Status().State)
	b.start()
	b.requireState(domain.WADisconnected, ReasonOwnedByOther)
	assert.Equal(t, 0, b.factory.freshCount())

	// Releasing the first instance's lock lets the second take over on a
	// manual reconnect (the periodic retry is the same code path).
	require.NoError(t, a.p.Stop(t.Context()))
	require.Eventually(t, func() bool {
		_ = b.p.Reconnect(t.Context())
		st, reason := b.state()
		return reason != ReasonOwnedByOther || st == domain.WAConnected
	}, 10*time.Second, 100*time.Millisecond)
}
