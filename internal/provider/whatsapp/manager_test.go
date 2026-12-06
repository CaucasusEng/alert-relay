package whatsapp

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// Each test below pins one row of the state machine table.

func TestRow1_StartWithDeviceConnects(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	c := newLinkedFake()
	h.factory.linked = c
	h.start()

	h.requireState(domain.WADisconnected, ReasonConnecting)
	assert.Equal(t, "true", h.p.Status().Info["paired"])
	c.waitConnect(t) // the supervisor armed and called Connect
	assert.Equal(t, 1, h.factory.prepared, "the device store is migrated at Start")
	c.noMoreConnects(t)

	// disconnected + Connected -> connected, identity persisted.
	c.emit(&evConnected)
	h.requireState(domain.WAConnected, "")
	row := h.sessions.current()
	assert.Equal(t, domain.WAConnected, row.State)
	assert.Equal(t, "15550001111@s.whatsapp.net", row.JID)
	assert.Equal(t, "15550001111", row.Phone)
	assert.Equal(t, "Ops Phone", row.PushName)
	assert.Equal(t, "android", row.Platform)
	assert.False(t, row.LastConnectedAt.IsZero())
	assert.Equal(t, "connected", h.metrics.lastState())
	assert.Contains(t, h.metrics.events(), "connected")
}

func TestRow2_StartWithoutDeviceIsUnpaired(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.start()
	h.requireState(domain.WADisconnected, "")
	assert.Equal(t, "false", h.p.Status().Info["paired"])
	assert.Equal(t, 0, h.factory.freshCount(), "no pairing without an explicit request")
	assert.Equal(t, domain.WADisconnected, h.sessions.current().State)
}

func TestRow3_LoggedOutBannerSurvivesRestart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sessions.row = domain.WhatsAppSession{ID: "default", State: domain.WALoggedOut, Reason: ReasonDeviceRemoved}
	h.start()
	h.requireState(domain.WALoggedOut, ReasonDeviceRemoved)
	assert.Equal(t, "false", h.p.Status().Info["paired"])
}

func TestRow3b_DeviceBeatsStaleLoggedOutRow(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sessions.row = domain.WhatsAppSession{ID: "default", State: domain.WALoggedOut}
	h.factory.linked = newLinkedFake()
	h.start()
	h.requireState(domain.WADisconnected, ReasonConnecting)
}

func TestRow5_DisconnectedEventThenWatchdog(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	c := h.connectLinked()

	c.emit(&events.Disconnected{})
	h.requireState(domain.WADisconnected, ReasonNetwork)
	assert.False(t, h.sessions.current().LastDisconnectedAt.IsZero())
	assert.Contains(t, h.metrics.events(), "disconnected")

	// The library reconnects by itself; the watchdog only acts after 10 minutes.
	assert.Equal(t, 10*time.Minute, h.sleeper.next(t))
	before, _, _, _, _ := c.counts()
	h.sleeper.unblock()
	c.waitConnect(t)
	connects, disconnects, _, _, _ := c.counts()
	assert.Equal(t, before+1, connects)
	assert.GreaterOrEqual(t, disconnects, 1, "watchdog does Disconnect then Connect once")
}

func TestRow5b_ReconnectBeforeWatchdogCancelsIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	c := h.connectLinked()
	c.emit(&events.Disconnected{})
	require.Equal(t, 10*time.Minute, h.sleeper.next(t))
	c.emit(&evConnected) // the library reconnected in time
	h.requireState(domain.WAConnected, "")
	before, _, _, _, _ := c.counts()
	require.NoError(t, h.p.Stop(t.Context())) // waits for every supervisor goroutine
	after, _, _, _, _ := c.counts()
	assert.Equal(t, before, after, "a cancelled watchdog never reconnects")
}

func TestRow6_LoggedOutEvent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	c := h.connectLinked()

	c.emit(&events.LoggedOut{OnConnect: false})
	h.requireState(domain.WALoggedOut, ReasonDeviceRemoved)
	assert.Equal(t, "false", h.p.Status().Info["paired"])
	row := h.sessions.current()
	assert.Equal(t, domain.WALoggedOut, row.State)
	assert.False(t, row.LoggedOutAt.IsZero())
	assert.Empty(t, row.Phone, "identity is cleared")
	assert.Contains(t, h.metrics.events(), "logged_out")
	assert.Equal(t, "logged_out", h.metrics.lastState())
	assert.Contains(t, h.logs.String(), "level=ERROR")

	// The dead client is discarded and nothing reconnects it.
	assert.Eventually(t, func() bool { return c.handlerCount() == 0 }, waitTimeout, time.Millisecond)
	c.noMoreConnects(t)
	// Stale events of the discarded client are ignored.
	c.emit(&evConnected)
	h.requireState(domain.WALoggedOut, ReasonDeviceRemoved)
}

func TestRow6b_LoggedOutOnConnectKeepsReasonCode(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	c := newLinkedFake()
	h.factory.linked = c
	h.start()
	c.waitConnect(t)
	c.emit(&events.LoggedOut{OnConnect: true, Reason: events.ConnectFailureLoggedOut})
	h.requireState(domain.WALoggedOut, ReasonDeviceRemoved)
	assert.NotEmpty(t, h.sessions.current().LastError)
}

func TestRow7_StreamReplacedNeedsManualReconnect(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	c := h.connectLinked()

	c.emit(&events.StreamReplaced{})
	h.requireState(domain.WADisconnected, ReasonStreamReplaced)
	assert.Contains(t, h.metrics.events(), "stream_replaced")
	assert.Contains(t, h.p.Status().Detail, "Reconnect")
	assert.Contains(t, h.logs.String(), "level=ERROR")
	c.noMoreConnects(t) // no automatic reconnect

	// Reconnect clears the reason and connects.
	require.NoError(t, h.p.Reconnect(t.Context()))
	h.requireState(domain.WADisconnected, ReasonConnecting)
	c.waitConnect(t)
	c.emit(&evConnected)
	h.requireState(domain.WAConnected, "")
}

func TestRow8_TemporaryBanReconnectsAfterExpire(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	c := h.connectLinked()

	c.emit(&events.TemporaryBan{Code: events.TempBanSentToTooManyPeople, Expire: 90 * time.Minute})
	h.requireState(domain.WADisconnected, ReasonTemporaryBan)
	info := h.p.Status().Info
	assert.NotEmpty(t, info["banned_until"])
	assert.Contains(t, h.metrics.events(), "temporary_ban")
	assert.Equal(t, 90*time.Minute, h.sleeper.next(t))
	c.noMoreConnects(t)

	h.sleeper.unblock()
	c.waitConnect(t)
	c.emit(&evConnected)
	h.requireState(domain.WAConnected, "")
	assert.NotContains(t, h.p.Status().Info, "banned_until")
}

func TestRow9_ClientOutdatedDoesNotRetry(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	c := h.connectLinked()
	c.emit(&events.ClientOutdated{})
	h.requireState(domain.WADisconnected, ReasonClientOutdated)
	assert.Contains(t, h.p.Status().Detail, "update alert-relay")
	assert.Contains(t, h.metrics.events(), "client_outdated")
	c.noMoreConnects(t)
	select {
	case d := <-h.sleeper.requests:
		t.Fatalf("a retry was scheduled (%v)", d)
	default:
	}
	require.NoError(t, h.p.Reconnect(t.Context()))
	c.waitConnect(t)
}

func TestRow10_ConnectFailureRetriesWithBackoff(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	c := h.connectLinked()
	h.sleeper = newSleeper(true)

	// The retry itself fails twice, then succeeds: delays grow, then stop.
	c.mu.Lock()
	c.connectErrs = []error{errTest, errTest}
	c.mu.Unlock()
	c.emit(&events.ConnectFailure{Reason: events.ConnectFailureServiceUnavailable})
	h.requireState(domain.WADisconnected, ReasonConnectFailure)
	assert.Contains(t, h.metrics.events(), "connect_failure")

	d1 := h.sleeper.next(t) // initial delay before the first retry
	c.waitConnect(t)
	d2 := h.sleeper.next(t)
	c.waitConnect(t)
	d3 := h.sleeper.next(t)
	c.waitConnect(t) // third Connect succeeds
	assert.InDelta(t, float64(5*time.Second), float64(d1), float64(time.Second)+1)
	assert.Greater(t, d2, d1/2)
	assert.Greater(t, d3, d2/2)
	assert.LessOrEqual(t, d3, 5*time.Minute+time.Minute)
	c.noMoreConnects(t)
}

func TestRow10b_CATRefreshErrorIsConnectFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	c := h.connectLinked()
	c.emit(&events.CATRefreshError{Error: errTest})
	h.requireState(domain.WADisconnected, ReasonConnectFailure)
}

func TestSupervisor_InitialConnectErrorRetries(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sleeper = newSleeper(true)
	c := newLinkedFake()
	c.connectErrs = []error{errTest}
	h.factory.linked = c
	h.start()
	c.waitConnect(t) // fails
	assert.InDelta(t, float64(5*time.Second), float64(h.sleeper.next(t)), float64(time.Second)+1)
	c.waitConnect(t) // succeeds
	c.noMoreConnects(t)
}

func TestSupervisor_DeletedDeviceBecomesLoggedOut(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	c := newLinkedFake()
	c.connectErrs = []error{store.ErrDeviceDeleted}
	h.factory.linked = c
	h.start()
	c.waitConnect(t)
	assert.Eventually(t, func() bool {
		st, _ := h.state()
		return st == domain.WALoggedOut
	}, waitTimeout, time.Millisecond)
}

func TestRow15_LogoutSetsOwnState(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	c := h.connectLinked()

	require.NoError(t, h.p.Logout(t.Context()))
	h.requireState(domain.WALoggedOut, ReasonUserLogout)
	_, _, logouts, deleted, _ := c.counts()
	assert.Equal(t, 1, logouts)
	assert.Equal(t, 0, deleted, "no fallback when the server accepted the logout")
	assert.Equal(t, "false", h.p.Status().Info["paired"])
	assert.Equal(t, domain.WALoggedOut, h.sessions.current().State)
	assert.Equal(t, ReasonUserLogout, h.sessions.current().Reason)
	assert.Contains(t, h.metrics.events(), "user_logout")
	assert.Equal(t, 0, c.handlerCount())

	// Idempotent: a second Logout changes nothing.
	require.NoError(t, h.p.Logout(t.Context()))
	h.requireState(domain.WALoggedOut, ReasonUserLogout)
}

func TestRow15b_LogoutFallsBackToLocalDelete(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	c := h.connectLinked()
	c.logoutErr = errTest

	require.NoError(t, h.p.Logout(t.Context()))
	h.requireState(domain.WALoggedOut, ReasonUserLogout)
	_, disconnects, logouts, deleted, _ := c.counts()
	assert.Equal(t, 1, logouts)
	assert.Equal(t, 1, deleted, "fallback: Disconnect + Store.Delete")
	assert.GreaterOrEqual(t, disconnects, 1)
	assert.Contains(t, h.logs.String(), "level=WARN")
}

func TestLogout_NotLinkedIsNoOp(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.start()
	require.NoError(t, h.p.Logout(t.Context()))
	h.requireState(domain.WADisconnected, "") // never linked: not logged_out
	assert.Equal(t, "false", h.p.Status().Info["paired"])
}

func TestReconnect_Preconditions(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	assert.ErrorIs(t, h.p.Reconnect(t.Context()), ErrNotStarted)
	h.start()
	assert.ErrorIs(t, h.p.Reconnect(t.Context()), ErrNotLinked)
	assert.ErrorIs(t, h.p.Logout(t.Context()), nil)

	h2 := newHarness(t)
	c := h2.connectLinked()
	require.NoError(t, h2.p.Reconnect(t.Context()), "already connected: no-op")
	c.noMoreConnects(t)
}

func TestLifecycle_StopDoesNotLogOut(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	c := h.connectLinked()
	require.NoError(t, h.p.Stop(t.Context()))
	h.requireState(domain.WADisconnected, ReasonStopped)
	_, disconnects, logouts, _, _ := c.counts()
	assert.Equal(t, 0, logouts)
	assert.GreaterOrEqual(t, disconnects, 1)
	assert.Equal(t, "true", h.p.Status().Info["paired"], "the device stays linked")
	require.NoError(t, h.p.Stop(t.Context()), "idempotent")
}

func TestLifecycle_StopKeepsLoggedOut(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sessions.row = domain.WhatsAppSession{ID: "default", State: domain.WALoggedOut, Reason: ReasonUserLogout}
	h.start()
	require.NoError(t, h.p.Stop(t.Context()))
	h.requireState(domain.WALoggedOut, ReasonUserLogout)
	assert.Equal(t, domain.WALoggedOut, h.sessions.current().State)
}

func TestStart_PrepareFailureIsAStartError(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.factory.prepareErr = errTest
	require.ErrorIs(t, h.p.Start(t.Context()), errTest)
	require.NoError(t, h.p.Stop(t.Context()))
}

func TestStartIsIdempotent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	c := newLinkedFake()
	h.factory.linked = c
	h.start()
	h.start()
	c.waitConnect(t)
	c.noMoreConnects(t)
	assert.Equal(t, 1, h.factory.prepared)
}

func TestStatusDetailsAreSecretFree(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	c := h.connectLinked()
	for _, evt := range []any{&events.StreamReplaced{}, &events.ClientOutdated{}} {
		c.emit(evt)
		st := h.p.Status()
		assert.NotEmpty(t, st.Detail)
		assert.False(t, strings.Contains(st.Detail, "@"))
		assert.False(t, st.Since.IsZero())
		require.NoError(t, h.p.Reconnect(t.Context()))
		c.waitConnect(t)
		c.emit(&evConnected)
	}
}

func TestSingleInstanceLock(t *testing.T) {
	t.Parallel()
	locker := &fakeLocker{}
	h := newHarness(t, func(o *Options) { o.Locker = locker })
	linked := newLinkedFake()
	h.factory.linked = linked
	h.start()

	// Not the owner: disconnected(owned_by_other_instance), nothing connects.
	h.requireState(domain.WADisconnected, ReasonOwnedByOther)
	linked.noMoreConnects(t)
	assert.Equal(t, domain.WADisconnected, h.sessions.current().State)
	assert.Equal(t, ReasonOwnedByOther, h.sessions.current().Reason)
	_, err := h.p.StartPairing(t.Context())
	assert.ErrorIs(t, err, ErrOwnedByOtherInstance)

	// The retry loop sleeps 30 s, then takes over once the lock is free.
	assert.Equal(t, 30*time.Second, h.sleeper.next(t))
	locker.setFree()
	h.sleeper.unblock()
	linked.waitConnect(t)
	linked.emit(&evConnected)
	h.requireState(domain.WAConnected, "")

	// Stop releases the lock.
	require.NoError(t, h.p.Stop(t.Context()))
	locker.mu.Lock()
	defer locker.mu.Unlock()
	assert.Equal(t, 1, locker.released)
}

func TestSingleInstanceLock_ManualReconnectRetriesTheLock(t *testing.T) {
	t.Parallel()
	locker := &fakeLocker{}
	h := newHarness(t, func(o *Options) { o.Locker = locker })
	linked := newLinkedFake()
	h.factory.linked = linked
	h.start()
	h.requireState(domain.WADisconnected, ReasonOwnedByOther)

	assert.ErrorIs(t, h.p.Reconnect(t.Context()), ErrOwnedByOtherInstance)
	locker.setFree()
	require.NoError(t, h.p.Reconnect(t.Context()))
	linked.waitConnect(t)
	linked.emit(&evConnected)
	h.requireState(domain.WAConnected, "")
}
