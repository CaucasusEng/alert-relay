package whatsapp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"rsc.io/qr"

	"github.com/NoobforAl/alert-relay/internal/logging"
	"github.com/NoobforAl/alert-relay/internal/provider"
)

// Defaults for Config.
const (
	// DefaultMaxStreams is the number of concurrent SSE streams per instance.
	DefaultMaxStreams = 5
	// DefaultMaxStreamsPerSession is the SSE stream cap of one admin session.
	DefaultMaxStreamsPerSession = 2
	// DefaultHeartbeat keeps proxies from closing an idle SSE stream.
	DefaultHeartbeat = 15 * time.Second
	// DefaultStatusPoll is how often the stream checks for a status change.
	DefaultStatusPoll = time.Second

	// qrScale is the pixel size of one QR module in the PNG.
	qrScale = 8
	// requestIDHeader is set by the request-id middleware.
	requestIDHeader = "X-Request-Id"
)

// Controller is what the handlers need from the WhatsApp provider. The
// provider/whatsapp Provider satisfies it.
type Controller interface {
	// Status is provider.Lifecycle.Status.
	Status() provider.ProviderStatus
	// StartPairing starts or attaches to the single pairing session
	// (provider.Pairing.StartPairing).
	StartPairing(ctx context.Context) (<-chan provider.PairingEvent, error)
	// WatchPairing attaches to the running session without starting one.
	WatchPairing(ctx context.Context) (<-chan provider.PairingEvent, bool)
	// LatestQR returns the QR currently on offer.
	LatestQR() (provider.PairingEvent, bool)
	// CancelPairing cancels the active session and reports whether one ran.
	CancelPairing() bool
	// Logout is provider.Pairing.Logout.
	Logout(ctx context.Context) error
	// Repair is Logout (when linked) followed by StartPairing.
	Repair(ctx context.Context) (<-chan provider.PairingEvent, error)
	// Reconnect is the manual reconnect after stream_replaced / client_outdated.
	Reconnect(ctx context.Context) error
}

// Guard is the authentication middleware supplied by the caller (admin auth).
// Session requires a valid admin session; SessionCSRF additionally
// enforces the CSRF token and same-origin check for state-changing requests.
// Both must answer failures themselves (401 / 403 with the admin error
// envelope) without calling next.
type Guard interface {
	Session(next http.Handler) http.Handler
	SessionCSRF(next http.Handler) http.Handler
}

// Config configures New.
type Config struct {
	Controller Controller // required
	Guard      Guard      // required
	Logger     *slog.Logger
	// MaxStreams bounds concurrent SSE streams (default 5).
	MaxStreams int
	// Heartbeat is the SSE comment interval (default 15s).
	Heartbeat time.Duration
	// StatusPoll is the SSE status and session re-validation interval (default 1s).
	StatusPoll time.Duration
	// MaxStreamsPerSession bounds concurrent SSE streams of one admin session
	// (default 2).
	MaxStreamsPerSession int
}

// Handler serves the WhatsApp admin routes.
type Handler struct {
	ctl        Controller
	guard      Guard
	log        *slog.Logger
	maxStreams int32
	heartbeat  time.Duration
	poll       time.Duration

	maxPerSession int
	probe         http.Handler // guard.Session around a no-op: re-validates a session

	streams    atomic.Int32
	perSession map[string]int // sha256(Cookie header) -> open streams
	sessMu     sync.Mutex
	done       chan struct{}
	doneOnce   sync.Once
}

// New validates cfg and builds the handler.
func New(cfg Config) (*Handler, error) {
	if cfg.Controller == nil || cfg.Guard == nil {
		return nil, errors.New("admin/whatsapp: Controller and Guard are required")
	}
	h := &Handler{
		ctl:        cfg.Controller,
		guard:      cfg.Guard,
		log:        cfg.Logger,
		maxStreams: int32(min(cfg.MaxStreams, 1<<20)), //nolint:gosec // clamped above
		heartbeat:  cfg.Heartbeat,
		poll:       cfg.StatusPoll,
		done:       make(chan struct{}),

		maxPerSession: cfg.MaxStreamsPerSession,
		perSession:    make(map[string]int),
	}
	h.probe = cfg.Guard.Session(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if ok, _ := r.Context().Value(probeKey{}).(*bool); ok != nil {
			*ok = true
		}
	}))
	if h.log == nil {
		h.log = slog.New(slog.DiscardHandler)
	}
	if h.maxStreams <= 0 {
		h.maxStreams = DefaultMaxStreams
	}
	if h.heartbeat <= 0 {
		h.heartbeat = DefaultHeartbeat
	}
	if h.poll <= 0 {
		h.poll = DefaultStatusPoll
	}
	if h.maxPerSession <= 0 {
		h.maxPerSession = DefaultMaxStreamsPerSession
	}
	return h, nil
}

// Close ends every open SSE stream (call it at shutdown, before the HTTP
// server's Shutdown, which would otherwise wait for them).
func (h *Handler) Close() { h.doneOnce.Do(func() { close(h.done) }) }

// ActiveStreams returns the number of open SSE streams.
func (h *Handler) ActiveStreams() int { return int(h.streams.Load()) }

// Register adds the routes to mux:
//
//	GET  /api/v1/whatsapp/status       session
//	GET  /api/v1/whatsapp/events       session   (SSE)
//	GET  /api/v1/whatsapp/qr.png       session   (current QR as PNG)
//	POST /api/v1/whatsapp/pair         session + CSRF
//	POST /api/v1/whatsapp/pair/cancel  session + CSRF
//	POST /api/v1/whatsapp/logout       session + CSRF
//	POST /api/v1/whatsapp/repair       session + CSRF
//	POST /api/v1/whatsapp/reconnect    session + CSRF
//
// Every response carries Cache-Control: no-store, including the guard's own
// rejections.
func (h *Handler) Register(mux *http.ServeMux) {
	read := func(f http.HandlerFunc) http.Handler { return noStore(h.guard.Session(f)) }
	write := func(f http.HandlerFunc) http.Handler { return noStore(h.guard.SessionCSRF(f)) }
	mux.Handle("GET /api/v1/whatsapp/status", read(h.status))
	mux.Handle("GET /api/v1/whatsapp/events", read(h.events))
	mux.Handle("GET /api/v1/whatsapp/qr.png", read(h.qrPNG))
	mux.Handle("POST /api/v1/whatsapp/pair", write(h.pair))
	mux.Handle("POST /api/v1/whatsapp/pair/cancel", write(h.cancel))
	mux.Handle("POST /api/v1/whatsapp/logout", write(h.logout))
	mux.Handle("POST /api/v1/whatsapp/repair", write(h.repair))
	mux.Handle("POST /api/v1/whatsapp/reconnect", write(h.reconnect))
}

func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------- JSON

type statusBody struct {
	State   string            `json:"state"`
	Detail  string            `json:"detail"`
	Since   string            `json:"since,omitempty"`
	Paired  bool              `json:"paired"`
	Pairing bool              `json:"pairing"`
	Reason  string            `json:"reason,omitempty"`
	Info    map[string]string `json:"info,omitempty"`
}

func toStatusBody(s provider.ProviderStatus) statusBody {
	b := statusBody{
		State:   s.State,
		Detail:  s.Detail,
		Paired:  s.Info["paired"] == "true",
		Pairing: s.Info["pairing"] == "true",
		Reason:  s.Info["reason"],
		Info:    s.Info,
	}
	if !s.Since.IsZero() {
		b.Since = s.Since.UTC().Format(time.RFC3339)
	}
	return b
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type errorBody struct {
	Error struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		RequestID string `json:"request_id,omitempty"`
	} `json:"error"`
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	var b errorBody
	b.Error.Code, b.Error.Message = code, msg
	b.Error.RequestID = w.Header().Get(requestIDHeader)
	writeJSON(w, status, b)
}

// fail maps a controller error to the admin error envelope. State errors carry
// their own code ("conflict" 409, "unavailable" 503); anything else is a 500
// whose detail goes to the log, never to the client.
func (h *Handler) fail(w http.ResponseWriter, r *http.Request, op string, err error) {
	var coded interface{ ErrorCode() string }
	if errors.As(err, &coded) {
		switch coded.ErrorCode() {
		case "conflict":
			writeError(w, http.StatusConflict, "conflict", err.Error())
			return
		case "unavailable":
			writeError(w, http.StatusServiceUnavailable, "unavailable", err.Error())
			return
		}
	}
	logging.FromContext(r.Context()).Error("whatsapp admin operation failed", "op", op, "err", err)
	writeError(w, http.StatusInternalServerError, "internal", "internal error")
}

// ---------------------------------------------------------------- handlers

func (h *Handler) status(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, toStatusBody(h.ctl.Status()))
}

func (h *Handler) pair(w http.ResponseWriter, r *http.Request) {
	// The subscription is tied to the request context and released when the
	// handler returns; the pairing session itself keeps running.
	if _, err := h.ctl.StartPairing(r.Context()); err != nil {
		h.fail(w, r, "pair", err)
		return
	}
	writeJSON(w, http.StatusOK, toStatusBody(h.ctl.Status()))
}

func (h *Handler) cancel(w http.ResponseWriter, _ *http.Request) {
	cancelled := h.ctl.CancelPairing()
	writeJSON(w, http.StatusOK, struct {
		Cancelled bool       `json:"cancelled"`
		Status    statusBody `json:"status"`
	}{cancelled, toStatusBody(h.ctl.Status())})
}

func (h *Handler) logout(w http.ResponseWriter, r *http.Request) {
	if err := h.ctl.Logout(r.Context()); err != nil {
		h.fail(w, r, "logout", err)
		return
	}
	writeJSON(w, http.StatusOK, toStatusBody(h.ctl.Status()))
}

func (h *Handler) repair(w http.ResponseWriter, r *http.Request) {
	if _, err := h.ctl.Repair(r.Context()); err != nil {
		h.fail(w, r, "repair", err)
		return
	}
	writeJSON(w, http.StatusOK, toStatusBody(h.ctl.Status()))
}

func (h *Handler) reconnect(w http.ResponseWriter, r *http.Request) {
	if err := h.ctl.Reconnect(r.Context()); err != nil {
		h.fail(w, r, "reconnect", err)
		return
	}
	writeJSON(w, http.StatusOK, toStatusBody(h.ctl.Status()))
}

func (h *Handler) qrPNG(w http.ResponseWriter, r *http.Request) {
	ev, ok := h.ctl.LatestQR()
	if !ok || ev.Type != provider.PairingQR {
		writeError(w, http.StatusNotFound, "not_found", "no QR code is available")
		return
	}
	png, err := renderQR(ev.Code.Reveal())
	if err != nil {
		h.fail(w, r, "qr_png", err)
		return
	}
	hd := w.Header()
	hd.Set("Content-Type", "image/png")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Content-Length", strconv.Itoa(len(png)))
	if secs := expiresSeconds(ev.ExpiresIn); secs > 0 {
		hd.Set("X-QR-Expires-In", strconv.Itoa(secs))
	}
	_, _ = w.Write(png)
}

// renderQR encodes code as a PNG (low error correction keeps the matrix small
// enough for the long WhatsApp payload).
func renderQR(code string) ([]byte, error) {
	c, err := qr.Encode(code, qr.L)
	if err != nil {
		return nil, fmt.Errorf("encode qr: %w", err)
	}
	c.Scale = qrScale
	return c.PNG(), nil
}

func expiresSeconds(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	return int((d + time.Second - 1) / time.Second)
}

// ---------------------------------------------------------------- SSE

// events streams server-sent events: status (on connect and on every change),
// closed (the admin session ended), qr (a data: PNG URI and its lifetime), success, timeout and error. The stream
// ends on client disconnect, when the pairing session it follows finishes, or
// at shutdown. The QR lives in the response only: it is never logged.
func (h *Handler) events(w http.ResponseWriter, r *http.Request) {
	if h.streams.Add(1) > h.maxStreams {
		h.streams.Add(-1)
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusServiceUnavailable, "unavailable", "too many open event streams")
		return
	}
	defer h.streams.Add(-1)
	key := sessionKey(r)
	if !h.acquireSession(key) {
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusServiceUnavailable, "unavailable", "too many open event streams for this session")
		return
	}
	defer h.releaseSession(key)

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{}) // a long-lived stream: no server write timeout
	hd := w.Header()
	hd.Set("Content-Type", "text/event-stream")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	ctx := r.Context()
	var buf bytes.Buffer
	send := func(name string, data any) bool {
		buf.Reset()
		if !encodeEvent(&buf, name, data) {
			return false
		}
		if _, err := w.Write(buf.Bytes()); err != nil {
			return false
		}
		_ = rc.Flush() // a dead connection shows up as a failed write on the next frame
		return true
	}
	sendStatus := func(last *string) bool {
		body, _ := json.Marshal(toStatusBody(h.ctl.Status()))
		if s := string(body); s != *last {
			*last = s
			return send("status", json.RawMessage(body))
		}
		return true
	}

	var lastStatus string
	if !sendStatus(&lastStatus) {
		return
	}
	var pairCh <-chan provider.PairingEvent
	attach := func() {
		if pairCh == nil {
			if ch, ok := h.ctl.WatchPairing(ctx); ok {
				pairCh = ch
			}
		}
	}
	attach()

	poll := time.NewTicker(h.poll)
	defer poll.Stop()
	beat := time.NewTicker(h.heartbeat)
	defer beat.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-h.done:
			return
		case ev, ok := <-pairCh:
			if !ok { // the session finished: report the final status and end
				sendStatus(&lastStatus)
				return
			}
			if ev.Type == provider.PairingQR && !h.sessionValid(r) { // never hand a QR to a dead session
				send("closed", map[string]string{"reason": "session_ended"})
				return
			}
			if !h.sendPairingEvent(send, ev) {
				return
			}
		case <-poll.C:
			// The stream must not outlive the session it was opened with: logout,
			// expiry, idle timeout or a password change end it within one tick.
			if !h.sessionValid(r) {
				send("closed", map[string]string{"reason": "session_ended"})
				return
			}
			if !sendStatus(&lastStatus) {
				return
			}
			attach()
		case <-beat.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			_ = rc.Flush()
		}
	}
}

type probeKey struct{}

// nopWriter swallows the guard's own rejection response during a re-check.
type nopWriter struct{ h http.Header }

func (w nopWriter) Header() http.Header       { return w.h }
func (nopWriter) Write(b []byte) (int, error) { return len(b), nil }
func (nopWriter) WriteHeader(int)             {}

// sessionValid re-runs the Guard's session check against the stream's request
// (same cookie) and reports whether it still passes.
func (h *Handler) sessionValid(r *http.Request) bool {
	ok := false
	ctx := context.WithValue(r.Context(), probeKey{}, &ok)
	req := r.Clone(ctx)
	req.Method = http.MethodGet
	h.probe.ServeHTTP(nopWriter{h: http.Header{}}, req)
	return ok
}

func sessionKey(r *http.Request) string {
	sum := sha256.Sum256([]byte(r.Header.Get("Cookie")))
	return hex.EncodeToString(sum[:])
}

func (h *Handler) acquireSession(key string) bool {
	h.sessMu.Lock()
	defer h.sessMu.Unlock()
	if h.perSession[key] >= h.maxPerSession {
		return false
	}
	h.perSession[key]++
	return true
}

func (h *Handler) releaseSession(key string) {
	h.sessMu.Lock()
	defer h.sessMu.Unlock()
	if h.perSession[key] <= 1 {
		delete(h.perSession, key)
		return
	}
	h.perSession[key]--
}

func (h *Handler) sendPairingEvent(send func(string, any) bool, ev provider.PairingEvent) bool {
	switch ev.Type {
	case provider.PairingQR:
		png, err := renderQR(ev.Code.Reveal())
		if err != nil {
			h.log.Warn("whatsapp qr image could not be rendered", "err", err)
			return send("error", map[string]string{"message": "the QR code could not be rendered"})
		}
		return send("qr", map[string]any{
			"png":        "data:image/png;base64," + base64.StdEncoding.EncodeToString(png),
			"expires_in": expiresSeconds(ev.ExpiresIn),
		})
	case provider.PairingSuccess:
		return send("success", map[string]string{})
	case provider.PairingTimeout:
		return send("timeout", map[string]string{"message": "the pairing session timed out"})
	case provider.PairingError:
		return send("error", map[string]string{"message": ev.Err})
	default:
		return true
	}
}

// encodeEvent writes one SSE frame. JSON never contains a raw newline, so one
// data line is always enough.
func encodeEvent(w *bytes.Buffer, name string, data any) bool {
	b, err := json.Marshal(data)
	if err != nil {
		return false
	}
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b)
	return true
}
