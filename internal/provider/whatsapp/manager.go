package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cenkalti/backoff/v7"
	"go.mau.fi/whatsmeow/store"
	"golang.org/x/term"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	appstore "github.com/NoobforAl/alert-relay/internal/store"
)

// Reasons attached to the disconnected and logged_out states (Status.Info["reason"]).
const (
	ReasonConnecting      = "connecting"
	ReasonNetwork         = "network"
	ReasonStreamReplaced  = "stream_replaced"
	ReasonTemporaryBan    = "temporary_ban"
	ReasonClientOutdated  = "client_outdated"
	ReasonConnectFailure  = "connect_failure"
	ReasonUserLogout      = "user_logout"
	ReasonDeviceRemoved   = "device_removed"
	ReasonOwnedByOther    = "owned_by_other_instance"
	ReasonStopped         = "stopped"
	lockName              = "whatsapp"
	defaultWatchdog       = 10 * time.Minute
	defaultLockRetry      = 30 * time.Second
	defaultLogoutTimeout  = 15 * time.Second
	defaultPairingTimeout = 3 * time.Minute
	defaultSendTimeout    = 30 * time.Second
	persistTimeout        = 5 * time.Second
)

// Recorder is the part of metrics.Recorder the manager uses.
type Recorder interface {
	WhatsAppState(state string)
	WhatsAppEvent(event string)
}

type noopRecorder struct{}

func (noopRecorder) WhatsAppState(string) {}
func (noopRecorder) WhatsAppEvent(string) {}

// TerminalOptions configures the opt-in terminal QR pairing.
type TerminalOptions struct {
	// Enabled turns terminal pairing on (whatsapp.pairing.terminal).
	Enabled bool
	// Out receives the hint line and the QR. Default os.Stdout.
	Out io.Writer
	// IsTTY reports whether Out is a terminal. Default: Out is an *os.File for
	// which golang.org/x/term reports a terminal.
	IsTTY func() bool
}

// Manager owns the WhatsApp client and the state machine. Its
// zero value is not usable; build it through New (as part of Provider).
type Manager struct {
	log     *slog.Logger
	now     func() time.Time
	sleep   func(ctx context.Context, d time.Duration) error
	factory clientFactory
	// sessions persists the display row; locker is the single-instance guard
	// (nil: not used).
	sessions appstore.WhatsAppRepo
	locker   appstore.Locker
	metrics  Recorder
	term     TerminalOptions

	sendTimeout    time.Duration
	pairingTimeout time.Duration
	watchdogAfter  time.Duration
	lockRetry      time.Duration
	logoutTimeout  time.Duration
	reconnectInit  time.Duration
	reconnectMax   time.Duration

	genCounter atomic.Uint64

	// persistMu serialises row writes; persisted is the newest version written.
	persistMu sync.Mutex
	// detached is the base of background writes: row persistence must outlive
	// any request context and the root context cancelled by Stop.
	detached  context.Context
	persisted uint64

	ownMu sync.Mutex // serialises lock acquisition and bring-up

	mu          sync.Mutex
	started     bool
	owned       bool
	rootCtx     context.Context
	rootCancel  context.CancelFunc
	releaseLock func()
	client      waClient
	handlerID   uint32
	gen         uint64
	state       domain.WhatsAppState
	reason      string
	since       time.Time
	paired      bool
	bannedUntil time.Time
	sess        domain.WhatsAppSession // persisted identity and timestamps
	ver         uint64
	pairing     *pairingSession
	supCancel   context.CancelFunc
	bo          *backoff.ExponentialBackOff
	wg          sync.WaitGroup
}

// supAction describes one supervisor run.
type supAction struct {
	delay   time.Duration // wait before acting
	force   bool          // Disconnect before Connect
	reasons []string      // act only while disconnected with one of these reasons; empty: any
}

func (m *Manager) init() {
	m.detached = context.WithoutCancel(context.Background())
	m.state = domain.WADisconnected
	m.since = m.now()
	m.sess = domain.WhatsAppSession{ID: "default", OwnerID: domain.DefaultOwnerID}
	m.bo = &backoff.ExponentialBackOff{
		InitialInterval:     m.reconnectInit,
		RandomizationFactor: 0.2,
		Multiplier:          2,
		MaxInterval:         m.reconnectMax,
	}
	m.bo.Reset()
}

func (m *Manager) nextGen() uint64 { return m.genCounter.Add(1) }

// ---------------------------------------------------------------- lifecycle

// Start implements provider.Lifecycle. It returns quickly: connection problems
// are state, not startup errors. Only a broken device store fails Start.
//
//nolint:contextcheck // background persistence, supervisor and event handlers are deliberately detached from the caller's context
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return nil
	}
	m.started = true
	m.rootCtx, m.rootCancel = context.WithCancel(context.Background())
	m.mu.Unlock()

	if err := m.factory.Prepare(ctx); err != nil {
		m.abortStart()
		return err
	}
	if m.locker != nil {
		owned, err := m.tryOwn(ctx)
		if err != nil {
			m.abortStart()
			return err
		}
		if !owned {
			m.enterNotOwner()
		}
		return nil
	}
	m.ownMu.Lock()
	defer m.ownMu.Unlock()
	m.mu.Lock()
	m.owned = true
	m.mu.Unlock()
	if err := m.bringUp(ctx); err != nil {
		m.abortStart()
		return err
	}
	return nil
}

func (m *Manager) abortStart() {
	m.mu.Lock()
	m.started = false
	if m.rootCancel != nil {
		m.rootCancel()
	}
	m.mu.Unlock()
}

// tryOwn takes the single-instance lock and, when it is acquired for the first
// time, brings the client up. It reports whether this instance owns the session.
func (m *Manager) tryOwn(ctx context.Context) (bool, error) {
	m.ownMu.Lock()
	defer m.ownMu.Unlock()
	m.mu.Lock()
	if m.owned {
		m.mu.Unlock()
		return true, nil
	}
	m.mu.Unlock()
	release, ok, err := m.locker.TryLock(ctx, lockName)
	if err != nil {
		m.log.Warn("whatsapp single-instance lock check failed", "err", err)
		return false, nil
	}
	if !ok {
		return false, nil
	}
	m.mu.Lock()
	m.owned = true
	m.releaseLock = release
	m.mu.Unlock()
	if err := m.bringUp(ctx); err != nil {
		return true, err
	}
	return true, nil
}

// enterNotOwner records the owned_by_other_instance state and keeps retrying
// the lock so a failover instance takes over.
//
//nolint:contextcheck // background persistence, supervisor and event handlers are deliberately detached from the caller's context
func (m *Manager) enterNotOwner() {
	m.mu.Lock()
	m.setStateLocked(domain.WADisconnected, ReasonOwnedByOther)
	snap := m.snapshotLocked()
	root := m.rootCtx
	m.wg.Add(1)
	m.mu.Unlock()
	m.persist(snap)
	m.log.Warn("whatsapp session is owned by another instance; sends are deferred", "retry_in", m.lockRetry.String())

	go func() {
		defer m.wg.Done()
		for {
			if err := m.sleep(root, m.lockRetry); err != nil {
				return
			}
			owned, err := m.tryOwn(root)
			if err != nil {
				m.log.Error("whatsapp bring-up after taking the lock failed", "err", err)
			}
			if owned {
				return
			}
		}
	}()
}

// bringUp loads the persisted row and the device and starts connecting.
//
//nolint:contextcheck // background persistence, supervisor and event handlers are deliberately detached from the caller's context
func (m *Manager) bringUp(ctx context.Context) error {
	row, err := m.sessions.Get(ctx)
	if err != nil {
		m.log.Warn("whatsapp session row unreadable, starting from defaults", "err", err)
		row = domain.WhatsAppSession{ID: "default", OwnerID: domain.DefaultOwnerID, State: domain.WADisconnected}
	}
	c, err := m.factory.Linked(ctx)
	if err != nil {
		return err
	}

	m.mu.Lock()
	m.sess = row
	m.sess.State = ""
	var snap snapshot
	switch {
	case c != nil: // row 1: device found
		gen := m.nextGen()
		m.mu.Unlock()
		id := c.AddEventHandler(func(evt any) { m.handle(gen, evt) })
		m.mu.Lock()
		m.client, m.handlerID, m.gen = c, id, gen
		m.paired = true
		m.fillIdentityLocked(c)
		m.setStateLocked(domain.WADisconnected, ReasonConnecting)
		m.armSupervisorLocked(supAction{})
		snap = m.snapshotLocked()
		m.log.Info("whatsapp device found, connecting")
	case row.State == domain.WALoggedOut: // row 3: banner survives restarts
		m.paired = false
		m.setStateLocked(domain.WALoggedOut, row.Reason)
		snap = m.snapshotLocked()
	default: // row 2: fresh install
		m.paired = false
		m.setStateLocked(domain.WADisconnected, "")
		snap = m.snapshotLocked()
	}
	unpaired := c == nil
	m.mu.Unlock()
	m.persist(snap)

	if unpaired {
		m.startTerminalPairing()
	}
	return nil
}

// Stop implements provider.Lifecycle: it disconnects, cancels background work
// and releases the single-instance lock. It never logs the device out and does
// not change a persisted logged_out state.
//
//nolint:contextcheck // background persistence, supervisor and event handlers are deliberately detached from the caller's context
func (m *Manager) Stop(ctx context.Context) error {
	m.mu.Lock()
	if !m.started {
		m.mu.Unlock()
		return nil
	}
	m.started = false
	m.rootCancel()
	if m.supCancel != nil {
		m.supCancel()
		m.supCancel = nil
	}
	ps := m.pairing
	m.pairing = nil
	c, id := m.client, m.handlerID
	m.client = nil
	m.gen = m.nextGen()
	release := m.releaseLock
	m.releaseLock, m.owned = nil, false
	var snap snapshot
	if m.state != domain.WALoggedOut {
		m.setStateLocked(domain.WADisconnected, ReasonStopped)
	}
	snap = m.snapshotLocked()
	m.mu.Unlock()

	if ps != nil {
		ps.cancel()
		ps.hub.finish(nil)
	}
	if c != nil {
		c.RemoveEventHandler(id)
		c.Disconnect()
	}
	m.persist(snap)

	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		return fmt.Errorf("whatsapp stop: %w", ctx.Err())
	}
	if release != nil {
		release()
	}
	return nil
}

// Status implements provider.Lifecycle.
func (m *Manager) Status() provider.ProviderStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	info := map[string]string{"paired": strconv.FormatBool(m.paired)}
	if m.reason != "" {
		info["reason"] = m.reason
	}
	if m.paired && m.sess.Phone != "" {
		info["phone"] = m.sess.Phone
	}
	if m.sess.PushName != "" && m.paired {
		info["push_name"] = m.sess.PushName
	}
	if m.sess.Platform != "" && m.paired {
		info["platform"] = m.sess.Platform
	}
	if !m.sess.LastConnectedAt.IsZero() {
		info["last_connected_at"] = m.sess.LastConnectedAt.UTC().Format(time.RFC3339)
	}
	if !m.bannedUntil.IsZero() && m.reason == ReasonTemporaryBan {
		info["banned_until"] = m.bannedUntil.UTC().Format(time.RFC3339)
	}
	if m.pairing != nil {
		info["pairing"] = "true"
	}
	return provider.ProviderStatus{
		State:  string(m.state),
		Detail: detailFor(m.state, m.reason, m.paired),
		Since:  m.since,
		Info:   info,
	}
}

func detailFor(state domain.WhatsAppState, reason string, paired bool) string {
	switch state {
	case domain.WAConnected:
		return "connected"
	case domain.WAPairing:
		return "waiting for the QR code to be scanned"
	case domain.WALoggedOut:
		if reason == ReasonUserLogout {
			return "logged out; pair again to resume sending"
		}
		return "the linked device was removed; pair again to resume sending"
	}
	switch reason {
	case ReasonConnecting:
		return "connecting"
	case ReasonNetwork:
		return "connection lost, reconnecting"
	case ReasonStreamReplaced:
		return "the session was opened elsewhere (stream replaced); use Reconnect"
	case ReasonTemporaryBan:
		return "temporarily banned by WhatsApp; sends are paused"
	case ReasonClientOutdated:
		return "WhatsApp rejected this client version; update alert-relay (whatsmeow)"
	case ReasonConnectFailure:
		return "connection refused by WhatsApp, retrying"
	case ReasonOwnedByOther:
		return "another instance owns the WhatsApp session"
	case ReasonStopped:
		return "stopped"
	}
	if !paired {
		return "not linked"
	}
	return "disconnected"
}

// ---------------------------------------------------------------- state helpers

// snapshot is a persisted-row image with a monotonically increasing version.
type snapshot struct {
	ver uint64
	row domain.WhatsAppSession
}

// setStateLocked changes state and reason; the caller holds m.mu.
func (m *Manager) setStateLocked(st domain.WhatsAppState, reason string) {
	stateChanged := m.state != st
	if stateChanged || m.reason != reason {
		m.since = m.now()
	}
	m.state, m.reason = st, reason
	if stateChanged {
		m.metrics.WhatsAppState(string(st))
	}
	if st != domain.WADisconnected || reason != ReasonTemporaryBan {
		m.bannedUntil = time.Time{}
	}
}

func (m *Manager) snapshotLocked() snapshot {
	m.ver++
	row := m.sess
	row.ID = "default"
	row.State = m.state
	row.Reason = m.reason
	row.UpdatedAt = m.now()
	return snapshot{ver: m.ver, row: row}
}

// persist writes a snapshot unless a newer one was already written. It never
// holds m.mu, so a slow database cannot stall event handling.
func (m *Manager) persist(s snapshot) {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	if s.ver <= m.persisted {
		return
	}
	ctx, cancel := context.WithTimeout(m.detached, persistTimeout)
	defer cancel()
	if err := m.sessions.Save(ctx, s.row); err != nil {
		m.log.Warn("whatsapp session state not persisted", "err", err)
		return
	}
	m.persisted = s.ver
}

func (m *Manager) fillIdentityLocked(c waClient) {
	jid, ok := c.StoreID()
	if !ok {
		return
	}
	m.sess.JID = jid.ToNonAD().String()
	m.sess.Phone = jid.User
	id := c.Identity()
	if id.PushName != "" {
		m.sess.PushName = id.PushName
	}
	if id.Platform != "" {
		m.sess.Platform = id.Platform
	}
}

func (m *Manager) event(name string) { m.metrics.WhatsAppEvent(name) }

// ---------------------------------------------------------------- supervisor

// armSupervisorLocked replaces the active supervisor run with a new one for the
// current client. The caller holds m.mu.
func (m *Manager) armSupervisorLocked(a supAction) {
	if m.supCancel != nil {
		m.supCancel()
	}
	c, gen := m.client, m.gen
	if c == nil || m.rootCtx == nil {
		m.supCancel = nil
		return
	}
	ctx, cancel := context.WithCancel(m.rootCtx)
	m.supCancel = cancel
	m.wg.Add(1)
	go m.runSupervisor(ctx, c, gen, a)
}

func (m *Manager) cancelSupervisorLocked() {
	if m.supCancel != nil {
		m.supCancel()
		m.supCancel = nil
	}
}

// wanted reports whether the run for gen should still act.
func (m *Manager) wanted(gen uint64, a supAction) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gen != gen || m.client == nil || m.state != domain.WADisconnected || m.pairing != nil {
		return false
	}
	if len(a.reasons) == 0 {
		return true
	}
	return slices.Contains(a.reasons, m.reason)
}

// runSupervisor waits a.delay, then connects with exponential backoff until
// Connect succeeds (the Connected event then drives the state), the client is
// replaced, or the run is cancelled. It never runs after LoggedOut,
// StreamReplaced or ClientOutdated (the callers do not arm it for them).
//
//nolint:contextcheck // background persistence, supervisor and event handlers are deliberately detached from the caller's context
func (m *Manager) runSupervisor(ctx context.Context, c waClient, gen uint64, a supAction) {
	defer m.wg.Done()
	if a.delay > 0 {
		if err := m.sleep(ctx, a.delay); err != nil {
			return
		}
	}
	for {
		if ctx.Err() != nil || !m.wanted(gen, a) {
			return
		}
		if a.force {
			c.Disconnect()
			a.force = false
		}
		err := c.Connect()
		switch {
		case err == nil:
			return
		case errors.Is(err, errAlreadyConnected):
			return
		case errors.Is(err, store.ErrDeviceDeleted):
			m.log.Error("whatsapp device was deleted underneath the client")
			m.handleLoggedOut(gen, ReasonDeviceRemoved, "device store entry deleted")
			return
		}
		m.mu.Lock()
		wait := m.bo.NextBackOff()
		m.mu.Unlock()
		if wait <= 0 {
			wait = m.reconnectMax
		}
		m.log.Warn("whatsapp connect failed, will retry", "err", scrubErr(err), "retry_in", wait.String())
		if err := m.sleep(ctx, wait); err != nil {
			return
		}
	}
}

func (m *Manager) nextBackoffLocked() time.Duration {
	d := m.bo.NextBackOff()
	if d <= 0 {
		d = m.reconnectMax
	}
	return d
}

// ---------------------------------------------------------------- reconnect

// Reconnect implements the manual reconnect (clears
// stream_replaced / client_outdated and reconnects). With the single-instance
// lock it first retries taking the lock.
//
//nolint:contextcheck // background persistence, supervisor and event handlers are deliberately detached from the caller's context
func (m *Manager) Reconnect(ctx context.Context) error {
	m.mu.Lock()
	if !m.started {
		m.mu.Unlock()
		return ErrNotStarted
	}
	needOwn := m.locker != nil && !m.owned
	m.mu.Unlock()
	if needOwn {
		owned, err := m.tryOwn(ctx)
		if err != nil {
			return err
		}
		if !owned {
			return ErrOwnedByOtherInstance
		}
		return nil
	}

	m.mu.Lock()
	c := m.client
	switch {
	case m.pairing != nil:
		m.mu.Unlock()
		return ErrPairingActive
	case c == nil || !m.paired:
		m.mu.Unlock()
		return ErrNotLinked
	case m.state == domain.WAConnected:
		m.mu.Unlock()
		return nil
	}
	m.bo.Reset()
	m.setStateLocked(domain.WADisconnected, ReasonConnecting)
	m.armSupervisorLocked(supAction{force: true})
	snap := m.snapshotLocked()
	m.mu.Unlock()
	m.persist(snap)
	m.log.Info("whatsapp manual reconnect requested")
	return nil
}

// ---------------------------------------------------------------- logout

// Logout implements provider.Pairing. It unlinks the device and sets the
// logged_out state itself because Client.Logout emits no event. With no linked
// device it is a no-op (idempotent); with a pairing in progress and nothing
// linked it cancels the pairing.
//
//nolint:contextcheck // background persistence, supervisor and event handlers are deliberately detached from the caller's context
func (m *Manager) Logout(ctx context.Context) error {
	m.mu.Lock()
	if !m.started {
		m.mu.Unlock()
		return ErrNotStarted
	}
	c, id := m.client, m.handlerID
	linked := m.paired && c != nil
	ps := m.pairing
	if !linked {
		m.mu.Unlock()
		if ps != nil {
			m.CancelPairing()
		}
		return nil
	}
	m.pairing = nil
	m.cancelSupervisorLocked()
	m.gen = m.nextGen() // events of the dying client are ignored from here on
	m.mu.Unlock()

	if ps != nil {
		ps.cancel()
		ps.hub.finish(nil)
	}
	c.RemoveEventHandler(id)

	lctx, cancel := context.WithTimeout(ctx, m.logoutTimeout)
	defer cancel()
	if err := c.Logout(lctx); err != nil {
		m.log.Warn("whatsapp logout request failed, deleting the local device instead", "err", scrubErr(err))
		c.Disconnect()
		if derr := c.DeleteStore(ctx); derr != nil {
			m.log.Warn("whatsapp local device deletion failed", "err", scrubErr(derr))
		}
	}

	m.mu.Lock()
	if m.client == c {
		m.client = nil
	}
	m.paired = false
	m.sess.JID, m.sess.Phone, m.sess.PushName, m.sess.Platform = "", "", "", ""
	m.sess.LoggedOutAt = m.now()
	m.setStateLocked(domain.WALoggedOut, ReasonUserLogout)
	snap := m.snapshotLocked()
	m.mu.Unlock()
	m.persist(snap)
	m.event("user_logout")
	m.log.Info("whatsapp device unlinked by the user")
	return nil
}

// Repair is Logout (when a device is linked) followed by StartPairing.
func (m *Manager) Repair(ctx context.Context) (<-chan provider.PairingEvent, error) {
	if err := m.Logout(ctx); err != nil {
		return nil, err
	}
	return m.StartPairing(ctx)
}

// ---------------------------------------------------------------- terminal

func (t TerminalOptions) out() io.Writer {
	if t.Out != nil {
		return t.Out
	}
	return os.Stdout
}

func (t TerminalOptions) isTTY() bool {
	if t.IsTTY != nil {
		return t.IsTTY()
	}
	f, ok := t.out().(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}
