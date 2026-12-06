package testutil

import (
	"sync"
	"time"
)

// BaseTime is the fixed origin of every fixture and fake clock
// (testdata/README.md: base time 2026-12-04T09:00:00Z).
var BaseTime = time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

// FakeClock is a manually advanced clock for components that take a
// Now func() time.Time. It is safe for concurrent use.
type FakeClock struct {
	mu  sync.Mutex
	now time.Time
}

// NewFakeClock returns a clock set to BaseTime.
func NewFakeClock() *FakeClock { return &FakeClock{now: BaseTime} }

// NewFakeClockAt returns a clock set to t (converted to UTC).
func NewFakeClockAt(t time.Time) *FakeClock { return &FakeClock{now: t.UTC()} }

// Now returns the current fake time. Pass c.Now as a Now func() time.Time.
func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance moves the clock forward by d (d may be negative in tests that need it).
func (c *FakeClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return c.now
}

// Set moves the clock to t (converted to UTC).
func (c *FakeClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t.UTC()
}

// Since returns the fake time elapsed since t.
func (c *FakeClock) Since(t time.Time) time.Duration { return c.Now().Sub(t) }

// FixedClock returns a Now func that always returns t.
func FixedClock(t time.Time) func() time.Time {
	t = t.UTC()
	return func() time.Time { return t }
}

// TruncMS truncates t to millisecond precision in UTC, the precision of the
// stores; use it to build expected values for round-trip assertions.
func TruncMS(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return time.UnixMilli(t.UnixMilli()).UTC()
}
