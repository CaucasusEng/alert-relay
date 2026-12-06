package postgres

import (
	"context"
	"embed"
	"fmt"
	"io/fs"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// withProvider runs fn with a goose provider over a database/sql wrapper of the
// pool. A Postgres session advisory lock serialises concurrent instances.
func (s *Store) withProvider(fn func(p *goose.Provider) error) error {
	sub, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("postgres: open embedded migrations: %w", err)
	}
	locker, err := lock.NewPostgresSessionLocker(lock.WithLockTimeout(1, 120))
	if err != nil {
		return fmt.Errorf("postgres: create migration locker: %w", err)
	}
	db := stdlib.OpenDBFromPool(s.pool)
	defer func() { _ = db.Close() }() // does not close the pool
	p, err := goose.NewProvider(goose.DialectPostgres, db, sub,
		goose.WithSessionLocker(locker), goose.WithDisableGlobalRegistry(true))
	if err != nil {
		return fmt.Errorf("postgres: create migration provider: %w", err)
	}
	return fn(p)
}

// Migrate applies every pending embedded migration. It is idempotent and safe
// to run from several instances at once.
func (s *Store) Migrate(ctx context.Context) error {
	return s.withProvider(func(p *goose.Provider) error {
		if _, err := p.Up(ctx); err != nil {
			return fmt.Errorf("postgres: apply migrations: %w", err)
		}
		return nil
	})
}

// MigrateDown rolls every migration back (development and tests only).
func (s *Store) MigrateDown(ctx context.Context) error {
	return s.withProvider(func(p *goose.Provider) error {
		if _, err := p.DownTo(ctx, 0); err != nil {
			return fmt.Errorf("postgres: roll back migrations: %w", err)
		}
		return nil
	})
}

// SchemaVersion returns the highest applied migration version (0 = none).
func (s *Store) SchemaVersion(ctx context.Context) (int64, error) {
	var v int64
	err := s.withProvider(func(p *goose.Provider) error {
		var err error
		if v, err = p.GetDBVersion(ctx); err != nil {
			return fmt.Errorf("postgres: read schema version: %w", err)
		}
		return nil
	})
	return v, err
}
