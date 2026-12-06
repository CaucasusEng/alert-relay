package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/mdp/qrterminal/v3"
	"go.mau.fi/whatsmeow"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
)

var (
	errPairingCancelled = errors.New("pairing cancelled")
	errPairingTimeout   = errors.New("pairing timed out")
)

type pairOutcome int

const (
	outcomeSuccess pairOutcome = iota
	outcomeTimeout
	outcomeCancelled
	outcomeError
)

// terminalHint is the one line printed before the first terminal QR.
const terminalHint = "Scan with WhatsApp: Settings > Linked devices (code refreshes automatically)"

// pairingSession is the single active pairing.
type pairingSession struct {
	hub    *hub
	client waClient
	gen    uint64
	ctx    context.Context
	cancel func() // cancels with errPairingCancelled

	successOnce sync.Once
	connected   chan struct{} // closed when the post-pairing Connected event arrived
}

// markSuccess publishes the success event exactly once.
func (ps *pairingSession) markSuccess() {
	ps.successOnce.Do(func() {
		ps.hub.publish(provider.PairingEvent{Type: provider.PairingSuccess})
	})
}

// StartPairing implements provider.Pairing. It starts the single pairing
// session or attaches to the running one; the returned channel carries the
// latest QR immediately and is closed after the terminal event or when ctx is
// done. The session itself outlives ctx: it ends on success, timeout, error or
// CancelPairing.
//
//nolint:contextcheck // background persistence, supervisor and event handlers are deliberately detached from the caller's context
func (m *Manager) StartPairing(ctx context.Context) (<-chan provider.PairingEvent, error) {
	m.mu.Lock()
	if !m.started {
		m.mu.Unlock()
		return nil, ErrNotStarted
	}
	if ps := m.pairing; ps != nil {
		ch := ps.hub.subscribe(ctx)
		m.mu.Unlock()
		return ch, nil
	}
	if m.locker != nil && !m.owned {
		m.mu.Unlock()
		return nil, ErrOwnedByOtherInstance
	}
	if m.paired {
		m.mu.Unlock()
		return nil, ErrAlreadyPaired
	}

	c, err := m.factory.Fresh(ctx)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	gen := m.nextGen()
	pctx, cancelCause := context.WithCancelCause(m.rootCtx)
	tctx, cancelTimeout := context.WithTimeoutCause(pctx, m.pairingTimeout, errPairingTimeout)
	cancel := func() { cancelCause(errPairingCancelled); cancelTimeout() }
	qrCh, err := c.GetQRChannel(tctx)
	if err != nil {
		cancel()
		m.mu.Unlock()
		if errors.Is(err, whatsmeow.ErrQRAlreadyConnected) || errors.Is(err, whatsmeow.ErrQRStoreContainsID) {
			return nil, ErrAlreadyPaired
		}
		return nil, fmt.Errorf("whatsapp: prepare pairing: %w", scrubErr(err))
	}
	ps := &pairingSession{
		hub:       newHub(m.now),
		client:    c,
		gen:       gen,
		ctx:       tctx,
		cancel:    cancel,
		connected: make(chan struct{}),
	}
	// AddEventHandler only takes the client's own lock; no event can fire before
	// Connect, so registering under m.mu cannot deadlock with a running handler.
	id := c.AddEventHandler(func(evt any) { m.handle(gen, evt) })
	m.client, m.handlerID, m.gen = c, id, gen
	m.pairing = ps
	m.cancelSupervisorLocked()
	m.setStateLocked(domain.WAPairing, "")
	snap := m.snapshotLocked()
	ch := ps.hub.subscribe(ctx)
	m.wg.Add(1)
	m.mu.Unlock()

	m.persist(snap)
	m.log.Info("whatsapp pairing started")
	go m.runPairing(ps, qrCh)
	return ch, nil
}

// WatchPairing attaches to the running pairing session without starting one.
// ok is false when none is active.
func (m *Manager) WatchPairing(ctx context.Context) (<-chan provider.PairingEvent, bool) {
	m.mu.Lock()
	ps := m.pairing
	m.mu.Unlock()
	if ps == nil {
		return nil, false
	}
	return ps.hub.subscribe(ctx), true
}

// LatestQR returns the QR currently on offer (with its remaining lifetime).
// The code lives in memory only and is empty once pairing ends.
func (m *Manager) LatestQR() (provider.PairingEvent, bool) {
	m.mu.Lock()
	ps := m.pairing
	m.mu.Unlock()
	if ps == nil {
		return provider.PairingEvent{}, false
	}
	return ps.hub.currentQR()
}

// CancelPairing cancels the active pairing session. It reports whether one was
// active.
func (m *Manager) CancelPairing() bool {
	m.mu.Lock()
	ps := m.pairing
	m.mu.Unlock()
	if ps == nil {
		return false
	}
	ps.cancel()
	return true
}

// runPairing connects the unpaired client and forwards QR channel items to the
// hub until a terminal item, cancellation or timeout.
func (m *Manager) runPairing(ps *pairingSession, qrCh <-chan whatsmeow.QRChannelItem) {
	defer m.wg.Done()
	if err := ps.client.Connect(); err != nil {
		m.endPairing(ps, outcomeError, "could not reach WhatsApp")
		m.log.Warn("whatsapp pairing connect failed", "err", scrubErr(err))
		return
	}
	for {
		select {
		case <-ps.ctx.Done():
			m.finishFromContext(ps)
			return
		case item, ok := <-qrCh:
			if !ok {
				m.afterChannelClosed(ps)
				return
			}
			switch item.Event {
			case whatsmeow.QRChannelEventCode:
				ps.hub.publish(qrEvent(item.Code, item.Timeout))
			case whatsmeow.QRChannelSuccess.Event:
				ps.markSuccess() // Connected follows; the state flips there
			case whatsmeow.QRChannelTimeout.Event:
				m.endPairing(ps, outcomeTimeout, "")
				return
			case whatsmeow.QRChannelClientOutdated.Event:
				m.endPairing(ps, outcomeError, "WhatsApp rejected this client version; update alert-relay")
				return
			case whatsmeow.QRChannelScannedWithoutMultidevice.Event:
				m.endPairing(ps, outcomeError, "the phone does not support multi-device linking")
				return
			case whatsmeow.QRChannelEventPasskeyRequest, whatsmeow.QRChannelEventPasskeyResponse:
				m.endPairing(ps, outcomeError, "passkey pairing is not supported")
				return
			default: // "error", "err-unexpected-state", anything new
				m.endPairing(ps, outcomeError, "pairing failed ("+item.Event+")")
				return
			}
		}
	}
}

// afterChannelClosed handles the QR channel closing: after a success item the
// post-pairing Connected event is awaited; otherwise the pairing ended without
// a terminal item.
func (m *Manager) afterChannelClosed(ps *pairingSession) {
	m.mu.Lock()
	linked := m.paired
	m.mu.Unlock()
	if !linked {
		m.endPairing(ps, outcomeError, "pairing ended unexpectedly")
		return
	}
	select {
	case <-ps.connected:
	case <-ps.ctx.Done():
		m.finishFromContext(ps)
	}
}

func (m *Manager) finishFromContext(ps *pairingSession) {
	switch cause := context.Cause(ps.ctx); {
	case errors.Is(cause, errPairingTimeout):
		m.endPairing(ps, outcomeTimeout, "")
	case errors.Is(cause, errPairingCancelled):
		m.endPairing(ps, outcomeCancelled, "pairing cancelled")
	default: // shutdown
		m.endPairing(ps, outcomeCancelled, "shutting down")
	}
}

// endPairing finishes a pairing that did not reach Connected through
// handleConnected. It is idempotent per session.
func (m *Manager) endPairing(ps *pairingSession, out pairOutcome, msg string) {
	m.mu.Lock()
	if m.pairing != ps {
		m.mu.Unlock()
		return
	}
	m.pairing = nil
	ps.cancel()
	c, id := ps.client, m.handlerID
	linked := m.paired && m.client == c
	var terminal provider.PairingEvent
	switch out {
	case outcomeTimeout:
		terminal = provider.PairingEvent{Type: provider.PairingTimeout}
	case outcomeSuccess:
		terminal = provider.PairingEvent{Type: provider.PairingSuccess}
	default:
		terminal = provider.PairingEvent{Type: provider.PairingError, Err: msg}
	}
	if linked {
		// Pair success without the follow-up Connected (rare): keep the device,
		// let the supervisor connect.
		m.setStateLocked(domain.WADisconnected, ReasonConnecting)
		m.armSupervisorLocked(supAction{})
	} else {
		m.client = nil
		m.gen = m.nextGen()
		m.paired = false
		m.sess.JID, m.sess.Phone, m.sess.PushName, m.sess.Platform = "", "", "", ""
		if out == outcomeError {
			m.sess.LastError = msg
		}
		m.setStateLocked(domain.WADisconnected, "")
	}
	snap := m.snapshotLocked()
	m.mu.Unlock()

	if !linked {
		go func() {
			c.RemoveEventHandler(id)
			c.Disconnect()
		}()
	}
	ps.hub.publish(terminal)
	ps.hub.finish(&terminal)
	m.persist(snap)
	if out == outcomeError {
		m.event("pair_error")
	}
	m.log.Info("whatsapp pairing ended", "outcome", outcomeName(out))
}

func outcomeName(o pairOutcome) string {
	switch o {
	case outcomeSuccess:
		return "success"
	case outcomeTimeout:
		return "timeout"
	case outcomeCancelled:
		return "cancelled"
	default:
		return "error"
	}
}

// startTerminalPairing runs the opt-in terminal QR. Without a TTY
// it logs one info line and does nothing else. The QR text only goes to the
// terminal writer, never to a logger.
func (m *Manager) startTerminalPairing() {
	if !m.term.Enabled {
		return
	}
	if !m.term.isTTY() {
		m.log.Info("whatsapp is not paired; terminal pairing needs a TTY, use the admin page /whatsapp")
		return
	}
	m.mu.Lock()
	root := m.rootCtx
	m.mu.Unlock()
	ch, err := m.StartPairing(root)
	if err != nil {
		m.log.Warn("whatsapp terminal pairing not started", "err", err)
		return
	}
	out := m.term.out()
	go func() {
		first := true
		for ev := range ch {
			switch ev.Type {
			case provider.PairingQR:
				if first {
					_, _ = fmt.Fprintln(out, terminalHint)
					first = false
				}
				qrterminal.GenerateHalfBlock(ev.Code.Reveal(), qrterminal.L, out)
			case provider.PairingSuccess:
				_, _ = fmt.Fprintln(out, "WhatsApp linked.")
			case provider.PairingTimeout:
				_, _ = fmt.Fprintln(out, "WhatsApp pairing timed out; use the admin page /whatsapp to try again.")
			case provider.PairingError:
				_, _ = fmt.Fprintln(out, "WhatsApp pairing failed; use the admin page /whatsapp to try again.")
			}
		}
	}()
}
