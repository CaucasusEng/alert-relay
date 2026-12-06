package whatsapp

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow"

	"github.com/NoobforAl/alert-relay/internal/secrets"
)

const (
	canaryToken  = "123456789:CANARYtokenCANARYtokenCANARYtoken_-abc"
	canarySecret = "SESSIONKEYMATERIALcanary0123456789"
)

func TestLogAdapter(t *testing.T) {
	t.Parallel()
	var buf syncBuf
	base := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	t.Run("level filter", func(t *testing.T) {
		buf.mu.Lock()
		buf.b.Reset()
		buf.mu.Unlock()
		l := newLogAdapter(base, slog.LevelWarn)
		l.Debugf("debug %d", 1)
		l.Infof("info %d", 2)
		l.Warnf("warn %d", 3)
		l.Errorf("error %d", 4)
		out := buf.String()
		assert.NotContains(t, out, "debug 1")
		assert.NotContains(t, out, "info 2")
		assert.Contains(t, out, "warn 3")
		assert.Contains(t, out, "level=ERROR")
		assert.Contains(t, out, "error 4")
	})
	t.Run("sub modules", func(t *testing.T) {
		buf.mu.Lock()
		buf.b.Reset()
		buf.mu.Unlock()
		l := newLogAdapter(base, slog.LevelDebug).Sub("Client").Sub("Socket")
		l.Infof("hello")
		assert.Contains(t, buf.String(), "module=Client/Socket")
	})
	t.Run("nil logger is a no-op", func(t *testing.T) {
		l := newLogAdapter(nil, slog.LevelDebug)
		l.Errorf("nothing %s", "happens")
		assert.NotNil(t, l.Sub("x"))
	})
	t.Run("scrubs and bounds", func(t *testing.T) {
		buf.mu.Lock()
		buf.b.Reset()
		buf.mu.Unlock()
		secrets.RegisterSecret(canarySecret)
		l := newLogAdapter(base, slog.LevelDebug)
		l.Errorf("pair payload %s token %s key %s bearer abcdefghijklmnop", canaryQR, canaryToken, canarySecret)
		l.Warnf("%s", strings.Repeat("a", 5000))
		out := buf.String()
		for _, leak := range []string{"CANARYREFERENCE", "CANARYnoise", "CANARYadv", "CANARYtoken", canarySecret, "abcdefghijklmnop"} {
			assert.NotContains(t, out, leak)
		}
		assert.Less(t, len(out), 2000, "one whatsmeow line is bounded")
	})
}

// TestCanary_QRAndSessionMaterialNeverLogged drives a complete pairing, an
// unlink and failing operations with secret-looking payloads everywhere and
// asserts that neither the QR text nor the session material reaches a log line.
func TestCanary_QRAndSessionMaterialNeverLogged(t *testing.T) {
	t.Parallel()
	for _, jsonFormat := range []bool{false, true} {
		name := "text"
		if jsonFormat {
			name = "json"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var buf syncBuf
			opts := &slog.HandlerOptions{Level: slog.LevelDebug}
			var handler slog.Handler = slog.NewTextHandler(&buf, opts)
			if jsonFormat {
				handler = slog.NewJSONHandler(&buf, opts)
			}
			logger := slog.New(handler)
			h := newHarness(t, func(o *Options) { o.Logger = logger; o.LogLevel = slog.LevelDebug })
			secrets.RegisterSecret(canarySecret)
			h.start()

			ch, err := h.p.StartPairing(t.Context())
			require.NoError(t, err)
			c := h.factory.freshClient(t, 0)
			c.qr <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: canaryQR, Timeout: time.Minute}
			ev := recv(t, ch)
			require.Equal(t, canaryQR, ev.Code.Reveal())
			// Formatting the event (as a careless logger would) does not reveal it.
			assert.NotContains(t, strings.Join([]string{ev.Code.String(), strings.TrimSpace(fmtAny(ev)), fmtAny(ev.Code)}, "|"), "CANARY")

			// Failure paths whose error text contains secret-looking material.
			c.qr <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventError, Error: &canaryErr{}}
			assert.Equal(t, "pairing failed (error)", recv(t, ch).Err)

			// A whatsmeow-style log line through the adapter, at debug.
			wl := newLogAdapter(logger, slog.LevelDebug)
			wl.Debugf("qr %s", canaryQR)
			wl.Errorf("connect failed: %s", canaryToken)

			// Connect errors that echo secrets, on a linked device.
			h2 := newHarness(t, func(o *Options) { o.Logger = logger; o.LogLevel = slog.LevelDebug })
			lc := newLinkedFake()
			lc.connectErrs = []error{&canaryErr{}}
			h2.sleeper = newSleeper(true)
			h2.factory.linked = lc
			h2.start()
			lc.waitConnect(t)
			h2.sleeper.next(t)
			lc.waitConnect(t)
			lc.logoutErr = &canaryErr{}
			lc.emit(&evConnected)
			require.NoError(t, h2.p.Logout(t.Context()))

			out := buf.String()
			require.NotEmpty(t, out, "the test must actually produce log lines")
			for _, leak := range []string{"CANARYREFERENCE", "CANARYnoise", "CANARYidentity", "CANARYadv", "CANARYtoken", canarySecret, "123456789:"} {
				assert.NotContains(t, out, leak)
			}
		})
	}
}

type canaryErr struct{}

func (*canaryErr) Error() string {
	return "failure echoing " + canaryQR + " and " + canaryToken + " and " + canarySecret
}

func fmtAny(v any) string { return strings.TrimSpace(sprint(v)) }

var _ = context.Background
