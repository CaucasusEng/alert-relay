package queue

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/NoobforAl/alert-relay/internal/provider"
)

var t0 = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

func noJitter(time.Duration) time.Duration { return 0 }

func TestKeyedLimiter_BurstThenPace(t *testing.T) {
	t.Parallel()
	l := NewLimiter(WithJitter(noJitter))
	spec := []provider.LimitSpec{{Key: "k", Every: time.Second, Burst: 2}}

	w1, _ := l.Reserve(spec, t0)
	w2, _ := l.Reserve(spec, t0)
	w3, _ := l.Reserve(spec, t0)
	w4, _ := l.Reserve(spec, t0)
	assert.Zero(t, w1)
	assert.Zero(t, w2)
	assert.Equal(t, time.Second, w3)
	assert.Equal(t, 2*time.Second, w4)

	// Time passes: the bucket refills.
	w5, _ := l.Reserve(spec, t0.Add(10*time.Second))
	assert.Zero(t, w5)
}

func TestKeyedLimiter_CancelReturnsTokens(t *testing.T) {
	t.Parallel()
	l := NewLimiter(WithJitter(noJitter))
	spec := []provider.LimitSpec{{Key: "k", Every: time.Second, Burst: 1}}

	_, c1 := l.Reserve(spec, t0)
	w2, c2 := l.Reserve(spec, t0)
	assert.Equal(t, time.Second, w2)
	c2()
	c2() // idempotent
	w3, _ := l.Reserve(spec, t0)
	assert.Equal(t, time.Second, w3, "the cancelled reservation was given back")
	c1()
}

func TestKeyedLimiter_LongestWaitOfAllBuckets(t *testing.T) {
	t.Parallel()
	l := NewLimiter(WithJitter(noJitter))
	specs := []provider.LimitSpec{
		{Key: "bot", Every: 40 * time.Millisecond, Burst: 25},
		{Key: "chat", Every: time.Second, Burst: 1},
	}
	w, _ := l.Reserve(specs, t0)
	assert.Zero(t, w)
	w, _ = l.Reserve(specs, t0)
	assert.Equal(t, time.Second, w, "the chat bucket is the slow one")
}

func TestKeyedLimiter_CancelRestoresEveryBucket(t *testing.T) {
	t.Parallel()
	l := NewLimiter(WithJitter(noJitter))
	specs := []provider.LimitSpec{
		{Key: "a", Every: time.Second, Burst: 1},
		{Key: "b", Every: time.Second, Burst: 1},
	}
	_, cancel := l.Reserve(specs, t0)
	cancel()
	w, _ := l.Reserve(specs, t0)
	assert.Zero(t, w)
}

func TestKeyedLimiter_JitterHook(t *testing.T) {
	t.Parallel()
	var asked []time.Duration
	l := NewLimiter(WithJitter(func(m time.Duration) time.Duration {
		asked = append(asked, m)
		return m / 2
	}))
	w, _ := l.Reserve([]provider.LimitSpec{
		{Key: "wa", Every: 4 * time.Second, Burst: 1, Jitter: 2 * time.Second},
		{Key: "plain", Every: time.Second, Burst: 5},
	}, t0)
	assert.Equal(t, time.Second, w, "jitter of the spec that has one is added to the wait")
	assert.Equal(t, []time.Duration{2 * time.Second}, asked, "hook is only asked for specs with Jitter")
}

func TestKeyedLimiter_DefaultJitterIsInRange(t *testing.T) {
	t.Parallel()
	for range 500 {
		j := randomJitter(2 * time.Second)
		assert.GreaterOrEqual(t, j, time.Duration(0))
		assert.Less(t, j, 2*time.Second)
	}
	assert.Zero(t, randomJitter(0))
}

func TestKeyedLimiter_BlockDelaysLaterReserves(t *testing.T) {
	t.Parallel()
	l := NewLimiter(WithJitter(noJitter))
	spec := []provider.LimitSpec{{Key: "bot", Every: 40 * time.Millisecond, Burst: 25}}

	l.Block("bot", t0.Add(7*time.Second))
	w, _ := l.Reserve(spec, t0)
	assert.Equal(t, 7*time.Second, w)
	w, _ = l.Reserve(spec, t0.Add(3*time.Second))
	assert.Equal(t, 4*time.Second, w)
	w, _ = l.Reserve(spec, t0.Add(8*time.Second))
	assert.Zero(t, w, "block expired")

	l.Block("bot", t0.Add(20*time.Second))
	l.Block("bot", t0.Add(15*time.Second)) // earlier deadline does not shorten it
	w, _ = l.Reserve(spec, t0.Add(10*time.Second))
	assert.Equal(t, 10*time.Second, w)
	l.Block("", t0.Add(time.Hour))      // ignored
	l.Block("other", t0.Add(time.Hour)) // other key unaffected
	w, _ = l.Reserve(spec, t0.Add(30*time.Second))
	assert.Zero(t, w)
}

func TestKeyedLimiter_IgnoresUnlimitedSpecs(t *testing.T) {
	t.Parallel()
	l := NewLimiter(WithJitter(noJitter))
	w, cancel := l.Reserve([]provider.LimitSpec{{Key: "", Every: time.Second}, {Key: "x", Every: 0}}, t0)
	assert.Zero(t, w)
	cancel()
	assert.Zero(t, l.size())
	w, _ = l.Reserve(nil, t0)
	assert.Zero(t, w)
}

func TestKeyedLimiter_SpecChangeRetunesBucket(t *testing.T) {
	t.Parallel()
	l := NewLimiter(WithJitter(noJitter))
	l.Reserve([]provider.LimitSpec{{Key: "k", Every: time.Second, Burst: 1}}, t0)
	w, _ := l.Reserve([]provider.LimitSpec{{Key: "k", Every: 10 * time.Second, Burst: 1}}, t0)
	assert.Equal(t, 10*time.Second, w)
}

func TestKeyedLimiter_ZeroBurstIsTreatedAsOne(t *testing.T) {
	t.Parallel()
	l := NewLimiter(WithJitter(noJitter))
	w, _ := l.Reserve([]provider.LimitSpec{{Key: "k", Every: time.Second, Burst: 0}}, t0)
	assert.Zero(t, w)
}

func TestKeyedLimiter_EvictsIdleBuckets(t *testing.T) {
	t.Parallel()
	l := NewLimiter(WithJitter(noJitter))
	for _, k := range []string{"a", "b", "c"} {
		l.Reserve([]provider.LimitSpec{{Key: k, Every: time.Second, Burst: 1}}, t0)
	}
	assert.Equal(t, 3, l.size())
	// Only "b" is used again; a later sweep after the idle TTL drops the rest.
	l.Reserve([]provider.LimitSpec{{Key: "b", Every: time.Second, Burst: 1}}, t0.Add(59*time.Minute))
	l.Reserve([]provider.LimitSpec{{Key: "d", Every: time.Second, Burst: 1}}, t0.Add(61*time.Minute+limiterPruneEvery))
	assert.Equal(t, 2, l.size(), "b (idle 2m+) and d survive, a and c are gone")
}
