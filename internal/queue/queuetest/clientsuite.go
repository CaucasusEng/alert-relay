package queuetest

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/queue/redisq"
)

// RunClientSuite is the contract of redisq.Client. The in-process Memory client
// and the go-redis client against a real Redis must both pass it, so the fast
// tests and the integration tests exercise the same semantics.
func RunClientSuite(t *testing.T, newClient func(t *testing.T) redisq.Client) {
	t.Helper()
	cases := []struct {
		name string
		fn   func(t *testing.T, c redisq.Client)
	}{
		{"PingWorks", clientPing},
		{"TakeReturnsDueMembersLowestScoreFirst", clientTakeOrder},
		{"TakeHonoursTheLimit", clientTakeLimit},
		{"TakeHidesMembersUntilTheVisibilityScore", clientTakeVisibility},
		{"TakeOnAnEmptySetReturnsNothing", clientTakeEmpty},
		{"SetInsertsAndOverwrites", clientSet},
		{"LowerInsertsAndNeverRaises", clientLower},
		{"RemoveDeletesAndIgnoresUnknownIDs", clientRemove},
		{"EmptyBatchesAreNoOps", clientEmptyBatches},
		{"ConcurrentTakersNeverShareAnID", clientConcurrentTake},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newClient(t)
			t.Cleanup(func() { _ = c.Close() })
			tc.fn(t, c)
		})
	}
}

func ctxOf(t *testing.T) context.Context { return t.Context() }

// takeAll drains every id due at now with visibility until visibleAt.
func takeAll(t *testing.T, c redisq.Client, now, visibleAt int64) []string {
	t.Helper()
	var out []string
	for {
		ids, err := c.Take(ctxOf(t), now, visibleAt, 1000)
		require.NoError(t, err)
		if len(ids) == 0 {
			return out
		}
		out = append(out, ids...)
	}
}

func clientPing(t *testing.T, c redisq.Client) { require.NoError(t, c.Ping(ctxOf(t))) }

func clientTakeOrder(t *testing.T, c redisq.Client) {
	require.NoError(t, c.Set(ctxOf(t), []redisq.Member{{ID: "c", Score: 300}, {ID: "a", Score: 100}, {ID: "b", Score: 200}, {ID: "late", Score: 10_000}}))
	ids, err := c.Take(ctxOf(t), 500, 900_000, 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b", "c"}, ids, "only members with score <= now, lowest score first")
}

func clientTakeLimit(t *testing.T, c redisq.Client) {
	var ms []redisq.Member
	for i := range 10 {
		ms = append(ms, redisq.Member{ID: fmt.Sprintf("m%02d", i), Score: int64(i)})
	}
	require.NoError(t, c.Set(ctxOf(t), ms))
	ids, err := c.Take(ctxOf(t), 100, 900_000, 4)
	require.NoError(t, err)
	assert.Equal(t, []string{"m00", "m01", "m02", "m03"}, ids)
	rest := takeAll(t, c, 100, 900_000)
	assert.Len(t, rest, 6)
}

func clientTakeVisibility(t *testing.T, c redisq.Client) {
	require.NoError(t, c.Set(ctxOf(t), []redisq.Member{{ID: "x", Score: 100}}))
	first, err := c.Take(ctxOf(t), 200, 1_000, 5)
	require.NoError(t, err)
	assert.Equal(t, []string{"x"}, first)
	again, err := c.Take(ctxOf(t), 999, 2_000, 5)
	require.NoError(t, err)
	assert.Empty(t, again, "a taken id is invisible until its visibility score")
	later, err := c.Take(ctxOf(t), 1_000, 2_000, 5)
	require.NoError(t, err)
	assert.Equal(t, []string{"x"}, later, "it reappears when the visibility timeout is over")
}

func clientTakeEmpty(t *testing.T, c redisq.Client) {
	ids, err := c.Take(ctxOf(t), 1_000, 2_000, 10)
	require.NoError(t, err)
	assert.Empty(t, ids)
}

func clientSet(t *testing.T, c redisq.Client) {
	require.NoError(t, c.Set(ctxOf(t), []redisq.Member{{ID: "a", Score: 100}, {ID: "b", Score: 5_000}}))
	require.NoError(t, c.Set(ctxOf(t), []redisq.Member{{ID: "b", Score: 50}, {ID: "a", Score: 9_000}}), "Set overwrites in both directions")
	ids, err := c.Take(ctxOf(t), 1_000, 900_000, 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"b"}, ids)
}

func clientLower(t *testing.T, c redisq.Client) {
	require.NoError(t, c.Set(ctxOf(t), []redisq.Member{{ID: "a", Score: 5_000}, {ID: "b", Score: 100}}))
	require.NoError(t, c.Lower(ctxOf(t), []redisq.Member{
		{ID: "a", Score: 50},    // lowers
		{ID: "b", Score: 9_000}, // would raise: ignored
		{ID: "n", Score: 70},    // inserts
	}))
	ids, err := c.Take(ctxOf(t), 1_000, 900_000, 10)
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "n", "b"}, ids, "a=50, n=70, b stays 100")
}

func clientRemove(t *testing.T, c redisq.Client) {
	require.NoError(t, c.Set(ctxOf(t), []redisq.Member{{ID: "a", Score: 1}, {ID: "b", Score: 2}}))
	require.NoError(t, c.Remove(ctxOf(t), "a", "ghost"))
	ids := takeAll(t, c, 100, 900_000)
	assert.Equal(t, []string{"b"}, ids)
}

func clientEmptyBatches(t *testing.T, c redisq.Client) {
	require.NoError(t, c.Set(ctxOf(t), nil))
	require.NoError(t, c.Lower(ctxOf(t), nil))
	require.NoError(t, c.Remove(ctxOf(t)))
}

func clientConcurrentTake(t *testing.T, c redisq.Client) {
	const total = 200
	ms := make([]redisq.Member, total)
	for i := range ms {
		ms[i] = redisq.Member{ID: fmt.Sprintf("id-%03d", i), Score: int64(i)}
	}
	require.NoError(t, c.Set(ctxOf(t), ms))
	var (
		mu   sync.Mutex
		seen = map[string]int{}
		wg   sync.WaitGroup
	)
	for range 8 {
		wg.Go(func() {
			for {
				ids, err := c.Take(ctxOf(t), 1_000_000, 9_000_000, 7)
				if !assert.NoError(t, err) || len(ids) == 0 {
					return
				}
				mu.Lock()
				for _, id := range ids {
					seen[id]++
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	assert.Len(t, seen, total)
	for id, n := range seen {
		assert.Equal(t, 1, n, "%s taken %d times", id, n)
	}
}
