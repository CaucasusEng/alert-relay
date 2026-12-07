package whatsapp

import (
	"context"
	"fmt"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// Identity is the device metadata the manager persists for display.
type Identity struct {
	PushName string
	Platform string
}

// waClient is the part of *whatsmeow.Client the manager uses. It keeps the
// state machine unit-testable with a fake: tests never touch the network.
type waClient interface {
	// Connect dials WhatsApp. With auto-reconnect on, a retryable network failure
	// is retried in the background and Connect returns nil.
	Connect() error
	Disconnect()
	IsConnected() bool
	IsLoggedIn() bool
	// Logout unlinks the device on the server and deletes the local store. It
	// emits no event.
	Logout(ctx context.Context) error
	// GetQRChannel must be called before Connect on an unpaired client.
	GetQRChannel(ctx context.Context) (<-chan whatsmeow.QRChannelItem, error)
	// SendMessage sends a plain text message and returns the message id.
	SendMessage(ctx context.Context, to types.JID, text string, timeout time.Duration) (string, error)
	AddEventHandler(fn func(evt any)) uint32
	RemoveEventHandler(id uint32)
	// StoreID returns the linked JID, or false for an unpaired device.
	StoreID() (types.JID, bool)
	Identity() Identity
	// DeleteStore removes the device row (fallback when Logout fails).
	DeleteStore(ctx context.Context) error
	// JoinedGroups lists the groups this account is in (one server query).
	JoinedGroups(ctx context.Context) ([]*types.GroupInfo, error)
	// KnownContacts returns the contacts in the local store (no network).
	KnownContacts(ctx context.Context) (map[types.JID]types.ContactInfo, error)
}

// realClient adapts *whatsmeow.Client to waClient.
type realClient struct {
	cli *whatsmeow.Client
}

// newRealClient builds a whatsmeow client for dev with the supervisor-friendly
// defaults.
func newRealClient(dev *store.Device, log waLog.Logger) waClient {
	cli := whatsmeow.NewClient(dev, log)
	cli.EnableAutoReconnect = true
	cli.InitialAutoReconnect = true
	cli.AutoTrustIdentity = true
	return &realClient{cli: cli}
}

func (c *realClient) Connect() error {
	if err := c.cli.Connect(); err != nil {
		return fmt.Errorf("whatsapp: connect: %w", err)
	}
	return nil
}

func (c *realClient) Disconnect()       { c.cli.Disconnect() }
func (c *realClient) IsConnected() bool { return c.cli.IsConnected() }
func (c *realClient) IsLoggedIn() bool  { return c.cli.IsLoggedIn() }

func (c *realClient) Logout(ctx context.Context) error {
	if err := c.cli.Logout(ctx); err != nil {
		return fmt.Errorf("whatsapp: log out: %w", err)
	}
	return nil
}

func (c *realClient) GetQRChannel(ctx context.Context) (<-chan whatsmeow.QRChannelItem, error) {
	ch, err := c.cli.GetQRChannel(ctx)
	if err != nil {
		return nil, fmt.Errorf("whatsapp: open pairing QR channel: %w", err)
	}
	return ch, nil
}

func (c *realClient) SendMessage(ctx context.Context, to types.JID, text string, timeout time.Duration) (string, error) {
	resp, err := c.cli.SendMessage(ctx, to, &waE2E.Message{Conversation: new(text)},
		whatsmeow.SendRequestExtra{Timeout: timeout})
	if err != nil {
		return "", fmt.Errorf("whatsapp: send message: %w", err)
	}
	return resp.ID, nil
}

func (c *realClient) AddEventHandler(fn func(evt any)) uint32 {
	return c.cli.AddEventHandler(whatsmeow.EventHandler(fn))
}

func (c *realClient) RemoveEventHandler(id uint32) { c.cli.RemoveEventHandler(id) }

func (c *realClient) StoreID() (types.JID, bool) {
	if c.cli.Store == nil || c.cli.Store.ID == nil {
		return types.JID{}, false
	}
	return *c.cli.Store.ID, true
}

func (c *realClient) Identity() Identity {
	if c.cli.Store == nil {
		return Identity{}
	}
	return Identity{PushName: c.cli.Store.PushName, Platform: c.cli.Store.Platform}
}

func (c *realClient) DeleteStore(ctx context.Context) error {
	if err := c.cli.Store.Delete(ctx); err != nil {
		return fmt.Errorf("whatsapp: delete device store: %w", err)
	}
	return nil
}

func (c *realClient) JoinedGroups(ctx context.Context) ([]*types.GroupInfo, error) {
	groups, err := c.cli.GetJoinedGroups(ctx)
	if err != nil {
		return nil, fmt.Errorf("whatsapp: list joined groups: %w", err)
	}
	return groups, nil
}

func (c *realClient) KnownContacts(ctx context.Context) (map[types.JID]types.ContactInfo, error) {
	if c.cli.Store == nil || c.cli.Store.Contacts == nil {
		return nil, nil
	}
	contacts, err := c.cli.Store.Contacts.GetAllContacts(ctx)
	if err != nil {
		return nil, fmt.Errorf("whatsapp: list contacts: %w", err)
	}
	return contacts, nil
}
