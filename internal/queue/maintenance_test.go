package queue

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/store"
)

func TestRetention_RunLoopsWhileBatchesAreFull(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cfg := testConfig() // BatchSize 100, pause 50ms
		h := newHarness(t, cfg, nil, nil)
		h.st.maint.setResults([]store.PurgeResult{
			{Deliveries: 100, Requests: 40},
			{Deliveries: 100, AdminSessions: 2},
			{Deliveries: 7, Payloads: 3, RepeatState: 5, EndpointSecrets: 1},
		})
		start := time.Now()
		h.q.RunMaintenance(context.Background())

		calls, times := h.st.maint.snapshot()
		require.Len(t, calls, 3, "stops at the first batch with no full counter")
		for _, c := range calls {
			assert.Equal(t, 100, c.BatchSize)
			assert.Equal(t, start, c.Now)
			assert.Equal(t, start.Add(-24*time.Hour), c.DeliveriesBefore)
			assert.Equal(t, start.Add(-24*time.Hour), c.RequestsBefore)
			assert.Equal(t, start.Add(-6*time.Hour), c.PayloadsBefore)
			assert.Equal(t, start.Add(-2*time.Minute), c.DedupeBefore)
		}
		assert.Equal(t, 50*time.Millisecond, times[1].Sub(times[0]))
		assert.Equal(t, 50*time.Millisecond, times[2].Sub(times[1]))

		assert.Equal(t, 2, h.met.count("retention:deliveries:100"))
		assert.Equal(t, 1, h.met.count("retention:deliveries:7"))
		assert.Equal(t, 1, h.met.count("retention:requests:40"))
		assert.Equal(t, 1, h.met.count("retention:payloads:3"))
		assert.Equal(t, 1, h.met.count("retention:admin_sessions:2"))
		assert.Equal(t, 1, h.met.count("retention:repeat_state:5"))
		assert.Equal(t, 1, h.met.count("retention:endpoint_secrets:1"))
	})
}

func TestRetention_AnyFullCounterContinues(t *testing.T) {
	t.Parallel()
	for name, full := range map[string]store.PurgeResult{
		"deliveries": {Deliveries: 100}, "requests": {Requests: 100}, "payloads": {Payloads: 100},
		"dedupe": {DedupeKeys: 100}, "sessions": {AdminSessions: 100}, "repeat": {RepeatState: 100},
		"secrets": {EndpointSecrets: 100},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, testConfig(), nil, nil)
				h.st.maint.setResults([]store.PurgeResult{full, {}})
				h.q.RunMaintenance(context.Background())
				assert.Equal(t, 2, h.st.maint.callCount())
			})
		})
	}
}

func TestRetention_EmptyRunIsOneCall(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), nil, nil)
		h.q.RunMaintenance(context.Background())
		assert.Equal(t, 1, h.st.maint.callCount())
		assert.Empty(t, h.met.events)
	})
}

func TestRetention_ErrorEndsTheRunAndKeepsRunning(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), nil, nil)
		h.st.maint.err = errors.New("database is locked")
		h.q.RunMaintenance(context.Background())
		assert.Equal(t, 1, h.st.maint.callCount())
	})
}

func TestRetention_BatchLimitBoundsARun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), nil, nil)
		h.st.maint.setResults([]store.PurgeResult{{Deliveries: 100}}) // always full
		h.q.RunMaintenance(context.Background())
		assert.Equal(t, maxPurgeBatches, h.st.maint.callCount())
	})
}

func TestRetention_CancelledContextStopsBetweenBatches(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), nil, nil)
		h.st.maint.setResults([]store.PurgeResult{{Deliveries: 100}})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); h.q.RunMaintenance(ctx) }()
		time.Sleep(120 * time.Millisecond)
		cancel()
		<-done
		assert.Less(t, h.st.maint.callCount(), 10)
	})
}

func TestRetention_JobRunsOnTheCleanupInterval(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), nil, nil) // CleanupInterval 1m
		require.NoError(t, h.q.Start(context.Background()))
		synctest.Wait()
		assert.Zero(t, h.st.maint.callCount(), "no run at start")

		time.Sleep(time.Minute)
		synctest.Wait()
		assert.Equal(t, 1, h.st.maint.callCount())
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		assert.Equal(t, 3, h.st.maint.callCount())
		h.stop(t)

		time.Sleep(5 * time.Minute)
		assert.Equal(t, 3, h.st.maint.callCount(), "stopped with the engine")
	})
}

func TestRetention_DefaultsAreFilled(t *testing.T) {
	t.Parallel()
	c := Config{}.withDefaults()
	d := DefaultConfig()
	assert.Equal(t, d.Retention.BatchSize, c.Retention.BatchSize)
	assert.Equal(t, 336*time.Hour, c.Retention.Deliveries)
	assert.Equal(t, 72*time.Hour, c.Retention.Payloads)
	assert.Equal(t, 15*time.Minute, c.Retention.CleanupInterval)
	assert.Equal(t, 4, c.Workers)
}
