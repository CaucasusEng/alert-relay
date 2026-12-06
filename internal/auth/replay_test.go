package auth_test

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/NoobforAl/alert-relay/internal/auth"
	"github.com/NoobforAl/alert-relay/internal/domain"
)

func TestNeedsReplayCache(t *testing.T) {
	t.Parallel()
	assert.True(t, auth.NeedsReplayCache(domain.EndpointAuth{Mode: domain.AuthHMAC}))
	assert.False(t, auth.NeedsReplayCache(domain.EndpointAuth{Mode: domain.AuthHMAC, TimestampHeader: "X-Ts"}))
	assert.False(t, auth.NeedsReplayCache(domain.EndpointAuth{Mode: domain.AuthBearer}))
}

func TestReplayKey(t *testing.T) {
	t.Parallel()
	a := domain.EndpointAuth{Mode: domain.AuthHMAC}
	h := http.Header{}
	assert.Empty(t, auth.ReplayKey("ep", a, h), "no signature header")

	h.Set(auth.DefaultSignatureHeader, "ABCD")
	assert.Equal(t, "ep|abcd", auth.ReplayKey("ep", a, h), "hex case does not matter")
	assert.NotEqual(t, auth.ReplayKey("ep", a, h), auth.ReplayKey("other", a, h), "scoped to the endpoint")

	h.Add(auth.DefaultSignatureHeader, "EF")
	assert.Empty(t, auth.ReplayKey("ep", a, h), "ambiguous header")

	custom := domain.EndpointAuth{Mode: domain.AuthHMAC, SignatureHeader: "X-Sig"}
	h2 := http.Header{}
	h2.Set("X-Sig", "aa")
	assert.Equal(t, "ep|aa", auth.ReplayKey("ep", custom, h2))
}

func TestReplayCache_WindowAndExpiry(t *testing.T) {
	t.Parallel()
	c := auth.NewReplayCache(10)
	now := time.Unix(1_700_000_000, 0)
	assert.False(t, c.Seen("k", now))
	c.Remember("k", time.Minute, now)
	assert.True(t, c.Seen("k", now.Add(59*time.Second)))
	assert.False(t, c.Seen("k", now.Add(time.Minute)), "expired at the window end")
	assert.Equal(t, 0, c.Len(), "an expired entry seen again is dropped")

	assert.False(t, c.Seen("", now), "empty key is never seen")
	c.Remember("", time.Minute, now)
	c.Remember("z", 0, now)
	assert.Equal(t, 0, c.Len(), "empty keys and zero windows are not stored")
}

func TestReplayCache_BoundedWithOldestEvicted(t *testing.T) {
	t.Parallel()
	c := auth.NewReplayCache(3)
	now := time.Unix(1_700_000_000, 0)
	for i := range 5 {
		c.Remember("k"+strconv.Itoa(i), time.Hour, now)
	}
	assert.Equal(t, 3, c.Len())
	assert.False(t, c.Seen("k0", now))
	assert.False(t, c.Seen("k1", now))
	assert.True(t, c.Seen("k4", now))

	// Expired entries are swept from the cold end as new ones arrive.
	later := now.Add(2 * time.Hour)
	c.Remember("fresh", time.Hour, later)
	assert.Less(t, c.Len(), 4)
	assert.True(t, c.Seen("fresh", later))
}

func TestReplayCache_ConstantTimeAtCapacity(t *testing.T) {
	t.Parallel()
	const n = 50_000
	c := auth.NewReplayCache(n)
	now := time.Unix(1_700_000_000, 0)
	for i := range n {
		c.Remember("k"+strconv.Itoa(i), time.Hour, now)
	}
	start := time.Now()
	const extra = 2000
	for i := range extra {
		c.Remember("x"+strconv.Itoa(i), time.Hour, now)
	}
	per := time.Since(start) / extra
	assert.Less(t, per, 100*time.Microsecond, "insert at capacity must not scan the table")
	assert.Equal(t, n, c.Len())
}
