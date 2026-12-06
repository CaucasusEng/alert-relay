package app

import (
	"context"
	"fmt"

	"github.com/NoobforAl/alert-relay/internal/config"
	"github.com/NoobforAl/alert-relay/internal/store"
	"github.com/NoobforAl/alert-relay/internal/store/postgres"
	"github.com/NoobforAl/alert-relay/internal/store/sqlite"
)

// managedStore is a store.Store together with the schema operations every
// driver offers. Both drivers implement it with the same method set.
type managedStore interface {
	store.Store
	Migrate(ctx context.Context) error
	SchemaVersion(ctx context.Context) (int64, error)
}

// openStore is the single place that maps database.driver onto a store
// implementation: serve, migrate and dev seed all open the database here.
func openStore(ctx context.Context, cfg *config.Config) (managedStore, error) {
	switch cfg.Database.Driver {
	case "sqlite":
		st, err := sqlite.Open(ctx, sqlite.Options{
			Path:        cfg.Database.Path,
			BusyTimeout: cfg.Database.SQLite.BusyTimeout,
			ReadConns:   cfg.Database.SQLite.ReadConns,
		})
		if err != nil {
			return nil, fmt.Errorf("open sqlite database: %w", err)
		}
		return st, nil
	case "postgres":
		st, err := postgres.Open(ctx, postgres.Options{
			DSN:             cfg.Database.DSN.Reveal(),
			MaxConns:        cfg.Database.MaxConns,
			MinConns:        cfg.Database.MinConns,
			ConnMaxLifetime: cfg.Database.ConnMaxLifetime,
			ConnectTimeout:  cfg.Database.ConnectTimeout,
		})
		if err != nil {
			return nil, fmt.Errorf("open postgres database: %w", err)
		}
		return st, nil
	default:
		return nil, fmt.Errorf("database.driver=%s: %w", cfg.Database.Driver, ErrNotWired)
	}
}
