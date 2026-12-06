package queue

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
)

// shutdownAsync runs Shutdown in a goroutine and returns a func that waits for
// its result.
func shutdownAsync(h *harness, budget time.Duration) func() error {
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	var (
		wg  sync.WaitGroup
		err error
	)
	wg.Go(func() {
		defer cancel()
		err = h.q.Shutdown(ctx)
	})
	return func() error { wg.Wait(); return err }
}

func TestShutdown_InFlightSendFinishesWithinBudget(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		s := func(context.Context, provider.Destination, provider.Message) (provider.Result, error) {
			<-gate
			return provider.Result{ProviderMessageID: "late"}, nil
		}
		h := newHarness(t, testConfig(), []step{s}, nil)
		h.ob.add(delivery("d1"))
		require.NoError(t, h.q.Start(context.Background()))
		synctest.Wait()
		require.Equal(t, 1, h.prov.callCount())

		wait := shutdownAsync(h, 30*time.Second)
		synctest.Wait()
		assert.False(t, h.q.Healthy(), "unhealthy while draining")

		time.Sleep(5 * time.Second) // still inside the budget
		close(gate)
		require.NoError(t, wait())

		got := h.ob.row("d1")
		assert.Equal(t, domain.DeliveryDelivered, got.Status)
		assert.Equal(t, "late", got.ProviderMessageID)
		h.ob.mu.Lock()
		defer h.ob.mu.Unlock()
		for _, st := range h.ob.settles {
			assert.NotEqual(t, 4, int(st.Kind), "no release for a send that finished")
		}
	})
}

func TestShutdown_DeadlineCancelsSendAndReleasesRow(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), []step{blockUntilCancelled()}, nil)
		h.ob.add(delivery("d1"))
		require.NoError(t, h.q.Start(context.Background()))
		synctest.Wait()
		require.Equal(t, 1, h.prov.callCount())

		start := time.Now()
		require.NoError(t, shutdownAsync(h, 5*time.Second)())
		assert.Equal(t, 5*time.Second, time.Since(start), "waited for the whole budget first")

		got := h.ob.row("d1")
		assert.Equal(t, domain.DeliveryPending, got.Status, "released back to pending")
		assert.Zero(t, got.Attempts, "release is not counted")
		assert.Empty(t, got.LastError)
		assert.Empty(t, h.ob.attemptLog("d1"), "release is not recorded")
		assert.Empty(t, got.LeaseOwner)
	})
}

func TestShutdown_QueuedRowsAreReleasedNotSent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cfg := testConfig()
		cfg.Workers = 1
		gate := make(chan struct{})
		first := func(context.Context, provider.Destination, provider.Message) (provider.Result, error) {
			<-gate
			return provider.Result{ProviderMessageID: "m"}, nil
		}
		h := newHarness(t, cfg, []step{first, okStep("m")}, nil)
		for _, id := range []string{"d1", "d2", "d3"} {
			d := delivery(id)
			d.NextAttemptAt = d.NextAttemptAt.Add(time.Duration(len(id)) * 0) // same instant, ordered by id
			h.ob.add(d)
		}
		require.NoError(t, h.q.Start(context.Background()))
		synctest.Wait()
		require.Equal(t, 1, h.prov.callCount(), "worker busy with d1")

		wait := shutdownAsync(h, 30*time.Second)
		synctest.Wait()
		close(gate)
		require.NoError(t, wait())

		assert.Equal(t, 1, h.prov.callCount(), "no row was started after shutdown began")
		assert.Equal(t, domain.DeliveryDelivered, h.ob.row("d1").Status)
		for _, id := range []string{"d2", "d3"} {
			got := h.ob.row(id)
			assert.Equal(t, domain.DeliveryPending, got.Status, id)
			assert.Zero(t, got.Attempts, id)
			assert.Empty(t, got.LeaseOwner, id)
		}
	})
}

func TestShutdown_ReleaseSurvivesCancelledContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), []step{blockUntilCancelled()}, nil)
		h.ob.settleErr = nil
		h.ob.add(delivery("d1"))
		require.NoError(t, h.q.Start(context.Background()))
		synctest.Wait()
		// An already expired budget: cancellation is immediate.
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		require.NoError(t, h.q.Shutdown(ctx))
		assert.Equal(t, domain.DeliveryPending, h.ob.row("d1").Status)
	})
}

func TestShutdown_Idempotent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), nil, nil)
		require.NoError(t, h.q.Shutdown(context.Background()), "before Start")
		require.NoError(t, h.q.Start(context.Background()))
		synctest.Wait()
		h.stop(t)
		h.stop(t)
	})
}

func TestShutdown_RootContextCancelStopsClaimingButNotWorkers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		s := func(context.Context, provider.Destination, provider.Message) (provider.Result, error) {
			<-gate
			return provider.Result{ProviderMessageID: "m"}, nil
		}
		h := newHarness(t, testConfig(), []step{s}, nil)
		h.ob.add(delivery("d1"))
		root, cancel := context.WithCancel(context.Background())
		require.NoError(t, h.q.Start(root))
		synctest.Wait()

		cancel() // SIGTERM: the claimer stops, the in-flight send must not be aborted
		synctest.Wait()
		assert.Equal(t, domain.DeliveryLeased, h.ob.row("d1").Status)

		h.ob.add(delivery("d2"))
		h.q.Wake()
		synctest.Wait()
		assert.Equal(t, domain.DeliveryPending, h.ob.row("d2").Status, "no claim after the root context ended")

		close(gate)
		h.stop(t)
		assert.Equal(t, domain.DeliveryDelivered, h.ob.row("d1").Status)
	})
}
