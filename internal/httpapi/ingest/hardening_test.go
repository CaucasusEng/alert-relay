package ingest_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/httpapi/ingest"
	"github.com/NoobforAl/alert-relay/internal/ratelimit"
)

// hexID returns the n-th distinct well-formed (32 lowercase hex) id.
func hexID(n int) string { return fmt.Sprintf("%032x", n+1) }

func TestIngest_MalformedIDsNeverReachTheStore(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, id := range []string{
		"short", strings.Repeat("a", 31), strings.Repeat("a", 33), strings.ToUpper(epID),
		"0123456789abcdef0123456789abcde-", "0123456789abcdef0123456789abcdeg", strings.Repeat("a", 500),
	} {
		resp := e.do(reqSpec{path: hook(id), headers: bearer(secretNew), body: goodBody})
		assert.Equal(t, 404, resp.Code, id)
	}
	assert.EqualValues(t, 0, e.eps.gets.Load(), "no lookup for ids that cannot be real")
	// Malformed ids do not spend the probe budget either: nothing was looked up.
	assert.Equal(t, 202, e.do(reqSpec{headers: bearer(secretNew), body: goodBody}).Code)
}

func TestIngest_UnknownIDProbesAreBudgetedPerClient(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	attacker := "198.51.100.7:4000"
	got429 := 0
	for i := range 200 {
		resp := e.do(reqSpec{path: hook(hexID(i)), remote: attacker})
		if resp.Code == http.StatusTooManyRequests {
			got429 = i
			assert.NotEmpty(t, resp.Headers.Get("Retry-After"))
			assert.Equal(t, "too many requests", resp.json(t)["error"])
			break
		}
		require.Equal(t, 404, resp.Code)
	}
	require.NotZero(t, got429, "the budget must run out")
	assert.Less(t, got429, 100)
	assert.EqualValues(t, got429, e.eps.gets.Load(), "refused probes never read the store")

	// A cached id still answers without a store read, for the same client.
	// Another client has its own budget.
	other := e.do(reqSpec{path: hook(hexID(1000)), remote: "198.51.100.8:4000"})
	assert.Equal(t, 404, other.Code)
	// The budget refills with time.
	e.clock.Advance(2 * time.Minute)
	assert.Equal(t, 404, e.do(reqSpec{path: hook(hexID(2000)), remote: attacker}).Code)
	assert.Contains(t, strings.Join(func() []string { _, _, l := e.metrics.snapshot(); return l }(), ","), "unknown_endpoint")
}

func TestIngest_ProbeBudgetDoesNotBlockRealEndpointOnWarmCache(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ip := "198.51.100.9:4000"
	require.Equal(t, 202, e.do(reqSpec{headers: bearer(secretNew), body: goodBody, remote: ip}).Code)
	for i := range 200 {
		e.do(reqSpec{path: hook(hexID(i)), remote: ip})
	}
	assert.Equal(t, 202, e.do(reqSpec{headers: bearer(secretNew), body: goodBody, remote: ip}).Code,
		"a cached live endpoint is served even when the client's probe budget is spent")
}

func TestIngest_NegativeEntriesNeverEvictLiveEndpoints(t *testing.T) {
	t.Parallel()
	e := newEnv(t, withConfig(func(c *ingest.Config) {
		c.ProbeThrottle = ratelimit.NewFailureThrottle(1_000_000, time.Now)
	}))
	require.Equal(t, 202, e.do(reqSpec{headers: bearer(secretNew), body: goodBody}).Code)
	getsBefore := e.eps.gets.Load()
	for i := range 5000 {
		require.Equal(t, 404, e.do(reqSpec{path: hook(hexID(i))}).Code)
	}
	assert.Equal(t, 202, e.do(reqSpec{headers: bearer(secretNew), body: goodBody}).Code)
	assert.EqualValues(t, 5000, e.eps.gets.Load()-getsBefore, "the live endpoint was served from cache")
}

func TestIngest_FailureThrottleIsPerEndpointAndClient(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	other := defaultEndpoint()
	other.ID = hexID(77)
	e.eps.put(other)
	ip := "198.51.100.20:4000"
	wrong := func(path, remote string) int {
		return e.do(reqSpec{path: path, headers: bearer("wrong-secret-value"), body: goodBody, remote: remote}).Code
	}

	for range 10 {
		wrong("", ip)
	}
	assert.Equal(t, 429, wrong("", ip), "the attacked endpoint answers this address 429 for failures")
	assert.Equal(t, 401, wrong(hook(other.ID), ip), "another endpoint has its own budget for the same address")
	assert.Equal(t, 401, wrong("", "198.51.100.21:4000"), "another address has its own budget")
	// Valid credentials are never refused, whatever the budget.
	assert.Equal(t, 202, e.do(reqSpec{headers: bearer(secretNew), body: goodBody, remote: ip}).Code)
}

func TestIngest_IPv6ClientsShareTheirSlash64(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	wrong := func(remote string) int {
		return e.do(reqSpec{headers: bearer("wrong-secret-value"), body: goodBody, remote: remote}).Code
	}
	for i := range 10 {
		wrong(fmt.Sprintf("[2001:db8:5:6:%x::1]:4000", i+1))
	}
	assert.Equal(t, 429, wrong("[2001:db8:5:6:ffff::9]:4000"), "a new address inside the throttled /64 gets no fresh budget")
	assert.Equal(t, 401, wrong("[2001:db8:5:7::9]:4000"), "another /64 is independent")
	assert.Equal(t, 202, e.do(reqSpec{headers: bearer(secretNew), body: goodBody, remote: "[2001:db8:5:6:ffff::9]:4000"}).Code)
}

// An identical signed request without a timestamp may be a replay or a
// legitimate repeat; a valid alert is never refused, so it is logged only.
func TestIngest_HMACWithoutTimestampRepeatIsLoggedNotRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t,
		withEndpoint(func(ep *domain.Endpoint) {
			ep.Auth = domain.EndpointAuth{Mode: domain.AuthHMAC, ReplayWindow: time.Minute}
		}))
	sig := map[string]string{"X-Grafana-Alerting-Signature": hmacHex(secretNew, "", goodBody)}
	require.Equal(t, 202, e.do(reqSpec{headers: sig, body: goodBody}).Code)
	assert.NotContains(t, e.logs.String(), "repeated inside the replay window")
	assert.Equal(t, 202, e.do(reqSpec{headers: sig, body: goodBody}).Code, "a repeat of a valid request is accepted")
	assert.Contains(t, e.logs.String(), "repeated inside the replay window")
	assert.NotContains(t, e.logs.String(), secretNew)
	_, failures, limits := e.metrics.snapshot()
	assert.Empty(t, failures)
	assert.Empty(t, limits)
}

// A client that spent its unknown-endpoint probe budget can still deliver to a
// real endpoint, whether its cache entry is cold, stale or the cache is off.
func TestIngest_ProbeBudgetNeverBlocksARealEndpoint(t *testing.T) {
	t.Parallel()
	ip := "198.51.100.30:4000"
	exhaust := func(e *env) {
		for i := range 200 {
			e.do(reqSpec{path: hook(hexID(i)), remote: ip})
		}
		require.Equal(t, 429, e.do(reqSpec{path: hook(hexID(9999)), remote: ip}).Code, "probe budget spent")
	}
	send := func(e *env) int {
		return e.do(reqSpec{headers: bearer(secretNew), body: goodBody, remote: ip}).Code
	}

	t.Run("cold cache, endpoint seen before by this process", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		require.Equal(t, 202, e.do(reqSpec{headers: bearer(secretNew), body: goodBody, remote: "198.51.100.99:1"}).Code, "another client loads it")
		e.handler.InvalidateAll() // cache emptied; the id is still known as real
		exhaust(e)
		assert.Equal(t, 202, send(e))
	})

	t.Run("stale entry is served and refreshed in the background", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		require.Equal(t, 202, send(e))
		exhaust(e)
		getsBefore := e.eps.gets.Load()
		e.clock.Advance(time.Minute) // past the 15 s TTL, inside the stale window
		assert.Equal(t, 202, send(e), "stale positive entry served while the client is over budget")
		assert.Eventually(t, func() bool { return e.eps.gets.Load() > getsBefore }, 2*time.Second, 5*time.Millisecond, "refreshed once")
		// Refreshes are limited to one per interval whatever the client does.
		after := e.eps.gets.Load()
		e.clock.Advance(time.Minute)
		for range 20 {
			send(e)
		}
		time.Sleep(50 * time.Millisecond)
		assert.LessOrEqual(t, e.eps.gets.Load()-after, int64(2))
	})

	t.Run("cache disabled", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, withConfig(func(c *ingest.Config) { c.CacheTTL = 0 }))
		require.Equal(t, 202, send(e))
		exhaust(e)
		assert.Equal(t, 202, send(e))
	})

	t.Run("endpoint created seconds ago, invalidated by the admin API", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		exhaust(e)
		fresh := defaultEndpoint()
		fresh.ID = hexID(424242)
		e.eps.put(fresh)
		// Before the admin API announces it, an unknown id is refused without a read.
		getsBefore := e.eps.gets.Load()
		assert.Equal(t, 429, e.do(reqSpec{path: hook(fresh.ID), headers: bearer(secretNew), body: goodBody, remote: ip}).Code)
		assert.Equal(t, getsBefore, e.eps.gets.Load())
		e.handler.InvalidateEndpoint(fresh.ID)
		assert.Equal(t, 202, e.do(reqSpec{path: hook(fresh.ID), headers: bearer(secretNew), body: goodBody, remote: ip}).Code)
	})

	t.Run("a negative entry is dropped on invalidate", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		fresh := defaultEndpoint()
		fresh.ID = hexID(515151)
		require.Equal(t, 404, e.do(reqSpec{path: hook(fresh.ID)}).Code, "cached as unknown")
		e.eps.put(fresh)
		assert.Equal(t, 404, e.do(reqSpec{path: hook(fresh.ID), headers: bearer(secretNew), body: goodBody}).Code, "still the negative entry")
		e.handler.InvalidateEndpoint(fresh.ID)
		assert.Equal(t, 202, e.do(reqSpec{path: hook(fresh.ID), headers: bearer(secretNew), body: goodBody}).Code)
	})
}
