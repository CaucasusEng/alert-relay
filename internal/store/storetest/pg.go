package storetest

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

// Environment variables and constants of the Postgres harness.
const (
	// EnvPGDSN names an existing Postgres server to test against. Every test
	// gets its own throwaway schema inside it.
	EnvPGDSN = "ALERT_RELAY_TEST_PG_DSN"
	// EnvRequirePG, when "1", turns "no Postgres available" from a skip into a
	// failure (CI sets it so Postgres jobs cannot silently skip).
	EnvRequirePG = "ALERT_RELAY_REQUIRE_PG"
	// PostgresImage is the container image used when EnvPGDSN is unset.
	PostgresImage = "postgres:16-alpine"
	// SkipMessage is the skip text when neither a DSN nor Docker is available.
	SkipMessage = "no Postgres: set ALERT_RELAY_TEST_PG_DSN or start Docker"

	// pgxDriver is the database/sql driver name registered by pgx's stdlib
	// package. storetest does not import pgx (depguard); the test binary gets
	// the driver because store/postgres imports it.
	pgxDriver = "pgx"
)

// pgShared is the process-wide Postgres: either the DSN from the environment or
// one container started on first use and reused by every test.
var pgShared struct {
	once      sync.Once
	dsn       string // base DSN; empty when unavailable
	reason    string // why it is unavailable
	container *postgres.PostgresContainer
}

// PostgresDSN returns a DSN for a fresh, empty schema on a shared Postgres, for
// use as the database.dsn of the store under test. The schema is dropped at test
// cleanup, after the store (cleanups run last-in first-out, so open the store
// after calling PostgresDSN).
//
// Resolution order: ALERT_RELAY_TEST_PG_DSN, else a testcontainers
// postgres:16-alpine when Docker is healthy, else t.Skip(SkipMessage) or, with
// ALERT_RELAY_REQUIRE_PG=1, t.Fatal.
func PostgresDSN(t *testing.T) string {
	t.Helper()
	baseDSN, reason := sharedPostgres()
	if baseDSN == "" {
		unavailable(t, reason)
	}
	if !slices.Contains(sql.Drivers(), pgxDriver) {
		t.Fatalf("the %q database/sql driver is not registered: the test binary must link internal/store/postgres", pgxDriver)
	}
	admin, err := sql.Open(pgxDriver, baseDSN)
	if err != nil {
		t.Fatalf("open Postgres admin connection: %v", err)
	}
	schema := "ar_" + shortID()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		_ = admin.Close()
		t.Fatalf("create throwaway schema: %v", err)
	}
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), time.Minute)
		defer ccancel()
		_, _ = admin.ExecContext(cctx, `DROP SCHEMA IF EXISTS `+schema+` CASCADE`)
		_ = admin.Close()
	})
	dsn, err := withSearchPath(baseDSN, schema)
	if err != nil {
		t.Fatalf("build schema DSN: %v", err)
	}
	return dsn
}

// ShutdownPostgres terminates the shared container, if one was started. Call it
// from TestMain after m.Run(); it is optional because Ryuk reaps the container
// when the test process exits.
func ShutdownPostgres() {
	if pgShared.container == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_ = pgShared.container.Terminate(ctx)
	pgShared.container = nil
}

// PostgresRequired reports whether ALERT_RELAY_REQUIRE_PG=1.
func PostgresRequired() bool { return os.Getenv(EnvRequirePG) == "1" }

// unavailable ends the test: failure when Postgres is required, skip otherwise.
func unavailable(t *testing.T, reason string) {
	t.Helper()
	if PostgresRequired() {
		t.Fatalf("Postgres is required (%s=1) but unavailable: %s", EnvRequirePG, reason)
	}
	t.Skip(reason)
}

// sharedPostgres resolves the base DSN once per process.
func sharedPostgres() (dsn, reason string) {
	pgShared.once.Do(func() {
		if v := os.Getenv(EnvPGDSN); v != "" {
			pgShared.dsn = v
			return
		}
		ctr, err := startContainer()
		if err != nil {
			pgShared.reason = fmt.Sprintf("%s (%v)", SkipMessage, err)
			return
		}
		pgShared.container = ctr
		cs, err := ctr.ConnectionString(context.Background(), "sslmode=disable")
		if err != nil {
			pgShared.reason = fmt.Sprintf("%s (container connection string: %v)", SkipMessage, err)
			return
		}
		pgShared.dsn = cs
	})
	return pgShared.dsn, pgShared.reason
}

// startContainer starts postgres:16-alpine if the Docker daemon is healthy.
func startContainer() (*postgres.PostgresContainer, error) {
	provider, err := testcontainers.NewDockerProvider()
	if err != nil {
		return nil, fmt.Errorf("docker provider: %w", err)
	}
	defer func() { _ = provider.Close() }()
	hctx, hcancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer hcancel()
	if err := provider.Health(hctx); err != nil {
		return nil, fmt.Errorf("docker is not healthy: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	ctr, err := postgres.Run(ctx, PostgresImage,
		postgres.WithDatabase("alertrelay_test"),
		postgres.WithUsername("alertrelay"),
		postgres.WithPassword("alertrelay-test-only"),
		postgres.BasicWaitStrategies(),
	)
	if err != nil {
		if ctr != nil {
			_ = ctr.Terminate(context.Background())
		}
		return nil, fmt.Errorf("start %s: %w", PostgresImage, err)
	}
	return ctr, nil
}

// withSearchPath returns dsn with search_path set to schema, for both the URL
// ("postgres://...") and the keyword/value ("host=... dbname=...") forms.
func withSearchPath(dsn, schema string) (string, error) {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			return "", fmt.Errorf("parse DSN: %w", err)
		}
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		return u.String(), nil
	}
	return dsn + " search_path=" + schema, nil
}
