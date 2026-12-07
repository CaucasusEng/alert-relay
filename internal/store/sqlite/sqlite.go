// Package sqlite implements the store interfaces on SQLite (pure-Go
// modernc.org/sqlite driver) with embedded goose migrations.
//
// Three connection pools share one database file: a single-connection
// write pool (every repository write, migrations, claim and settle), a
// query-only read pool, and a dedicated pool handed to whatsmeow's sqlstore.
// All pools carry the same pragmas and are verified at startup.
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	msqlite "modernc.org/sqlite"

	"github.com/NoobforAl/alert-relay/internal/store"
)

// DriverName is the database/sql driver name registered by modernc.org/sqlite.
const DriverName = "sqlite"

const (
	defaultBusyTimeout    = 5 * time.Second
	defaultReadConns      = 4
	defaultWhatsmeowConns = 4
)

var strictOnce sync.Once

// StrictPragmas turns on the driver's strict mode for `_pragma` DSN values
// (multi-statement pragma values are rejected). The DSNs built here contain raw
// pragma SQL and a path that comes from configuration, so Open calls this once;
// it is exported for callers that open their own handles.
func StrictPragmas(on bool) { msqlite.StrictPragmas(on) }

// Options configures Open.
type Options struct {
	// Path is the database file (a plain path, never a DSN). The parent
	// directory is created when missing.
	Path string
	// BusyTimeout is the busy_timeout pragma of every pool (default 5s).
	BusyTimeout time.Duration
	// ReadConns is the size of the read-only pool (default 4).
	ReadConns int
	// WhatsmeowConns is the size of the whatsmeow pool (default 4).
	WhatsmeowConns int
	// Migrate applies the embedded goose migrations during Open.
	Migrate bool
	// Now is the clock used for updated_at style columns (default time.Now).
	Now func() time.Time
	// Logger receives warnings (for example a failed permission tightening).
	// Nil discards them.
	Logger *slog.Logger
}

// Store is the SQLite implementation of store.Store. It is safe for concurrent
// use.
type Store struct {
	wdb *sql.DB // write pool: 1 connection, _txlock=immediate
	rdb *sql.DB // read pool: query_only
	wm  *sql.DB // whatsmeow pool: _txlock=immediate

	path   string // absolute database file path
	busy   time.Duration
	reads  int
	wmCons int
	now    func() time.Time

	log    *slog.Logger
	locker *memLocker
	closed sync.Once
	cerr   error
}

var _ store.Store = (*Store)(nil)

// Open opens the three pools on opts.Path, verifies the pragmas of every pool
// (foreign_keys, journal_mode=wal, busy_timeout, synchronous) and optionally
// runs the migrations.
func Open(ctx context.Context, opts Options) (*Store, error) {
	if strings.TrimSpace(opts.Path) == "" || strings.ContainsRune(opts.Path, 0) {
		return nil, errors.New("sqlite: database path is empty or invalid")
	}
	if opts.BusyTimeout <= 0 {
		opts.BusyTimeout = defaultBusyTimeout
	}
	if opts.ReadConns <= 0 {
		opts.ReadConns = defaultReadConns
	}
	if opts.WhatsmeowConns <= 0 {
		opts.WhatsmeowConns = defaultWhatsmeowConns
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	strictOnce.Do(func() { StrictPragmas(true) })

	abs, err := filepath.Abs(opts.Path)
	if err != nil {
		return nil, fmt.Errorf("sqlite: resolve path: %w", err)
	}
	// MkdirAll leaves an existing (operator-chosen) directory untouched and
	// creates missing ones private; the database file is created 0600 so that
	// SQLite gives the -wal/-shm companions the same mode.
	if err = os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return nil, fmt.Errorf("sqlite: create database directory: %w", err)
	}
	if err = precreateFile(abs); err != nil {
		return nil, err
	}

	s := &Store{
		path:   abs,
		log:    opts.Logger,
		busy:   opts.BusyTimeout,
		reads:  opts.ReadConns,
		wmCons: opts.WhatsmeowConns,
		now:    opts.Now,
		locker: newMemLocker(),
	}
	fail := func(err error) (*Store, error) {
		_ = s.closePools()
		return nil, err
	}

	// The write pool goes first: it creates the file and switches it to WAL.
	s.wdb, err = openPool(abs, opts.BusyTimeout, 1, "_txlock=immediate")
	if err != nil {
		return fail(fmt.Errorf("sqlite: open write pool: %w", err))
	}
	if err = s.checkPool(ctx, poolWrite, s.wdb, 1); err != nil {
		return fail(err)
	}
	s.rdb, err = openPool(abs, opts.BusyTimeout, opts.ReadConns, "_pragma=query_only(1)")
	if err != nil {
		return fail(fmt.Errorf("sqlite: open read pool: %w", err))
	}
	if err = s.checkPool(ctx, poolRead, s.rdb, opts.ReadConns); err != nil {
		return fail(err)
	}
	s.wm, err = openPool(abs, opts.BusyTimeout, opts.WhatsmeowConns, "_txlock=immediate")
	if err != nil {
		return fail(fmt.Errorf("sqlite: open whatsmeow pool: %w", err))
	}
	if err := s.checkPool(ctx, poolWhatsmeow, s.wm, opts.WhatsmeowConns); err != nil {
		return fail(err)
	}
	s.tightenPermissions()
	if opts.Migrate {
		if err := s.Migrate(ctx); err != nil {
			return fail(err)
		}
		s.tightenPermissions()
	}
	return s, nil
}

// precreateFile creates the database file with mode 0600 when it does not
// exist; an existing file is left alone here (tightenPermissions handles it).
func precreateFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) // #nosec G304 -- path is the operator-configured database file
	if err != nil {
		return fmt.Errorf("sqlite: create database file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("sqlite: create database file: %w", err)
	}
	return nil
}

// tightenPermissions best-effort chmods the database and its -wal/-shm
// companions to 0600 (the file also holds the whatsmeow device keys). The
// whatsmeow pool opens the same file, so one pass covers all three pools.
// It never fails Open; a failure is logged as a warning. Skipped on Windows,
// where POSIX modes do not apply.
func (s *Store) tightenPermissions() {
	if runtime.GOOS == "windows" {
		return
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		p := s.path + suffix
		fi, err := os.Stat(p)
		if err != nil {
			continue // the companion files exist only while the WAL is in use
		}
		if fi.Mode().Perm() == 0o600 {
			continue
		}
		if err := os.Chmod(p, 0o600); err != nil {
			s.log.Warn("could not restrict sqlite file permissions", "file", filepath.Base(p), "err", err)
		}
	}
}

// fileURI builds the `file:` URI for an absolute path (forward slashes, with
// the characters that are special in a URI escaped).
func fileURI(abs string) string {
	p := filepath.ToSlash(abs)
	p = strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23", " ", "%20").Replace(p)
	if runtime.GOOS == "windows" || !strings.HasPrefix(p, "/") {
		p = "/" + strings.TrimPrefix(p, "/")
	}
	return "file://" + p
}

// buildDSN returns the DSN of one pool: the shared pragmas followed by extra
// raw query parameters.
func buildDSN(abs string, busy time.Duration, extra ...string) string {
	q := []string{
		"_pragma=foreign_keys(1)",
		fmt.Sprintf("_pragma=busy_timeout(%d)", busy.Milliseconds()),
		"_pragma=journal_mode(WAL)",
		"_pragma=synchronous(NORMAL)",
	}
	q = append(q, extra...)
	return fileURI(abs) + "?" + strings.Join(q, "&")
}

func openPool(abs string, busy time.Duration, conns int, extra ...string) (*sql.DB, error) {
	db, err := sql.Open(DriverName, buildDSN(abs, busy, extra...))
	if err != nil {
		return nil, fmt.Errorf("sqlite: open pool: %w", err)
	}
	db.SetMaxOpenConns(conns)
	db.SetMaxIdleConns(conns)
	db.SetConnMaxLifetime(0)
	return db, nil
}

// Pool names used in PoolPragmas and self-check errors.
const (
	poolWrite     = "write"
	poolRead      = "read"
	poolWhatsmeow = "whatsmeow"
)

// PoolPragmas is the effective pragma state of one connection of a pool.
type PoolPragmas struct {
	Pool          string
	ForeignKeys   int    // PRAGMA foreign_keys
	JournalMode   string // PRAGMA journal_mode (lower case)
	BusyTimeoutMS int64  // PRAGMA busy_timeout
	Synchronous   int    // PRAGMA synchronous (1 = NORMAL)
	QueryOnly     int    // PRAGMA query_only
}

func readPragmas(ctx context.Context, name string, c *sql.Conn) (PoolPragmas, error) {
	pp := PoolPragmas{Pool: name}
	if err := c.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&pp.ForeignKeys); err != nil {
		return pp, fmt.Errorf("sqlite: read foreign_keys on %s pool: %w", name, err)
	}
	if err := c.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&pp.JournalMode); err != nil {
		return pp, fmt.Errorf("sqlite: read journal_mode on %s pool: %w", name, err)
	}
	pp.JournalMode = strings.ToLower(pp.JournalMode)
	if err := c.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&pp.BusyTimeoutMS); err != nil {
		return pp, fmt.Errorf("sqlite: read busy_timeout on %s pool: %w", name, err)
	}
	if err := c.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&pp.Synchronous); err != nil {
		return pp, fmt.Errorf("sqlite: read synchronous on %s pool: %w", name, err)
	}
	if err := c.QueryRowContext(ctx, "PRAGMA query_only").Scan(&pp.QueryOnly); err != nil {
		return pp, fmt.Errorf("sqlite: read query_only on %s pool: %w", name, err)
	}
	return pp, nil
}

// pragmaReport pins n connections of db at once (so every connection of the
// pool is covered) and reads their pragmas.
func pragmaReport(ctx context.Context, name string, db *sql.DB, n int) ([]PoolPragmas, error) {
	conns := make([]*sql.Conn, 0, n)
	defer func() {
		for _, c := range conns {
			_ = c.Close()
		}
	}()
	for range n {
		c, err := db.Conn(ctx)
		if err != nil {
			return nil, fmt.Errorf("sqlite: acquire %s pool connection: %w", name, err)
		}
		conns = append(conns, c)
	}
	out := make([]PoolPragmas, 0, n)
	for _, c := range conns {
		pp, err := readPragmas(ctx, name, c)
		if err != nil {
			return nil, err
		}
		out = append(out, pp)
	}
	return out, nil
}

func (s *Store) checkPool(ctx context.Context, name string, db *sql.DB, n int) error {
	reps, err := pragmaReport(ctx, name, db, n)
	if err != nil {
		return err
	}
	wantQO := 0
	if name == poolRead {
		wantQO = 1
	}
	for _, pp := range reps {
		switch {
		case pp.ForeignKeys != 1:
			return fmt.Errorf("sqlite: self-check failed on %s pool: foreign_keys=%d, want 1", name, pp.ForeignKeys)
		case pp.JournalMode != "wal":
			return fmt.Errorf("sqlite: self-check failed on %s pool: journal_mode=%q, want wal", name, pp.JournalMode)
		case pp.BusyTimeoutMS != s.busy.Milliseconds():
			return fmt.Errorf("sqlite: self-check failed on %s pool: busy_timeout=%d, want %d", name, pp.BusyTimeoutMS, s.busy.Milliseconds())
		case pp.Synchronous != 1:
			return fmt.Errorf("sqlite: self-check failed on %s pool: synchronous=%d, want 1 (NORMAL)", name, pp.Synchronous)
		case pp.QueryOnly != wantQO:
			return fmt.Errorf("sqlite: self-check failed on %s pool: query_only=%d, want %d", name, pp.QueryOnly, wantQO)
		}
	}
	return nil
}

// PragmaReport returns the effective pragmas of every connection of the three
// pools (write, read, whatsmeow). It is the same data the startup self-check
// asserts and is exposed for tests and diagnostics.
func (s *Store) PragmaReport(ctx context.Context) ([]PoolPragmas, error) {
	var all []PoolPragmas
	for _, p := range []struct {
		name string
		db   *sql.DB
		n    int
	}{
		{poolWrite, s.wdb, 1},
		{poolRead, s.rdb, s.reads},
		{poolWhatsmeow, s.wm, s.wmCons},
	} {
		r, err := pragmaReport(ctx, p.name, p.db, p.n)
		if err != nil {
			return nil, err
		}
		all = append(all, r...)
	}
	return all, nil
}

// Dialect implements store.Store.
func (s *Store) Dialect() string { return "sqlite" }

// WhatsmeowDB implements store.Store: the dedicated whatsmeow pool and the
// dialect string for sqlstore.NewWithDB.
func (s *Store) WhatsmeowDB() (*sql.DB, string) { return s.wm, "sqlite" }

// Ping implements store.Store.
func (s *Store) Ping(ctx context.Context) error {
	if err := s.wdb.PingContext(ctx); err != nil {
		return fmt.Errorf("sqlite: ping write pool: %w", err)
	}
	if err := s.rdb.PingContext(ctx); err != nil {
		return fmt.Errorf("sqlite: ping read pool: %w", err)
	}
	return nil
}

func (s *Store) closePools() error {
	var errs []error
	for _, db := range []*sql.DB{s.wdb, s.rdb, s.wm} {
		if db != nil {
			errs = append(errs, db.Close())
		}
	}
	return errors.Join(errs...)
}

// Close implements store.Store: runs PRAGMA optimize and closes the pools. It
// is safe to call more than once.
func (s *Store) Close() error {
	s.closed.Do(func() {
		if s.wdb != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, _ = s.wdb.ExecContext(ctx, "PRAGMA optimize")
			cancel()
		}
		s.cerr = s.closePools()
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
