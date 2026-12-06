package adminauth

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/bcrypt"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/httpapi/middleware"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/store/sqlite"
)

const (
	testUser     = "admin"
	testPassword = "correct horse battery staple"
	publicOrigin = "https://relay.example.com"
)

var epoch = time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// lowCostArgon2 builds a valid argon2id PHC string with test-sized parameters.
func lowCostArgon2(t testing.TB, password string) string {
	t.Helper()
	salt := []byte("0123456789abcdef")
	key := argon2.IDKey([]byte(password), salt, 1, 64, 1, 32)
	enc := base64.RawStdEncoding
	return "$argon2id$v=19$m=64,t=1,p=1$" + enc.EncodeToString(salt) + "$" + enc.EncodeToString(key)
}

func bcryptHash(t testing.TB, password string) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte(password), 10)
	require.NoError(t, err)
	return string(h)
}

func openStore(t *testing.T) *sqlite.Store {
	t.Helper()
	dir, err := os.MkdirTemp("", "alert-relay-adminauth-*")
	require.NoError(t, err)
	st, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(dir, "t.db"), Migrate: true})
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = st.Close()
		deadline := time.Now().Add(5 * time.Second)
		for os.RemoveAll(dir) != nil && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
	})
	_, err = st.Users().EnsureDefault(t.Context(), testUser)
	require.NoError(t, err)
	return st
}

type env struct {
	svc   *Service
	store *sqlite.Store
	clock *fakeClock
	logs  *bytes.Buffer
	h     http.Handler
}

type envOpt func(*Config)

func newEnv(t *testing.T, opts ...envOpt) *env {
	t.Helper()
	st := openStore(t)
	clock := &fakeClock{t: epoch}
	oc, err := middleware.NewOriginChecker(publicOrigin, nil)
	require.NoError(t, err)
	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewJSONHandler(&syncWriter{w: logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	cfg := Config{
		Enabled: true, Username: testUser, PasswordHash: secrets.Secret(lowCostArgon2(t, testPassword)),
		SessionTTL: 12 * time.Hour, IdleTimeout: 2 * time.Hour, CookieSecure: true, LoginAttemptsPerMin: 5,
		Sessions: st.AdminSessions(), Origin: oc, Logger: logger, Now: clock.Now,
	}
	for _, o := range opts {
		o(&cfg)
	}
	svc, err := New(cfg)
	require.NoError(t, err)

	mux := http.NewServeMux()
	svc.Register(mux)
	mux.Handle("GET /api/v1/things", svc.Require(echoPrincipal()))
	mux.Handle("POST /api/v1/things", svc.Require(echoPrincipal()))
	mux.Handle("DELETE /api/v1/things", svc.Require(echoPrincipal()))
	mux.Handle("GET /endpoints", svc.RequirePage("/login")(echoPrincipal()))
	h := middleware.RequestID(logger)(mux)
	return &env{svc: svc, store: st, clock: clock, logs: logs, h: h}
}

func echoPrincipal() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := PrincipalFrom(r.Context())
		if !ok {
			http.Error(w, "no principal", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"user": p.Username, "user_id": p.UserID})
	})
}

type syncWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

type resp struct {
	Code    int
	Body    string
	Headers http.Header
	cookies []*http.Cookie
}

func (r resp) cookie(name string) *http.Cookie {
	for _, c := range r.cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func (r resp) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(r.Body), &m), r.Body)
	return m
}

type call struct {
	method  string
	path    string
	body    string
	headers map[string]string
	cookie  string // session cookie value to send
	remote  string
}

func (e *env) do(c call) resp {
	method := c.method
	if method == "" {
		method = http.MethodGet
	}
	r := httptest.NewRequest(method, c.path, strings.NewReader(c.body))
	r.RemoteAddr = "203.0.113.10:5000"
	if c.remote != "" {
		r.RemoteAddr = c.remote
	}
	for k, v := range c.headers {
		r.Header.Set(k, v)
	}
	if c.cookie != "" {
		r.AddCookie(&http.Cookie{Name: e.svc.CookieName(), Value: c.cookie})
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, r)
	res := rec.Result()
	return resp{Code: rec.Code, Body: rec.Body.String(), Headers: rec.Header(), cookies: res.Cookies()}
}

func loginBody(user, pass string) string {
	b, _ := json.Marshal(map[string]string{"username": user, "password": pass})
	return string(b)
}

func jsonOrigin() map[string]string {
	return map[string]string{"Content-Type": "application/json", "Origin": publicOrigin}
}

func (e *env) login(user, pass string) resp {
	return e.do(call{method: http.MethodPost, path: LoginPath, body: loginBody(user, pass), headers: jsonOrigin()})
}

// session logs in and returns the cookie value and CSRF token.
func (e *env) session(t *testing.T) (token, csrf string) {
	t.Helper()
	r := e.login(testUser, testPassword)
	require.Equal(t, http.StatusOK, r.Code, r.Body)
	c := r.cookie(e.svc.CookieName())
	require.NotNil(t, c)
	return c.Value, r.json(t)["csrf_token"].(string)
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func domainDefaultOwner() string { return domain.DefaultOwnerID }

// remoteN returns a distinct documentation-range client address.
func remoteN(n int) string { return "198.51.100." + itoa(n) + ":1" }

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
