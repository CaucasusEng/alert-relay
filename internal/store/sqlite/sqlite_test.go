package sqlite

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

var t0 = time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

func openStore(t *testing.T, migrate bool) *Store {
	t.Helper()
	s, err := Open(t.Context(), Options{Path: filepath.Join(tempDir(t), "sub dir", "t#1.db"), Migrate: migrate})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func seedEndpoint(t *testing.T, s *Store) domain.Endpoint {
	t.Helper()
	e := domain.Endpoint{
		ID: domain.NewID(), Name: "ep-" + domain.NewID(), Source: domain.SourceAlertmanager, Service: "telegram",
		Destination: []byte(`{"chat_id":"1"}`), Enabled: true, Auth: domain.EndpointAuth{Mode: domain.AuthBearer},
		CreatedAt: t0, UpdatedAt: t0,
	}
	require.NoError(t, s.Endpoints().Create(t.Context(), e))
	return e
}

func seedDelivery(id, ep, dedupe string, next time.Time) store.EnqueueItem {
	return store.EnqueueItem{Delivery: domain.Delivery{
		ID: id, EndpointID: ep, Provider: "telegram", Destination: []byte(`{}`), Message: "m", Dialect: domain.DialectPlain,
		Source: domain.SourceAlertmanager, Status: domain.DeliveryPending, MaxAttempts: 5, NextAttemptAt: next,
		DedupeKey: dedupe, CreatedAt: t0, UpdatedAt: t0, ExpiresAt: t0.Add(time.Hour),
	}}
}

func TestOpen_PragmasOnEveryPool(t *testing.T) {
	s := openStore(t, true)
	rep, err := s.PragmaReport(t.Context())
	require.NoError(t, err)
	counts := map[string]int{}
	for _, pp := range rep {
		counts[pp.Pool]++
		assert.Equal(t, 1, pp.ForeignKeys, pp.Pool)
		assert.Equal(t, "wal", pp.JournalMode, pp.Pool)
		assert.Equal(t, int64(5000), pp.BusyTimeoutMS, pp.Pool)
		assert.Equal(t, 1, pp.Synchronous, pp.Pool)
		if pp.Pool == poolRead {
			assert.Equal(t, 1, pp.QueryOnly)
		} else {
			assert.Equal(t, 0, pp.QueryOnly, pp.Pool)
		}
	}
	assert.Equal(t, map[string]int{poolWrite: 1, poolRead: 4, poolWhatsmeow: 4}, counts)

	db, dialect := s.WhatsmeowDB()
	assert.Equal(t, "sqlite", dialect)
	assert.NotSame(t, s.wdb, db)
	assert.Equal(t, "sqlite", s.Dialect())
	require.NoError(t, s.Ping(t.Context()))
}

func TestOpen_ReadPoolIsReadOnly(t *testing.T) {
	s := openStore(t, true)
	_, err := s.rdb.ExecContext(t.Context(), `INSERT INTO settings (key, value, updated_at) VALUES ('k','1',0)`)
	require.Error(t, err)
}

func TestOpen_InvalidPath(t *testing.T) {
	_, err := Open(t.Context(), Options{Path: " "})
	require.Error(t, err)
}

func TestMigrate_IdempotentAndDown(t *testing.T) {
	s := openStore(t, false)
	ctx := t.Context()
	v, err := s.SchemaVersion(ctx)
	require.NoError(t, err)
	assert.Zero(t, v)

	require.NoError(t, s.Migrate(ctx))
	require.NoError(t, s.Migrate(ctx))
	v, err = s.SchemaVersion(ctx)
	require.NoError(t, err)
	assert.EqualValues(t, 5, v)

	u, err := s.Users().EnsureDefault(ctx, "root")
	require.NoError(t, err)
	assert.Equal(t, domain.DefaultOwnerID, u.ID)
	assert.Equal(t, "root", u.Username)

	require.NoError(t, s.MigrateDown(ctx))
	var n int
	require.NoError(t, s.wdb.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name IN ('users','deliveries','admin_sessions')`).Scan(&n))
	assert.Zero(t, n)
	require.NoError(t, s.Migrate(ctx))
}

func TestOpen_MigrateOptionAndReopen(t *testing.T) {
	path := filepath.Join(tempDir(t), "a.db")
	s1, err := Open(t.Context(), Options{Path: path, Migrate: true})
	require.NoError(t, err)
	ep := seedEndpoint(t, s1)
	require.NoError(t, s1.Close())
	require.NoError(t, s1.Close()) // idempotent

	s2, err := Open(t.Context(), Options{Path: path, Migrate: true})
	require.NoError(t, err)
	defer s2.Close()
	got, err := s2.Endpoints().Get(t.Context(), ep.ID)
	require.NoError(t, err)
	assert.Equal(t, ep.Name, got.Name)
}

func TestClaim_ConcurrentClaimersLeaseEveryRowOnce(t *testing.T) {
	s := openStore(t, true)
	ctx := t.Context()
	ep := seedEndpoint(t, s)
	const rows = 60
	items := make([]store.EnqueueItem, rows)
	for i := range items {
		items[i] = seedDelivery(fmt.Sprintf("d%03d", i), ep.ID, "", t0.Add(time.Duration(i)*time.Millisecond))
	}
	_, err := s.Outbox().Enqueue(ctx, store.EnqueueBatch{
		Request: domain.RequestLog{ID: "r1", EndpointID: ep.ID, Outcome: domain.RequestAccepted, HTTPStatus: 202},
		Items:   items, Now: t0,
	})
	require.NoError(t, err)

	var (
		mu   sync.Mutex
		seen = map[string]int{}
		wg   sync.WaitGroup
	)
	for w := range 8 {
		wg.Go(func() {
			for {
				got, err := s.Outbox().Claim(ctx, store.ClaimParams{
					Owner: fmt.Sprintf("w%d", w), Now: t0.Add(time.Second), Lease: time.Minute, Limit: 3,
				})
				if err != nil || len(got) == 0 {
					assert.NoError(t, err)
					return
				}
				mu.Lock()
				for _, d := range got {
					seen[d.ID]++
					assert.Equal(t, domain.DeliveryLeased, d.Status)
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

func TestEnqueue_ConcurrentSameKeyInsertsOnce(t *testing.T) {
	s := openStore(t, true)
	ctx := t.Context()
	ep := seedEndpoint(t, s)
	var (
		mu       sync.Mutex
		inserted int
		dups     int
		wg       sync.WaitGroup
	)
	for i := range 12 {
		wg.Go(func() {
			res, err := s.Outbox().Enqueue(ctx, store.EnqueueBatch{
				Request: domain.RequestLog{ID: fmt.Sprintf("req%d", i), EndpointID: ep.ID, Outcome: domain.RequestAccepted, HTTPStatus: 202},
				Items: []store.EnqueueItem{func() store.EnqueueItem {
					it := seedDelivery(fmt.Sprintf("dl%d", i), ep.ID, "same-key", t0)
					it.RepeatMarks = []store.RepeatMark{{EndpointID: ep.ID, StateHash: fmt.Sprintf("h%d", i), ExpiresAt: t0.Add(time.Hour)}}
					return it
				}()},
				Now: t0, IdempotencyWindow: time.Hour,
			})
			assert.NoError(t, err)
			mu.Lock()
			inserted += len(res.Inserted)
			dups += res.Duplicates
			mu.Unlock()
		})
	}
	wg.Wait()
	assert.Equal(t, 1, inserted)
	assert.Equal(t, 11, dups)

	// Marks exist only for the inserted row.
	seen, err := s.Repeat().Seen(ctx, ep.ID, []string{"h0", "h1", "h2", "h3", "h4", "h5", "h6", "h7", "h8", "h9", "h10", "h11"}, t0)
	require.NoError(t, err)
	assert.Len(t, seen, 1)
}

func TestEnqueue_WindowReleaseAndDuplicateRewrite(t *testing.T) {
	s := openStore(t, true)
	ctx := t.Context()
	ep := seedEndpoint(t, s)
	enq := func(reqID, delID string, now time.Time) store.EnqueueResult {
		it := seedDelivery(delID, ep.ID, "k", now)
		it.Delivery.CreatedAt = now
		res, err := s.Outbox().Enqueue(ctx, store.EnqueueBatch{
			Request: domain.RequestLog{ID: reqID, EndpointID: ep.ID, Outcome: domain.RequestAccepted, HTTPStatus: 202},
			Items:   []store.EnqueueItem{it}, Now: now, IdempotencyWindow: 10 * time.Minute,
		})
		require.NoError(t, err)
		return res
	}
	assert.Len(t, enq("r1", "d1", t0).Inserted, 1)
	res := enq("r2", "d2", t0.Add(9*time.Minute))
	assert.Equal(t, 1, res.Duplicates)
	rl, err := s.Requests().Get(ctx, "r2")
	require.NoError(t, err)
	assert.Equal(t, domain.RequestDuplicate, rl.Outcome)
	assert.Equal(t, 200, rl.HTTPStatus)
	// Older than the window: accepted again.
	assert.Len(t, enq("r3", "d3", t0.Add(11*time.Minute)).Inserted, 1)
}

func TestSettle_FencingAndAttemptRows(t *testing.T) {
	s := openStore(t, true)
	ctx := t.Context()
	ep := seedEndpoint(t, s)
	_, err := s.Outbox().Enqueue(ctx, store.EnqueueBatch{
		Request: domain.RequestLog{ID: "r", EndpointID: ep.ID, Outcome: domain.RequestAccepted, HTTPStatus: 202},
		Items:   []store.EnqueueItem{seedDelivery("d1", ep.ID, "", t0)}, Now: t0,
	})
	require.NoError(t, err)
	got, err := s.Outbox().Claim(ctx, store.ClaimParams{Owner: "A", Now: t0, Lease: time.Minute, Limit: 1})
	require.NoError(t, err)
	require.Len(t, got, 1)

	err = s.Outbox().Settle(ctx, store.Settlement{DeliveryID: "d1", LeaseOwner: "B", Kind: store.SettleDelivered, Now: t0,
		Attempt: domain.Attempt{Outcome: domain.AttemptOK}})
	require.ErrorIs(t, err, store.ErrLeaseLost)
	_, atts, err := s.Outbox().Get(ctx, "d1")
	require.NoError(t, err)
	assert.Empty(t, atts, "no attempt row on a lost lease")

	// Retry then expired-lease reclaim.
	require.NoError(t, s.Outbox().Settle(ctx, store.Settlement{DeliveryID: "d1", LeaseOwner: "A", Kind: store.SettleRetry,
		Now: t0, NextAttemptAt: t0.Add(time.Second), LastError: "boom", LastErrorKind: "retryable",
		Attempt: domain.Attempt{Outcome: domain.AttemptRetry, Duration: 1500 * time.Millisecond}}))
	d, atts, err := s.Outbox().Get(ctx, "d1")
	require.NoError(t, err)
	assert.Equal(t, domain.DeliveryPending, d.Status)
	assert.Equal(t, 1, d.Attempts)
	require.Len(t, atts, 1)
	assert.Equal(t, 1, atts[0].AttemptNo)
	assert.Equal(t, 1500*time.Millisecond, atts[0].Duration)

	got, err = s.Outbox().Claim(ctx, store.ClaimParams{Owner: "A", Now: t0.Add(time.Second), Lease: time.Minute, Limit: 1})
	require.NoError(t, err)
	require.Len(t, got, 1)
	got, err = s.Outbox().Claim(ctx, store.ClaimParams{Owner: "C", Now: t0.Add(30 * time.Second), Lease: time.Minute, Limit: 1})
	require.NoError(t, err)
	assert.Empty(t, got, "unexpired lease")
	got, err = s.Outbox().Claim(ctx, store.ClaimParams{Owner: "C", Now: t0.Add(2 * time.Minute), Lease: time.Minute, Limit: 1})
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, 2, got[0].Attempts, "reclaim of an expired lease counts")

	// Release records no attempt and keeps the count.
	require.NoError(t, s.Outbox().Settle(ctx, store.Settlement{DeliveryID: "d1", LeaseOwner: "C", Kind: store.SettleRelease, Now: t0.Add(3 * time.Minute)}))
	d, atts, err = s.Outbox().Get(ctx, "d1")
	require.NoError(t, err)
	assert.Equal(t, 2, d.Attempts)
	assert.Len(t, atts, 1)
	assert.Equal(t, "boom", d.LastError)
}

func TestPurge_OnlyTerminalAndBatched(t *testing.T) {
	s := openStore(t, true)
	ctx := t.Context()
	ep := seedEndpoint(t, s)
	var items []store.EnqueueItem
	for i := range 5 {
		it := seedDelivery(fmt.Sprintf("m%d", i), ep.ID, fmt.Sprintf("mk%d", i), t0)
		it.Delivery.Status = domain.DeliveryMuted
		items = append(items, it)
	}
	items = append(items, seedDelivery("p1", ep.ID, "", t0))
	_, err := s.Outbox().Enqueue(ctx, store.EnqueueBatch{
		Request: domain.RequestLog{ID: "r", EndpointID: ep.ID, Outcome: domain.RequestAccepted, HTTPStatus: 202, Payload: "body"},
		Items:   items, Now: t0,
	})
	require.NoError(t, err)

	p := store.PurgeParams{Now: t0.Add(time.Hour), DeliveriesBefore: t0.Add(time.Minute), PayloadsBefore: t0.Add(time.Minute),
		DedupeBefore: t0.Add(time.Minute), BatchSize: 3}
	res, err := s.Maintenance().Purge(ctx, p)
	require.NoError(t, err)
	assert.EqualValues(t, 3, res.Deliveries)
	assert.EqualValues(t, 1, res.Payloads)
	res, err = s.Maintenance().Purge(ctx, p)
	require.NoError(t, err)
	assert.EqualValues(t, 2, res.Deliveries)
	st, err := s.Outbox().Stats(ctx)
	require.NoError(t, err)
	assert.EqualValues(t, 1, st.Pending)
	assert.True(t, st.OldestPendingAt.Equal(t0))
	rl, err := s.Requests().Get(ctx, "r")
	require.NoError(t, err)
	assert.Empty(t, rl.Payload)
}

func TestLocker(t *testing.T) {
	s := openStore(t, true)
	ctx := t.Context()
	rel, ok, err := s.Locker().TryLock(ctx, "n")
	require.NoError(t, err)
	require.True(t, ok)
	_, ok2, err := s.Locker().TryLock(ctx, "n")
	require.NoError(t, err)
	assert.False(t, ok2)
	_, other, _ := s.Locker().TryLock(ctx, "other")
	assert.True(t, other)
	rel()
	rel()
	_, ok3, _ := s.Locker().TryLock(ctx, "n")
	assert.True(t, ok3)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	_, _, err = s.Locker().TryLock(cctx, "z")
	require.ErrorIs(t, err, context.Canceled)
}

func TestPatchDestination_MergePatch(t *testing.T) {
	s := openStore(t, true)
	ctx := t.Context()
	ep := seedEndpoint(t, s)
	require.NoError(t, s.Endpoints().PatchDestination(ctx, ep.ID, []byte(`{"chat_id":"9007199254740993","x":{"a":1},"y":null}`)))
	require.NoError(t, s.Endpoints().PatchDestination(ctx, ep.ID, []byte(`{"x":{"b":2},"chat_id":null}`)))
	got, err := s.Endpoints().Get(ctx, ep.ID)
	require.NoError(t, err)
	assert.JSONEq(t, `{"x":{"a":1,"b":2}}`, string(got.Destination))
	require.ErrorIs(t, s.Endpoints().PatchDestination(ctx, "nope", []byte(`{}`)), store.ErrNotFound)
	require.Error(t, s.Endpoints().PatchDestination(ctx, ep.ID, []byte(`{`)))
}

func TestErrorMapping(t *testing.T) {
	s := openStore(t, true)
	ctx := t.Context()
	ep := seedEndpoint(t, s)
	dup := ep
	dup.ID = domain.NewID()
	require.ErrorIs(t, s.Endpoints().Create(ctx, dup), store.ErrConflict)

	conn := domain.Connection{ID: "c1", Provider: "telegram", Name: "c", CreatedAt: t0, UpdatedAt: t0}
	require.NoError(t, s.Connections().Create(ctx, conn))
	ep2 := ep
	ep2.ID, ep2.Name, ep2.ConnectionID = domain.NewID(), "other", "c1"
	require.NoError(t, s.Endpoints().Create(ctx, ep2))
	require.ErrorIs(t, s.Connections().Delete(ctx, "c1"), store.ErrConflict)
	ep3 := ep
	ep3.ID, ep3.Name, ep3.ConnectionID = domain.NewID(), "third", "missing"
	require.ErrorIs(t, s.Endpoints().Create(ctx, ep3), store.ErrNotFound)

	require.ErrorIs(t, s.Outbox().Cancel(ctx, "nope"), store.ErrNotFound)
	_, err := s.Outbox().Enqueue(ctx, store.EnqueueBatch{
		Request: domain.RequestLog{ID: "r", EndpointID: ep.ID, Outcome: domain.RequestAccepted, HTTPStatus: 202},
		Items:   []store.EnqueueItem{seedDelivery("d", ep.ID, "", t0)}, Now: t0,
	})
	require.NoError(t, err)
	require.NoError(t, s.Outbox().Cancel(ctx, "d"))
	require.ErrorIs(t, s.Outbox().Cancel(ctx, "d"), store.ErrConflict)
	require.NoError(t, s.Outbox().Requeue(ctx, "d"))
}

func TestPagination_KeysetStableUnderInserts(t *testing.T) {
	s := openStore(t, true)
	ctx := t.Context()
	ep := seedEndpoint(t, s)
	add := func(i int) {
		it := seedDelivery(fmt.Sprintf("d%03d", i), ep.ID, "", t0)
		it.Delivery.CreatedAt = t0.Add(time.Duration(i) * time.Second)
		_, err := s.Outbox().Enqueue(ctx, store.EnqueueBatch{
			Request: domain.RequestLog{ID: fmt.Sprintf("r%03d", i), EndpointID: ep.ID, Outcome: domain.RequestAccepted, HTTPStatus: 202},
			Items:   []store.EnqueueItem{it}, Now: t0,
		})
		require.NoError(t, err)
	}
	for i := range 10 {
		add(i)
	}
	p1, err := s.Outbox().List(ctx, store.DeliveryFilter{EndpointID: ep.ID}, store.Page{Limit: 4})
	require.NoError(t, err)
	require.Len(t, p1.Items, 4)
	require.NotEmpty(t, p1.NextCursor)
	add(100) // newer: must not shift the next page
	p2, err := s.Outbox().List(ctx, store.DeliveryFilter{EndpointID: ep.ID}, store.Page{Limit: 4, Cursor: p1.NextCursor})
	require.NoError(t, err)
	require.Len(t, p2.Items, 4)
	assert.Equal(t, "d005", p2.Items[0].ID)
	p3, err := s.Outbox().List(ctx, store.DeliveryFilter{EndpointID: ep.ID}, store.Page{Limit: 4, Cursor: p2.NextCursor})
	require.NoError(t, err)
	assert.Len(t, p3.Items, 2)
	assert.Empty(t, p3.NextCursor)
	_, err = s.Outbox().List(ctx, store.DeliveryFilter{}, store.Page{Cursor: "!!"})
	require.Error(t, err)
}

func TestFileURI(t *testing.T) {
	assert.Contains(t, fileURI(filepath.Join(t.TempDir(), "a b#c%d.db")), "a%20b%23c%25d.db")
}

func TestOpen_FilePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file modes are not enforced on Windows")
	}
	root := tempDir(t)
	dir := filepath.Join(root, "new", "data")
	path := filepath.Join(dir, "p.db")
	s, err := Open(t.Context(), Options{Path: path, Migrate: true})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	_, err = s.Outbox().Stats(t.Context()) // make sure the WAL is in use
	require.NoError(t, err)
	require.NoError(t, s.Endpoints().Create(t.Context(), domain.Endpoint{
		ID: "e", Name: "n", Source: domain.SourceAuto, Service: "telegram", Auth: domain.EndpointAuth{Mode: domain.AuthBearer},
	}))

	for _, d := range []string{filepath.Dir(dir), dir} {
		fi, err := os.Stat(d)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), fi.Mode().Perm(), d)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		fi, err := os.Stat(path + suffix)
		if err != nil {
			require.NotEmpty(t, suffix, "database file must exist")
			continue
		}
		assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm(), path+suffix)
	}
}

func TestOpen_TightensExistingFileAndKeepsExistingDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file modes are not enforced on Windows")
	}
	dir := tempDir(t)
	require.NoError(t, os.Chmod(dir, 0o755))
	path := filepath.Join(dir, "old.db")
	require.NoError(t, os.WriteFile(path, nil, 0o644))
	require.NoError(t, os.Chmod(path, 0o644))

	s, err := Open(t.Context(), Options{Path: path, Migrate: true})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })

	fi, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	di, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), di.Mode().Perm(), "an existing directory is not chmodded")
}
