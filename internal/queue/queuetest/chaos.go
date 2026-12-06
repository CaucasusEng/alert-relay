package queuetest

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
)

// RunChaos is the failure-mode contract of the Redis backend: a flushed Redis,
// an unreachable Redis and a Redis that comes back (empty) lose nothing and
// never cause a double send. The backend must support Flush, Down and Up.
func RunChaos(t *testing.T, b Backend) {
	t.Helper()
	cases := []struct {
		name string
		fn   func(t *testing.T, b Backend)
	}{
		{"FlushedRedisLosesNothing", chaosFlushBeforeStart},
		{"FlushWhileWorkingLosesNothing", chaosFlushMidRun},
		{"RedisDownFallsBackToTheDatabaseAndRecovers", chaosDownUp},
		{"RedisDownBeforeStartThenUp", chaosDownAtStart},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { tc.fn(t, b) })
	}
}

func slowSend(d time.Duration) behaviour {
	return func(ctx context.Context, id string, _ int) (provider.Result, error) {
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return provider.Result{}, ctx.Err()
		}
		return ok(id)
	}
}

func chaosFlushBeforeStart(t *testing.T, b Backend) {
	r := newRig(t, b)
	require.NotNil(t, r.tr.Flush)
	idle := r.idle()
	ids := r.enqueue(idle, 40) // announced to the transport...
	r.tr.Flush()               // ...which then loses everything
	r.start()
	r.waitStatus(domain.DeliveryDelivered, ids...)
	r.requireExactlyOnce(ids)
}

func chaosFlushMidRun(t *testing.T, b Backend) {
	r := newRig(t, b, withBehaviour(slowSend(15*time.Millisecond)))
	in := r.start()
	ids := r.enqueue(in, 80)
	time.Sleep(100 * time.Millisecond)
	r.tr.Flush()
	ids = append(ids, r.enqueue(in, 20)...)
	time.Sleep(50 * time.Millisecond)
	r.tr.Flush()
	r.waitStatus(domain.DeliveryDelivered, ids...)
	r.requireExactlyOnce(ids)
}

func chaosDownUp(t *testing.T, b Backend) {
	r := newRig(t, b)
	require.NotNil(t, r.tr.Down)
	in := r.start()
	first := r.enqueue(in, 20)
	r.waitStatus(domain.DeliveryDelivered, first...)
	require.True(t, in.q.BackendStatus().Up)

	r.tr.Down()
	// Rows keep being accepted (the post-commit push fails, the row is safe) and
	// are delivered by database polling.
	second := r.enqueue(in, 20)
	r.waitStatus(domain.DeliveryDelivered, second...)
	require.Eventually(t, func() bool {
		st := in.q.BackendStatus()
		return !st.Up && st.Detail != ""
	}, 15*time.Second, 20*time.Millisecond, "the outage is reported")
	assert.NotContains(t, in.q.BackendStatus().Detail, "\n")

	r.tr.Up()
	require.Eventually(t, func() bool { return in.q.BackendStatus().Up }, 30*time.Second, 50*time.Millisecond, "recovery is detected")
	third := r.enqueue(in, 20)
	r.waitStatus(domain.DeliveryDelivered, third...)

	all := append(append(first, second...), third...)
	r.requireExactlyOnce(all)
}

func chaosDownAtStart(t *testing.T, b Backend) {
	r := newRig(t, b)
	require.NotNil(t, r.tr.Down)
	r.tr.Down()
	in := r.start() // an unreachable Redis is not a start-up error
	ids := r.enqueue(in, 15)
	r.waitStatus(domain.DeliveryDelivered, ids...)
	assert.False(t, in.q.BackendStatus().Up)
	r.tr.Up()
	require.Eventually(t, func() bool { return in.q.BackendStatus().Up }, 30*time.Second, 50*time.Millisecond)
	more := r.enqueue(in, 15)
	r.waitStatus(domain.DeliveryDelivered, more...)
	r.requireExactlyOnce(append(ids, more...))
}
