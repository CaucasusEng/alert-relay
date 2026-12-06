package adminauth

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/config"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/store"
)

func TestSessionFixation(t *testing.T) {
	t.Parallel()

	t.Run("a planted cookie is never adopted", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		planted := strings.Repeat("A", 43)
		r := e.do(call{method: http.MethodPost, path: LoginPath, body: loginBody(testUser, testPassword), headers: jsonOrigin(), cookie: planted})
		require.Equal(t, 200, r.Code)
		fresh := r.cookie(e.svc.CookieName())
		require.NotNil(t, fresh)
		assert.NotEqual(t, planted, fresh.Value, "a new id is issued on login")
		assert.Equal(t, 401, e.do(call{path: "/api/v1/things", cookie: planted}).Code, "the planted value never becomes a session")
		assert.Equal(t, 200, e.do(call{path: "/api/v1/things", cookie: fresh.Value}).Code)
	})

	t.Run("logging in again revokes the session behind the presented cookie", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		old, _ := e.session(t)
		require.Equal(t, 200, e.do(call{path: "/api/v1/things", cookie: old}).Code)
		r := e.do(call{method: http.MethodPost, path: LoginPath, body: loginBody(testUser, testPassword), headers: jsonOrigin(), cookie: old})
		require.Equal(t, 200, r.Code)
		fresh := r.cookie(e.svc.CookieName()).Value
		assert.NotEqual(t, old, fresh)
		assert.Equal(t, 401, e.do(call{path: "/api/v1/things", cookie: old}).Code, "old session revoked")
		assert.Equal(t, 200, e.do(call{path: "/api/v1/things", cookie: fresh}).Code)
	})

	t.Run("every login issues a distinct id and csrf token", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, func(c *Config) { c.LoginAttemptsPerMin = 100 })
		seen := map[string]bool{}
		for range 10 {
			tok, csrf := e.session(t)
			assert.False(t, seen[tok] || seen[csrf])
			seen[tok], seen[csrf] = true, true
		}
	})

	t.Run("a failed login does not touch the presented session", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		tok, _ := e.session(t)
		e.do(call{method: http.MethodPost, path: LoginPath, body: loginBody(testUser, "bad"), headers: jsonOrigin(), cookie: tok})
		assert.Equal(t, 200, e.do(call{path: "/api/v1/things", cookie: tok}).Code)
	})
}

func TestSessionExpiry(t *testing.T) {
	t.Parallel()

	t.Run("idle timeout", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t) // idle 2h, absolute 12h
		tok, _ := e.session(t)
		e.clock.Advance(2*time.Hour - time.Second)
		assert.Equal(t, 200, e.do(call{path: "/api/v1/things", cookie: tok}).Code)
		e.clock.Advance(2*time.Hour + time.Second)
		assert.Equal(t, 401, e.do(call{path: "/api/v1/things", cookie: tok}).Code, "idle for more than 2h")
		_, err := e.store.AdminSessions().Get(t.Context(), sha(tok), e.clock.Now())
		assert.ErrorIs(t, err, store.ErrNotFound, "the idle session is deleted")
	})

	t.Run("activity slides the idle window", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		tok, _ := e.session(t)
		for i := range 5 { // 5 x 1h30 = 7h30, never idle for 2h
			e.clock.Advance(90 * time.Minute)
			require.Equal(t, 200, e.do(call{path: "/api/v1/things", cookie: tok}).Code, "step %d", i)
		}
	})

	t.Run("absolute lifetime never slides", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		tok, _ := e.session(t)
		for i := range 11 {
			e.clock.Advance(time.Hour)
			require.Equal(t, 200, e.do(call{path: "/api/v1/things", cookie: tok}).Code, "hour %d", i+1)
		}
		e.clock.Advance(time.Hour - time.Second)
		require.Equal(t, 200, e.do(call{path: "/api/v1/things", cookie: tok}).Code)
		e.clock.Advance(2 * time.Second) // 12h + 1s after login, despite constant activity
		assert.Equal(t, 401, e.do(call{path: "/api/v1/things", cookie: tok}).Code)
	})

	t.Run("last_seen is touched at most once a minute", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		tok, _ := e.session(t)
		e.clock.Advance(30 * time.Second)
		e.do(call{path: "/api/v1/things", cookie: tok})
		s, err := e.store.AdminSessions().Get(t.Context(), sha(tok), e.clock.Now())
		require.NoError(t, err)
		assert.Equal(t, epoch.UnixMilli(), s.LastSeenAt.UnixMilli(), "no touch inside a minute")
		e.clock.Advance(31 * time.Second)
		e.do(call{path: "/api/v1/things", cookie: tok})
		s, err = e.store.AdminSessions().Get(t.Context(), sha(tok), e.clock.Now())
		require.NoError(t, err)
		assert.Equal(t, e.clock.Now().UnixMilli(), s.LastSeenAt.UnixMilli())
		assert.Equal(t, epoch.Add(12*time.Hour).UnixMilli(), s.ExpiresAt.UnixMilli(), "absolute expiry unchanged by a touch")
	})
}

func TestRequire_Unauthenticated(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tests := []struct {
		name string
		c    call
	}{
		{"no cookie", call{path: "/api/v1/things"}},
		{"garbage cookie", call{path: "/api/v1/things", cookie: "garbage"}},
		{"unknown token", call{path: "/api/v1/things", cookie: strings.Repeat("B", 43)}},
		{"mutating without session", call{method: http.MethodPost, path: "/api/v1/things", headers: map[string]string{"Origin": publicOrigin, CSRFHeader: "x"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := e.do(tc.c)
			assert.Equal(t, 401, r.Code, "401 before any CSRF verdict")
			body := r.json(t)["error"].(map[string]any)
			assert.Equal(t, "unauthenticated", body["code"])
			assert.Equal(t, "authentication required", body["message"])
			assert.NotEmpty(t, body["request_id"])
			assert.Equal(t, "no-store", r.Headers.Get("Cache-Control"))
		})
	}
}

func TestRequire_PrincipalInContext(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tok, _ := e.session(t)
	r := e.do(call{path: "/api/v1/things", cookie: tok})
	require.Equal(t, 200, r.Code)
	assert.JSONEq(t, `{"user":"admin","user_id":"default"}`, r.Body)

	info := e.do(call{path: SessionPath, cookie: tok})
	require.Equal(t, 200, info.Code)
	m := info.json(t)
	assert.Equal(t, "admin", m["username"])
	assert.NotEmpty(t, m["csrf_token"])
}

func TestRequirePage_RedirectsToLogin(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.do(call{path: "/endpoints"})
	assert.Equal(t, 303, r.Code)
	assert.Equal(t, "/login", r.Headers.Get("Location"))
	tok, _ := e.session(t)
	assert.Equal(t, 200, e.do(call{path: "/endpoints", cookie: tok}).Code)
}

func TestCSRFAndOriginMatrix(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tok, csrf := e.session(t)

	tests := []struct {
		name    string
		method  string
		headers map[string]string
		want    int
	}{
		{"GET needs no token or origin", "GET", nil, 200},
		{"GET with hostile origin is still served (read-only)", "GET", map[string]string{"Origin": "https://evil.example.org"}, 200},
		{"POST ok: token + origin", "POST", map[string]string{CSRFHeader: csrf, "Origin": publicOrigin}, 200},
		{"DELETE ok: token + origin", "DELETE", map[string]string{CSRFHeader: csrf, "Origin": publicOrigin}, 200},
		{"POST ok: token + same-origin fetch metadata", "POST", map[string]string{CSRFHeader: csrf, "Sec-Fetch-Site": "same-origin"}, 200},
		{"POST ok: token + Referer of the public url", "POST", map[string]string{CSRFHeader: csrf, "Referer": publicOrigin + "/endpoints"}, 200},
		{"POST ok: token + Sec-Fetch-Site none", "POST", map[string]string{CSRFHeader: csrf, "Sec-Fetch-Site": "none"}, 200},
		{"POST no token", "POST", map[string]string{"Origin": publicOrigin}, 403},
		{"POST wrong token", "POST", map[string]string{CSRFHeader: "wrong", "Origin": publicOrigin}, 403},
		{"POST empty token", "POST", map[string]string{CSRFHeader: "", "Origin": publicOrigin}, 403},
		{"POST token with a suffix", "POST", map[string]string{CSRFHeader: csrf + "x", "Origin": publicOrigin}, 403},
		{"POST token but cross-site origin", "POST", map[string]string{CSRFHeader: csrf, "Origin": "https://evil.example.org"}, 403},
		{"POST token but null origin", "POST", map[string]string{CSRFHeader: csrf, "Origin": "null"}, 403},
		{"POST token but cross-site fetch metadata", "POST", map[string]string{CSRFHeader: csrf, "Sec-Fetch-Site": "cross-site"}, 403},
		{"POST token but no origin information", "POST", map[string]string{CSRFHeader: csrf}, 403},
		{"POST token but hostile Referer", "POST", map[string]string{CSRFHeader: csrf, "Referer": "https://evil.example.org/"}, 403},
		{"POST origin only (no token)", "POST", map[string]string{"Origin": publicOrigin, "Sec-Fetch-Site": "same-origin"}, 403},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := e.do(call{method: tc.method, path: "/api/v1/things", cookie: tok, headers: tc.headers})
			require.Equal(t, tc.want, r.Code, r.Body)
			if tc.want == 403 {
				assert.Equal(t, "forbidden_csrf", r.json(t)["error"].(map[string]any)["code"])
			}
		})
	}
}

func TestCSRFTokenIsPerSession(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(c *Config) { c.LoginAttemptsPerMin = 100 })
	tokA, csrfA := e.session(t)
	tokB, csrfB := e.session(t)
	require.NotEqual(t, csrfA, csrfB)
	h := func(csrf string) map[string]string {
		return map[string]string{CSRFHeader: csrf, "Origin": publicOrigin}
	}
	assert.Equal(t, 200, e.do(call{method: "POST", path: "/api/v1/things", cookie: tokA, headers: h(csrfA)}).Code)
	assert.Equal(t, 403, e.do(call{method: "POST", path: "/api/v1/things", cookie: tokA, headers: h(csrfB)}).Code, "another session's token does not work")
	assert.Equal(t, 200, e.do(call{method: "POST", path: "/api/v1/things", cookie: tokB, headers: h(csrfB)}).Code)
}

func TestLogout(t *testing.T) {
	t.Parallel()
	t.Run("revokes the session and clears the cookie", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		tok, csrf := e.session(t)
		r := e.do(call{method: "POST", path: LogoutPath, cookie: tok, headers: map[string]string{CSRFHeader: csrf, "Origin": publicOrigin}})
		require.Equal(t, 204, r.Code)
		c := r.cookie(e.svc.CookieName())
		require.NotNil(t, c)
		assert.Empty(t, c.Value)
		assert.Less(t, c.MaxAge, 0, "cookie deleted")
		assert.True(t, c.HttpOnly && c.Secure)
		_, err := e.store.AdminSessions().Get(t.Context(), sha(tok), epoch)
		assert.ErrorIs(t, err, store.ErrNotFound)
		assert.Equal(t, 401, e.do(call{path: "/api/v1/things", cookie: tok}).Code)
		assert.Equal(t, 401, e.do(call{path: SessionPath, cookie: tok}).Code)
	})

	t.Run("requires the CSRF token", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		tok, _ := e.session(t)
		r := e.do(call{method: "POST", path: LogoutPath, cookie: tok, headers: map[string]string{"Origin": publicOrigin}})
		assert.Equal(t, 403, r.Code)
		assert.Equal(t, 200, e.do(call{path: "/api/v1/things", cookie: tok}).Code, "session survives a forged logout")
	})

	t.Run("without a session", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		assert.Equal(t, 401, e.do(call{method: "POST", path: LogoutPath, headers: map[string]string{"Origin": publicOrigin}}).Code)
	})

	t.Run("other sessions stay valid", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, func(c *Config) { c.LoginAttemptsPerMin = 100 })
		tokA, csrfA := e.session(t)
		tokB, _ := e.session(t)
		e.do(call{method: "POST", path: LogoutPath, cookie: tokA, headers: map[string]string{CSRFHeader: csrfA, "Origin": publicOrigin}})
		assert.Equal(t, 200, e.do(call{path: "/api/v1/things", cookie: tokB}).Code)
	})
}

// TestAdminHashChangeInvalidatesSessions mirrors what internal/app does at
// startup when sha256(admin.password_hash) changed: every session of the
// default user is deleted at the store level.
func TestAdminHashChangeInvalidatesSessions(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(c *Config) { c.LoginAttemptsPerMin = 100 })
	tokA, _ := e.session(t)
	tokB, _ := e.session(t)
	require.Equal(t, 200, e.do(call{path: "/api/v1/things", cookie: tokA}).Code)

	require.NoError(t, e.store.AdminSessions().DeleteForUser(t.Context(), domainDefaultOwner()))

	assert.Equal(t, 401, e.do(call{path: "/api/v1/things", cookie: tokA}).Code)
	assert.Equal(t, 401, e.do(call{path: "/api/v1/things", cookie: tokB}).Code)
	tok, _ := e.session(t)
	assert.Equal(t, 200, e.do(call{path: "/api/v1/things", cookie: tok}).Code, "a fresh login works afterwards")
}

func TestDisabledAdminAuthenticatesNobody(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tok, _ := e.session(t)
	off := newEnv(t, func(c *Config) { c.Enabled = false })
	assert.Equal(t, 401, off.do(call{path: "/api/v1/things", cookie: tok}).Code)
}

func TestNew_Validation(t *testing.T) {
	t.Parallel()
	st := openStore(t)
	base := Config{Enabled: true, Username: "a", PasswordHash: secrets.Secret(lowCostArgon2(t, "x")), Sessions: st.AdminSessions(), Origin: fakeOrigin{}}

	_, err := New(base)
	require.NoError(t, err)

	bad := base
	bad.PasswordHash = "plaintext-password"
	_, err = New(bad)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "plaintext-password")

	bad = base
	bad.Sessions = nil
	_, err = New(bad)
	require.Error(t, err)

	bad = base
	bad.Origin = nil
	_, err = New(bad)
	require.Error(t, err)

	bad = base
	bad.Username = ""
	_, err = New(bad)
	require.Error(t, err)

	off := base
	off.Enabled, off.PasswordHash = false, ""
	_, err = New(off)
	require.NoError(t, err, "a disabled service needs no hash")
}

type fakeOrigin struct{}

func (fakeOrigin) Check(*http.Request) bool { return true }

func TestPasswordHashes(t *testing.T) {
	t.Parallel()

	t.Run("hash produced by config.HashPassword verifies (real cost)", func(t *testing.T) {
		t.Parallel()
		h, err := config.HashPassword(testPassword)
		require.NoError(t, err)
		require.NoError(t, config.ParsePasswordHash(h))
		ph, err := parseHash(h)
		require.NoError(t, err)
		assert.True(t, ph.verify(testPassword))
		assert.False(t, ph.verify(testPassword+"x"))
		assert.False(t, ph.verify(""))
	})

	t.Run("bcrypt", func(t *testing.T) {
		t.Parallel()
		h := bcryptHash(t, testPassword)
		require.NoError(t, config.ParsePasswordHash(h))
		ph, err := parseHash(h)
		require.NoError(t, err)
		assert.True(t, ph.verify(testPassword))
		assert.False(t, ph.verify("nope"))
	})

	t.Run("rejected hashes agree with the config parser", func(t *testing.T) {
		t.Parallel()
		good := lowCostArgon2(t, "x")
		for name, h := range map[string]string{
			"empty":             "",
			"plaintext":         "hunter2",
			"md5-ish":           "$1$salt$abcdefghijklmnopqrstuv",
			"argon2i":           strings.Replace(good, "argon2id", "argon2i", 1),
			"wrong version":     strings.Replace(good, "v=19", "v=16", 1),
			"memory too large":  strings.Replace(good, "m=64", "m=999999999", 1),
			"time too large":    strings.Replace(good, "t=1", "t=99", 1),
			"threads too large": strings.Replace(good, "p=1", "p=99", 1),
			"zero time":         strings.Replace(good, "t=1", "t=0", 1),
			"truncated":         good[:40],
			"bad base64":        good + "!!",
			"unknown parameter": strings.Replace(good, "p=1", "x=1", 1),
			"bcrypt garbage":    "$2a$10$short",
		} {
			_, err := parseHash(h)
			assert.Error(t, err, name)
			assert.Error(t, config.ParsePasswordHash(h), "config parser also rejects: %s", name)
		}
	})

	t.Run("verification of a mismatching key fails closed", func(t *testing.T) {
		t.Parallel()
		ph := &passwordHash{memory: 64, time: 1, threads: 1, salt: []byte("saltsaltsalt"), key: []byte("0123456789abcdef")}
		assert.False(t, ph.verify("anything"))
	})
}
