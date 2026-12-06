package queue

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
)

// TestEngine_NotConnectedDeferralsDoNotConsumeAttempts keeps a delivery
// deferred for many rounds and then delivers it: attempts stays 0 throughout,
// the delay doubles from 2s and is capped at 60s.
func TestEngine_NotConnectedDeferralsDoNotConsumeAttempts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const offline = 9
		script := make([]step, 0, offline+1)
		for range offline {
			script = append(script, failStep(provider.NotConnected("offline")))
		}
		script = append(script, okStep("m"))

		h := newHarness(t, testConfig(), script, nil)
		h.ob.add(delivery("d1"))
		require.NoError(t, h.q.Start(context.Background()))
		time.Sleep(15 * time.Minute)
		synctest.Wait()

		got := h.ob.row("d1")
		assert.Equal(t, domain.DeliveryDelivered, got.Status)
		assert.Zero(t, got.Attempts, "deferrals never consume attempts")

		calls := h.prov.callsCopy()
		require.Len(t, calls, offline+1)
		wantGaps := []time.Duration{2, 4, 8, 16, 32, 60, 60, 60, 60}
		for i, w := range wantGaps {
			gap := calls[i+1].at.Sub(calls[i].at)
			want := w * time.Second
			assert.GreaterOrEqual(t, gap, want, "gap %d", i)
			assert.LessOrEqual(t, gap, want+testConfig().PollInterval, "gap %d", i)
		}

		deferred := 0
		for _, a := range h.ob.attemptLog("d1") {
			if a.Outcome == domain.AttemptDeferred {
				deferred++
				assert.Equal(t, "not_connected", a.ErrorKind)
			}
		}
		assert.Equal(t, offline, deferred)
		h.stop(t)
	})
}

func TestEngine_NotConnectedJitterStaysBelowTheCap(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, testConfig(), []step{failStep(provider.NotConnected("offline"))}, func(_ *harness, d *Deps) {
			d.Rand = func() float64 { return 0 }
		})
		d := delivery("d1")
		h.ob.add(d)
		start := time.Now()
		h.runOnce(t)
		assert.Equal(t, 1500*time.Millisecond, h.ob.row("d1").NextAttemptAt.Sub(start), "0.75 * 2s")
	})
}

func TestEngine_RateLimitedDeferralsDoNotConsumeAttempts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rl := failStep(provider.RateLimitedErr(5*time.Second, errBoom, "telegram_429"))
		h := newHarness(t, testConfig(), []step{rl, rl, rl, okStep("m")}, nil)
		h.ob.add(delivery("d1"))
		require.NoError(t, h.q.Start(context.Background()))
		time.Sleep(time.Minute)
		synctest.Wait()

		got := h.ob.row("d1")
		assert.Equal(t, domain.DeliveryDelivered, got.Status)
		assert.Zero(t, got.Attempts)
		assert.Equal(t, 4, h.prov.callCount())
		h.stop(t)
	})
}

// TestEngine_DeferredRowExpires: a row that is only ever deferred is
// dead-lettered as expired once queue.max_age passes, and a deferral settled
// after the expiry is turned into the expiry right away.
func TestEngine_DeferredRowExpires(t *testing.T) {
	t.Parallel()

	t.Run("expires on a later claim", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			h := newHarness(t, testConfig(), []step{failStep(provider.NotConnected("offline"))}, nil)
			d := delivery("d1")
			d.ExpiresAt = d.CreatedAt.Add(5 * time.Minute)
			h.ob.add(d)
			require.NoError(t, h.q.Start(context.Background()))
			time.Sleep(10 * time.Minute)
			synctest.Wait()

			got := h.ob.row("d1")
			assert.Equal(t, domain.DeliveryDead, got.Status)
			assert.Equal(t, "expired", got.DeadReason)
			assert.Zero(t, got.Attempts)
			log := h.ob.attemptLog("d1")
			assert.Equal(t, domain.AttemptExpired, log[len(log)-1].Outcome)
			h.stop(t)
		})
	})

	t.Run("deferral settled after the expiry becomes the expiry", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			slow := func(ctx context.Context, _ provider.Destination, _ provider.Message) (provider.Result, error) {
				time.Sleep(3 * time.Second)
				return provider.Result{}, provider.NotConnected("offline")
			}
			h := newHarness(t, testConfig(), []step{slow}, nil)
			d := delivery("d1")
			d.ExpiresAt = d.CreatedAt.Add(time.Second)
			h.ob.add(d)
			h.runOnce(t)

			got := h.ob.row("d1")
			assert.Equal(t, domain.DeliveryDead, got.Status)
			assert.Equal(t, "expired", got.DeadReason)
			assert.Zero(t, got.Attempts)
		})
	})
}
