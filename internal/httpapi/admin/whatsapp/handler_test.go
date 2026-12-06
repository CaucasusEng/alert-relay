package whatsapp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/secrets"
)

const canaryQR = "2@CANARYREFERENCE0123456789abcdefghij,CANARYnoiseKEY0123456789abcdefghijklmnopqrs=,CANARYidentityKEY0123456789abcdefghijklmnopq=,CANARYadvSECRET0123456789abcdefghijklmnopqrstu="

// stateErr mimics the provider's state errors (ErrorCode drives the mapping).
type stateErr struct{ code, msg string }

func (e *stateErr) Error() string     { return e.msg }
func (e *stateErr) ErrorCode() string { return e.code }

// fakeController is a scripted Controller.
type fakeController struct {
	mu       sync.Mutex
	status   provider.ProviderStatus
	hub      chan provider.PairingEvent // events for WatchPairing / StartPairing subscribers
	pairing  bool
	qr       *provider.PairingEvent
	calls    []string
	err      error
	cancelOK bool
}

func (c *fakeController) record(op string) { c.mu.Lock(); c.calls = append(c.calls, op); c.mu.Unlock() }

func (c *fakeController) called() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.calls...)
}

func (c *fakeController) setStatus(s provider.ProviderStatus) {
	c.mu.Lock()
	c.status = s
	c.mu.Unlock()
}

func (c *fakeController) Status() provider.ProviderStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}

func (c *fakeController) StartPairing(context.Context) (<-chan provider.PairingEvent, error) {
	c.record("pair")
	if c.err != nil {
		return nil, c.err
	}
	return c.hub, nil
}

func (c *fakeController) WatchPairing(context.Context) (<-chan provider.PairingEvent, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.pairing {
		return nil, false
	}
	return c.hub, true
}

func (c *fakeController) LatestQR() (provider.PairingEvent, bool) {
	c.record("qr")
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.qr == nil {
		return provider.PairingEvent{}, false
	}
	return *c.qr, true
}

func (c *fakeController) CancelPairing() bool { c.record("cancel"); return c.cancelOK }

func (c *fakeController) Logout(context.Context) error { c.record("logout"); return c.err }

func (c *fakeController) Repair(context.Context) (<-chan provider.PairingEvent, error) {
	c.record("repair")
	return c.hub, c.err
}

func (c *fakeController) Reconnect(context.Context) error { c.record("reconnect"); return c.err }

// fakeGuard accepts requests carrying the session header (and, for writes, the
// CSRF header) and rejects everything else without calling the handler.
type fakeGuard struct {
	revoked atomic.Bool // simulates logout/expiry of every session
}

func (g *fakeGuard) Session(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-Session") != "ok" || g.revoked.Load() {
			writeError(w, http.StatusUnauthorized, "unauthenticated", "authentication required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (g *fakeGuard) SessionCSRF(next http.Handler) http.Handler {
	return g.Session(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-CSRF") != "ok" {
			writeError(w, http.StatusForbidden, "forbidden_csrf", "csrf check failed")
			return
		}
		next.ServeHTTP(w, r)
	}))
}

type rig struct {
	ctl   *fakeController
	guard *fakeGuard
	h     *Handler
	srv   *httptest.Server
	logs  *lockedBuf
}

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func newRig(t *testing.T, mutate ...func(*Config)) *rig {
	t.Helper()
	ctl := &fakeController{
		hub:    make(chan provider.PairingEvent, 16),
		status: provider.ProviderStatus{State: "disconnected", Detail: "not linked", Since: time.Unix(1700000000, 0), Info: map[string]string{"paired": "false"}},
	}
	logs := &lockedBuf{}
	guard := &fakeGuard{}
	cfg := Config{
		Controller: ctl,
		Guard:      guard,
		Logger:     slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Heartbeat:  20 * time.Millisecond,
		StatusPoll: 20 * time.Millisecond,
	}
	for _, m := range mutate {
		m(&cfg)
	}
	h, err := New(cfg)
	require.NoError(t, err)
	mux := http.NewServeMux()
	h.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(func() { h.Close(); srv.Close() })
	return &rig{ctl: ctl, guard: guard, h: h, srv: srv, logs: logs}
}

func (r *rig) do(t *testing.T, method, path string, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, r.srv.URL+path, nil)
	require.NoError(t, err)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp, b
}

var (
	authed = map[string]string{"X-Test-Session": "ok"}
	authCS = map[string]string{"X-Test-Session": "ok", "X-Test-CSRF": "ok"}
)

func TestRoutesRequireAuthAndNeverTouchTheController(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.ctl.qr = &provider.PairingEvent{Type: provider.PairingQR, Code: secrets.Secret(canaryQR), ExpiresIn: time.Minute}
	r.ctl.pairing = true

	routes := []struct{ method, path string }{
		{"GET", "/api/v1/whatsapp/status"},
		{"GET", "/api/v1/whatsapp/events"},
		{"GET", "/api/v1/whatsapp/qr.png"},
		{"POST", "/api/v1/whatsapp/pair"},
		{"POST", "/api/v1/whatsapp/pair/cancel"},
		{"POST", "/api/v1/whatsapp/logout"},
		{"POST", "/api/v1/whatsapp/repair"},
		{"POST", "/api/v1/whatsapp/reconnect"},
	}
	for _, rt := range routes {
		resp, body := r.do(t, rt.method, rt.path, nil)
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%s %s", rt.method, rt.path)
		assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"), "the rejection is not cacheable either")
		assert.NotContains(t, string(body), "CANARY")
		assert.NotContains(t, string(body), "data:image")
	}
	assert.Empty(t, r.ctl.called(), "nothing reached the controller")

	// Session without CSRF: state-changing routes are refused.
	for _, rt := range routes {
		if rt.method != "POST" {
			continue
		}
		resp, _ := r.do(t, rt.method, rt.path, authed)
		assert.Equal(t, http.StatusForbidden, resp.StatusCode, rt.path)
	}
	assert.Empty(t, r.ctl.called())
}

func TestStatus(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.ctl.setStatus(provider.ProviderStatus{
		State: "connected", Detail: "connected", Since: time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC),
		Info: map[string]string{"paired": "true", "phone": "15550001111"},
	})
	resp, body := r.do(t, "GET", "/api/v1/whatsapp/status", authed)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	assert.Equal(t, "application/json", resp.Header.Get("Content-Type"))
	var got statusBody
	require.NoError(t, json.Unmarshal(body, &got))
	assert.Equal(t, "connected", got.State)
	assert.True(t, got.Paired)
	assert.False(t, got.Pairing)
	assert.Equal(t, "2026-12-04T09:00:00Z", got.Since)
	assert.Equal(t, "15550001111", got.Info["phone"])
}

func TestActionsCallTheController(t *testing.T) {
	t.Parallel()
	tests := []struct {
		path string
		op   string
	}{
		{"/api/v1/whatsapp/pair", "pair"},
		{"/api/v1/whatsapp/logout", "logout"},
		{"/api/v1/whatsapp/repair", "repair"},
		{"/api/v1/whatsapp/reconnect", "reconnect"},
		{"/api/v1/whatsapp/pair/cancel", "cancel"},
	}
	for _, tc := range tests {
		t.Run(tc.op, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.ctl.cancelOK = true
			resp, body := r.do(t, "POST", tc.path, authCS)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
			assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
			assert.Equal(t, []string{tc.op}, r.ctl.called())
			assert.Contains(t, string(body), `"state":"disconnected"`)
		})
	}

	t.Run("cancel with nothing to cancel is not an error", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		_, body := r.do(t, "POST", "/api/v1/whatsapp/pair/cancel", authCS)
		assert.Contains(t, string(body), `"cancelled":false`)
	})
}

func TestErrorMapping(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		err    error
		status int
		code   string
		leaks  string
	}{
		{"conflict", &stateErr{"conflict", "a device is already linked"}, http.StatusConflict, "conflict", ""},
		{"wrapped conflict", fmt.Errorf("outer: %w", &stateErr{"conflict", "x"}), http.StatusConflict, "conflict", ""},
		{"unavailable", &stateErr{"unavailable", "not running"}, http.StatusServiceUnavailable, "unavailable", ""},
		{"internal hides detail", errors.New("db password=hunter2 failed"), http.StatusInternalServerError, "internal", "hunter2"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.ctl.err = tc.err
			for _, path := range []string{"pair", "logout", "repair", "reconnect"} {
				resp, body := r.do(t, "POST", "/api/v1/whatsapp/"+path, authCS)
				assert.Equal(t, tc.status, resp.StatusCode, path)
				var env errorBody
				require.NoError(t, json.Unmarshal(body, &env), string(body))
				assert.Equal(t, tc.code, env.Error.Code)
				assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
				if tc.leaks != "" {
					assert.NotContains(t, string(body), tc.leaks)
				}
			}
		})
	}
}

func TestQRImage(t *testing.T) {
	t.Parallel()
	r := newRig(t)

	resp, body := r.do(t, "GET", "/api/v1/whatsapp/qr.png", authed)
	assert.Equal(t, http.StatusNotFound, resp.StatusCode, "no QR while not pairing")
	assert.Contains(t, string(body), "not_found")
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))

	r.ctl.qr = &provider.PairingEvent{Type: provider.PairingQR, Code: secrets.Secret(canaryQR), ExpiresIn: 17 * time.Second}
	resp, body = r.do(t, "GET", "/api/v1/whatsapp/qr.png", authed)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "image/png", resp.Header.Get("Content-Type"))
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
	assert.Equal(t, "nosniff", resp.Header.Get("X-Content-Type-Options"))
	assert.Equal(t, "17", resp.Header.Get("X-QR-Expires-In"))
	img, err := png.Decode(bytes.NewReader(body))
	require.NoError(t, err)
	assert.Greater(t, img.Bounds().Dx(), 100)
	assert.NotContains(t, r.logs.String(), "CANARY")
}

// sseReader parses a text/event-stream response.
type sseFrame struct {
	Event string
	Data  string
	Raw   string
}

type sseStream struct {
	resp   *http.Response
	frames chan sseFrame
	cancel context.CancelFunc
}

func openSSE(t *testing.T, r *rig, headers map[string]string) *sseStream {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.srv.URL+"/api/v1/whatsapp/events", nil)
	require.NoError(t, err)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	s := &sseStream{resp: resp, frames: make(chan sseFrame, 64), cancel: cancel}
	t.Cleanup(func() { cancel(); _ = resp.Body.Close() })
	go func() {
		defer close(s.frames)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		var f sseFrame
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if f.Event != "" || f.Raw != "" {
					s.frames <- f
				}
				f = sseFrame{}
			case strings.HasPrefix(line, "event: "):
				f.Event = strings.TrimPrefix(line, "event: ")
				f.Raw += line + "\n"
			case strings.HasPrefix(line, "data: "):
				f.Data = strings.TrimPrefix(line, "data: ")
				f.Raw += line + "\n"
			default:
				f.Raw += line + "\n"
			}
		}
	}()
	return s
}

func (s *sseStream) next(t *testing.T, event string) sseFrame {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case f, ok := <-s.frames:
			require.True(t, ok, "stream ended while waiting for %q", event)
			if f.Event == event {
				return f
			}
		case <-deadline:
			t.Fatalf("timed out waiting for event %q", event)
		}
	}
}

func (s *sseStream) requireEnds(t *testing.T) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case _, ok := <-s.frames:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("the stream did not end")
		}
	}
}

func TestSSE_QRThenSuccess(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.ctl.pairing = true
	s := openSSE(t, r, authed)

	assert.Equal(t, http.StatusOK, s.resp.StatusCode)
	assert.Equal(t, "text/event-stream", s.resp.Header.Get("Content-Type"))
	assert.Equal(t, "no-store", s.resp.Header.Get("Cache-Control"))
	assert.Equal(t, "no", s.resp.Header.Get("X-Accel-Buffering"))

	first := s.next(t, "status")
	assert.Contains(t, first.Data, `"state":"disconnected"`)

	r.ctl.hub <- provider.PairingEvent{Type: provider.PairingQR, Code: secrets.Secret(canaryQR), ExpiresIn: 19*time.Second + time.Millisecond}
	qrFrame := s.next(t, "qr")
	var qrBody struct {
		PNG       string `json:"png"`
		ExpiresIn int    `json:"expires_in"`
	}
	require.NoError(t, json.Unmarshal([]byte(qrFrame.Data), &qrBody))
	assert.Equal(t, 20, qrBody.ExpiresIn)
	b64, ok := strings.CutPrefix(qrBody.PNG, "data:image/png;base64,")
	require.True(t, ok)
	raw, err := base64.StdEncoding.DecodeString(b64)
	require.NoError(t, err)
	_, err = png.Decode(bytes.NewReader(raw))
	require.NoError(t, err)
	assert.NotContains(t, qrFrame.Raw, "CANARY", "the payload text is drawn, never sent")

	r.ctl.setStatus(provider.ProviderStatus{State: "connected", Info: map[string]string{"paired": "true"}})
	r.ctl.hub <- provider.PairingEvent{Type: provider.PairingSuccess}
	s.next(t, "success")
	close(r.ctl.hub) // the session finished
	// The final status is reported, then the stream ends.
	s.requireEnds(t)
	assert.NotContains(t, r.logs.String(), "CANARY")
	assert.NotContains(t, r.logs.String(), b64[:40], "no image data in logs")
	assert.Eventually(t, func() bool { return r.h.ActiveStreams() == 0 }, 5*time.Second, time.Millisecond)
}

func TestSSE_TimeoutAndErrorEvents(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ev   provider.PairingEvent
		want string
		msg  string
	}{
		{"timeout", provider.PairingEvent{Type: provider.PairingTimeout}, "timeout", "timed out"},
		{"error", provider.PairingEvent{Type: provider.PairingError, Err: "pairing cancelled"}, "error", "pairing cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.ctl.pairing = true
			s := openSSE(t, r, authed)
			s.next(t, "status")
			r.ctl.hub <- provider.PairingEvent{Type: provider.PairingQR, Code: secrets.Secret(canaryQR), ExpiresIn: time.Minute}
			s.next(t, "qr")
			r.ctl.hub <- tc.ev
			f := s.next(t, tc.want)
			assert.Contains(t, f.Data, tc.msg)
			close(r.ctl.hub)
			s.requireEnds(t)
			assert.NotContains(t, r.logs.String(), "CANARY")
		})
	}
}

func TestSSE_UnauthenticatedGetsNoStream(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.ctl.pairing = true
	r.ctl.hub <- provider.PairingEvent{Type: provider.PairingQR, Code: secrets.Secret(canaryQR), ExpiresIn: time.Minute}
	resp, body := r.do(t, "GET", "/api/v1/whatsapp/events", nil)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	assert.NotContains(t, resp.Header.Get("Content-Type"), "event-stream")
	assert.NotContains(t, string(body), "data:image")
}

func TestSSE_StatusChangesAndHeartbeatWithoutPairing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s := openSSE(t, r, authed)
	s.next(t, "status")
	r.ctl.setStatus(provider.ProviderStatus{State: "connected", Info: map[string]string{"paired": "true"}})
	f := s.next(t, "status")
	assert.Contains(t, f.Data, `"state":"connected"`)

	// A comment heartbeat keeps the stream open.
	deadline := time.After(5 * time.Second)
	for {
		select {
		case f := <-s.frames:
			if strings.Contains(f.Raw, ": ping") {
				return
			}
		case <-deadline:
			t.Fatal("no heartbeat")
		}
	}
}

func TestSSE_AttachesWhenPairingStartsLater(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s := openSSE(t, r, authed)
	s.next(t, "status")
	r.ctl.mu.Lock()
	r.ctl.pairing = true
	r.ctl.mu.Unlock()
	r.ctl.hub <- provider.PairingEvent{Type: provider.PairingQR, Code: secrets.Secret(canaryQR), ExpiresIn: time.Minute}
	s.next(t, "qr")
}

func TestSSE_ClientDisconnectReleasesTheStream(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s := openSSE(t, r, authed)
	s.next(t, "status")
	assert.Equal(t, 1, r.h.ActiveStreams())
	s.cancel()
	assert.Eventually(t, func() bool { return r.h.ActiveStreams() == 0 }, 5*time.Second, time.Millisecond)
}

func TestSSE_StreamLimitAndShutdown(t *testing.T) {
	t.Parallel()
	r := newRig(t, func(c *Config) { c.MaxStreams = 2 })
	a := openSSE(t, r, authedAs("a"))
	b := openSSE(t, r, authedAs("b"))
	a.next(t, "status")
	b.next(t, "status")

	resp, body := r.do(t, "GET", "/api/v1/whatsapp/events", authedAs("c"))
	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	assert.Equal(t, "5", resp.Header.Get("Retry-After"))
	assert.Contains(t, string(body), "unavailable")
	assert.Equal(t, 2, r.h.ActiveStreams(), "a refused stream does not leak a slot")

	r.h.Close()
	a.requireEnds(t)
	b.requireEnds(t)
	assert.Eventually(t, func() bool { return r.h.ActiveStreams() == 0 }, 5*time.Second, time.Millisecond)
}

func authedAs(cookie string) map[string]string {
	return map[string]string{"X-Test-Session": "ok", "Cookie": "session=" + cookie}
}

func TestSSE_PerSessionLimit(t *testing.T) {
	t.Parallel()
	r := newRig(t, func(c *Config) { c.MaxStreamsPerSession = 2 })
	a1 := openSSE(t, r, authedAs("a"))
	a2 := openSSE(t, r, authedAs("a"))
	a1.next(t, "status")
	a2.next(t, "status")

	resp, _ := r.do(t, "GET", "/api/v1/whatsapp/events", authedAs("a"))
	assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, "third stream of one session")

	// Another session is unaffected, and a slot frees up when a stream ends.
	b := openSSE(t, r, authedAs("b"))
	b.next(t, "status")
	a1.cancel()
	require.Eventually(t, func() bool { return r.h.ActiveStreams() == 2 }, 5*time.Second, time.Millisecond)
	a3 := openSSE(t, r, authedAs("a"))
	a3.next(t, "status")
}

// Regression for: an open stream must end once its
// session is no longer valid.
func TestSSE_ClosesWhenSessionEnds(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.ctl.pairing = true
	s := openSSE(t, r, authed)
	s.next(t, "status")

	r.guard.revoked.Store(true) // logout / expiry / password change
	f := s.next(t, "closed")
	assert.Contains(t, f.Data, "session_ended")
	s.requireEnds(t)

	// A QR published afterwards is never delivered.
	r.ctl.hub <- provider.PairingEvent{Type: provider.PairingQR, Code: secrets.Secret(canaryQR), ExpiresIn: time.Minute}
	assert.Eventually(t, func() bool { return r.h.ActiveStreams() == 0 }, 5*time.Second, time.Millisecond)
	assert.NotContains(t, r.logs.String(), "CANARY")
}

func TestNew_RequiresControllerAndGuard(t *testing.T) {
	t.Parallel()
	_, err := New(Config{})
	require.Error(t, err)
	_, err = New(Config{Controller: &fakeController{}})
	require.Error(t, err)
	_, err = New(Config{Guard: &fakeGuard{}})
	require.Error(t, err)
}
