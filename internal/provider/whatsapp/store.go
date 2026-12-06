package whatsapp

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// clientFactory creates whatsmeow clients over the device store.
type clientFactory interface {
	// Prepare migrates the device store (whatsmeow's own whatsmeow_* tables).
	Prepare(ctx context.Context) error
	// Linked returns the client of the linked device, or nil when none exists.
	Linked(ctx context.Context) (waClient, error)
	// Fresh returns a client for a brand new, unpaired device. After a logout or
	// an external unlink the old client is dead (Connect returns
	// store.ErrDeviceDeleted), so re-pairing always starts from here.
	Fresh(ctx context.Context) (waClient, error)
}

// sqlFactory is the production clientFactory over sqlstore.
type sqlFactory struct {
	container *sqlstore.Container
	wrap      func(dev *store.Device) waClient
}

// ErrUnsupportedDialect is returned when the whatsmeow dialect string is not
// one whatsmeow's sqlstore accepts from this application.
var ErrUnsupportedDialect = errors.New("whatsapp: unsupported whatsmeow database dialect")

// newSQLFactory wires whatsmeow's sqlstore onto the application's dedicated
// whatsmeow handle: dialect is "sqlite" (modernc, foreign_keys on for every
// pooled connection) or "pgx"/"postgres". It does not run migrations; Prepare
// does.
func newSQLFactory(db *sql.DB, dialect string, log waLog.Logger, wrap func(*store.Device) waClient) (*sqlFactory, error) {
	if db == nil {
		return nil, errors.New("whatsapp: database handle is nil")
	}
	d := strings.ToLower(dialect)
	if d != "sqlite" && d != "pgx" && d != "postgres" {
		return nil, fmt.Errorf("%w %q", ErrUnsupportedDialect, dialect)
	}
	c := sqlstore.NewWithDB(db, d, log)
	if wrap == nil {
		wrap = func(dev *store.Device) waClient { return newRealClient(dev, log) }
	}
	return &sqlFactory{container: c, wrap: wrap}, nil
}

func (f *sqlFactory) Prepare(ctx context.Context) error {
	if err := f.container.Upgrade(ctx); err != nil {
		return fmt.Errorf("whatsapp: upgrade device store: %w", err)
	}
	return nil
}

func (f *sqlFactory) Linked(ctx context.Context) (waClient, error) {
	dev, err := f.container.GetFirstDevice(ctx)
	if err != nil {
		return nil, fmt.Errorf("whatsapp: load device: %w", err)
	}
	if dev.ID == nil {
		return nil, nil
	}
	return f.wrap(dev), nil
}

func (f *sqlFactory) Fresh(context.Context) (waClient, error) {
	return f.wrap(f.container.NewDevice()), nil
}
