package adminauth

import (
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/store"
)

func bcryptOpt(t *testing.T) envOpt {
	return func(c *Config) { c.PasswordHash = secrets.Secret(bcryptHash(t, testPassword)) }
}

func TestLogin_Matrix(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		opts    []envOpt
		call    call
		want    int
		errCode string
	}{
		{"good password (argon2id)", nil, call{body: loginBody(testUser, testPassword)}, 200, ""},
		{"good password (bcrypt)", []envOpt{bcryptOpt(t)}, call{body: loginBody(testUser, testPassword)}, 200, ""},
		{"bad password", nil, call{body: loginBody(testUser, "nope")}, 401, "unauthenticated"},
		{"bad password (bcrypt)", []envOpt{bcryptOpt(t)}, call{body: loginBody(testUser, "nope")}, 401, "unauthenticated"},
		{"unknown user, right password", nil, call{body: loginBody("mallory", testPassword)}, 401, "unauthenticated"},
		{"unknown user, wrong password", nil, call{body: loginBody("mallory", "nope")}, 401, "unauthenticated"},
		{"username case matters", nil, call{body: loginBody("ADMIN", testPassword)}, 401, "unauthenticated"},
		{"empty password", nil, call{body: loginBody(testUser, "")}, 401, "unauthenticated"},
		{"password over 1024 bytes", nil, call{body: loginBody(testUser, strings.Repeat("a", 1025))}, 401, "unauthenticated"},
		{"admin disabled", []envOpt{func(c *Config) { c.Enabled = false }}, call{body: loginBody(testUser, testPassword)}, 404, "not_found"},
		{"cross-site origin", nil, call{body: loginBody(testUser, testPassword), headers: map[string]string{"Content-Type": "application/json", "Origin": "https://evil.example.org"}}, 403, "forbidden_csrf"},
		{"no origin headers", nil, call{body: loginBody(testUser, testPassword), headers: map[string]string{"Content-Type": "application/json"}}, 403, "forbidden_csrf"},
		{"wrong content type", nil, call{body: loginBody(testUser, testPassword), headers: map[string]string{"Content-Type": "text/plain", "Origin": publicOrigin}}, 415, "unsupported_media_type"},
		{"malformed json", nil, call{body: "{nope"}, 400, "bad_request"},
		{"unknown field", nil, call{body: `{"username":"admin","password":"x","extra":1}`}, 400, "bad_request"},
		{"trailing data", nil, call{body: loginBody(testUser, testPassword) + `{}`}, 400, "bad_request"},
		{"oversized body", nil, call{body: `{"username":"admin","password":"` + strings.Repeat("a", 5000) + `"}`}, 413, "payload_too_large"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, tc.opts...)
			c := tc.call
			c.method, c.path = http.MethodPost, LoginPath
			if c.headers == nil {
				c.headers = jsonOrigin()
			}
			r := e.do(c)
			require.Equal(t, tc.want, r.Code, r.Body)
			if tc.errCode != "" {
				errObj, ok := r.json(t)["error"].(map[string]any)
				require.True(t, ok, r.Body)
				assert.Equal(t, tc.errCode, errObj["code"])
				assert.NotEmpty(t, errObj["request_id"])
				assert.Nil(t, r.cookie(e.svc.CookieName()), "no cookie on failure")
			}
			assert.Equal(t, "no-store", r.Headers.Get("Cache-Control"))
		})
	}
}

func TestLogin_FailureBodiesAreIdentical(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	strip := func(s string) string { // request ids differ per request
		head, _, _ := strings.Cut(s, `"request_id"`)
		return head
	}
	wrongPass := e.login(testUser, "nope")
	unknownUser := e.login("mallory", "nope")
	unknownUserRightPass := e.login("mallory", testPassword)
	assert.Equal(t, strip(wrongPass.Body), strip(unknownUser.Body))
	assert.Equal(t, strip(wrongPass.Body), strip(unknownUserRightPass.Body))
	assert.Equal(t, wrongPass.Code, unknownUser.Code)
}

func TestLogin_RateLimits(t *testing.T) {
	t.Parallel()

	t.Run("per IP: 429 with Retry-After, no hashing, other IPs unaffected", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		var calls atomic.Int64
		inner := e.svc.verify
		e.svc.verify = func(p string) bool { calls.Add(1); return inner(p) }
		for i := range 5 {
			require.Equal(t, 401, e.login(testUser, "bad").Code, "attempt %d", i)
		}
		before := calls.Load()
		r := e.login(testUser, testPassword)
		assert.Equal(t, 429, r.Code, "even the right password is refused once out of budget")
		assert.Equal(t, "rate_limited", r.json(t)["error"].(map[string]any)["code"])
		assert.Equal(t, "12", r.Headers.Get("Retry-After"), "5/min => one token per 12 s")
		assert.Equal(t, before, calls.Load(), "no hash verification when rate limited")

		other := e.do(call{method: http.MethodPost, path: LoginPath, body: loginBody("someone-else", "bad"), headers: jsonOrigin(), remote: remoteN(1)})
		assert.Equal(t, 401, other.Code, "another IP is not rate limited (and the username budget is a separate limiter)")

		e.clock.Advance(13 * time.Second)
		assert.Equal(t, 200, e.login(testUser, testPassword).Code, "budget refills")
	})

	fromN := func(e *env, n int, user, pass string) resp {
		return e.do(call{method: http.MethodPost, path: LoginPath, body: loginBody(user, pass), headers: jsonOrigin(), remote: remoteN(n)})
	}

	t.Run("five failures from other addresses do not lock the real admin out", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		for i := 1; i <= 5; i++ {
			require.Equal(t, 401, fromN(e, i, testUser, "bad").Code)
		}
		assert.Equal(t, 200, fromN(e, 50, testUser, testPassword).Code, "the username-only budget is larger and soft")
	})

	t.Run("the hard block is per username and address", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, func(c *Config) { c.LoginAttemptsPerMin = 3 })
		// One attacker address uses its own pair budget (3) and is then refused.
		for range 3 {
			require.Equal(t, 401, fromN(e, 1, testUser, "bad").Code)
		}
		assert.Equal(t, 429, fromN(e, 1, testUser, testPassword).Code, "the attacker's own pair is blocked")
		assert.Equal(t, 200, fromN(e, 2, testUser, testPassword).Code, "the admin on another address is not")
	})

	t.Run("a spent username budget refuses unknown addresses but never a known one", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		require.Equal(t, 200, fromN(e, 7, testUser, testPassword).Code, "the admin logged in before from address 7")
		// 10 = UserSoftFactor * 5 failures from ten other addresses spend the username budget.
		for i := 20; i < 30; i++ {
			require.Equal(t, 401, fromN(e, i, testUser, "bad").Code)
		}
		r := fromN(e, 99, testUser, testPassword)
		assert.Equal(t, 429, r.Code, "an unknown address is held back while the username is under attack")
		assert.NotEmpty(t, r.Headers.Get("Retry-After"))
		assert.Equal(t, 200, fromN(e, 7, testUser, testPassword).Code, "the known address still logs in")
		assert.Equal(t, 401, fromN(e, 98, "someone-else", "bad").Code, "another username is independent")
	})

	t.Run("IPv6 addresses of one /64 share a budget", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		for i := range 5 {
			r := e.do(call{method: http.MethodPost, path: LoginPath, body: loginBody("u"+itoa(i), "bad"), headers: jsonOrigin(),
				remote: "[2001:db8:1:2:" + itoa(i+1) + "::1]:5000"})
			require.Equal(t, 401, r.Code)
		}
		r := e.do(call{method: http.MethodPost, path: LoginPath, body: loginBody("u9", "bad"), headers: jsonOrigin(), remote: "[2001:db8:1:2:ffff::1]:5000"})
		assert.Equal(t, 429, r.Code, "a fresh address inside the same /64 gets no fresh budget")
		r = e.do(call{method: http.MethodPost, path: LoginPath, body: loginBody("u9", "bad"), headers: jsonOrigin(), remote: "[2001:db8:1:3::1]:5000"})
		assert.Equal(t, 401, r.Code, "another /64 is independent")
	})

	t.Run("successful logins do not eat the username budget", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, func(c *Config) { c.LoginAttemptsPerMin = 100 })
		for range 20 {
			require.Equal(t, 200, e.login(testUser, testPassword).Code)
		}
	})

	t.Run("global failure budget is 6x the per-IP rate and spares known addresses", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, func(c *Config) { c.LoginAttemptsPerMin = 2 })
		require.Equal(t, 200, fromN(e, 200, testUser, testPassword).Code)
		got := 0
		for i := 1; i <= 30; i++ {
			r := e.do(call{method: http.MethodPost, path: LoginPath, body: loginBody("u"+itoa(i), "bad"), headers: jsonOrigin(), remote: remoteN(i)})
			if r.Code == 429 {
				break
			}
			got++
		}
		assert.Equal(t, 12, got, "only failures count toward the global budget (6 x 2)")
		assert.Equal(t, 200, fromN(e, 200, testUser, testPassword).Code, "correct credentials from a known address are never refused")
		assert.Equal(t, 429, fromN(e, 250, testUser, testPassword).Code, "an unknown address waits while the global budget is spent")
	})

	t.Run("successful logins never spend the global budget", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, func(c *Config) { c.LoginAttemptsPerMin = 1 })
		for i := 1; i <= 12; i++ {
			e.clock.Advance(61 * time.Second)
			require.Equal(t, 200, fromN(e, i, testUser, testPassword).Code, "login %d", i)
		}
	})

	t.Run("rejections are counted", func(t *testing.T) {
		t.Parallel()
		m := &countingMetrics{}
		e := newEnv(t, func(c *Config) { c.Metrics = m; c.LoginAttemptsPerMin = 1 })
		e.login(testUser, "bad")
		e.login(testUser, "bad")
		assert.EqualValues(t, 1, m.n.Load())
	})
}

type countingMetrics struct{ n atomic.Int64 }

func (m *countingMetrics) RateLimitRejection(scope string) {
	if scope == "login" {
		m.n.Add(1)
	}
}

func TestLogin_SuccessCookieAndSessionRow(t *testing.T) {
	t.Parallel()
	for _, secure := range []bool{true, false} {
		name := "cookie_secure=true"
		if !secure {
			name = "cookie_secure=false"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, func(c *Config) { c.CookieSecure = secure })
			r := e.do(call{method: http.MethodPost, path: LoginPath, body: loginBody(testUser, testPassword),
				headers: map[string]string{"Content-Type": "application/json", "Origin": publicOrigin, "User-Agent": "TestAgent/1"}})
			require.Equal(t, 200, r.Code, r.Body)

			wantName := "ar_session"
			if secure {
				wantName = "__Host-ar_session"
			}
			c := r.cookie(wantName)
			require.NotNil(t, c, "cookie %s", wantName)
			assert.True(t, c.HttpOnly)
			assert.Equal(t, secure, c.Secure)
			assert.Equal(t, http.SameSiteStrictMode, c.SameSite)
			assert.Equal(t, "/", c.Path)
			assert.Empty(t, c.Domain, "__Host- cookies must not set Domain")
			assert.Equal(t, 12*3600, c.MaxAge)
			assert.Len(t, c.Value, 43, "256-bit token, base64url")
			assert.Len(t, r.cookies, 1)

			csrf := r.json(t)["csrf_token"].(string)
			assert.Len(t, csrf, 43)
			assert.NotEqual(t, c.Value, csrf)

			// Only the hash of the token is stored.
			sess, err := e.store.AdminSessions().Get(t.Context(), sha(c.Value), epoch)
			require.NoError(t, err)
			assert.Equal(t, domainDefaultOwner(), sess.UserID)
			assert.Equal(t, csrf, sess.CSRFToken)
			assert.Equal(t, epoch.Add(12*time.Hour).UnixMilli(), sess.ExpiresAt.UnixMilli())
			assert.Equal(t, "203.0.113.10", sess.RemoteIP)
			assert.Equal(t, "TestAgent/1", sess.UserAgent)
			_, err = e.store.AdminSessions().Get(t.Context(), c.Value, epoch)
			assert.ErrorIs(t, err, store.ErrNotFound, "the raw token is not a key")
		})
	}
}

func TestLogin_NoSecretsInLogs(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	token, csrf := e.session(t)
	e.login(testUser, "wrong-password-canary")
	e.login("mallory-canary", testPassword)
	e.do(call{path: "/api/v1/things", cookie: token})
	logs := e.logs.String()
	require.NotEmpty(t, logs)
	for _, c := range []string{testPassword, "wrong-password-canary", "mallory-canary", token, csrf, lowCostArgon2(t, testPassword)} {
		assert.NotContains(t, logs, c)
	}
	assert.NotContains(t, logs, `"admin"`, "the username is not logged either")
}

func TestUsernamePath_ConstantWork(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var calls atomic.Int64
	inner := e.svc.verify
	e.svc.verify = func(p string) bool { calls.Add(1); return inner(p) }

	cases := []struct{ name, user, pass string }{
		{"right user, wrong password", testUser, "nope"},
		{"unknown user, wrong password", "mallory", "nope"},
		{"unknown user, right password", "mallory", testPassword},
		{"right user, right password", testUser, testPassword},
	}
	for _, tc := range cases {
		calls.Store(0)
		e.login(tc.user, tc.pass)
		assert.EqualValues(t, 1, calls.Load(), "%s: exactly one hash verification, whatever the username", tc.name)
		e.clock.Advance(time.Hour) // keep the limiters out of the way
	}
}

func TestHashVerification_ConcurrencyIsBounded(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(c *Config) { c.LoginAttemptsPerMin = 1000 })
	var cur, peak atomic.Int64
	release := make(chan struct{})
	e.svc.verify = func(string) bool {
		n := cur.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		<-release
		cur.Add(-1)
		return false
	}
	var wg sync.WaitGroup
	for i := 1; i <= 12; i++ {
		wg.Go(func() {
			e.do(call{method: http.MethodPost, path: LoginPath, body: loginBody(testUser, "pw"), headers: jsonOrigin(), remote: remoteN(i)})
		})
	}
	for cur.Load() < MaxConcurrentHashes {
		runtime.Gosched()
	}
	for range 200 {
		runtime.Gosched()
	}
	assert.EqualValues(t, MaxConcurrentHashes, cur.Load())
	close(release)
	wg.Wait()
	assert.LessOrEqual(t, peak.Load(), int64(MaxConcurrentHashes))
}
