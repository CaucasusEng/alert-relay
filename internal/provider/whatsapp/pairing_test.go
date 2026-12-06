package whatsapp

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
)

// canaryQR looks like a real WhatsApp pairing payload: ref,noise,identity,adv.
const canaryQR = "2@CANARYREFERENCE0123456789abcdefghij,CANARYnoiseKEY0123456789abcdefghijklmnopqrs=,CANARYidentityKEY0123456789abcdefghijklmnopq=,CANARYadvSECRET0123456789abcdefghijklmnopqrstu="

func recv(t *testing.T, ch <-chan provider.PairingEvent) provider.PairingEvent {
	t.Helper()
	select {
	case ev, ok := <-ch:
		require.True(t, ok, "channel closed, expected an event")
		return ev
	case <-time.After(waitTimeout):
		t.Fatal("timed out waiting for a pairing event")
		return provider.PairingEvent{}
	}
}

func requireClosed(t *testing.T, ch <-chan provider.PairingEvent) {
	t.Helper()
	select {
	case ev, ok := <-ch:
		require.False(t, ok, "expected the channel to be closed, got %+v", ev)
	case <-time.After(waitTimeout):
		t.Fatal("timed out waiting for the channel to close")
	}
}

func TestRow11_StartPairingCreatesNewClientAndAsksForQRFirst(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.start()

	ch, err := h.p.StartPairing(t.Context())
	require.NoError(t, err)
	h.requireState(domain.WAPairing, "")
	c := h.factory.freshClient(t, 0)
	c.waitConnect(t)
	c.mu.Lock()
	order := append([]string(nil), c.order...)
	c.mu.Unlock()
	assert.Equal(t, []string{"qr", "connect"}, order, "GetQRChannel must precede Connect")
	assert.Equal(t, "true", h.p.Status().Info["pairing"])
	_ = ch
}

func TestRow12_QRCodesAreRelayedAndLatestIsReplayed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.start()
	ch, err := h.p.StartPairing(t.Context())
	require.NoError(t, err)
	c := h.factory.freshClient(t, 0)

	c.qr <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: canaryQR, Timeout: 20 * time.Second}
	ev := recv(t, ch)
	assert.Equal(t, provider.PairingQR, ev.Type)
	assert.Equal(t, canaryQR, ev.Code.Reveal())
	assert.Equal(t, 20*time.Second, ev.ExpiresIn)
	assert.NotContains(t, ev.Code.String(), "CANARY", "the secret type never prints itself")

	// A second caller attaches to the same session and gets the latest QR at once.
	ch2, err := h.p.StartPairing(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, h.factory.freshCount(), "one active pairing session")
	ev2 := recv(t, ch2)
	assert.Equal(t, canaryQR, ev2.Code.Reveal())
	assert.LessOrEqual(t, ev2.ExpiresIn, 20*time.Second)

	// WatchPairing attaches without starting; LatestQR serves the PNG route.
	ch3, ok := h.p.WatchPairing(t.Context())
	require.True(t, ok)
	assert.Equal(t, canaryQR, recv(t, ch3).Code.Reveal())
	qr, ok := h.p.LatestQR()
	require.True(t, ok)
	assert.Equal(t, canaryQR, qr.Code.Reveal())

	// A new code replaces the cache.
	c.qr <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: canaryQR + "x", Timeout: 20 * time.Second}
	assert.Equal(t, canaryQR+"x", recv(t, ch).Code.Reveal())
}

func TestRow13_PairSuccessThenConnected(t *testing.T) {
	t.Parallel()
	h := newHarness(t, func(o *Options) { o.Metrics = nil })
	h.start()
	ch, err := h.p.StartPairing(t.Context())
	require.NoError(t, err)
	c := h.factory.freshClient(t, 0)
	c.waitConnect(t)
	c.qr <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: canaryQR, Timeout: 20 * time.Second}
	assert.Equal(t, provider.PairingQR, recv(t, ch).Type)

	c.completePairing(testJID)

	ev := recv(t, ch)
	assert.Equal(t, provider.PairingSuccess, ev.Type)
	requireClosed(t, ch)
	h.requireState(domain.WAConnected, "")
	assert.Equal(t, "true", h.p.Status().Info["paired"])
	assert.NotContains(t, h.p.Status().Info, "pairing")
	row := h.sessions.current()
	assert.Equal(t, domain.WAConnected, row.State)
	assert.Equal(t, "15550001111", row.Phone)
	assert.False(t, row.PairedAt.IsZero())

	// The QR is gone from memory.
	_, ok := h.p.LatestQR()
	assert.False(t, ok)
	_, ok = h.p.WatchPairing(t.Context())
	assert.False(t, ok)
}

func TestRow13b_PairSuccessWithoutConnectedKeepsDeviceAndRetries(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.start()
	ch, err := h.p.StartPairing(t.Context())
	require.NoError(t, err)
	c := h.factory.freshClient(t, 0)
	c.waitConnect(t)
	c.mu.Lock()
	id := testJID
	c.id = &id
	c.mu.Unlock()
	c.emit(newPairSuccess(testJID))
	c.qr <- whatsmeow.QRChannelSuccess
	close(c.qr)
	assert.Equal(t, provider.PairingSuccess, recv(t, ch).Type)

	// The pairing deadline passes without a Connected event.
	h.p.CancelPairing()
	assert.Eventually(t, func() bool {
		st, reason := h.state()
		return st == domain.WADisconnected && reason == ReasonConnecting
	}, waitTimeout, time.Millisecond)
	assert.Equal(t, "true", h.p.Status().Info["paired"])
	c.waitConnect(t) // the supervisor connects the linked device
}

func TestRow14_PairingFailureOutcomes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		item whatsmeow.QRChannelItem
		want provider.PairingEventType
		err  string
	}{
		{"timeout", whatsmeow.QRChannelTimeout, provider.PairingTimeout, ""},
		{"unexpected state", whatsmeow.QRChannelErrUnexpectedEvent, provider.PairingError, "err-unexpected-state"},
		{"client outdated", whatsmeow.QRChannelClientOutdated, provider.PairingError, "update alert-relay"},
		{"scanned without multidevice", whatsmeow.QRChannelScannedWithoutMultidevice, provider.PairingError, "multi-device"},
		{"error item", whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventError, Error: errTest}, provider.PairingError, "error"},
		{"passkey", whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventPasskeyRequest}, provider.PairingError, "passkey"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.start()
			ch, err := h.p.StartPairing(t.Context())
			require.NoError(t, err)
			c := h.factory.freshClient(t, 0)
			c.qr <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: canaryQR, Timeout: time.Minute}
			assert.Equal(t, provider.PairingQR, recv(t, ch).Type)

			c.qr <- tc.item
			ev := recv(t, ch)
			assert.Equal(t, tc.want, ev.Type)
			assert.Contains(t, ev.Err, tc.err)
			requireClosed(t, ch)

			h.requireState(domain.WADisconnected, "")
			assert.Equal(t, "false", h.p.Status().Info["paired"])
			_, ok := h.p.LatestQR()
			assert.False(t, ok, "QR cleared on every terminal outcome")
			assert.Eventually(t, func() bool { return c.handlerCount() == 0 }, waitTimeout, time.Millisecond)
			// The persisted session row is written asynchronously after the state
			// change, so under load it can lag: wait for it to settle.
			assert.Eventually(t, func() bool { return h.sessions.current().State == domain.WADisconnected },
				waitTimeout, time.Millisecond)
		})
	}
}

func TestRow14b_CancelAndPairingDeadline(t *testing.T) {
	t.Parallel()
	t.Run("cancel", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.start()
		ch, err := h.p.StartPairing(t.Context())
		require.NoError(t, err)
		assert.True(t, h.p.CancelPairing())
		ev := recv(t, ch)
		assert.Equal(t, provider.PairingError, ev.Type)
		assert.Equal(t, "pairing cancelled", ev.Err)
		requireClosed(t, ch)
		h.requireState(domain.WADisconnected, "")
		assert.False(t, h.p.CancelPairing(), "nothing left to cancel")
	})
	t.Run("deadline", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, func(o *Options) { o.PairingTimeout = 30 * time.Millisecond })
		h.start()
		ch, err := h.p.StartPairing(t.Context())
		require.NoError(t, err)
		assert.Equal(t, provider.PairingTimeout, recv(t, ch).Type)
		requireClosed(t, ch)
		h.requireState(domain.WADisconnected, "")
	})
	t.Run("connect failure", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.factory.newFresh = func() *fakeClient {
			c := newFakeClient()
			c.connectErrs = []error{errTest}
			return c
		}
		h.start()
		ch, err := h.p.StartPairing(t.Context())
		require.NoError(t, err)
		ev := recv(t, ch)
		assert.Equal(t, provider.PairingError, ev.Type)
		assert.NotContains(t, ev.Err, errTest.Error(), "raw error text is not surfaced")
		h.requireState(domain.WADisconnected, "")
	})
}

func TestSlowSubscriberNeverBlocksAndStillGetsTerminalEvent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.start()
	slow, err := h.p.StartPairing(t.Context())
	require.NoError(t, err)
	c := h.factory.freshClient(t, 0)
	for i := range 30 { // far more than the 8-event buffer, nobody reads
		c.qr <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: canaryQR + strings.Repeat("x", i), Timeout: time.Minute}
	}
	c.qr <- whatsmeow.QRChannelTimeout

	var last provider.PairingEvent
	for ev := range slow {
		last = ev
	}
	assert.Equal(t, provider.PairingTimeout, last.Type, "the outcome is never dropped")
}

func TestSubscriberContextEndsOnlyItsOwnChannel(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.start()
	ctx, cancel := context.WithCancel(t.Context())
	ch, err := h.p.StartPairing(ctx)
	require.NoError(t, err)
	cancel()
	requireClosed(t, ch)
	h.requireState(domain.WAPairing, "") // the session itself survives
	assert.True(t, h.p.CancelPairing())
}

func TestStartPairing_Preconditions(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, err := h.p.StartPairing(t.Context())
	assert.ErrorIs(t, err, ErrNotStarted)

	h2 := newHarness(t)
	h2.connectLinked()
	_, err = h2.p.StartPairing(t.Context())
	assert.ErrorIs(t, err, ErrAlreadyPaired)

	h3 := newHarness(t)
	h3.factory.newFresh = func() *fakeClient {
		c := newFakeClient()
		c.qrErr = whatsmeow.ErrQRStoreContainsID
		return c
	}
	h3.start()
	_, err = h3.p.StartPairing(t.Context())
	assert.ErrorIs(t, err, ErrAlreadyPaired, "ErrQRStoreContainsID maps to conflict")
	var coded interface{ ErrorCode() string }
	require.ErrorAs(t, err, &coded)
	assert.Equal(t, "conflict", coded.ErrorCode())
	h3.requireState(domain.WADisconnected, "")
}

func TestLogoutThenRepairUsesANewClient(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	old := h.connectLinked()

	require.NoError(t, h.p.Logout(t.Context()))
	h.requireState(domain.WALoggedOut, ReasonUserLogout)

	// Re-pair from logged_out: a brand new client, the dead one is not reused.
	ch, err := h.p.StartPairing(t.Context())
	require.NoError(t, err)
	h.requireState(domain.WAPairing, "")
	fresh := h.factory.freshClient(t, 0)
	assert.NotSame(t, old, fresh)
	fresh.waitConnect(t)
	fresh.completePairing(testJID)
	assert.Equal(t, provider.PairingSuccess, recv(t, ch).Type)
	h.requireState(domain.WAConnected, "")
	assert.Equal(t, domain.WAConnected, h.sessions.current().State)
}

func TestRepair(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	old := h.connectLinked()
	ch, err := h.p.Repair(t.Context())
	require.NoError(t, err)
	_, _, logouts, _, _ := old.counts()
	assert.Equal(t, 1, logouts)
	h.requireState(domain.WAPairing, "")
	c := h.factory.freshClient(t, 0)
	c.qr <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: canaryQR, Timeout: time.Minute}
	assert.Equal(t, provider.PairingQR, recv(t, ch).Type)

	// Repair without a linked device just starts pairing (attaches here).
	ch2, err := h.p.Repair(t.Context())
	require.NoError(t, err)
	assert.Equal(t, provider.PairingQR, recv(t, ch2).Type)
}

func TestLogoutDuringPairingCancelsIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.start()
	ch, err := h.p.StartPairing(t.Context())
	require.NoError(t, err)
	require.NoError(t, h.p.Logout(t.Context()))
	assert.Equal(t, provider.PairingError, recv(t, ch).Type)
	h.requireState(domain.WADisconnected, "")
}

func TestPairingEventOnLoggedOutDuringPairing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.start()
	ch, err := h.p.StartPairing(t.Context())
	require.NoError(t, err)
	h.factory.freshClient(t, 0).emit(&events.LoggedOut{})
	assert.Equal(t, provider.PairingError, recv(t, ch).Type)
	h.requireState(domain.WALoggedOut, ReasonDeviceRemoved)
}

func TestTerminalPairing(t *testing.T) {
	t.Parallel()
	t.Run("tty prints hint and qr", func(t *testing.T) {
		t.Parallel()
		var out syncBuf
		h := newHarness(t, func(o *Options) {
			o.Terminal = TerminalOptions{Enabled: true, Out: &out, IsTTY: func() bool { return true }}
		})
		h.start()
		h.requireState(domain.WAPairing, "")
		c := h.factory.freshClient(t, 0)
		c.qr <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: canaryQR, Timeout: time.Minute}
		assert.Eventually(t, func() bool {
			return strings.Contains(out.String(), terminalHint) && strings.ContainsAny(out.String(), "█▀▄")
		},
			waitTimeout, time.Millisecond)
		c.completePairing(testJID)
		assert.Eventually(t, func() bool { return strings.Contains(out.String(), "WhatsApp linked.") }, waitTimeout, time.Millisecond)
		assert.NotContains(t, h.logs.String(), "CANARY", "the QR text goes to the terminal only")
		assert.NotContains(t, out.String(), "CANARY", "the raw payload is drawn, never printed")
	})
	t.Run("no tty logs one line and does not pair", func(t *testing.T) {
		t.Parallel()
		var out bytes.Buffer
		h := newHarness(t, func(o *Options) {
			o.Terminal = TerminalOptions{Enabled: true, Out: &out, IsTTY: func() bool { return false }}
		})
		h.start()
		h.requireState(domain.WADisconnected, "")
		assert.Equal(t, 0, h.factory.freshCount())
		assert.Empty(t, out.String())
		line := "whatsapp is not paired; terminal pairing needs a TTY, use the admin page /whatsapp"
		assert.Equal(t, 1, strings.Count(h.logs.String(), line))
	})
	t.Run("disabled does nothing", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, func(o *Options) {
			o.Terminal = TerminalOptions{Enabled: false, IsTTY: func() bool { return true }}
		})
		h.start()
		assert.Equal(t, 0, h.factory.freshCount())
	})
	t.Run("not used when a device exists", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, func(o *Options) {
			o.Terminal = TerminalOptions{Enabled: true, IsTTY: func() bool { return true }, Out: &bytes.Buffer{}}
		})
		h.factory.linked = newLinkedFake()
		h.start()
		assert.Equal(t, 0, h.factory.freshCount())
	})
	t.Run("web and terminal share one session", func(t *testing.T) {
		t.Parallel()
		var out syncBuf
		h := newHarness(t, func(o *Options) {
			o.Terminal = TerminalOptions{Enabled: true, Out: &out, IsTTY: func() bool { return true }}
		})
		h.start()
		ch, err := h.p.StartPairing(t.Context())
		require.NoError(t, err)
		assert.Equal(t, 1, h.factory.freshCount())
		c := h.factory.freshClient(t, 0)
		c.qr <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: canaryQR, Timeout: time.Minute}
		assert.Equal(t, provider.PairingQR, recv(t, ch).Type)
	})
}
