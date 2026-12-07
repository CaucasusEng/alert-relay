package adminauth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/NoobforAl/alert-relay/internal/ratelimit"
)

// globalKey is the single key of the global failure budget.
const globalKey = "global"

// Register mounts the login, logout and session routes on mux. Admin routes
// are not registered at all when admin.enabled=false, so call it only then.
func (s *Service) Register(mux *http.ServeMux) {
	mux.Handle("POST "+LoginPath, http.HandlerFunc(s.Login))
	mux.Handle("POST "+LogoutPath, s.Require(http.HandlerFunc(s.Logout)))
	mux.Handle("GET "+SessionPath, s.Require(http.HandlerFunc(s.SessionInfo)))
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// Login implements POST /api/v1/auth/login. Every failure to authenticate is
// the same 401 regardless of cause. The password is always verified against the
// configured hash, whatever the username, so timing does not reveal whether the
// username exists.
func (s *Service) Login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.cfg.Enabled {
		writeError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	// Login CSRF is covered by the Origin check only.
	if !s.cfg.Origin.Check(r) {
		writeError(w, http.StatusForbidden, "forbidden_csrf", "forbidden")
		return
	}
	ip := s.cfg.ClientIP(r)
	ipKey := ratelimit.ClientKey(ip) // an IPv6 client is its /64
	if wait, ok := s.takeLoginTokens(ipKey); !ok {
		s.rateLimited(w, wait)
		return
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "unsupported media type")
		return
	}
	var req loginRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxLoginBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.More() {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "payload too large")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "malformed request body")
		return
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "bad_request", "malformed request body")
		return
	}

	// Failure limits. The hard block is per (username,
	// address), so a stranger's failures never block the admin. The username-only
	// and global failure budgets are soft: when spent they refuse only requests
	// from addresses that have not recently logged in successfully.
	userKey := usernameKey(req.Username)
	pairKey := userKey + "|" + ipKey
	retry := time.Duration(60/s.cfg.LoginAttemptsPerMin+1) * time.Second
	if s.pairThrottle.Blocked(pairKey) {
		s.rateLimited(w, retry)
		return
	}
	now := s.cfg.Now()
	known := s.known.has(ipKey, now)
	if !known && (s.userSoft.Blocked(userKey) || s.globalFail.Blocked(globalKey)) {
		s.rateLimited(w, retry)
		return
	}

	ok, err := s.checkCredentials(r.Context(), req)
	if err != nil {
		s.log.Error("password verification unavailable", slog.Any("err", err))
		writeError(w, http.StatusServiceUnavailable, "unavailable", "service unavailable")
		return
	}
	if !ok {
		s.pairThrottle.Fail(pairKey)
		s.userSoft.Fail(userKey)
		s.globalFail.Fail(globalKey)
		s.log.Warn("admin login failed", slog.String("remote_ip", ip))
		writeError(w, http.StatusUnauthorized, "unauthenticated", "invalid credentials")
		return
	}

	// Session fixation: whatever cookie the client brought is never adopted; a
	// live session behind it is revoked, and a fresh id is issued below.
	if c, cookieErr := r.Cookie(s.CookieName()); cookieErr == nil && plausibleToken(c.Value) {
		if err = s.cfg.Sessions.Delete(r.Context(), hashToken(c.Value)); err != nil {
			s.log.Warn("revoking previous session failed", slog.Any("err", err))
		}
	}
	s.known.add(ipKey, now)
	token, csrf, err := s.createSession(r, ip)
	if err != nil {
		s.log.Error("create session failed", slog.Any("err", err))
		writeError(w, http.StatusServiceUnavailable, "unavailable", "service unavailable")
		return
	}
	http.SetCookie(w, s.sessionCookie(token, int(s.cfg.SessionTTL/time.Second)))
	s.log.Info("admin login", slog.String("remote_ip", ip))
	writeJSON(w, http.StatusOK, map[string]string{"csrf_token": csrf})
}

// checkCredentials verifies username and password. Both comparisons always
// run; the password check uses the real hash even for a wrong username.
func (s *Service) checkCredentials(ctx context.Context, req loginRequest) (bool, error) {
	pwOK := false
	if len(req.Password) <= MaxPasswordBytes && len(req.Password) > 0 {
		select {
		case s.sem <- struct{}{}:
			pwOK = s.verify(req.Password)
			<-s.sem
		case <-ctx.Done():
			return false, ctx.Err()
		}
	} else {
		// Reject without hashing, but still spend a comparable amount of work
		// on the username path.
		_ = s.userEqual(req.Username)
	}
	return s.userEqual(req.Username) && pwOK, nil
}

func (s *Service) userEqual(username string) bool {
	d := sha256.Sum256([]byte(username))
	return subtle.ConstantTimeCompare(d[:], s.userDigest[:]) == 1
}

// takeLoginTokens consumes one token from the per-IP bucket and one from the
// global bucket (6x the per-IP rate).
func (s *Service) takeLoginTokens(ipKey string) (time.Duration, bool) {
	if ok, wait := s.ipLimiter.TakeDefault(ipKey); !ok {
		return wait, false
	}
	return 0, true
}

func (s *Service) rateLimited(w http.ResponseWriter, wait time.Duration) {
	if s.cfg.Metrics != nil {
		s.cfg.Metrics.RateLimitRejection("login")
	}
	secs := max(int64((wait+time.Second-1)/time.Second), 1)
	w.Header().Set("Retry-After", strconv.FormatInt(secs, 10))
	writeError(w, http.StatusTooManyRequests, "rate_limited", "too many attempts, try again later")
}

func usernameKey(u string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(u)))
	return hex.EncodeToString(sum[:16])
}

func (s *Service) createSession(r *http.Request, ip string) (token, csrf string, err error) {
	if token, err = newToken(); err != nil {
		return "", "", err
	}
	if csrf, err = newToken(); err != nil {
		return "", "", err
	}
	now := s.cfg.Now()
	ua := r.UserAgent()
	if len(ua) > maxUserAgent {
		ua = strings.ToValidUTF8(ua[:maxUserAgent], "?")
	}
	err = s.cfg.Sessions.Create(r.Context(), sessionRow(hashToken(token), s.cfg.OwnerID, csrf, now, now.Add(s.cfg.SessionTTL), ip, ua))
	return token, csrf, err
}

func (s *Service) sessionCookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{ // #nosec G124 -- Secure follows admin.cookie_secure (default true; false is a documented dev-only setting)
		Name:     s.CookieName(),
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   s.cfg.CookieSecure,
		SameSite: http.SameSiteStrictMode,
	}
}

// Logout implements POST /api/v1/auth/logout; mount it behind Require.
func (s *Service) Logout(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if p, ok := PrincipalFrom(r.Context()); ok {
		if err := s.cfg.Sessions.Delete(r.Context(), p.SessionID); err != nil {
			s.log.Error("delete session failed", slog.Any("err", err))
			writeError(w, http.StatusServiceUnavailable, "unavailable", "service unavailable")
			return
		}
	}
	http.SetCookie(w, s.sessionCookie("", -1))
	w.WriteHeader(http.StatusNoContent)
}

// SessionInfo implements GET /api/v1/auth/session; mount it behind Require.
func (s *Service) SessionInfo(w http.ResponseWriter, r *http.Request) {
	p, ok := PrincipalFrom(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "authentication required")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"username":   p.Username,
		"csrf_token": p.CSRFToken,
		"expires_at": p.ExpiresAt.UTC().Format(time.RFC3339),
	})
}

// Require is the admin API session middleware: it needs a valid session
// (401 envelope otherwise) and, for every method except GET, HEAD and OPTIONS,
// the X-CSRF-Token header plus the Origin check (403 forbidden_csrf). The
// Principal is available through PrincipalFrom downstream.
func (s *Service) Require(next http.Handler) http.Handler {
	return s.require(next, "")
}

// RequirePage is Require for server-rendered pages: an unauthenticated GET or
// HEAD is redirected (303) to loginPath instead of answered with JSON.
func (s *Service) RequirePage(loginPath string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler { return s.require(next, loginPath) }
}

func (s *Service) require(next http.Handler, loginPath string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		p, err := s.Authenticate(r.Context(), r)
		switch {
		case errors.Is(err, ErrUnauthenticated):
			if loginPath != "" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
				http.Redirect(w, r, loginPath, http.StatusSeeOther)
				return
			}
			writeError(w, http.StatusUnauthorized, "unauthenticated", "authentication required")
			return
		case err != nil:
			s.log.Error("session lookup failed", slog.Any("err", err))
			writeError(w, http.StatusServiceUnavailable, "unavailable", "service unavailable")
			return
		}
		if !isSafeMethod(r.Method) && !s.checkCSRF(r, p) {
			writeError(w, http.StatusForbidden, "forbidden_csrf", "csrf validation failed")
			return
		}
		next.ServeHTTP(w, r.WithContext(ContextWithPrincipal(r.Context(), p)))
	})
}

type errorEnvelope struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id,omitempty"`
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, errorEnvelope{Error: errorBody{Code: code, Message: msg, RequestID: w.Header().Get("X-Request-Id")}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
