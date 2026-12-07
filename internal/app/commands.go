package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/pflag"

	"github.com/NoobforAl/alert-relay/internal/config"
)

// LoadConfig loads and validates the configuration with the application's
// stricter checks wired in (database.dsn must parse with pgxpool.ParseConfig).
// fs may be nil; when given it must be parsed.
func LoadConfig(fs *pflag.FlagSet) (*config.Config, error) {
	return config.Load(fs, config.LoadOptions{DSNCheck: func(dsn string) error {
		if _, err := pgxpool.ParseConfig(dsn); err != nil {
			return fmt.Errorf("parse postgres dsn: %w", err)
		}
		return nil
	}})
}

// ErrNotWired is returned by commands whose backing component is not available
// yet.
var ErrNotWired = errors.New("not available yet")

// ConfigCheck writes the redacted effective configuration as YAML to out and the
// non-fatal warnings to errOut.
func ConfigCheck(cfg *config.Config, out, errOut io.Writer) error {
	b, err := cfg.DumpYAML()
	if err != nil {
		return err
	}
	if _, err := out.Write(b); err != nil {
		return fmt.Errorf("write output: %w", err)
	}
	for _, w := range cfg.Warnings() {
		_, _ = fmt.Fprintln(errOut, "warning:", w)
	}
	return nil
}

// HealthCheck performs GET /healthz against server.listen (loopback when the
// listener binds a wildcard address) and returns nil for HTTP 200. It is used by
// the container HEALTHCHECK.
func HealthCheck(ctx context.Context, cfg *config.Config) error {
	host, port, err := net.SplitHostPort(cfg.Server.Listen)
	if err != nil {
		return fmt.Errorf("parse server.listen: %w", err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	scheme := "http"
	client := &http.Client{Timeout: 5 * time.Second}
	if cfg.Server.TLS.CertFile != "" {
		scheme = "https"
		// The probe targets the local listener only; the certificate is issued
		// for the public name, so verification would always fail.
		client.Transport = &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}} // #nosec G402
	}
	u := url.URL{Scheme: scheme, Host: net.JoinHostPort(host, port), Path: "/healthz"}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("healthz request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz returned status %d", resp.StatusCode)
	}
	return nil
}

// Migrate runs "up" (apply pending migrations) or "status" (print the schema
// version) against the configured database (SQLite or PostgreSQL).
func Migrate(ctx context.Context, cfg *config.Config, action string, out io.Writer) error {
	if action != "up" && action != "status" {
		return fmt.Errorf("unknown migrate action %q (want up or status)", action)
	}
	st, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }() //nolint:contextcheck // Close uses its own bounded context

	if action == "up" {
		if err = st.Migrate(ctx); err != nil {
			return err
		}
	}
	v, err := st.SchemaVersion(ctx)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "schema version: %d\n", v)
	return nil
}
