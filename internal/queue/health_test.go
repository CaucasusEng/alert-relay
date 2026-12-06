package queue

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

func TestHealthy_Lifecycle(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), nil, nil)
		assert.False(t, h.q.Healthy(), "before Start")

		require.NoError(t, h.q.Start(context.Background()))
		synctest.Wait()
		assert.True(t, h.q.Healthy())

		time.Sleep(time.Minute) // the ticker keeps the heartbeat fresh
		assert.True(t, h.q.Healthy())

		h.stop(t)
		assert.False(t, h.q.Healthy(), "after Shutdown")
	})
}

func TestHealthy_FailingClaimsMakeItUnhealthyAndRecover(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), nil, nil) // heartbeat timeout 15s
		require.NoError(t, h.q.Start(context.Background()))
		synctest.Wait()
		require.True(t, h.q.Healthy())

		h.ob.setClaimErr(errors.New("database is locked"))
		time.Sleep(10 * time.Second)
		assert.True(t, h.q.Healthy(), "a short outage is tolerated")
		time.Sleep(10 * time.Second)
		assert.False(t, h.q.Healthy(), "heartbeat is stale")

		h.ob.setClaimErr(nil)
		time.Sleep(time.Second)
		assert.True(t, h.q.Healthy())
		h.stop(t)
	})
}

func TestDepth_FromStatsAndAdjustments(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), []step{blockUntilCancelled()}, nil)
		assert.Zero(t, h.q.Depth())

		for _, id := range []string{"a", "b", "c"} {
			h.ob.add(domain.Delivery{ID: id, Provider: "fake", Status: domain.DeliveryPending, NextAttemptAt: time.Now().Add(time.Hour), ExpiresAt: time.Now().Add(2 * time.Hour)})
		}
		require.NoError(t, h.q.Start(context.Background()))
		synctest.Wait()
		assert.EqualValues(t, 3, h.q.Depth(), "pending rows")
		assert.EqualValues(t, [3]int64{3, 0, 0}, h.met.queueDepth())

		h.q.AddDepth(2)
		assert.EqualValues(t, 5, h.q.Depth(), "ingest adds after an enqueue")
		h.q.AddDepth(-100)
		assert.Zero(t, h.q.Depth(), "never negative")

		time.Sleep(6 * time.Second) // StatsInterval 5s: refreshed from the store
		assert.EqualValues(t, 3, h.q.Depth())
		h.stop(t)
	})
}

func TestDepth_DropsWhenRowsLeaveTheQueue(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cfg := testConfig()
		cfg.StatsInterval = time.Hour
		h := newHarness(t, cfg, []step{okStep("m")}, nil)
		h.q.AddDepth(2) // as the ingest path would after enqueueing two rows
		h.ob.add(delivery("a"))
		h.ob.add(delivery("b"))
		require.NoError(t, h.q.Start(context.Background()))
		synctest.Wait()
		// The first poll's Stats ran before anything was delivered and set 2; both
		// rows were then delivered and decremented the cache.
		assert.Zero(t, h.q.Depth())
		h.stop(t)
	})
}

func TestDepth_StatsRefreshEveryPollNearMaxDepth(t *testing.T) {
	t.Parallel()

	run := func(t *testing.T, rows int) (extra int) {
		var calls int
		synctest.Test(t, func(t *testing.T) {
			cfg := testConfig()
			cfg.StatsInterval = time.Hour
			cfg.MaxDepth = 100
			h := newHarness(t, cfg, nil, nil)
			for i := range rows {
				h.ob.add(domain.Delivery{ID: string(rune('a'+i%26)) + string(rune('A'+i/26)), Provider: "fake", Status: domain.DeliveryPending,
					NextAttemptAt: time.Now().Add(time.Hour), ExpiresAt: time.Now().Add(2 * time.Hour)})
			}
			require.NoError(t, h.q.Start(context.Background()))
			synctest.Wait()
			h.ob.mu.Lock()
			base := h.ob.statsCalls
			h.ob.mu.Unlock()
			time.Sleep(3 * time.Second)
			h.ob.mu.Lock()
			calls = h.ob.statsCalls - base
			h.ob.mu.Unlock()
			h.stop(t)
		})
		return calls
	}

	t.Run("far from the limit the interval applies", func(t *testing.T) {
		t.Parallel()
		assert.Zero(t, run(t, 3))
	})
	t.Run("within 5 percent of the limit every poll refreshes", func(t *testing.T) {
		t.Parallel()
		assert.GreaterOrEqual(t, run(t, 96), 5)
	})
}
