// Package postgres implements the store interfaces on PostgreSQL (pgx v5 with
// pgxpool) with embedded goose migrations.
//
// One pgxpool serves every repository. The *sql.DB handed to whatsmeow's
// sqlstore and the one used by goose are thin database/sql wrappers over the
// same pool (stdlib.OpenDBFromPool); closing a wrapper does not close the pool.
// The advisory Locker takes a dedicated pool connection per held lock.
package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/NoobforAl/alert-relay/internal/store"
)

const (
	defaultMaxConns       = 20
	defaultConnectTimeout = 10 * time.Second
	defaultMaxLifetime    = 30 * time.Minute
)

// Options configures Open.
type Options struct {
	// DSN is the pgx connection string (URL or keyword/value form). It contains
	// a password and is never logged or put into an error.
	DSN string
	// MaxConns, MinConns and ConnMaxLifetime size the pgxpool (defaults 20, 0,
	// 30m). The pool serves the repositories, whatsmeow and goose together.
	MaxConns        int
	MinConns        int
	ConnMaxLifetime time.Duration
	// ConnectTimeout bounds the first connection and ping (default 10s).
	ConnectTimeout time.Duration
	// Migrate applies the embedded goose migrations during Open.
	Migrate bool
	// Now is the clock used for updated_at style columns (default time.Now).
	Now func() time.Time
	// Logger receives warnings. Nil discards them.
	Logger *slog.Logger
}

// Store is the PostgreSQL implementation of store.Store. It is safe for
// concurrent use.
type Store struct {
	pool *pgxpool.Pool
	wm   *sql.DB // whatsmeow's database/sql view of the pool
	now  func() time.Time
	log  *slog.Logger

	locker *advisoryLocker
	closed sync.Once
	cerr   error
}

var _ store.Store = (*Store)(nil)

// Open connects the pool, pings it and optionally runs the migrations.
func Open(ctx context.Context, opts Options) (*Store, error) {
	if strings.TrimSpace(opts.DSN) == "" {
		return nil, errors.New("postgres: database DSN is empty")
	}
	if opts.MaxConns <= 0 {
		opts.MaxConns = defaultMaxConns
	}
	opts.MinConns = max(0, min(opts.MinConns, opts.MaxConns))
	if opts.ConnMaxLifetime <= 0 {
		opts.ConnMaxLifetime = defaultMaxLifetime
	}
	if opts.ConnectTimeout <= 0 {
		opts.ConnectTimeout = defaultConnectTimeout
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}

	cfg, err := pgxpool.ParseConfig(opts.DSN)
	if err != nil {
		// The pgx error text can echo parts of the DSN; keep it out.
		return nil, errors.New("postgres: database DSN is invalid")
	}
	cfg.MaxConns = int32(min(opts.MaxConns, 1<<30)) //nolint:gosec // bounded by the min above
	cfg.MinConns = int32(min(opts.MinConns, 1<<30)) //nolint:gosec // bounded by the min above
	cfg.MaxConnLifetime = opts.ConnMaxLifetime
	cfg.ConnConfig.ConnectTimeout = opts.ConnectTimeout

	cctx, cancel := context.WithTimeout(ctx, opts.ConnectTimeout)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(cctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("postgres: create pool: %w", err)
	}
	if err := pool.Ping(cctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("postgres: ping: %w", err)
	}
	s := &Store{pool: pool, now: opts.Now, log: opts.Logger, locker: &advisoryLocker{pool: pool}}
	s.wm = stdlib.OpenDBFromPool(pool)
	if opts.Migrate {
		if err := s.Migrate(ctx); err != nil {
			_ = s.Close()
			return nil, err
		}
	}
	return s, nil
}

// Dialect implements store.Store.
func (s *Store) Dialect() string { return "postgres" }

// WhatsmeowDB implements store.Store: a database/sql handle over the pool and the
// dialect string for sqlstore.NewWithDB.
func (s *Store) WhatsmeowDB() (*sql.DB, string) { return s.wm, "pgx" }

// Ping implements store.Store.
func (s *Store) Ping(ctx context.Context) error {
	if err := s.pool.Ping(ctx); err != nil {
		return fmt.Errorf("postgres: ping: %w", err)
	}
	return nil
}

// Close implements store.Store. It is safe to call more than once.
func (s *Store) Close() error {
	s.closed.Do(func() {
		if s.wm != nil {
			s.cerr = s.wm.Close() // the wrapper does not own the pool
		}
		s.pool.Close()
	})
	return s.cerr
}

// Repository accessors.

// Endpoints implements store.Store.
func (s *Store) Endpoints() store.EndpointRepo { return endpointRepo{s} }

// Connections implements store.Store.
func (s *Store) Connections() store.ConnectionRepo { return connectionRepo{s} }

// Secrets implements store.Store.
func (s *Store) Secrets() store.SecretRepo { return secretRepo{s} }

// Rules implements store.Store.
func (s *Store) Rules() store.RuleRepo { return ruleRepo{s} }

// Outbox implements store.Store.
func (s *Store) Outbox() store.OutboxRepo { return outboxRepo{s} }

// Requests implements store.Store.
func (s *Store) Requests() store.RequestRepo { return requestRepo{s} }

// Repeat implements store.Store.
func (s *Store) Repeat() store.RepeatRepo { return repeatRepo{s} }

// WhatsApp implements store.Store.
func (s *Store) WhatsApp() store.WhatsAppRepo { return whatsappRepo{s} }

// Users implements store.Store.
func (s *Store) Users() store.UserRepo { return userRepo{s} }

// AdminSessions implements store.Store.
func (s *Store) AdminSessions() store.SessionRepo { return sessionRepo{s} }

// Settings implements store.Store.
func (s *Store) Settings() store.SettingsRepo { return settingsRepo{s} }

// Maintenance implements store.Store.
func (s *Store) Maintenance() store.MaintenanceRepo { return maintenanceRepo{s} }

// Locker implements store.Store.
func (s *Store) Locker() store.Locker { return s.locker }

// querier is satisfied by *pgxpool.Pool and pgx.Tx.
type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}
