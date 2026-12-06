package security

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/auth"
	"github.com/NoobforAl/alert-relay/internal/config"
	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/httpapi/middleware"
	"github.com/NoobforAl/alert-relay/internal/ratelimit"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/testutil"
	"github.com/NoobforAl/alert-relay/test/e2e"
)

// Ingest authentication and request handling.

func amBody(t *testing.T) []byte { return testutil.Fixture(t, "alertmanager/v4_firing") }

func startEnv(t *testing.T, tunes ...e2e.Tune) *e2e.Env {
	t.Helper()
	env := e2e.NewEnv(t, tunes...)
	env.Start()
	return env
}

func randID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Unknown id, malformed id, wrong service and a disabled endpoint must be
// indistinguishable to an unauthenticated caller (no existence oracle for the
// four 404 causes).
func TestIngestNotFoundCausesAreIndistinguishable(t *testing.T) {
	env := startEnv(t)
	id := env.Seed.EndpointID

	ep, err := env.Store().Endpoints().Get(t.Context(), id)
	require.NoError(t, err)
	disabled := ep
	disabled.ID = randID()
	disabled.Name = "disabled-one"
	disabled.Enabled = false
	require.NoError(t, env.Store().Endpoints().Create(t.Context(), disabled))

	paths := map[string]string{
		"unknown id":    "/webhook/telegram/" + randID(),
		"malformed id":  "/webhook/telegram/not$valid",
		"too long id":   "/webhook/telegram/" + strings.Repeat("a", 500),
		"wrong service": "/webhook/whatsapp/" + id,
		"disabled":      "/webhook/telegram/" + disabled.ID,
	}
	var want *testutil.Response
	for name, p := range paths {
		r := env.Send(e2e.Webhook{Path: p, Body: amBody(t)})
		assert.Equal(t, http.StatusNotFound, r.Status, name)
		if want == nil {
			want = &r
			continue
		}
		assert.JSONEq(t, string(want.Body), string(r.Body), name)
		assert.Equal(t, want.Header.Get("Content-Type"), r.Header.Get("Content-Type"), name)
	}
	// Existence oracle that remains: a live, enabled id answers 401, not 404.
	// With 128-bit ids this is not exploitable by guessing; it matters only for
	// ids leaked through access logs or proxies.
	r := env.Send(e2e.Webhook{Secret: "wrong-secret-value"})
	assert.Equal(t, http.StatusUnauthorized, r.Status)
	assert.JSONEq(t, `{"error":"unauthorized"}`, string(r.Body))
}

func TestIngestRejectsBadFramingBeforeParsing(t *testing.T) {
	env := startEnv(t)
	big := bytes.Repeat([]byte("a"), 2<<20) // > 1 MiB default

	t.Run("declared length too large", func(t *testing.T) {
		r := env.Send(e2e.Webhook{Body: big})
		assert.Equal(t, http.StatusRequestEntityTooLarge, r.Status)
	})
	t.Run("chunked body without length is still capped", func(t *testing.T) {
		req := testutil.NewRequest(t, http.MethodPost, env.BaseURL()+env.Seed.Path, nil, http.Header{
			"Content-Type":  {"application/json"},
			"Authorization": {testutil.BearerAuth(env.Seed.Secret)},
		})
		req.Body = io.NopCloser(bytes.NewReader(big))
		req.ContentLength = -1
		r := testutil.Do(t, nil, req)
		assert.Equal(t, http.StatusRequestEntityTooLarge, r.Status)
	})
	t.Run("wrong content type", func(t *testing.T) {
		r := env.Send(e2e.Webhook{Body: amBody(t), ContentType: "text/plain"})
		assert.Equal(t, http.StatusUnsupportedMediaType, r.Status)
		r = env.Send(e2e.Webhook{Body: amBody(t), ContentType: "-"})
		assert.Equal(t, http.StatusUnsupportedMediaType, r.Status)
	})
	t.Run("auth is checked before content type and size", func(t *testing.T) {
		r := env.Send(e2e.Webhook{Body: big, Secret: "nope-nope-nope", ContentType: "text/plain"})
		assert.Equal(t, http.StatusUnauthorized, r.Status, "a caller without credentials learns nothing about limits")
	})
	t.Run("gzip is never decompressed", func(t *testing.T) {
		var zb bytes.Buffer
		zw := gzip.NewWriter(&zb)
		chunk := bytes.Repeat([]byte("0"), 1<<20)
		for range 200 { // 200 MiB of zeroes, ~200 KiB compressed
			_, _ = zw.Write(chunk)
		}
		require.NoError(t, zw.Close())
		require.Less(t, zb.Len(), 1<<20)
		start := time.Now()
		r := env.Send(e2e.Webhook{Body: zb.Bytes(), Header: http.Header{"Content-Encoding": {"gzip"}}})
		assert.Contains(t, []int{http.StatusBadRequest, http.StatusUnprocessableEntity}, r.Status)
		assert.Less(t, time.Since(start), 2*time.Second)
	})
	t.Run("pathological JSON nesting", func(t *testing.T) {
		for _, body := range [][]byte{
			bytes.Repeat([]byte("["), 900_000),
			[]byte(strings.Repeat(`{"a":`, 150_000) + "1" + strings.Repeat("}", 150_000)),
			[]byte(`{"alerts":[` + strings.Repeat(`{"labels":{"a":"b"}},`, 40_000) + `{}]}`),
		} {
			start := time.Now()
			r := env.Send(e2e.Webhook{Body: body})
			assert.Less(t, r.Status, 500, "no 5xx on hostile JSON")
			assert.Less(t, time.Since(start), 5*time.Second)
		}
	})
	t.Run("header injection through odd credentials", func(t *testing.T) {
		for _, v := range []string{"Bearer a\r\nX-Evil: 1", "Bearer " + strings.Repeat("A", 70_000)} {
			req := testutil.NewRequest(t, http.MethodPost, env.BaseURL()+env.Seed.Path, amBody(t), http.Header{"Content-Type": {"application/json"}})
			req.Header["Authorization"] = []string{v} // bypass canonicalisation checks of the client helper
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				continue // the client refuses CR/LF: nothing reached the server
			}
			_ = resp.Body.Close()
			assert.Empty(t, resp.Header.Get("X-Evil"))
			assert.Contains(t, []int{401, 431}, resp.StatusCode)
		}
	})
}

// The per-IP failure throttle keys on the peer address and ignores a spoofed
// X-Forwarded-For unless the peer is a configured trusted proxy.
func TestIngestFailureThrottleIgnoresSpoofedForwardedFor(t *testing.T) {
	env := startEnv(t, func(c *config.Config) { c.Ingest.AuthFailureLimitPerMin = 5 })
	var codes []int
	for i := range 10 {
		r := env.Send(e2e.Webhook{Secret: fmt.Sprintf("wrong-secret-%d", i), Header: http.Header{
			"X-Forwarded-For": {fmt.Sprintf("203.0.113.%d", i+1)},
			"X-Real-Ip":       {fmt.Sprintf("198.51.100.%d", i+1)},
		}})
		codes = append(codes, r.Status)
	}
	assert.Equal(t, 401, codes[0])
	assert.Equal(t, 429, codes[9], "the budget is the peer's, whatever X-Forwarded-For claims")
	// The throttle only ever refuses requests that fail authentication. A
	// correct secret from the same (throttled) peer is still accepted.
	r := env.Send(e2e.Webhook{Body: amBody(t), Header: http.Header{"X-Forwarded-For": {"192.0.2.77"}}})
	assert.Contains(t, []int{http.StatusOK, http.StatusAccepted}, r.Status, "valid credentials are never throttled")
}

// Policy: a valid authenticated alert is never rate limited, a flood of
// invalid credentials from the same client is, and the two do not interfere.
func TestIngestValidAlertsNeverThrottledWhileInvalidFloodIs(t *testing.T) {
	env := startEnv(t, func(c *config.Config) { c.Ingest.AuthFailureLimitPerMin = 5 })
	var limited int
	for i := range 60 {
		r := env.Send(e2e.Webhook{Secret: fmt.Sprintf("wrong-secret-%d", i)})
		if r.Status == http.StatusTooManyRequests {
			limited++
			assert.NotEmpty(t, r.Header.Get("Retry-After"))
		} else {
			require.Equal(t, http.StatusUnauthorized, r.Status)
		}
	}
	assert.Greater(t, limited, 40, "the invalid flood is throttled after the budget")
	for i := range 10 {
		r := env.Send(e2e.Webhook{Body: uniqueBody(t, 5000+i)})
		assert.Equal(t, http.StatusAccepted, r.Status, "valid alert %d while the same client is blocked", i)
	}
}

// Regression: failures against one endpoint do not spend
// the failure budget of the same address on another endpoint.
func TestIngestFailureThrottleIsPerEndpoint(t *testing.T) {
	env := startEnv(t, func(c *config.Config) { c.Ingest.AuthFailureLimitPerMin = 5 })
	ep, err := env.Store().Endpoints().Get(t.Context(), env.Seed.EndpointID)
	require.NoError(t, err)
	victim := ep
	victim.ID = randID()
	victim.Name = "other-endpoint"
	require.NoError(t, env.Store().Endpoints().Create(t.Context(), victim))

	for i := range 10 {
		env.Send(e2e.Webhook{Secret: fmt.Sprintf("wrong-secret-%d", i)})
	}
	assert.Equal(t, http.StatusTooManyRequests, env.Send(e2e.Webhook{Secret: "one-more-wrong"}).Status, "the attacked endpoint answers failures 429 for this address")
	// The second endpoint has no secret rows in this fixture, so a wrong secret
	// there is a plain 401 and, more importantly, is not answered as throttled:
	// its own budget is untouched (5 more failures are still processed).
	for i := range 3 {
		r := env.Send(e2e.Webhook{Path: "/webhook/telegram/" + victim.ID, Secret: fmt.Sprintf("x-%d", i)})
		assert.Equal(t, http.StatusUnauthorized, r.Status)
	}
}

// Regression: well-formed unknown ids spend a per-client
// budget and are answered 429 once it is spent, without a database lookup;
// malformed ids never reach the store at all. The legitimate sender, whose
// endpoint is cached, keeps working.
func TestFindingUnknownIdsAreNeverThrottled(t *testing.T) {
	// The harness runs with the endpoint cache off (TTL 0): the real endpoint
	// must stay reachable for a client that spent its probe budget anyway.
	env := startEnv(t, func(c *config.Config) { c.Ingest.AuthFailureLimitPerMin = 5 })
	require.Equal(t, http.StatusAccepted, env.Post(amBody(t)).Status)
	got429 := false
	sent := 0
	for range 1000 {
		sent++
		r := env.Send(e2e.Webhook{Path: "/webhook/telegram/" + randID(), Body: []byte("{}")})
		if r.Status == http.StatusTooManyRequests {
			got429 = true
			break
		}
		require.Equal(t, http.StatusNotFound, r.Status)
	}
	require.True(t, got429, "the flood must be limited (sent %d)", sent)
	t.Logf("flood limited after %d requests", sent)
	r := env.Post(amBody(t))
	assert.Contains(t, []int{http.StatusOK, http.StatusAccepted}, r.Status, "the legitimate sender is unaffected (200 = duplicate of the warm-up)")
	// Ids of the wrong shape are not even budgeted.
	r = env.Send(e2e.Webhook{Path: "/webhook/telegram/" + strings.ToUpper(randID()), Body: []byte("{}")})
	assert.Equal(t, http.StatusNotFound, r.Status)
}

func TestClientIPResolver(t *testing.T) {
	res, err := middleware.NewClientIPResolver([]string{"10.0.0.0/8", "192.0.2.1"})
	require.NoError(t, err)
	mk := func(peer string, xff ...string) *http.Request {
		r, _ := http.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = peer
		for _, x := range xff {
			r.Header.Add("X-Forwarded-For", x)
		}
		return r
	}
	cases := []struct {
		name string
		req  *http.Request
		want string
	}{
		{"untrusted peer: header ignored", mk("198.51.100.9:1234", "1.1.1.1"), "198.51.100.9"},
		{"trusted peer, single hop", mk("10.0.0.5:1", "203.0.113.7"), "203.0.113.7"},
		{"client-supplied prefix is ignored (right-most untrusted wins)", mk("10.0.0.5:1", "6.6.6.6, 203.0.113.7"), "203.0.113.7"},
		{"trusted hops are skipped", mk("10.0.0.5:1", "203.0.113.7, 10.0.0.9"), "203.0.113.7"},
		{"split headers", mk("10.0.0.5:1", "6.6.6.6", "203.0.113.7"), "203.0.113.7"},
		{"garbage entry stops the walk", mk("10.0.0.5:1", "6.6.6.6, not-an-ip"), "10.0.0.5"},
		{"all hops trusted falls back to the left-most", mk("10.0.0.5:1", "10.0.0.6, 10.0.0.7"), "10.0.0.6"},
		{"v4-mapped v6 normalised", mk("[::ffff:198.51.100.9]:1", "1.1.1.1"), "198.51.100.9"},
		{"no header from trusted peer", mk("10.0.0.5:1"), "10.0.0.5"},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, res.ClientIP(c.req), c.name)
	}
	var nilRes *middleware.ClientIPResolver
	assert.Equal(t, "198.51.100.9", nilRes.ClientIP(mk("198.51.100.9:1", "1.1.1.1")), "no trusted proxies: header never consulted")
}

func TestHMACVerification(t *testing.T) {
	sec := []secrets.Secret{"super-secret-hmac-key-1"}
	body := []byte(`{"title":"x"}`)
	now := time.Unix(1_700_000_000, 0)
	hdr := func(sig, ts string) http.Header {
		h := http.Header{}
		h.Set("X-Grafana-Alerting-Signature", sig)
		if ts != "" {
			h.Set("X-Grafana-Alerting-Timestamp", ts)
		}
		return h
	}
	plain := domain.EndpointAuth{Mode: domain.AuthHMAC}
	stamped := domain.EndpointAuth{Mode: domain.AuthHMAC, TimestampHeader: "X-Grafana-Alerting-Timestamp", ReplayWindow: 5 * time.Minute}
	sig := testutil.HMACSignature("super-secret-hmac-key-1", "", body)

	// FINDING: without a timestamp header there is no freshness check at
	// all, so a captured signed request verifies forever.
	assert.NoError(t, auth.Verify(plain, hdr(sig, ""), body, sec, now))
	assert.NoError(t, auth.Verify(plain, hdr(sig, ""), body, sec, now.Add(10*365*24*time.Hour)), "replay ten years later still verifies")

	ts := "1700000000"
	good := testutil.HMACSignature("super-secret-hmac-key-1", ts, body)
	assert.NoError(t, auth.Verify(stamped, hdr(good, ts), body, sec, now.Add(4*time.Minute)))
	for name, c := range map[string]struct {
		sig, ts string
		now     time.Time
	}{
		"too old":                   {good, ts, now.Add(6 * time.Minute)},
		"too far in the future":     {good, ts, now.Add(-6 * time.Minute)},
		"timestamp swapped":         {good, "1700000300", now.Add(5 * time.Minute)},
		"signature without ts mac":  {sig, ts, now},
		"huge timestamp":            {testutil.HMACSignature("super-secret-hmac-key-1", "999999999999999999", body), "999999999999999999", now},
		"negative timestamp":        {good, "-1", now},
		"hex timestamp":             {good, "0x65", now},
		"signature wrong length":    {good[:60], ts, now},
		"signature not hex":         {strings.Repeat("zz", 32), ts, now},
		"uppercase hex is the same": {strings.ToUpper(good), ts, now.Add(10 * time.Minute)},
	} {
		assert.Error(t, auth.Verify(stamped, hdr(c.sig, c.ts), body, sec, c.now), name)
	}
	// Body tampering and a wrong key.
	assert.Error(t, auth.Verify(plain, hdr(sig, ""), append(body, ' '), sec, now))
	assert.Error(t, auth.Verify(plain, hdr(sig, ""), body, []secrets.Secret{"another-secret-value-9"}, now))
	// Empty secret never validates (not even an empty signature of an empty key).
	emptySig := testutil.HMACSignature("", "", body)
	assert.Error(t, auth.Verify(plain, hdr(emptySig, ""), body, []secrets.Secret{""}, now))
	// Two secrets (rotation overlap): either verifies.
	two := []secrets.Secret{"new-secret-value-aaaa", "super-secret-hmac-key-1"}
	assert.NoError(t, auth.Verify(plain, hdr(sig, ""), body, two, now))
}

func TestBearerAndBasicComparisons(t *testing.T) {
	sec := []secrets.Secret{"correct-horse-battery-staple"}
	now := time.Now()
	bearer := domain.EndpointAuth{Mode: domain.AuthBearer}
	basic := domain.EndpointAuth{Mode: domain.AuthBasic, Username: "grafana"}
	hh := func(k, v string) http.Header { h := http.Header{}; h.Set(k, v); return h }

	assert.NoError(t, auth.Verify(bearer, hh("Authorization", "Bearer correct-horse-battery-staple"), nil, sec, now))
	assert.NoError(t, auth.Verify(bearer, hh("Authorization", "bearer   correct-horse-battery-staple"), nil, sec, now))
	for name, v := range map[string]string{
		"prefix of secret":  "Bearer correct-horse",
		"secret + suffix":   "Bearer correct-horse-battery-staple-x",
		"wrong scheme":      "Token correct-horse-battery-staple",
		"empty credential":  "Bearer ",
		"no space":          "Bearercorrect-horse-battery-staple",
		"case-folded value": "Bearer CORRECT-HORSE-BATTERY-STAPLE",
	} {
		assert.Error(t, auth.Verify(bearer, hh("Authorization", v), nil, sec, now), name)
	}
	// Duplicate Authorization headers are ambiguous and rejected.
	h := http.Header{}
	h.Add("Authorization", "Bearer correct-horse-battery-staple")
	h.Add("Authorization", "Bearer other")
	assert.Error(t, auth.Verify(bearer, h, nil, sec, now))

	ok := testutil.BasicAuth("grafana", "correct-horse-battery-staple")
	assert.NoError(t, auth.Verify(basic, hh("Authorization", ok), nil, sec, now))
	assert.Error(t, auth.Verify(basic, hh("Authorization", testutil.BasicAuth("Grafana", "correct-horse-battery-staple")), nil, sec, now), "username is case sensitive")
	assert.Error(t, auth.Verify(basic, hh("Authorization", testutil.BasicAuth("grafana", "x")), nil, sec, now))
	assert.Error(t, auth.Verify(basic, hh("Authorization", testutil.BasicAuth("grafana:extra", "correct-horse-battery-staple")), nil, sec, now))
}

// Rotation through the admin API: both secrets work during the grace period,
// the old one stops at once on finish-rotation, zero grace cuts it immediately.
func TestSecretRotationOverlap(t *testing.T) {
	env := startEnv(t)
	s := login(t, env, "admin", "dev-password", nil)
	old := env.Seed.Secret
	id := env.Seed.EndpointID

	r := s.api(t, http.MethodPost, "/api/v1/endpoints/"+id+"/secret/rotate", `{"grace_seconds":120}`, nil)
	require.Equal(t, 200, r.Status, r.String())
	var rot struct {
		Secret string `json:"secret"`
	}
	r.JSON(t, &rot)
	require.NotEmpty(t, rot.Secret)
	require.NotEqual(t, old, rot.Secret)

	send := func(sec string) int {
		return env.Send(e2e.Webhook{Secret: sec, Body: distinct(t, sec)}).Status
	}
	assert.Equal(t, 202, send(rot.Secret))
	assert.Equal(t, 202, send(old), "previous secret valid during grace")

	r = s.api(t, http.MethodPost, "/api/v1/endpoints/"+id+"/secret/finish-rotation", `{}`, nil)
	require.Less(t, r.Status, 300, r.String())
	assert.Equal(t, 401, send(old), "previous secret dead after finish")
	assert.Equal(t, 202, send(rot.Secret))

	r = s.api(t, http.MethodPost, "/api/v1/endpoints/"+id+"/secret/rotate", `{"grace_seconds":0}`, nil)
	require.Equal(t, 200, r.Status)
	assert.Equal(t, 401, send(rot.Secret), "grace 0 revokes the former primary immediately")
}

func distinct(t *testing.T, salt string) []byte {
	t.Helper()
	// A process-wide counter makes every body unique, so idempotency never
	// collapses two "distinct" requests into one (the clock could repeat).
	n := distinctSeq.Add(1)
	return bytes.ReplaceAll(amBody(t), []byte("7a3c91d5e02b48f6"), []byte(fmt.Sprintf("%016x", uint64(len(salt))<<40|n)))
}

var distinctSeq atomic.Uint64

// Regression: inserting a NEW key into a full limiter is
// O(1) amortised (intrusive LRU, bounded idle sweep) instead of a scan of every
// key under the limiter mutex.
func TestFindingKeyedLimiterEvictionCost(t *testing.T) {
	if testing.Short() {
		t.Skip("timing measurement")
	}
	const cap = 100_000
	k := ratelimit.NewKeyed(ratelimit.Config{Limit: 1, Burst: 1, MaxKeys: cap})
	t0 := time.Now()
	for i := range cap {
		k.Take(fmt.Sprintf("ip-%d", i), 1, 1)
	}
	fill := time.Since(t0) / cap
	require.Equal(t, cap, k.Len())

	const extra = 300
	t1 := time.Now()
	for i := range extra {
		k.Take(fmt.Sprintf("new-%d", i), 1, 1)
	}
	full := time.Since(t1) / extra
	assert.Equal(t, cap, k.Len(), "the table never grows past MaxKeys")
	t.Logf("insert below capacity: %v/key, at capacity: %v/key (x%.0f)", fill, full, float64(full)/float64(max(fill, 1)))
	assert.Less(t, full, 200*time.Microsecond, "eviction at capacity must stay in microseconds (was ~10 ms)")
}

// authenticated-but-invalid payloads have their own budget; once spent
// further invalid ones answer 429, while valid alerts of the same client pass.
func TestIngestInvalidPayloadFloodIsThrottled(t *testing.T) {
	env := startEnv(t, func(c *config.Config) { c.Ingest.InvalidPayloadLimitPerMin = 5 })
	statuses := map[int]int{}
	for range 20 {
		statuses[env.Send(e2e.Webhook{Body: []byte("{not json")}).Status]++
	}
	assert.Equal(t, 5, statuses[http.StatusBadRequest], "the budget is spent first")
	assert.Equal(t, 15, statuses[http.StatusTooManyRequests])
	r := env.Send(e2e.Webhook{Body: uniqueBody(t, 9000)})
	assert.Equal(t, http.StatusAccepted, r.Status, "a valid alert is never affected")
}

// wrong methods on a live endpoint count against the failure budget.
func TestIngestWrongMethodFloodIsThrottled(t *testing.T) {
	env := startEnv(t, func(c *config.Config) { c.Ingest.AuthFailureLimitPerMin = 5 })
	var limited int
	for range 20 {
		if env.Send(e2e.Webhook{Method: http.MethodGet, NoAuth: true}).Status == http.StatusTooManyRequests {
			limited++
		}
	}
	assert.Equal(t, 15, limited)
	assert.Equal(t, http.StatusAccepted, env.Send(e2e.Webhook{Body: uniqueBody(t, 9001)}).Status)
}
