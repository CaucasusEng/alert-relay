package queuetest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/queue"
	"github.com/NoobforAl/alert-relay/internal/store"
)

var errBoom = errors.New("boom")

func ok(id string) (provider.Result, error) {
	return provider.Result{ProviderMessageID: "m-" + id}, nil
}

// RunContract is the engine-level contract every queue backend must satisfy:
// the same scenarios run for queue.driver=local and queue.driver=redis (fake
// client, real Redis). The SQL store is the source of truth in all of them, so
// the observable behaviour must not depend on the backend.
//
// The scenarios run one after another (not in parallel) so that the goroutine
// leak check sees only its own goroutines.
func RunContract(t *testing.T, b Backend) {
	t.Helper()
	cases := []struct {
		name string
		fn   func(t *testing.T, b Backend)
	}{
		{"ManyRowsDeliveredExactlyOnce", contractMany},
		{"RowsEnqueuedWhileRunningAreDelivered", contractWhileRunning},
		{"RowsEnqueuedBeforeStartAreDelivered", contractBeforeStart},
		{"RetryThenDelivered", contractRetry},
		{"PermanentFailureDeadLetters", contractPermanent},
		{"ExhaustedRetriesDeadLetter", contractExhausted},
		{"RateLimitedWaitDefersWithoutAnAttempt", contractRateLimited},
		{"NotConnectedDefersWithoutAnAttempt", contractNotConnected},
		{"TwoInstancesSendEachRowOnce", contractTwoInstances},
		{"ShutdownDrainsInFlightSends", contractShutdownDrains},
		{"ShutdownReleasesStuckSendsAndRestartDelivers", contractReleaseRestart},
		{"RequeueDeliversADeadRowAgain", contractRequeue},
		{"CrashedLeaseIsReclaimed", contractCrashedLease},
		{"NoGoroutinesLeakAfterShutdown", contractNoLeaks},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { tc.fn(t, b) })
	}
}

func contractMany(t *testing.T, b Backend) {
	r := newRig(t, b)
	in := r.start()
	ids := r.enqueue(in, 60)
	r.waitStatus(domain.DeliveryDelivered, ids...)
	r.requireExactlyOnce(ids)

	// The scenarios must exercise the backend they are named after, not silently
	// run on the database fallback.
	st := in.q.BackendStatus()
	if r.tr.New == nil {
		assert.Equal(t, queue.DriverLocal, st.Driver)
		return
	}
	assert.Equal(t, queue.DriverRedis, st.Driver)
	assert.True(t, st.Up, "the transport was reachable the whole time: %q", st.Detail)
}

func contractWhileRunning(t *testing.T, b Backend) {
	r := newRig(t, b)
	in := r.start()
	var all []string
	for range 5 {
		all = append(all, r.enqueue(in, 4)...)
		time.Sleep(30 * time.Millisecond)
	}
	r.waitStatus(domain.DeliveryDelivered, all...)
	r.requireExactlyOnce(all)
}

func contractBeforeStart(t *testing.T, b Backend) {
	r := newRig(t, b)
	// A first instance announces the rows and stops before sending anything; the
	// second starts later (a restart): it finds them in the database (local) or
	// through the transport or the reconciler (redis).
	r.prov.by = func(ctx context.Context, _ string, _ int) (provider.Result, error) {
		<-ctx.Done()
		return provider.Result{}, ctx.Err()
	}
	first := r.start()
	ids := r.enqueue(first, 12)
	require.Eventually(t, func() bool { return r.prov.total() > 0 }, 10*time.Second, 5*time.Millisecond)
	require.NoError(t, r.stop(first, 300*time.Millisecond))
	r.prov.mu.Lock()
	r.prov.by = nil
	r.prov.sends = map[string]int{}
	r.prov.mu.Unlock()

	r.start()
	r.waitStatus(domain.DeliveryDelivered, ids...)
	r.requireExactlyOnce(ids)
}

func contractRetry(t *testing.T, b Backend) {
	r := newRig(t, b, withBehaviour(func(_ context.Context, id string, n int) (provider.Result, error) {
		if n <= 2 {
			return provider.Result{}, provider.Retryable(errBoom, "http_500")
		}
		return ok(id)
	}))
	in := r.start()
	ids := r.enqueue(in, 6)
	r.waitStatus(domain.DeliveryDelivered, ids...)
	for _, id := range ids {
		assert.Equal(t, 3, r.prov.count(id), "two retries then success")
		d, at := r.row(id)
		assert.Equal(t, 2, d.Attempts)
		assert.Len(t, at, 3)
	}
}

func contractPermanent(t *testing.T, b Backend) {
	r := newRig(t, b, withBehaviour(func(context.Context, string, int) (provider.Result, error) {
		return provider.Result{}, provider.Permanent(errBoom, "http_400")
	}))
	in := r.start()
	ids := r.enqueue(in, 5)
	r.waitStatus(domain.DeliveryDead, ids...)
	for _, id := range ids {
		assert.Equal(t, 1, r.prov.count(id), "a permanent failure is not retried")
	}
	// The transport forgets dead rows: nothing is sent later.
	time.Sleep(400 * time.Millisecond)
	assert.Equal(t, len(ids), r.prov.total())
}

func contractExhausted(t *testing.T, b Backend) {
	r := newRig(t, b,
		withConfig(func(c *queue.Config) { c.MaxAttempts = 3 }),
		withBehaviour(func(context.Context, string, int) (provider.Result, error) {
			return provider.Result{}, provider.Retryable(errBoom, "http_503")
		}))
	in := r.start()
	ids := r.enqueue(in, 4)
	r.waitStatus(domain.DeliveryDead, ids...)
	for _, id := range ids {
		d, _ := r.row(id)
		assert.Equal(t, 3, r.prov.count(id), "max_attempts sends, then dead")
		assert.Equal(t, 3, d.Attempts)
	}
}

// waitOnce is a limiter that asks the worker to wait longer than
// max_inline_wait for the first reservation of every key.
type waitOnce struct {
	mu   sync.Mutex
	seen map[string]bool
	wait time.Duration
}

func (l *waitOnce) Reserve(specs []provider.LimitSpec, _ time.Time) (time.Duration, func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var wait time.Duration
	for _, s := range specs {
		if !l.seen[s.Key] {
			l.seen[s.Key] = true
			wait = l.wait
		}
	}
	return wait, func() {}
}

func (*waitOnce) Block(string, time.Time) {}

func contractRateLimited(t *testing.T, b Backend) {
	lim := &waitOnce{seen: map[string]bool{}, wait: 700 * time.Millisecond}
	r := newRig(t, b, withLimiter(lim, []provider.LimitSpec{{Key: "bucket", Every: time.Second, Burst: 1}}))
	in := r.start()
	start := time.Now()
	id := r.enqueue(in, 1)[0]
	// The first claim defers by the limiter's wait (longer than max_inline_wait):
	// the row goes back to pending without counting an attempt.
	require.Eventually(t, func() bool {
		d, _ := r.row(id)
		return d.Status == domain.DeliveryPending && d.NextAttemptAt.After(start.Add(300*time.Millisecond))
	}, 10*time.Second, 5*time.Millisecond, "the row is rescheduled")
	d, at := r.row(id)
	assert.Equal(t, 0, d.Attempts)
	assert.Zero(t, r.prov.total(), "nothing was sent while the bucket was empty")
	for _, a := range at {
		assert.NotEqual(t, domain.AttemptRetry, a.Outcome, "a deferral is not a counted failure")
	}
	r.waitStatus(domain.DeliveryDelivered, id)
	assert.GreaterOrEqual(t, time.Since(start), 600*time.Millisecond, "it waited for the rescheduled time")
	assert.Equal(t, 1, r.prov.count(id))
}

func contractNotConnected(t *testing.T, b Backend) {
	var mu sync.Mutex
	connected := false
	r := newRig(t, b, withBehaviour(func(_ context.Context, id string, _ int) (provider.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		if !connected {
			return provider.Result{}, provider.NotConnected("offline")
		}
		return ok(id)
	}))
	in := r.start()
	ids := r.enqueue(in, 3)
	require.Eventually(t, func() bool { return r.prov.total() >= 3 }, 10*time.Second, 5*time.Millisecond)
	for _, id := range ids {
		require.Eventually(t, func() bool { d, _ := r.row(id); return d.Status == domain.DeliveryPending }, 10*time.Second, 5*time.Millisecond)
		d, _ := r.row(id)
		assert.Equal(t, 0, d.Attempts, "not connected is not a counted attempt")
	}
	mu.Lock()
	connected = true
	mu.Unlock()
	r.waitStatus(domain.DeliveryDelivered, ids...)
}

func contractTwoInstances(t *testing.T, b Backend) {
	r := newRig(t, b)
	a, c := r.start(), r.start()
	var all []string
	for i := range 10 {
		in := a
		if i%2 == 1 {
			in = c
		}
		all = append(all, r.enqueue(in, 10)...)
	}
	r.waitStatus(domain.DeliveryDelivered, all...)
	r.requireExactlyOnce(all)
}

func contractShutdownDrains(t *testing.T, b Backend) {
	started := make(chan string, 16)
	release := make(chan struct{})
	r := newRig(t, b, withBehaviour(func(_ context.Context, id string, _ int) (provider.Result, error) {
		started <- id
		<-release // deliberately ignores ctx: a send that is in flight when the shutdown begins
		return ok(id)
	}), withConfig(func(c *queue.Config) { c.Workers = 3 }))
	in := r.start()
	ids := r.enqueue(in, 3)
	for range 3 {
		select {
		case <-started:
		case <-time.After(10 * time.Second):
			t.Fatal("sends did not start")
		}
	}
	done := make(chan error, 1)
	go func() { done <- r.stop(in, 10*time.Second) }()
	select {
	case err := <-done:
		t.Fatalf("shutdown returned while sends were in flight: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("shutdown did not finish after the sends completed")
	}
	// Everything in flight was settled by the drain, not released.
	for _, id := range ids {
		d, _ := r.row(id)
		assert.Equal(t, domain.DeliveryDelivered, d.Status)
		assert.Equal(t, 1, r.prov.count(id))
	}
}

func contractReleaseRestart(t *testing.T, b Backend) {
	r := newRig(t, b, withBehaviour(func(ctx context.Context, _ string, _ int) (provider.Result, error) {
		<-ctx.Done()
		return provider.Result{}, ctx.Err()
	}), withConfig(func(c *queue.Config) { c.SendTimeout = 30 * time.Second }))
	first := r.start()
	ids := r.enqueue(first, 3)
	require.Eventually(t, func() bool { return r.prov.total() >= 3 }, 10*time.Second, 5*time.Millisecond)
	// The drain budget is shorter than the stuck sends: they are cancelled and
	// released (not counted).
	require.NoError(t, r.stop(first, 300*time.Millisecond))
	for _, id := range ids {
		d, _ := r.row(id)
		assert.Equal(t, domain.DeliveryPending, d.Status, "released")
		assert.Equal(t, 0, d.Attempts, "a release is not a counted attempt")
	}
	r.prov.mu.Lock()
	r.prov.by = nil
	r.prov.mu.Unlock()
	r.start()
	r.waitStatus(domain.DeliveryDelivered, ids...)
}

func contractRequeue(t *testing.T, b Backend) {
	var mu sync.Mutex
	fail := true
	r := newRig(t, b, withBehaviour(func(_ context.Context, id string, _ int) (provider.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		if fail {
			return provider.Result{}, provider.Permanent(errBoom, "http_400")
		}
		return ok(id)
	}))
	in := r.start()
	id := r.enqueue(in, 1)[0]
	r.waitStatus(domain.DeliveryDead, id)
	mu.Lock()
	fail = false
	mu.Unlock()
	require.NoError(t, in.ost.Outbox().Requeue(t.Context(), id))
	r.waitStatus(domain.DeliveryDelivered, id)
	assert.Equal(t, 2, r.prov.count(id))
}

func contractCrashedLease(t *testing.T, b Backend) {
	r := newRig(t, b)
	// A process announced the row, claimed it and crashed: it never settles.
	idle := r.idle()
	id := r.enqueue(idle, 1)[0]
	got, err := r.st.Outbox().Claim(t.Context(), store.ClaimParams{Owner: "crashed-owner", Now: time.Now().UTC(), Lease: 700 * time.Millisecond, Limit: 10})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, id, got[0].ID)

	r.start()
	// Not before the lease expires, then reclaimed (the redis backend dropped the
	// id when the fenced claim failed; the reconciler announces it again).
	time.Sleep(200 * time.Millisecond)
	assert.Zero(t, r.prov.count(id), "the lease of the crashed owner still holds")
	r.waitStatus(domain.DeliveryDelivered, id)
	d, _ := r.row(id)
	assert.Equal(t, 1, d.Attempts, "reclaiming an expired lease counts the possible send")
	assert.Equal(t, 1, r.prov.count(id))
}

func contractNoLeaks(t *testing.T, b Backend) {
	func() {
		r := newRig(t, b)
		a, c := r.start(), r.start()
		ids := r.enqueue(a, 20)
		r.waitStatus(domain.DeliveryDelivered, ids...)
		require.NoError(t, r.stop(a, 10*time.Second))
		require.NoError(t, r.stop(c, 10*time.Second))
	}()
	requireNoLeaks(t)
}
