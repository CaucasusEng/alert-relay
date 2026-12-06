package whatsapp

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// waitTimeout bounds every wait on a channel in these tests.
const waitTimeout = 5 * time.Second

// testJID is a fake linked number.
var testJID = types.NewJID("15550001111", types.DefaultUserServer)

type sentMsg struct {
	To   types.JID
	Text string
}

// fakeClient is a scripted waClient. Events are emitted synchronously by the
// test through emit, so state assertions need no sleeping.
type fakeClient struct {
	mu       sync.Mutex
	handlers map[uint32]func(any)
	nextID   uint32

	id          *types.JID
	identity    Identity
	connected   bool
	connectErrs []error // consumed one per Connect call
	autoConnect bool    // emit Connected from Connect (a reconnect of a linked device)
	connects    int
	disconnects int
	removed     int
	logoutErr   error
	logouts     int
	deleted     int
	qr          chan whatsmeow.QRChannelItem
	qrErr       error
	qrCalls     int
	order       []string // "qr", "connect": proves GetQRChannel precedes Connect
	sendErr     error
	sent        []sentMsg
	connectCh   chan struct{} // one tick per Connect call
	onPair      func(jid types.JID)

	groups      []*types.GroupInfo
	groupsErr   error
	groupsCalls int
	contacts    map[types.JID]types.ContactInfo
	contactsErr error
}

func newFakeClient() *fakeClient {
	return &fakeClient{
		handlers:  map[uint32]func(any){},
		qr:        make(chan whatsmeow.QRChannelItem, 16),
		connectCh: make(chan struct{}, 64),
	}
}

func newLinkedFake() *fakeClient {
	c := newFakeClient()
	id := testJID
	c.id = &id
	c.identity = Identity{PushName: "Ops Phone", Platform: "android"}
	c.autoConnect = false
	return c
}

func (c *fakeClient) Connect() error {
	c.mu.Lock()
	c.connects++
	c.order = append(c.order, "connect")
	var err error
	if len(c.connectErrs) > 0 {
		err, c.connectErrs = c.connectErrs[0], c.connectErrs[1:]
	}
	if err == nil {
		c.connected = true
	}
	auto := c.autoConnect && err == nil
	c.mu.Unlock()
	c.connectCh <- struct{}{}
	if auto {
		c.emit(&evConnected)
	}
	return err
}

func (c *fakeClient) Disconnect() {
	c.mu.Lock()
	c.disconnects++
	c.connected = false
	c.mu.Unlock()
}

func (c *fakeClient) IsConnected() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.connected }
func (c *fakeClient) IsLoggedIn() bool  { return c.IsConnected() }

func (c *fakeClient) Logout(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.logouts++
	if c.logoutErr != nil {
		return c.logoutErr
	}
	c.connected = false
	c.id = nil
	return nil
}

func (c *fakeClient) GetQRChannel(context.Context) (<-chan whatsmeow.QRChannelItem, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.qrCalls++
	c.order = append(c.order, "qr")
	if c.qrErr != nil {
		return nil, c.qrErr
	}
	return c.qr, nil
}

func (c *fakeClient) SendMessage(_ context.Context, to types.JID, text string, _ time.Duration) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sendErr != nil {
		return "", c.sendErr
	}
	c.sent = append(c.sent, sentMsg{To: to, Text: text})
	return "3EB0FAKEID", nil
}

func (c *fakeClient) AddEventHandler(fn func(any)) uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	c.handlers[c.nextID] = fn
	return c.nextID
}

func (c *fakeClient) RemoveEventHandler(id uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.handlers, id)
	c.removed++
}

func (c *fakeClient) StoreID() (types.JID, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.id == nil {
		return types.JID{}, false
	}
	return *c.id, true
}

func (c *fakeClient) Identity() Identity { c.mu.Lock(); defer c.mu.Unlock(); return c.identity }

func (c *fakeClient) DeleteStore(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deleted++
	c.id = nil
	return nil
}

func (c *fakeClient) JoinedGroups(context.Context) ([]*types.GroupInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.groupsCalls++
	return c.groups, c.groupsErr
}

func (c *fakeClient) KnownContacts(context.Context) (map[types.JID]types.ContactInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.contacts, c.contactsErr
}

// emit delivers evt to the registered handlers, like whatsmeow's dispatcher.
func (c *fakeClient) emit(evt any) {
	c.mu.Lock()
	hs := make([]func(any), 0, len(c.handlers))
	for _, h := range c.handlers {
		hs = append(hs, h)
	}
	c.mu.Unlock()
	for _, h := range hs {
		h(evt)
	}
}

func (c *fakeClient) counts() (connects, disconnects, logouts, deleted, removed int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connects, c.disconnects, c.logouts, c.deleted, c.removed
}

func (c *fakeClient) handlerCount() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.handlers) }

func (c *fakeClient) waitConnect(t *testing.T) {
	t.Helper()
	select {
	case <-c.connectCh:
	case <-time.After(waitTimeout):
		t.Fatal("timed out waiting for Connect")
	}
}

func (c *fakeClient) noMoreConnects(t *testing.T) {
	t.Helper()
	select {
	case <-c.connectCh:
		t.Fatal("unexpected Connect call")
	default:
	}
}

// completePairing simulates the phone scanning the code: PairSuccess, the QR
// "success" item, channel close, then the reconnect's Connected event.
func (c *fakeClient) completePairing(jid types.JID) {
	c.mu.Lock()
	c.id = &jid
	c.identity = Identity{PushName: "Ops Phone", Platform: "android"}
	hook := c.onPair
	c.mu.Unlock()
	if hook != nil {
		hook(jid)
	}
	c.emit(newPairSuccess(jid))
	c.qr <- whatsmeow.QRChannelSuccess
	close(c.qr)
	c.emit(&evConnected)
}

// fakeFactory hands out scripted clients.
type fakeFactory struct {
	mu         sync.Mutex
	linked     *fakeClient
	fresh      []*fakeClient
	prepareErr error
	prepared   int
	newFresh   func() *fakeClient
}

func (f *fakeFactory) Prepare(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prepared++
	return f.prepareErr
}

func (f *fakeFactory) Linked(context.Context) (waClient, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.linked == nil {
		return nil, nil
	}
	return f.linked, nil
}

func (f *fakeFactory) Fresh(context.Context) (waClient, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var c *fakeClient
	if f.newFresh != nil {
		c = f.newFresh()
	} else {
		c = newFakeClient()
	}
	f.fresh = append(f.fresh, c)
	return c, nil
}

func (f *fakeFactory) freshClient(t *testing.T, i int) *fakeClient {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	require.Greater(t, len(f.fresh), i, "fresh client %d was not created", i)
	return f.fresh[i]
}

func (f *fakeFactory) freshCount() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.fresh) }

// fakeSessions is an in-memory store.WhatsAppRepo.
type fakeSessions struct {
	mu    sync.Mutex
	row   domain.WhatsAppSession
	saves int
}

func (s *fakeSessions) Get(context.Context) (domain.WhatsAppSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.row.ID == "" {
		return domain.WhatsAppSession{ID: "default", OwnerID: domain.DefaultOwnerID, State: domain.WADisconnected}, nil
	}
	return s.row, nil
}

func (s *fakeSessions) Save(_ context.Context, w domain.WhatsAppSession) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.row = w
	s.saves++
	return nil
}

func (s *fakeSessions) current() domain.WhatsAppSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.row
}

// fakeLocker is a controllable store.Locker.
type fakeLocker struct {
	mu       sync.Mutex
	free     bool
	attempts int
	released int
}

func (l *fakeLocker) TryLock(context.Context, string) (func(), bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.attempts++
	if !l.free {
		return func() {}, false, nil
	}
	l.free = false
	return func() { l.mu.Lock(); l.released++; l.free = true; l.mu.Unlock() }, true, nil
}

func (l *fakeLocker) setFree() { l.mu.Lock(); l.free = true; l.mu.Unlock() }

// recMetrics records metric calls.
type recMetrics struct {
	mu     sync.Mutex
	states []string
	evts   []string
}

func (r *recMetrics) WhatsAppState(s string) {
	r.mu.Lock()
	r.states = append(r.states, s)
	r.mu.Unlock()
}
func (r *recMetrics) WhatsAppEvent(e string) { r.mu.Lock(); r.evts = append(r.evts, e); r.mu.Unlock() }

func (r *recMetrics) events() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.evts...)
}

func (r *recMetrics) lastState() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.states) == 0 {
		return ""
	}
	return r.states[len(r.states)-1]
}

// sleeper replaces the manager's sleep: it records the requested delays and
// blocks until the test releases it (or the context ends), so supervisor
// behaviour is deterministic and instant.
type sleeper struct {
	mu       sync.Mutex
	delays   []time.Duration
	requests chan time.Duration
	release  chan struct{}
	auto     bool // return immediately instead of blocking
}

func newSleeper(auto bool) *sleeper {
	return &sleeper{requests: make(chan time.Duration, 64), release: make(chan struct{}, 64), auto: auto}
}

func (s *sleeper) sleep(ctx context.Context, d time.Duration) error {
	s.mu.Lock()
	s.delays = append(s.delays, d)
	s.mu.Unlock()
	s.requests <- d
	if s.auto {
		return ctx.Err()
	}
	select {
	case <-s.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// next waits for the next sleep request and returns its duration.
func (s *sleeper) next(t *testing.T) time.Duration {
	t.Helper()
	select {
	case d := <-s.requests:
		return d
	case <-time.After(waitTimeout):
		t.Fatal("timed out waiting for the supervisor to sleep")
		return 0
	}
}

func (s *sleeper) unblock() { s.release <- struct{}{} }

type harness struct {
	t        *testing.T
	p        *Provider
	factory  *fakeFactory
	sessions *fakeSessions
	metrics  *recMetrics
	sleeper  *sleeper
	logs     *syncBuf
}

type harnessOpt func(*Options)

// newHarness builds a Provider over fakes. The caller sets factory.linked
// before Start to simulate a stored device.
func newHarness(t *testing.T, opts ...harnessOpt) *harness {
	t.Helper()
	h := &harness{
		t:        t,
		factory:  &fakeFactory{},
		sessions: &fakeSessions{},
		metrics:  &recMetrics{},
		sleeper:  newSleeper(false),
		logs:     &syncBuf{},
	}
	o := Options{
		Sessions:       h.sessions,
		Metrics:        h.metrics,
		Logger:         slog.New(slog.NewTextHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		PairingTimeout: time.Minute,
		factory:        h.factory,
		sleep:          func(ctx context.Context, d time.Duration) error { return h.sleeper.sleep(ctx, d) },
	}
	for _, f := range opts {
		f(&o)
	}
	p, err := New(o)
	require.NoError(t, err)
	h.p = p
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
		defer cancel()
		_ = p.Stop(ctx)
	})
	return h
}

func (h *harness) start() {
	h.t.Helper()
	require.NoError(h.t, h.p.Start(h.t.Context()))
}

func (h *harness) state() (domain.WhatsAppState, string) {
	st := h.p.Status()
	return domain.WhatsAppState(st.State), st.Info["reason"]
}

func (h *harness) requireState(want domain.WhatsAppState, reason string) {
	h.t.Helper()
	got, gotReason := h.state()
	require.Equal(h.t, want, got, "state (reason %q)", gotReason)
	require.Equal(h.t, reason, gotReason, "reason")
}

// connectLinked starts with a linked device and drives it to connected.
func (h *harness) connectLinked() *fakeClient {
	h.t.Helper()
	c := newLinkedFake()
	h.factory.linked = c
	h.start()
	c.waitConnect(h.t)
	c.emit(&evConnected)
	h.requireState(domain.WAConnected, "")
	return c
}

// syncBuf is a goroutine-safe log sink.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

var errTest = errors.New("scripted failure")
