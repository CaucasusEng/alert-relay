package whatsapp

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider"
	"github.com/NoobforAl/alert-relay/internal/store/sqlite"
)

// patientTempDir is a temp dir whose removal tolerates Windows file handles
// that linger for a moment after a database closes.
func patientTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "alert-relay-wa-*")
	require.NoError(t, err)
	t.Cleanup(func() {
		deadline := time.Now().Add(10 * time.Second)
		for {
			err := os.RemoveAll(dir)
			if err == nil || time.Now().After(deadline) {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
	return dir
}

// dbClients tracks the fake clients the real sqlstore factory wrapped, and how
// each was obtained.
type dbClients struct {
	mu      sync.Mutex
	clients []*fakeClient
	devices []*store.Device
}

// wrapOver returns the wrap hook of the real sqlFactory: every client is a fake
// bound to the real sqlstore device, so "pairing" writes a real device row.
func (d *dbClients) wrapOver(container func() *sqlFactory) func(*store.Device) waClient {
	return func(dev *store.Device) waClient {
		c := newFakeClient()
		if dev.ID != nil { // a linked device loaded from the database
			id := *dev.ID
			c.id = &id
			c.identity = Identity{PushName: dev.PushName, Platform: dev.Platform}
			c.autoConnect = true
		}
		c.onPair = func(jid types.JID) {
			dev.ID = &jid
			dev.PushName = "Ops Phone"
			dev.Platform = "android"
			// The real pairing fills the signed device identity; a zero value is
			// enough for the row.
			dev.Account = &waAdv.ADVSignedDeviceIdentity{Details: []byte("d"), AccountSignature: make([]byte, 64),
				AccountSignatureKey: make([]byte, 32), DeviceSignature: make([]byte, 64)}
			if err := container().container.PutDevice(context.Background(), dev); err != nil {
				panic(err) // surfaces as a failed test
			}
		}
		d.mu.Lock()
		d.clients = append(d.clients, c)
		d.devices = append(d.devices, dev)
		d.mu.Unlock()
		return c
	}
}

func (d *dbClients) last(t *testing.T) *fakeClient {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	require.NotEmpty(t, d.clients)
	return d.clients[len(d.clients)-1]
}

func (d *dbClients) count() int { d.mu.Lock(); defer d.mu.Unlock(); return len(d.clients) }

// openProvider opens the SQLite store at path and builds a provider on its
// dedicated whatsmeow handle with the real sqlstore underneath.
func openProvider(t *testing.T, path string, clients *dbClients) (*Provider, *sqlite.Store) {
	t.Helper()
	ctx := t.Context()
	s, err := sqlite.Open(ctx, sqlite.Options{Path: path, Migrate: true})
	require.NoError(t, err)
	db, dialect := s.WhatsmeowDB()
	require.Equal(t, "sqlite", dialect)

	var p *Provider
	p, err = New(Options{
		DB:       db,
		Dialect:  dialect,
		Sessions: s.WhatsApp(),
		Locker:   nil,
		wrap: clients.wrapOver(func() *sqlFactory {
			f, ok := p.factory.(*sqlFactory)
			require.True(t, ok)
			return f
		}),
		sleep:          func(ctx context.Context, d time.Duration) error { <-ctx.Done(); return ctx.Err() },
		PairingTimeout: time.Minute,
	})
	require.NoError(t, err)
	return p, s
}

// TestRestartPersistence pairs with a fake client over a real SQLite file and
// the real whatsmeow sqlstore, restarts the whole provider over the same file
// and asserts it reconnects as connected without any pairing.
func TestRestartPersistence(t *testing.T) {
	t.Parallel()
	path := filepath.Join(patientTempDir(t), "app.db")
	clients := &dbClients{}

	// First run: fresh install, pair, connected.
	p1, s1 := openProvider(t, path, clients)
	require.NoError(t, p1.Start(t.Context()))
	assert.Equal(t, string(domain.WADisconnected), p1.Status().State)
	assert.Equal(t, "false", p1.Status().Info["paired"])

	ch, err := p1.StartPairing(t.Context())
	require.NoError(t, err)
	c1 := clients.last(t)
	c1.waitConnect(t)
	c1.qr <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: canaryQR, Timeout: time.Minute}
	assert.Equal(t, provider.PairingQR, recv(t, ch).Type)
	c1.completePairing(testJID)
	assert.Equal(t, provider.PairingSuccess, recv(t, ch).Type)
	assert.Equal(t, string(domain.WAConnected), p1.Status().State)

	// The real sqlstore now holds the device row.
	f1, ok := p1.factory.(*sqlFactory)
	require.True(t, ok)
	devs, err := f1.container.GetAllDevices(t.Context())
	require.NoError(t, err)
	require.Len(t, devs, 1)
	assert.Equal(t, "15550001111", devs[0].ID.User)

	require.NoError(t, p1.Stop(t.Context()))
	row, err := s1.WhatsApp().Get(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "15550001111", row.Phone)
	require.NoError(t, s1.Close())
	pairedClients := clients.count()

	// Second run over the same file: the device survives, no QR is involved.
	p2, s2 := openProvider(t, path, clients)
	t.Cleanup(func() { _ = s2.Close() })
	require.NoError(t, p2.Start(t.Context()))
	assert.Equal(t, "true", p2.Status().Info["paired"], "device found in the store")
	c2 := clients.last(t)
	assert.Equal(t, pairedClients+1, clients.count())
	c2.waitConnect(t) // the supervisor connects; autoConnect emits Connected
	assert.Eventually(t, func() bool { return p2.Status().State == string(domain.WAConnected) }, waitTimeout, time.Millisecond)
	c2.mu.Lock()
	assert.Zero(t, c2.qrCalls, "no pairing after a restart")
	c2.mu.Unlock()
	assert.Equal(t, "15550001111", p2.Status().Info["phone"])

	// Logout removes the device row (the fake's Logout only unlinks in memory,
	// so apply the store deletion the real client performs).
	f2, ok := p2.factory.(*sqlFactory)
	require.True(t, ok)
	require.NoError(t, p2.Logout(t.Context()))
	devs2, err := f2.container.GetAllDevices(t.Context())
	require.NoError(t, err)
	if len(devs2) > 0 { // emulate whatsmeow's Store.Delete done by Client.Logout
		require.NoError(t, f2.container.DeleteDevice(t.Context(), devs2[0]))
	}
	assert.Equal(t, string(domain.WALoggedOut), p2.Status().State)
	require.NoError(t, p2.Stop(t.Context()))

	// Third run: logged_out survives the restart and no device exists.
	require.NoError(t, s2.Close())
	p3, s3 := openProvider(t, path, clients)
	t.Cleanup(func() { _ = s3.Close() })
	require.NoError(t, p3.Start(t.Context()))
	assert.Equal(t, string(domain.WALoggedOut), p3.Status().State)
	assert.Equal(t, ReasonUserLogout, p3.Status().Info["reason"])
	assert.Equal(t, "false", p3.Status().Info["paired"])
	require.NoError(t, p3.Stop(t.Context()))
}

// TestWhatsmeowHandleDialectAndForeignKeys checks the real wiring: the store's
// dedicated handle uses the "sqlite" dialect, whatsmeow migrates its own tables
// on it (which requires foreign_keys on every pooled connection) and the app
// tables keep working next to them.
func TestWhatsmeowHandleDialectAndForeignKeys(t *testing.T) {
	t.Parallel()
	clients := &dbClients{}
	p, s := openProvider(t, filepath.Join(patientTempDir(t), "wm.db"), clients)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, p.Start(t.Context()), "sqlstore.Upgrade succeeds on the store's whatsmeow pool")

	db, _ := s.WhatsmeowDB()
	var n int
	require.NoError(t, db.QueryRowContext(t.Context(),
		`SELECT count(*) FROM sqlite_master WHERE type='table' AND name LIKE 'whatsmeow_%'`).Scan(&n))
	assert.Positive(t, n)
	var fk int
	require.NoError(t, db.QueryRowContext(t.Context(), `PRAGMA foreign_keys`).Scan(&fk))
	assert.Equal(t, 1, fk)
	require.NoError(t, s.Ping(t.Context()))
	require.NoError(t, p.Stop(t.Context()))
}
