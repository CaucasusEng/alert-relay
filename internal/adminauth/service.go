// Package adminauth implements admin authentication: login with argon2id or
// bcrypt verification, server-side sessions, CSRF and Origin checks, login
// rate limiting and the session middleware.
//
// Concurrency: Service is safe for concurrent use. Its only mutable state is
// inside the limiters (internal/ratelimit) and the hash-verification semaphore.
package adminauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/ratelimit"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// Cookie names: the __Host- prefix requires Secure, Path=/ and no Domain.
const (
	CookieNameSecure = "__Host-ar_session"
	CookieNamePlain  = "ar_session"

	// CSRFHeader carries the per-session CSRF token on every mutating request.
	CSRFHeader = "X-CSRF-Token"

	// Route paths of the auth endpoints.
	LoginPath   = "/api/v1/auth/login"
	LogoutPath  = "/api/v1/auth/logout"
	SessionPath = "/api/v1/auth/session"

	// MaxConcurrentHashes bounds simultaneous password verifications (memory DoS guard).
	MaxConcurrentHashes = 4
	// GlobalLoginFactor multiplies the per-IP rate to get the global failure budget.
	GlobalLoginFactor = 6
	// UserSoftFactor multiplies the per-IP rate to get the username-only failure budget.
	UserSoftFactor = 2
	// TouchInterval is the minimum spacing of last_seen_at updates.
	TouchInterval = time.Minute

	tokenBytes   = 32
	maxLoginBody = 4096
	maxUserAgent = 256
)

// Origin decides whether a request comes from an allowed origin.
// middleware.OriginChecker satisfies it.
type Origin interface {
	Check(r *http.Request) bool
}

// Metrics is the subset of metrics.Recorder used here.
type Metrics interface {
	RateLimitRejection(scope string)
}

// Config configures a Service. It mirrors the admin.* keys.
type Config struct {
	// Enabled is admin.enabled; when false Login answers 404 and nothing authenticates.
	Enabled bool
	// Username is admin.username.
	Username string
	// PasswordHash is admin.password_hash (argon2id PHC or bcrypt).
	PasswordHash secrets.Secret
	// SessionTTL is admin.session_ttl, the absolute session lifetime.
	SessionTTL time.Duration
	// IdleTimeout is admin.idle_timeout, the sliding idle limit.
	IdleTimeout time.Duration
	// CookieSecure is admin.cookie_secure; it also selects the __Host- cookie name.
	CookieSecure bool
	// LoginAttemptsPerMin is admin.login_attempts_per_min (burst equal).
	LoginAttemptsPerMin int
	// OwnerID is the user id sessions belong to (default domain.DefaultOwnerID).
	OwnerID string

	// Sessions is the session store (store.Store.AdminSessions()).
	Sessions store.SessionRepo
	// Origin is the Origin/Referer check; required.
	Origin Origin
	// Metrics may be nil.
	Metrics Metrics
	// Logger may be nil (slog.Default).
	Logger *slog.Logger
	// ClientIP resolves the client address; the peer address when nil.
	ClientIP func(*http.Request) string
	// Now is the clock (default time.Now).
	Now func() time.Time
}

// Service is the admin authentication service.
type Service struct {
	cfg  Config
	hash *passwordHash
	log  *slog.Logger

	userDigest [sha256.Size]byte
	sem        chan struct{}

	// ipLimiter counts every attempt per client key; the throttles count failed
	// attempts only: pairThrottle per (username, client) is a hard block,
	// userSoft per username and globalFail overall are soft (see Login).
	ipLimiter    *ratelimit.Keyed
	pairThrottle *ratelimit.FailureThrottle
	userSoft     *ratelimit.FailureThrottle
	globalFail   *ratelimit.FailureThrottle
	known        *knownAddrs

	// verify checks a password against the configured hash; replaceable in
	// package tests to count invocations.
	verify func(password string) bool
}

// New validates cfg and builds the service.
func New(cfg Config) (*Service, error) {
	switch {
	case cfg.Sessions == nil:
		return nil, errors.New("adminauth: Sessions is required")
	case cfg.Origin == nil:
		return nil, errors.New("adminauth: Origin is required")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.OwnerID == "" {
		cfg.OwnerID = domain.DefaultOwnerID
	}
	if cfg.LoginAttemptsPerMin < 1 {
		cfg.LoginAttemptsPerMin = 10
	}
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = 12 * time.Hour
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = 2 * time.Hour
	}
	if cfg.ClientIP == nil {
		cfg.ClientIP = peerIP
	}
	s := &Service{cfg: cfg, log: cfg.Logger, sem: make(chan struct{}, MaxConcurrentHashes)}
	if s.log == nil {
		s.log = slog.Default()
	}
	s.log = s.log.With(slog.String("component", "adminauth"))
	if cfg.Enabled {
		h, err := parseHash(cfg.PasswordHash.Reveal())
		if err != nil {
			return nil, err
		}
		if cfg.Username == "" {
			return nil, errors.New("adminauth: Username is required when enabled")
		}
		s.hash = h
		s.verify = h.verify
	}
	s.userDigest = sha256.Sum256([]byte(cfg.Username))
	perMin := cfg.LoginAttemptsPerMin
	s.ipLimiter = ratelimit.NewPerMinute(perMin, cfg.Now)
	s.pairThrottle = ratelimit.NewFailureThrottle(perMin, cfg.Now)
	s.userSoft = ratelimit.NewFailureThrottle(perMin*UserSoftFactor, cfg.Now)
	s.globalFail = ratelimit.NewFailureThrottle(perMin*GlobalLoginFactor, cfg.Now)
	s.known = newKnownAddrs()
	return s, nil
}

// Janitors returns the limiters that need a periodic Evict (run
// Keyed.Janitor for each under the app's WaitGroup).
func (s *Service) Janitors() []*ratelimit.Keyed {
	return []*ratelimit.Keyed{s.ipLimiter, s.pairThrottle.Keyed(), s.userSoft.Keyed(), s.globalFail.Keyed()}
}

// CookieName is the session cookie name in effect.
func (s *Service) CookieName() string {
	if s.cfg.CookieSecure {
		return CookieNameSecure
	}
	return CookieNamePlain
}

// Principal is the authenticated admin of a request.
type Principal struct {
	UserID   string
	Username string
	// SessionID is hex(sha256(cookie token)), the store key. The token itself is
	// never exposed.
	SessionID string
	// CSRFToken is the per-session token the client must echo in X-CSRF-Token.
	CSRFToken string
	// ExpiresAt is the absolute end of the session.
	ExpiresAt time.Time
}

type ctxKey struct{}

// PrincipalFrom returns the authenticated principal stored by Require.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(ctxKey{}).(Principal)
	return p, ok
}

// ContextWithPrincipal returns ctx carrying p (used by Require; exposed for tests of other packages).
func ContextWithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

// Errors returned by Authenticate.
var (
	// ErrUnauthenticated: no, unknown, expired or idle session.
	ErrUnauthenticated = errors.New("adminauth: unauthenticated")
)

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func newToken() (string, error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// plausibleToken is a cheap shape check so garbage cookies never reach the store.
func plausibleToken(t string) bool {
	return len(t) == base64.RawURLEncoding.EncodedLen(tokenBytes)
}

// Authenticate resolves the session cookie of r. It enforces the absolute
// expiry (the store row) and the sliding idle timeout, and touches
// last_seen_at at most once per TouchInterval. Failures other than a
// store outage return ErrUnauthenticated; an outage returns the store error.
func (s *Service) Authenticate(ctx context.Context, r *http.Request) (Principal, error) {
	if !s.cfg.Enabled {
		return Principal{}, ErrUnauthenticated
	}
	c, err := r.Cookie(s.CookieName())
	if err != nil || !plausibleToken(c.Value) {
		return Principal{}, ErrUnauthenticated
	}
	id := hashToken(c.Value)
	now := s.cfg.Now()
	sess, err := s.cfg.Sessions.Get(ctx, id, now)
	if errors.Is(err, store.ErrNotFound) {
		return Principal{}, ErrUnauthenticated
	}
	if err != nil {
		return Principal{}, fmt.Errorf("load session: %w", err)
	}
	if !now.Before(sess.ExpiresAt) || now.Sub(sess.LastSeenAt) > s.cfg.IdleTimeout {
		_ = s.cfg.Sessions.Delete(context.WithoutCancel(ctx), id)
		return Principal{}, ErrUnauthenticated
	}
	if now.Sub(sess.LastSeenAt) >= TouchInterval {
		// The absolute expiry never slides: keep the stored ExpiresAt.
		if err := s.cfg.Sessions.Touch(ctx, id, now, sess.ExpiresAt); err != nil && !errors.Is(err, store.ErrNotFound) {
			s.log.Warn("session touch failed", slog.Any("err", err))
		}
	}
	return Principal{
		UserID: sess.UserID, Username: s.cfg.Username, SessionID: id,
		CSRFToken: sess.CSRFToken, ExpiresAt: sess.ExpiresAt,
	}, nil
}

// checkCSRF verifies the synchronizer token (constant time) and the Origin
// check for a mutating request.
func (s *Service) checkCSRF(r *http.Request, p Principal) bool {
	got := sha256.Sum256([]byte(r.Header.Get(CSRFHeader)))
	want := sha256.Sum256([]byte(p.CSRFToken))
	tokenOK := subtle.ConstantTimeCompare(got[:], want[:]) == 1 && p.CSRFToken != ""
	originOK := s.cfg.Origin.Check(r)
	return tokenOK && originOK
}

func isSafeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

func peerIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

func sessionRow(idHash, userID, csrf string, now, expires time.Time, ip, ua string) domain.AdminSession {
	return domain.AdminSession{
		IDHash: idHash, UserID: userID, CSRFToken: csrf,
		CreatedAt: now, LastSeenAt: now, ExpiresAt: expires, RemoteIP: ip, UserAgent: ua,
	}
}
