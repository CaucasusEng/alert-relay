package whatsapp

import (
	"errors"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/secrets"
)

// errAlreadyConnected is whatsmeow's sentinel for a Connect on a live socket.
var errAlreadyConnected = whatsmeow.ErrAlreadyConnected

// scrubErr returns err with URLs, tokens and registered secrets removed, for
// use as a log attribute.
func scrubErr(err error) error { return secrets.SanitizeError(err) }

// handle is the whatsmeow event handler. gen identifies the client generation
// that registered it: events of a replaced or discarded client are ignored.
func (m *Manager) handle(gen uint64, evt any) {
	switch e := evt.(type) {
	case *events.Connected:
		m.handleConnected(gen)
	case *events.Disconnected:
		m.handleDisconnected(gen)
	case *events.LoggedOut:
		detail := ""
		if e.OnConnect {
			detail = e.Reason.String()
		}
		m.handleLoggedOut(gen, ReasonDeviceRemoved, detail)
	case *events.StreamReplaced:
		m.handleStreamReplaced(gen)
	case *events.TemporaryBan:
		m.handleTemporaryBan(gen, e.Expire)
	case *events.ClientOutdated:
		m.handleClientOutdated(gen)
	case *events.ConnectFailure:
		m.handleConnectFailure(gen, "connect failure: "+e.Reason.String())
	case *events.CATRefreshError:
		m.handleConnectFailure(gen, "token refresh failed")
	case *events.PairSuccess:
		m.handlePairSuccess(gen, e)
	case *events.PairError:
		m.handlePairError(gen)
	}
}

// handleConnected: disconnected|pairing -> connected (rows 4 and 13).
func (m *Manager) handleConnected(gen uint64) {
	m.mu.Lock()
	if m.gen != gen || m.client == nil {
		m.mu.Unlock()
		return
	}
	c := m.client
	ps := m.pairing
	m.pairing = nil
	m.cancelSupervisorLocked()
	m.bo.Reset()
	m.paired = true
	m.fillIdentityLocked(c)
	now := m.now()
	m.sess.LastConnectedAt = now
	if m.sess.PairedAt.IsZero() || ps != nil {
		m.sess.PairedAt = now
	}
	m.sess.LastError = ""
	m.setStateLocked(domain.WAConnected, "")
	snap := m.snapshotLocked()
	m.mu.Unlock()

	if ps != nil {
		ps.cancel()
		ps.markSuccess()
		ps.hub.finish(&provider.PairingEvent{Type: provider.PairingSuccess})
		close(ps.connected)
	}
	m.persist(snap)
	m.event("connected")
	m.log.Info("whatsapp connected")
}

// handleDisconnected: connected -> disconnected(network) and arm the watchdog (row 5).
func (m *Manager) handleDisconnected(gen uint64) {
	m.mu.Lock()
	if m.gen != gen || m.state != domain.WAConnected {
		m.mu.Unlock()
		return
	}
	m.sess.LastDisconnectedAt = m.now()
	m.setStateLocked(domain.WADisconnected, ReasonNetwork)
	// The library reconnects on its own; the watchdog only steps in when that
	// has not worked for a long time.
	m.armSupervisorLocked(supAction{delay: m.watchdogAfter, force: true, reasons: []string{ReasonNetwork}})
	snap := m.snapshotLocked()
	m.mu.Unlock()
	m.persist(snap)
	m.event("disconnected")
	m.log.Warn("whatsapp disconnected, the client is reconnecting")
}

// handleLoggedOut: any -> logged_out; the library already deleted the device (row 6).
func (m *Manager) handleLoggedOut(gen uint64, reason, detail string) {
	m.mu.Lock()
	if m.gen != gen || m.client == nil {
		m.mu.Unlock()
		return
	}
	c, id := m.client, m.handlerID
	m.client = nil
	m.gen = m.nextGen()
	m.cancelSupervisorLocked()
	ps := m.pairing
	m.pairing = nil
	m.paired = false
	m.sess.JID, m.sess.Phone, m.sess.PushName, m.sess.Platform = "", "", "", ""
	m.sess.LoggedOutAt = m.now()
	m.sess.LastError = detail
	m.setStateLocked(domain.WALoggedOut, reason)
	snap := m.snapshotLocked()
	m.mu.Unlock()

	if ps != nil {
		ps.cancel()
		term := provider.PairingEvent{Type: provider.PairingError, Err: "device was removed"}
		ps.hub.publish(term)
		ps.hub.finish(&term)
	}
	go func() { // never block the library's event loop on teardown
		c.RemoveEventHandler(id)
		c.Disconnect()
	}()
	m.persist(snap)
	m.event("logged_out")
	m.log.Error("whatsapp device was unlinked; pair again to resume sending", "reason", reason, "detail", detail)
}

// handleStreamReplaced: no auto-reconnect; needs a manual Reconnect (row 7).
func (m *Manager) handleStreamReplaced(gen uint64) {
	if !m.markDisconnected(gen, ReasonStreamReplaced, "", time.Time{}) {
		return
	}
	m.event("stream_replaced")
	m.log.Error("whatsapp session was opened by another client (stream replaced); automatic reconnect is off, use Reconnect")
}

// handleClientOutdated: no retry (row 9).
func (m *Manager) handleClientOutdated(gen uint64) {
	if !m.markDisconnected(gen, ReasonClientOutdated, "", time.Time{}) {
		return
	}
	m.event("client_outdated")
	m.log.Error("whatsapp rejected this client version; update alert-relay (whatsmeow)")
}

// markDisconnected moves to disconnected(reason), cancels the supervisor and
// optionally records an error text or ban expiry. It reports whether gen was
// current.
func (m *Manager) markDisconnected(gen uint64, reason, lastErr string, banUntil time.Time) bool {
	m.mu.Lock()
	if m.gen != gen || m.client == nil || m.pairing != nil {
		m.mu.Unlock()
		return false
	}
	m.cancelSupervisorLocked()
	m.sess.LastDisconnectedAt = m.now()
	if lastErr != "" {
		m.sess.LastError = lastErr
	}
	m.setStateLocked(domain.WADisconnected, reason)
	m.bannedUntil = banUntil
	snap := m.snapshotLocked()
	m.mu.Unlock()
	m.persist(snap)
	return true
}

// handleTemporaryBan: sends paused; reconnect after Expire (row 8).
func (m *Manager) handleTemporaryBan(gen uint64, expire time.Duration) {
	if expire <= 0 {
		expire = time.Minute
	}
	until := m.now().Add(expire)
	if !m.markDisconnected(gen, ReasonTemporaryBan, "", until) {
		return
	}
	m.mu.Lock()
	if m.gen == gen {
		m.armSupervisorLocked(supAction{delay: expire, force: true, reasons: []string{ReasonTemporaryBan}})
	}
	m.mu.Unlock()
	m.event("temporary_ban")
	m.log.Error("whatsapp temporarily banned this number; sends are paused", "expires_in", expire.String())
}

// handleConnectFailure: retry slowly with backoff (row 10). Unknown failure
// codes are treated as recoverable because the library gives no list.
func (m *Manager) handleConnectFailure(gen uint64, text string) {
	if !m.markDisconnected(gen, ReasonConnectFailure, text, time.Time{}) {
		return
	}
	m.mu.Lock()
	if m.gen == gen {
		m.armSupervisorLocked(supAction{
			delay: m.nextBackoffLocked(), force: true, reasons: []string{ReasonConnectFailure},
		})
	}
	m.mu.Unlock()
	m.event("connect_failure")
	m.log.Warn("whatsapp connect failure, retrying with backoff", "detail", text)
}

// handlePairSuccess records the new identity; the state becomes connected on
// the Connected event that follows (row 13).
func (m *Manager) handlePairSuccess(gen uint64, e *events.PairSuccess) {
	m.mu.Lock()
	if m.gen != gen {
		m.mu.Unlock()
		return
	}
	m.paired = true
	m.sess.JID = e.ID.ToNonAD().String()
	m.sess.Phone = e.ID.User
	if e.Platform != "" {
		m.sess.Platform = e.Platform
	}
	m.sess.PairedAt = m.now()
	ps := m.pairing
	snap := m.snapshotLocked()
	m.mu.Unlock()
	if ps != nil {
		ps.markSuccess()
	}
	m.persist(snap)
	m.event("pair_success")
	m.log.Info("whatsapp pairing succeeded, waiting for the connection")
}

func (m *Manager) handlePairError(gen uint64) {
	m.mu.Lock()
	ps := m.pairing
	cur := m.gen == gen
	m.mu.Unlock()
	if !cur || ps == nil {
		return
	}
	m.event("pair_error")
	m.endPairing(ps, outcomeError, "pairing could not be completed")
}

// sendError maps a whatsmeow send failure to the typed provider errors (11.7).
func (m *Manager) sendError(err error) error {
	clean := scrubErr(err)
	switch {
	case errors.Is(err, whatsmeow.ErrNotConnected), errors.Is(err, whatsmeow.ErrNotLoggedIn):
		return provider.NotConnected("connection lost during send")
	case errors.Is(err, whatsmeow.ErrRecipientADJID),
		errors.Is(err, whatsmeow.ErrBroadcastListUnsupported),
		errors.Is(err, whatsmeow.ErrUnknownServer):
		return provider.Permanent(clean, "whatsapp_recipient")
	default:
		return provider.Retryable(clean, "whatsapp_send")
	}
}
