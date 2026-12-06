package queue

import (
	"testing"
	"time"

	"github.com/cenkalti/backoff/v7"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBackoff_DefaultScheduleWithoutJitter(t *testing.T) {
	t.Parallel()
	b := NewBackoff(BackoffConfig{Initial: 10 * time.Second, Max: 15 * time.Minute, Multiplier: 2, Jitter: 0})
	want := []time.Duration{10, 20, 40, 80, 160, 320, 640, 900, 900, 900, 900}
	for i, w := range want {
		assert.Equal(t, w*time.Second, b.Delay(i+1), "attempt %d", i+1)
	}
}

func TestBackoff_BoundsWithJitter(t *testing.T) {
	t.Parallel()
	cfg := DefaultBackoffConfig() // jitter 0.2
	b := NewBackoff(cfg)

	nominal := func(n int) time.Duration {
		d := cfg.Initial
		for range n - 1 {
			d = min(time.Duration(float64(d)*cfg.Multiplier), cfg.Max)
		}
		return d
	}
	for n := 1; n <= 20; n++ {
		lo := time.Duration(float64(nominal(n)) * (1 - cfg.Jitter))
		hi := min(time.Duration(float64(nominal(n))*(1+cfg.Jitter))+time.Second, cfg.Max)
		for range 200 {
			got := b.Delay(n)
			require.GreaterOrEqual(t, got, lo, "attempt %d", n)
			require.LessOrEqual(t, got, hi, "attempt %d", n)
			require.LessOrEqual(t, got, cfg.Max, "never above the maximum, attempt %d", n)
			require.Positive(t, got)
		}
	}
}

func TestBackoff_NeverExceedsMaxForAnyAttempt(t *testing.T) {
	t.Parallel()
	cfg := BackoffConfig{Initial: time.Second, Max: 30 * time.Second, Multiplier: 10, Jitter: 1}
	b := NewBackoff(cfg)
	for _, n := range []int{-5, 0, 1, 2, 5, 50, 64, 65, 1000, 1 << 30} {
		for range 100 {
			got := b.Delay(n)
			require.LessOrEqual(t, got, cfg.Max, "attempt %d", n)
			require.Positive(t, got, "attempt %d", n)
		}
	}
}

func TestBackoff_AttemptBelowOneActsAsOne(t *testing.T) {
	t.Parallel()
	b := NewBackoff(BackoffConfig{Initial: 5 * time.Second, Max: time.Minute, Multiplier: 2})
	assert.Equal(t, 5*time.Second, b.Delay(0))
	assert.Equal(t, 5*time.Second, b.Delay(-3))
}

func TestBackoff_InvalidConfigFallsBackToDefaults(t *testing.T) {
	t.Parallel()
	b := NewBackoff(BackoffConfig{})
	for range 50 {
		d := b.Delay(1)
		assert.GreaterOrEqual(t, d, 8*time.Second)
		assert.LessOrEqual(t, d, 15*time.Minute)
	}
	// Max below Initial is raised to Initial; Jitter above 1 is clamped.
	b2 := NewBackoff(BackoffConfig{Initial: time.Minute, Max: time.Second, Multiplier: 2, Jitter: 9})
	for range 50 {
		assert.LessOrEqual(t, b2.Delay(3), time.Minute)
	}
}

// stopSource reports backoff.Stop after a number of good values.
type stopSource struct {
	goodLeft int
	value    time.Duration
}

func (s *stopSource) NextBackOff() time.Duration {
	if s.goodLeft <= 0 {
		return backoff.Stop
	}
	s.goodLeft--
	return s.value
}

func TestBackoff_NeverReturnsStop(t *testing.T) {
	t.Parallel()
	cfg := BackoffConfig{Initial: time.Second, Max: time.Minute, Multiplier: 2}.withDefaults()

	t.Run("library reports Stop", func(t *testing.T) {
		t.Parallel()
		b := &exponential{cfg: cfg, newSource: func(BackoffConfig) backOffSource { return &stopSource{goodLeft: 2, value: time.Second} }}
		assert.Equal(t, time.Second, b.Delay(2))
		got := b.Delay(3)
		assert.Equal(t, cfg.Max, got, "Stop is mapped to the maximum")
		assert.NotEqual(t, backoff.Stop, got)
	})

	t.Run("library reports a non-positive value", func(t *testing.T) {
		t.Parallel()
		b := &exponential{cfg: cfg, newSource: func(BackoffConfig) backOffSource { return &stopSource{goodLeft: 1, value: 0} }}
		assert.Equal(t, cfg.Max, b.Delay(1))
	})

	t.Run("library exceeds the maximum", func(t *testing.T) {
		t.Parallel()
		b := &exponential{cfg: cfg, newSource: func(BackoffConfig) backOffSource { return &stopSource{goodLeft: 5, value: time.Hour} }}
		assert.Equal(t, cfg.Max, b.Delay(1))
	})

	t.Run("the real source never stops", func(t *testing.T) {
		t.Parallel()
		src := newExponentialSource(DefaultBackoffConfig())
		for range 10000 {
			require.NotEqual(t, backoff.Stop, src.NextBackOff())
		}
	})
}

func TestBackoff_ConcurrentUse(t *testing.T) {
	t.Parallel()
	b := NewBackoff(DefaultBackoffConfig())
	done := make(chan struct{})
	for range 8 {
		go func() {
			defer func() { done <- struct{}{} }()
			for i := range 200 {
				_ = b.Delay(i%12 + 1)
			}
		}()
	}
	for range 8 {
		<-done
	}
}
