package ratelimit

import (
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestKeyed_EvictionIsConstantTimeAtCapacity(t *testing.T) {
	t.Parallel()
	const maxKeys = 100_000
	k := NewKeyed(Config{Limit: 1, Burst: 1, MaxKeys: maxKeys})
	keys := make([]string, maxKeys+20_000)
	for i := range keys {
		keys[i] = "ip-" + strconv.Itoa(i)
	}
	for _, key := range keys[:maxKeys] {
		k.Take(key, 1, 1)
	}
	require.Equal(t, maxKeys, k.Len())

	start := time.Now()
	for _, key := range keys[maxKeys:] {
		k.Take(key, 1, 1)
	}
	per := time.Since(start) / time.Duration(len(keys)-maxKeys)
	assert.Equal(t, maxKeys, k.Len(), "the table never grows past MaxKeys")
	// The old implementation took ~10 ms per new key here. A generous bound keeps
	// slow CI machines green while still failing any O(n) scan.
	assert.Less(t, per, 200*time.Microsecond, "insert at capacity must not scan the table")

	// Recently used keys survive: the oldest ones were evicted, not random ones.
	assert.False(t, k.has(keys[0]), "the least recently used key went first")
	assert.True(t, k.has(keys[len(keys)-1]))
}

func TestKeyed_LRUOrderAndBoundedIdleSweep(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_000_000, 0)
	k := NewKeyed(Config{Limit: 1, Burst: 1, MaxKeys: 3, IdleTTL: time.Minute, Now: func() time.Time { return now }})
	k.Take("a", 1, 1)
	k.Take("b", 1, 1)
	k.Take("c", 1, 1)
	k.Take("a", 1, 1) // a is now the most recent; b the least
	k.Take("d", 1, 1) // evicts b
	assert.True(t, k.has("a") && k.has("c") && k.has("d"))
	assert.False(t, k.has("b"))

	// Idle keys are swept from the cold end without a full scan.
	now = now.Add(2 * time.Minute)
	assert.Equal(t, 3, k.Evict())
	assert.Equal(t, 0, k.Len())

	// A blocked key is not swept even when idle.
	k.Take("x", 1, 1)
	k.Block("x", now.Add(time.Hour))
	now = now.Add(2 * time.Minute)
	assert.Equal(t, 0, k.Evict())
	assert.Equal(t, 1, k.Len())
}

func BenchmarkKeyed_InsertAtCapacity(b *testing.B) {
	const maxKeys = 100_000
	k := NewKeyed(Config{Limit: 1, Burst: 1, MaxKeys: maxKeys})
	for i := range maxKeys {
		k.Take("warm-"+strconv.Itoa(i), 1, 1)
	}
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		k.Take("new-"+strconv.Itoa(i), 1, 1)
	}
}

func (k *Keyed) has(key string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	_, ok := k.entries[key]
	return ok
}
