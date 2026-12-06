package ratelimit_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"

	"github.com/NoobforAl/alert-relay/internal/ratelimit"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Unix(1_700_000_000, 0)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func TestKeyed_AllowBurstAndRefill(t *testing.T) {
	t.Parallel()
	c := newClock()
	k := ratelimit.NewKeyed(ratelimit.Config{Limit: 1, Burst: 3, Now: c.Now})
	for i := range 3 {
		require.True(t, k.Allow("a"), "burst token %d", i)
	}
	assert.False(t, k.Allow("a"), "burst exhausted")
	assert.True(t, k.Allow("b"), "keys are independent")
	c.Advance(1 * time.Second)
	assert.True(t, k.Allow("a"), "one token refilled")
	assert.False(t, k.Allow("a"))
}

func TestKeyed_TakeReportsRetryAfter(t *testing.T) {
	t.Parallel()
	c := newClock()
	k := ratelimit.NewKeyed(ratelimit.Config{Limit: 1, Burst: 1, Now: c.Now})
	ok, _ := k.Take("a", 1, 1)
	require.True(t, ok)
	ok, wait := k.Take("a", 1, 1)
	assert.False(t, ok)
	assert.Equal(t, time.Second, wait)
	c.Advance(400 * time.Millisecond)
	ok, wait = k.Take("a", 1, 1)
	assert.False(t, ok)
	assert.Equal(t, 600*time.Millisecond, wait)
	c.Advance(600 * time.Millisecond)
	ok, _ = k.Take("a", 1, 1)
	assert.True(t, ok, "a refused Take must not consume a token")
}

func TestKeyed_TakeChangesParameters(t *testing.T) {
	t.Parallel()
	c := newClock()
	k := ratelimit.NewKeyed(ratelimit.Config{Limit: 1, Burst: 1, Now: c.Now})
	ok, _ := k.Take("a", 1, 1)
	require.True(t, ok)
	ok, _ = k.Take("a", 1, 1)
	require.False(t, ok)
	// Raising the burst (an endpoint override edited in the UI) takes effect.
	c.Advance(time.Second)
	ok, _ = k.Take("a", 1, 5)
	require.True(t, ok)
	c.Advance(10 * time.Second)
	for i := range 5 {
		ok, _ = k.Take("a", 1, 5)
		require.True(t, ok, "token %d under the new burst", i)
	}
	ok, _ = k.Take("a", 1, 5)
	assert.False(t, ok)
}

func TestKeyed_Peek(t *testing.T) {
	t.Parallel()
	c := newClock()
	k := ratelimit.NewKeyed(ratelimit.Config{Limit: 1, Burst: 1, Now: c.Now})
	assert.True(t, k.Peek("a"))
	assert.Equal(t, 0, k.Len(), "Peek of an unknown key creates no state")
	require.True(t, k.Allow("a"))
	assert.False(t, k.Peek("a"))
	assert.False(t, k.Peek("a"), "Peek consumes nothing")
	c.Advance(time.Second)
	assert.True(t, k.Peek("a"))
}

func TestKeyed_BlockAndReserve(t *testing.T) {
	t.Parallel()
	c := newClock()
	k := ratelimit.NewKeyed(ratelimit.Config{Limit: 100, Burst: 100, Now: c.Now})

	wait, _ := k.Reserve("bot", 100, 100)
	assert.Zero(t, wait)

	k.Block("bot", c.Now().Add(30*time.Second))
	wait, cancel := k.Reserve("bot", 100, 100)
	assert.Equal(t, 30*time.Second, wait, "Reserve honours the provider retry_after")
	cancel()

	ok, retry := k.Take("bot", 100, 100)
	assert.False(t, ok)
	assert.Equal(t, 30*time.Second, retry)

	// A shorter block never shortens an existing one.
	k.Block("bot", c.Now().Add(time.Second))
	_, retry = k.Take("bot", 100, 100)
	assert.Equal(t, 30*time.Second, retry)

	c.Advance(31 * time.Second)
	ok, _ = k.Take("bot", 100, 100)
	assert.True(t, ok)
}

func TestKeyed_ReserveCancelGivesTokenBack(t *testing.T) {
	t.Parallel()
	c := newClock()
	k := ratelimit.NewKeyed(ratelimit.Config{Limit: rate.Every(time.Hour), Burst: 1, Now: c.Now})
	wait, cancel := k.Reserve("k", rate.Every(time.Hour), 1)
	require.Zero(t, wait)
	wait2, cancel2 := k.Reserve("k", rate.Every(time.Hour), 1)
	require.Positive(t, wait2, "second reservation must wait")
	cancel2()
	cancel()
	wait3, _ := k.Reserve("k", rate.Every(time.Hour), 1)
	assert.Zero(t, wait3, "tokens returned by cancel are usable again")
}

func TestKeyed_EvictIdle(t *testing.T) {
	t.Parallel()
	c := newClock()
	k := ratelimit.NewKeyed(ratelimit.Config{Limit: 1, Burst: 1, IdleTTL: time.Hour, Now: c.Now})
	k.Allow("old")
	c.Advance(30 * time.Minute)
	k.Allow("fresh")
	c.Advance(31 * time.Minute)
	assert.Equal(t, 1, k.Evict(), "only the idle key goes")
	assert.Equal(t, 1, k.Len())
	c.Advance(2 * time.Hour)
	assert.Equal(t, 1, k.Evict())
	assert.Equal(t, 0, k.Len())
}

func TestKeyed_BlockedKeysSurviveEviction(t *testing.T) {
	t.Parallel()
	c := newClock()
	k := ratelimit.NewKeyed(ratelimit.Config{Limit: 1, Burst: 1, IdleTTL: time.Minute, Now: c.Now})
	k.Block("k", c.Now().Add(3*time.Hour))
	c.Advance(2 * time.Hour)
	assert.Zero(t, k.Evict())
	assert.Equal(t, 1, k.Len())
}

func TestKeyed_MaxKeysBoundsMemory(t *testing.T) {
	t.Parallel()
	c := newClock()
	k := ratelimit.NewKeyed(ratelimit.Config{Limit: 1, Burst: 1, MaxKeys: 10, Now: c.Now})
	for i := range 1000 {
		k.Allow(fmt.Sprintf("ip-%d", i))
		c.Advance(time.Millisecond)
	}
	assert.LessOrEqual(t, k.Len(), 10)
}

func TestKeyed_JanitorEvicts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k := ratelimit.NewKeyed(ratelimit.Config{Limit: 1, Burst: 1, IdleTTL: time.Hour})
		k.Allow("a")
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { k.Janitor(ctx, 5*time.Minute); close(done) }()

		time.Sleep(30 * time.Minute)
		synctest.Wait()
		assert.Equal(t, 1, k.Len(), "not idle long enough")
		time.Sleep(40 * time.Minute)
		synctest.Wait()
		assert.Equal(t, 0, k.Len(), "janitor evicted the idle key")

		cancel()
		<-done
	})
}

func TestKeyed_ConcurrentUse(t *testing.T) {
	t.Parallel()
	k := ratelimit.NewKeyed(ratelimit.Config{Limit: 1000, Burst: 1000})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for i := range 500 {
				key := fmt.Sprintf("k%d", i%7)
				k.Allow(key)
				k.Peek(key)
				k.Block(key, time.Now().Add(time.Millisecond))
				k.Evict()
			}
		})
	}
	wg.Wait()
}

func TestFailureThrottle(t *testing.T) {
	t.Parallel()
	c := newClock()
	th := ratelimit.NewFailureThrottle(3, c.Now)
	assert.False(t, th.Blocked("1.2.3.4"))
	th.Fail("1.2.3.4")
	th.Fail("1.2.3.4")
	assert.False(t, th.Blocked("1.2.3.4"), "one token left")
	th.Fail("1.2.3.4")
	assert.True(t, th.Blocked("1.2.3.4"), "budget exhausted")
	assert.True(t, th.Blocked("1.2.3.4"), "Blocked consumes nothing")
	assert.False(t, th.Blocked("5.6.7.8"), "other IPs are unaffected")
	c.Advance(20 * time.Second) // 3/min => one token per 20 s
	assert.False(t, th.Blocked("1.2.3.4"), "a token refilled")
}

func TestNewPerMinute_TakeDefault(t *testing.T) {
	t.Parallel()
	c := newClock()
	k := ratelimit.NewPerMinute(6, c.Now) // burst 6, one token per 10 s
	for range 6 {
		ok, _ := k.TakeDefault("ip")
		require.True(t, ok)
	}
	ok, wait := k.TakeDefault("ip")
	assert.False(t, ok)
	assert.Equal(t, 10*time.Second, wait)
	ok, _ = k.TakeDefault("other")
	assert.True(t, ok)
}

func TestClientKey(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, want string }{
		{"203.0.113.7", "203.0.113.7"},
		{"::ffff:203.0.113.7", "203.0.113.7"},
		{"2001:db8:1:2:3:4:5:6", "2001:db8:1:2::/64"},
		{"2001:db8:1:2:ffff:ffff:ffff:ffff", "2001:db8:1:2::/64"},
		{"2001:db8:1:3::1", "2001:db8:1:3::/64"},
		{"fe80::1%eth0", "fe80::/64"},
		{"not-an-ip", "not-an-ip"},
		{"", ""},
	}
	for _, tc := range tests {
		assert.Equal(t, tc.want, ratelimit.ClientKey(tc.in), tc.in)
	}
	assert.Equal(t, ratelimit.ClientKey("2001:db8:1:2::1"), ratelimit.ClientKey("2001:db8:1:2:aaaa::9"), "one /64 is one client")
}
