package postgres

import (
	"context"
	"fmt"
	"hash/fnv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// advisoryLocker is the Postgres store.Locker: pg_try_advisory_lock on a
// dedicated connection that is held until release (session-level locks die
// with the connection, so a crashed instance never keeps a lock).
type advisoryLocker struct{ pool *pgxpool.Pool }

// lockKey maps a lock name onto the bigint key space of advisory locks.
func lockKey(name string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("alert-relay/" + name))
	return int64(h.Sum64() >> 1)
}

// TryLock implements store.Locker. The returned release is idempotent and keeps
// working after ctx ends.
func (l *advisoryLocker) TryLock(ctx context.Context, name string) (func(), bool, error) {
	conn, err := l.pool.Acquire(ctx)
	if err != nil {
		return func() {}, false, fmt.Errorf("postgres: acquire lock connection: %w", err)
	}
	key := lockKey(name)
	var got bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&got); err != nil {
		// The connection state is unknown: destroy it rather than pool it.
		_ = conn.Hijack().Close(context.WithoutCancel(ctx))
		return func() {}, false, fmt.Errorf("postgres: try advisory lock: %w", err)
	}
	if !got {
		conn.Release()
		return func() {}, false, nil
	}
	var once sync.Once
	//nolint:contextcheck // the release closure must work after the caller context ends
	release := func() {
		once.Do(func() {
			uctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var unlocked bool
			if err := conn.QueryRow(uctx, `SELECT pg_advisory_unlock($1)`, key).Scan(&unlocked); err != nil || !unlocked {
				// Closing the session frees the lock for certain.
				_ = conn.Hijack().Close(context.WithoutCancel(ctx))
				return
			}
			conn.Release()
		})
	}
	return release, true, nil
}
