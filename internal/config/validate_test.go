package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/secrets"
)

func TestValidate_Baseline(t *testing.T) {
	t.Parallel()
	require.NoError(t, validConfig(t).Validate())
	// Defaults alone are invalid only for the secrets.
	ps := problemsOf(t, DefaultConfig().Validate())
	assert.True(t, hasProblem(ps, "admin.username:"))
	assert.True(t, hasProblem(ps, "admin.password_hash:"))
	assert.True(t, hasProblem(ps, "crypto.active_key_id:"))
	assert.True(t, hasProblem(ps, "crypto.keys:"))
	assert.Len(t, ps, 4, "%v", ps)
}

func TestValidate_Rules(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	notDir := filepath.Join(dir, "file")
	require.NoError(t, os.WriteFile(notDir, []byte("x"), 0o600))
	unreadable := filepath.Join(dir, "missing.pem")
	readable := filepath.Join(dir, "cert.pem")
	require.NoError(t, os.WriteFile(readable, []byte("x"), 0o600))

	tests := []struct {
		name   string
		mutate func(c *Config)
		path   string // expected problem path prefix; "" means must be valid
	}{
		// 12.5 database
		{"postgres without dsn", func(c *Config) { c.Database.Driver = "postgres" }, "database.dsn:"},
		{"postgres dsn garbage", func(c *Config) { c.Database.Driver = "postgres"; c.Database.DSN = "garbage" }, "database.dsn:"},
		{"postgres dsn url ok", func(c *Config) { c.Database.Driver = "postgres"; c.Database.DSN = "postgres://u:p@h:5432/db" }, ""},
		{"postgres dsn keyword ok", func(c *Config) { c.Database.Driver = "postgres"; c.Database.DSN = "host=h user=u dbname=d" }, ""},
		{"postgres with custom sqlite path", func(c *Config) {
			c.Database.Driver, c.Database.DSN, c.Database.Path = "postgres", "postgres://h/db", "/x/y.db"
		}, "database.path:"},
		{"postgres with sqlite tuning", func(c *Config) {
			c.Database.Driver, c.Database.DSN = "postgres", "postgres://h/db"
			c.Database.SQLite.ReadConns = 8
		}, "database.sqlite:"},
		{"sqlite without path", func(c *Config) { c.Database.Path = "" }, "database.path:"},
		{"sqlite with dsn", func(c *Config) { c.Database.DSN = "postgres://h/db" }, "database.dsn:"},
		{"sqlite with pool keys", func(c *Config) { c.Database.MaxConns = 50 }, "database.max_conns:"},
		{"sqlite path under a file", func(c *Config) { c.Database.Path = filepath.Join(notDir, "x.db") }, "database.path:"},
		{"sqlite path creatable", func(c *Config) { c.Database.Path = filepath.Join(dir, "new", "deep", "x.db") }, ""},
		{"driver enum", func(c *Config) { c.Database.Driver = "mysql" }, "database.driver:"},
		{"min conns above max", func(c *Config) {
			c.Database.Driver, c.Database.DSN = "postgres", "postgres://h/db"
			c.Database.MaxConns, c.Database.MinConns = 5, 6
		}, "database.min_conns:"},
		// admin
		{"admin enabled needs username", func(c *Config) { c.Admin.Username = "" }, "admin.username:"},
		{"admin username chars", func(c *Config) { c.Admin.Username = "bad name!" }, "admin.username:"},
		{"admin needs hash", func(c *Config) { c.Admin.PasswordHash = "" }, "admin.password_hash:"},
		{"admin hash garbage", func(c *Config) { c.Admin.PasswordHash = "plaintext-password" }, "admin.password_hash:"},
		{"admin bcrypt low cost", func(c *Config) { c.Admin.PasswordHash = "$2a$04$qERKHVTgYoUAV9007ybrfuBT02TaupTTE.cxdeo28/diWRBlcVs4q" }, "admin.password_hash:"},
		{"admin disabled needs nothing", func(c *Config) { c.Admin.Enabled, c.Admin.Username, c.Admin.PasswordHash = false, "", "" }, ""},
		{"admin idle above ttl", func(c *Config) { c.Admin.IdleTimeout = 24 * time.Hour }, "admin.idle_timeout:"},
		{"admin origin bad", func(c *Config) { c.Admin.AllowedOrigins = []string{"relay.example.com"} }, "admin.allowed_origins[0]:"},
		{"admin origin with path", func(c *Config) { c.Admin.AllowedOrigins = []string{"https://a.example/x"} }, "admin.allowed_origins[0]:"},
		{"admin origin ok", func(c *Config) { c.Admin.AllowedOrigins = []string{"https://a.example:8443"} }, ""},
		// crypto
		{"no keys", func(c *Config) { c.Crypto.Keys = map[string]secrets.Secret{} }, "crypto.keys:"},
		{"active not in keys", func(c *Config) { c.Crypto.ActiveKeyID = "k9" }, "crypto.active_key_id:"},
		{"active empty", func(c *Config) { c.Crypto.ActiveKeyID = "" }, "crypto.active_key_id:"},
		{"active bad id", func(c *Config) { c.Crypto.ActiveKeyID = "K_1" }, "crypto.active_key_id:"},
		{"key wrong length", func(c *Config) { c.Crypto.Keys["k1"] = "c2hvcnQ=" }, "crypto.keys.k1:"},
		{"key not base64", func(c *Config) { c.Crypto.Keys["k1"] = "%%%" }, "crypto.keys.k1:"},
		{"key bad id", func(c *Config) { c.Crypto.Keys["Bad-ID"] = devKey }, "crypto.keys:"},
		{"second key ok", func(c *Config) { c.Crypto.Keys["k2"] = devKey }, ""},
		// tls
		{"tls cert only", func(c *Config) { c.Server.TLS.CertFile = readable }, "server.tls.cert_file:"},
		{"tls key only", func(c *Config) { c.Server.TLS.KeyFile = readable }, "server.tls.cert_file:"},
		{"tls unreadable", func(c *Config) { c.Server.TLS.CertFile, c.Server.TLS.KeyFile = unreadable, readable }, "server.tls.cert_file:"},
		{"tls both ok", func(c *Config) { c.Server.TLS.CertFile, c.Server.TLS.KeyFile = readable, readable }, ""},
		// metrics
		{"metrics listen equals server", func(c *Config) { c.Metrics.Listen = ":8080" }, "metrics.listen:"},
		{"metrics listen wildcard overlap", func(c *Config) { c.Metrics.Listen = "0.0.0.0:8080" }, "metrics.listen:"},
		{"metrics listen different", func(c *Config) { c.Metrics.Listen = ":9090" }, ""},
		{"metrics listen bad", func(c *Config) { c.Metrics.Listen = "9090" }, "metrics.listen:"},
		{"metrics path webhook", func(c *Config) { c.Metrics.Path = "/webhook/x" }, "metrics.path:"},
		{"metrics path api", func(c *Config) { c.Metrics.Path = "/api/v1/metrics" }, "metrics.path:"},
		{"metrics path admin", func(c *Config) { c.Metrics.Path = "/admin" }, "metrics.path:"},
		{"metrics path static", func(c *Config) { c.Metrics.Path = "/static/m" }, "metrics.path:"},
		{"metrics path healthz", func(c *Config) { c.Metrics.Path = "/healthz" }, "metrics.path:"},
		{"metrics path readyz", func(c *Config) { c.Metrics.Path = "/readyz/" }, "metrics.path:"},
		{"metrics path relative", func(c *Config) { c.Metrics.Path = "metrics" }, "metrics.path:"},
		{"metrics path braces", func(c *Config) { c.Metrics.Path = "/m/{x}" }, "metrics.path:"},
		{"metrics path space", func(c *Config) { c.Metrics.Path = "/m x" }, "metrics.path:"},
		{"metrics path root", func(c *Config) { c.Metrics.Path = "/" }, "metrics.path:"},
		{"metrics path similar ok", func(c *Config) { c.Metrics.Path = "/administrative-metrics" }, ""},
		{"metrics token short", func(c *Config) { c.Metrics.Token = "short" }, "metrics.token:"},
		{"metrics token ok", func(c *Config) { c.Metrics.Token = "0123456789abcdef" }, ""},
		// queue
		{"lease not above send timeout", func(c *Config) { c.Queue.LeaseDuration = c.Queue.SendTimeout }, "queue.lease_duration:"},
		{"backoff max below initial", func(c *Config) { c.Queue.Backoff.Max = c.Queue.Backoff.Initial - time.Second }, "queue.backoff.max:"},
		{"inline wait not below lease", func(c *Config) { c.Queue.MaxInlineWait = c.Queue.LeaseDuration }, "queue.max_inline_wait:"},
		{"shutdown below 5s", func(c *Config) { c.Server.ShutdownTimeout = 4 * time.Second }, "server.shutdown_timeout:"},
		// retention
		{"payloads above requests", func(c *Config) { c.Retention.Payloads = c.Retention.Requests + time.Hour }, "retention.payloads:"},
		// telegram
		{"telegram http remote", func(c *Config) { c.Telegram.APIBaseURL = "http://api.telegram.org" }, "telegram.api_base_url:"},
		{"telegram http loopback ok", func(c *Config) { c.Telegram.APIBaseURL = "http://127.0.0.1:9999" }, ""},
		{"telegram http localhost ok", func(c *Config) { c.Telegram.APIBaseURL = "http://localhost:9999" }, ""},
		{"telegram ftp", func(c *Config) { c.Telegram.APIBaseURL = "ftp://x" }, "telegram.api_base_url:"},
		{"telegram no host", func(c *Config) { c.Telegram.APIBaseURL = "https://" }, "telegram.api_base_url:"},
		// whatsapp / render
		{"whatsapp reconnect max below initial", func(c *Config) { c.WhatsApp.Reconnect.Max = time.Second }, "whatsapp.reconnect.max:"},
		{"render timezone", func(c *Config) { c.Render.Timezone = "Mars/Olympus" }, "render.timezone:"},
		{"render timezone ok", func(c *Config) { c.Render.Timezone = "Europe/Berlin" }, ""},
		// server misc
		{"listen no port", func(c *Config) { c.Server.Listen = "localhost" }, "server.listen:"},
		{"listen port 0", func(c *Config) { c.Server.Listen = ":0" }, "server.listen:"},
		{"listen port too high", func(c *Config) { c.Server.Listen = ":70000" }, "server.listen:"},
		{"public url relative", func(c *Config) { c.Server.PublicURL = "relay.example.com" }, "server.public_url:"},
		{"public url with path", func(c *Config) { c.Server.PublicURL = "https://relay.example.com/app" }, "server.public_url:"},
		{"public url with query", func(c *Config) { c.Server.PublicURL = "https://relay.example.com?x=1" }, "server.public_url:"},
		{"public url ok", func(c *Config) { c.Server.PublicURL = "https://relay.example.com/" }, ""},
		{"trusted proxy bad", func(c *Config) { c.Server.TrustedProxies = []string{"10.0.0.0/8", "nope"} }, "server.trusted_proxies[1]:"},
		{"trusted proxy ok", func(c *Config) { c.Server.TrustedProxies = []string{"10.0.0.0/8", "::1", "192.0.2.1"} }, ""},
		// tag rules: ranges and enums
		{"log format enum", func(c *Config) { c.Log.Format = "xml" }, "log.format:"},
		{"log level enum", func(c *Config) { c.Log.Level = "trace" }, "log.level:"},
		{"log output required", func(c *Config) { c.Log.Output = "" }, "log.output:"},
		{"log output under file", func(c *Config) { c.Log.Output = filepath.Join(notDir, "x.log") }, "log.output:"},
		{"workers zero", func(c *Config) { c.Queue.Workers = 0 }, "queue.workers:"},
		{"workers too many", func(c *Config) { c.Queue.Workers = 65 }, "queue.workers:"},
		{"read timeout too small", func(c *Config) { c.Server.ReadTimeout = time.Millisecond }, "server.read_timeout:"},
		{"read timeout too large", func(c *Config) { c.Server.ReadTimeout = time.Hour }, "server.read_timeout:"},
		{"body bytes too small", func(c *Config) { c.Ingest.MaxBodyBytes = 10 }, "ingest.max_body_bytes:"},
		{"cache ttl zero ok", func(c *Config) { c.Ingest.EndpointCacheTTL = 0 }, ""},
		{"cache ttl negative", func(c *Config) { c.Ingest.EndpointCacheTTL = -time.Second }, "ingest.endpoint_cache_ttl:"},
		{"multiplier too low", func(c *Config) { c.Queue.Backoff.Multiplier = 1.0 }, "queue.backoff.multiplier:"},
		{"jitter above one", func(c *Config) { c.Queue.Backoff.Jitter = 1.5 }, "queue.backoff.jitter:"},
		{"telegram chat rate", func(c *Config) { c.RateLimits.Telegram.ChatPerSec = 0.01 }, "ratelimits.telegram.chat_per_sec:"},
		{"telegram length too big", func(c *Config) { c.Telegram.MaxMessageLength = 5000 }, "telegram.max_message_length:"},
		{"whatsapp send timeout", func(c *Config) { c.WhatsApp.SendTimeout = 2 * time.Minute }, "whatsapp.send_timeout:"},
		{"whatsapp log level", func(c *Config) { c.WhatsApp.LogLevel = "loud" }, "whatsapp.log_level:"},
		{"whatsapp device name empty", func(c *Config) { c.WhatsApp.DeviceName = "" }, "whatsapp.device_name:"},
		{"whatsapp device name too long", func(c *Config) { c.WhatsApp.DeviceName = strings.Repeat("a", 33) }, "whatsapp.device_name:"},
		{"whatsapp device name control char", func(c *Config) { c.WhatsApp.DeviceName = "bad\x07name" }, "whatsapp.device_name:"},
		{"retention batch", func(c *Config) { c.Retention.BatchSize = 5 }, "retention.batch_size:"},
		{"session ttl too short", func(c *Config) { c.Admin.SessionTTL = time.Minute }, "admin.session_ttl:"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := validConfig(t)
			tc.mutate(c)
			err := c.Validate()
			if tc.path == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			ps := problemsOf(t, err)
			assert.True(t, hasProblem(ps, tc.path), "want %q in %v", tc.path, ps)
		})
	}
}

func TestWarnings(t *testing.T) {
	t.Parallel()
	c := validConfig(t)
	assert.Len(t, c.Warnings(), 2, "the empty public_url and the shared public listener warn by default: %v", c.Warnings())
	c.Server.PublicURL = "https://relay.example.com"
	c.Server.Listen = "127.0.0.1:8080"
	assert.Empty(t, c.Warnings())
	c.Admin.CookieSecure = false
	c.Server.PublicURL = "http://localhost:8080"
	assert.Len(t, c.Warnings(), 1, "cookie_secure=false warns: %v", c.Warnings())
}

func TestAdminModes_Validation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mutate func(c *Config)
		path   string // expected problem path; "" means valid
	}{
		{"separate listener", func(c *Config) { c.Admin.Listen = "127.0.0.1:8081" }, ""},
		{"separate wildcard host", func(c *Config) { c.Admin.Listen = "0.0.0.0:8081" }, ""},
		{"same as server.listen", func(c *Config) { c.Admin.Listen = ":8080" }, "admin.listen:"},
		{"overlaps the wildcard server.listen", func(c *Config) { c.Admin.Listen = "127.0.0.1:8080" }, "admin.listen:"},
		{"same as metrics.listen", func(c *Config) {
			c.Metrics.Listen = "127.0.0.1:9090"
			c.Admin.Listen = "127.0.0.1:9090"
		}, "admin.listen:"},
		{"not host:port", func(c *Config) { c.Admin.Listen = "8081" }, "admin.listen:"},
		{"port out of range", func(c *Config) { c.Admin.Listen = "127.0.0.1:70000" }, "admin.listen:"},
		{"admin disabled with a listen address", func(c *Config) {
			c.Admin.Enabled = false
			c.Admin.Listen = "127.0.0.1:8081"
		}, "admin.listen:"},
		{"admin disabled, no listen", func(c *Config) { c.Admin.Enabled = false }, ""},
		{"public url ok", func(c *Config) {
			c.Admin.Listen = "127.0.0.1:8081"
			c.Admin.PublicURL = "https://admin.example.com"
		}, ""},
		{"public url relative", func(c *Config) { c.Admin.PublicURL = "admin.example.com" }, "admin.public_url:"},
		{"public url with path", func(c *Config) { c.Admin.PublicURL = "https://admin.example.com/ui" }, "admin.public_url:"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := validConfig(t)
			tc.mutate(c)
			err := c.Validate()
			if tc.path == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			ps := problemsOf(t, err)
			assert.True(t, hasProblem(ps, tc.path), "want %q in %v", tc.path, ps)
		})
	}
	// The plain message names what to do.
	c := validConfig(t)
	c.Admin.Enabled, c.Admin.Listen = false, "127.0.0.1:8081"
	assert.Contains(t, strings.Join(problemsOf(t, c.Validate()), "\n"), "admin.enabled=true")
}

func TestAdminModes_Warnings(t *testing.T) {
	t.Parallel()
	joined := func(c *Config) string { return strings.Join(c.Warnings(), "\n") }

	c := validConfig(t)
	assert.Contains(t, joined(c), "share the public listener; set admin.listen=127.0.0.1:8081", "shared + public listener")
	c.Server.Listen = "127.0.0.1:8080"
	assert.NotContains(t, joined(c), "share the public listener", "a loopback main listener is private already")

	c = validConfig(t)
	c.Admin.Listen = "127.0.0.1:8081"
	assert.NotContains(t, joined(c), "reachable", "separate and loopback: nothing to warn about, got: %s", joined(c))
	assert.NotContains(t, joined(c), "share the public listener")
	c.Admin.Listen = "0.0.0.0:8081"
	assert.Contains(t, joined(c), "admin pages are reachable from other machines: put them behind a VPN or a TLS reverse proxy")
	c.Admin.Listen = "10.0.0.5:8081"
	assert.Contains(t, joined(c), "reachable from other machines")

	c = validConfig(t)
	c.Admin.Enabled = false
	assert.NotContains(t, joined(c), "share the public listener", "no admin, no warning")

	c = validConfig(t)
	c.Admin.PublicURL = "https://admin.example.com"
	assert.Contains(t, joined(c), "admin.public_url is ignored")
}

func TestAdminURL(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mutate func(c *Config)
		want   string
		sep    bool
	}{
		{"shared uses server.public_url", func(c *Config) { c.Server.PublicURL = "https://relay.example.com" }, "https://relay.example.com", false},
		{"shared, no public url", func(*Config) {}, "", false},
		{"disabled", func(c *Config) { c.Admin.Enabled = false; c.Server.PublicURL = "https://x.example.com" }, "https://x.example.com", false},
		{"loopback derives localhost", func(c *Config) { c.Admin.Listen = "127.0.0.1:8081" }, "http://localhost:8081", true},
		{"ipv6 loopback derives localhost", func(c *Config) { c.Admin.Listen = "[::1]:8081" }, "http://localhost:8081", true},
		{"wildcard derives localhost", func(c *Config) { c.Admin.Listen = "0.0.0.0:8081" }, "http://localhost:8081", true},
		{"empty host derives localhost", func(c *Config) { c.Admin.Listen = ":8081" }, "http://localhost:8081", true},
		{"concrete host is used", func(c *Config) { c.Admin.Listen = "10.0.0.5:8081" }, "http://10.0.0.5:8081", true},
		{"tls makes it https", func(c *Config) {
			c.Admin.Listen = "127.0.0.1:8081"
			c.Server.TLS.CertFile, c.Server.TLS.KeyFile = "c.pem", "k.pem"
		}, "https://localhost:8081", true},
		{"explicit admin.public_url wins", func(c *Config) {
			c.Admin.Listen = "127.0.0.1:8081"
			c.Admin.PublicURL = "https://admin.example.com"
			c.Server.PublicURL = "https://relay.example.com"
		}, "https://admin.example.com", true},
		{"server.public_url never leaks into the admin url", func(c *Config) {
			c.Admin.Listen = "127.0.0.1:8081"
			c.Server.PublicURL = "https://relay.example.com"
		}, "http://localhost:8081", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := validConfig(t)
			tc.mutate(c)
			assert.Equal(t, tc.want, c.AdminURL())
			assert.Equal(t, tc.sep, c.AdminSeparate())
		})
	}
}

func TestAdminModes_CookieSecureAgainstEffectiveURL(t *testing.T) {
	t.Parallel()
	// Shared: the public listener's https url decides (unchanged rule).
	c := validConfig(t)
	c.Server.PublicURL, c.Admin.CookieSecure = "https://relay.example.com", false
	assert.True(t, hasProblem(problemsOf(t, c.Validate()), "admin.cookie_secure:"))

	// Separate with a plain-HTTP admin url: the public https url no longer forces Secure on the admin cookie.
	c = validConfig(t)
	c.Server.PublicURL, c.Admin.CookieSecure = "https://relay.example.com", false
	c.Admin.Listen = "127.0.0.1:8081"
	require.NoError(t, c.Validate(), "the admin is plain HTTP on loopback")

	// Separate with an https admin url (explicit or derived from server.tls): Secure is required.
	c.Admin.PublicURL = "https://admin.example.com"
	assert.True(t, hasProblem(problemsOf(t, c.Validate()), "admin.cookie_secure:"))
	c.Admin.PublicURL = ""
	c.Server.TLS.CertFile, c.Server.TLS.KeyFile = writeFile(t, "c.pem", "x"), writeFile(t, "k.pem", "x")
	assert.True(t, hasProblem(problemsOf(t, c.Validate()), "admin.cookie_secure:"), "derived https")
	c.Admin.CookieSecure = true
	require.NoError(t, c.Validate())
}

func TestDevCredentials_AdminListenCountsAsAListener(t *testing.T) {
	t.Parallel()
	c := validConfig(t)
	c.Server.Listen = "127.0.0.1:8080"
	c.Admin.PasswordHash = publishedDevBcrypt
	c.Admin.Listen = "127.0.0.1:8081"
	require.NoError(t, c.Validate())
	c.Admin.Listen = "0.0.0.0:8081"
	assert.True(t, hasProblem(problemsOf(t, c.Validate()), "admin.password_hash:"), "a public admin listener refuses the published hash")
}

func TestValidate_MetricsNeedTokenOrSeparateListener(t *testing.T) {
	t.Parallel()
	c := validConfig(t)
	c.Metrics.Enabled = true
	ps := problemsOf(t, c.Validate())
	assert.True(t, hasProblem(ps, "metrics.token:"), "%v", ps)
	c.Metrics.Token = "0123456789abcdef"
	require.NoError(t, c.Validate())
	c.Metrics.Token = ""
	c.Metrics.Listen = "127.0.0.1:9090"
	require.NoError(t, c.Validate(), "a separate listener needs no token")
	c.Metrics.Enabled = false
	c.Metrics.Listen = ""
	require.NoError(t, c.Validate(), "disabled metrics need nothing")
}

func TestValidate_CookieSecureAgainstPublicURL(t *testing.T) {
	t.Parallel()
	c := validConfig(t)
	c.Server.PublicURL = "https://relay.example.com"
	require.True(t, c.Admin.CookieSecure, "the default is secure")
	require.NoError(t, c.Validate())
	c.Admin.CookieSecure = false
	ps := problemsOf(t, c.Validate())
	assert.True(t, hasProblem(ps, "admin.cookie_secure:"), "%v", ps)
	c.Server.PublicURL = "http://localhost:8080"
	require.NoError(t, c.Validate(), "plain-HTTP development may opt out explicitly")
}

func TestValidate_ShutdownTimeoutRange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		d    time.Duration
		want bool
	}{{500 * time.Millisecond, false}, {4 * time.Second, false}, {5 * time.Second, true}, {5 * time.Minute, true}, {6 * time.Minute, false}} {
		c := validConfig(t)
		c.Server.ShutdownTimeout = tc.d
		err := c.Validate()
		if tc.want {
			assert.NoError(t, err, "%v", tc.d)
			continue
		}
		ps := problemsOf(t, err)
		require.Len(t, ps, 1, "%v: %v", tc.d, ps)
		assert.True(t, hasProblem(ps, "server.shutdown_timeout:"), "%v", ps)
	}
}

func TestValidate_PublishedDevCredentials(t *testing.T) {
	t.Parallel()
	dev := func() *Config {
		c := validConfig(t)
		c.Admin.PasswordHash = publishedDevBcrypt
		c.Crypto.Keys["k1"] = publishedDevKey
		return c
	}
	for _, tc := range []struct {
		name   string
		listen string
		metric string
		ok     bool
	}{
		{"loopback v4", "127.0.0.1:8080", "", true},
		{"loopback v6", "[::1]:8080", "", true},
		{"localhost", "localhost:8080", "", true},
		{"wildcard", ":8080", "", false},
		{"wildcard v4", "0.0.0.0:8080", "", false},
		{"public address", "203.0.113.10:8080", "", false},
		{"loopback main, public metrics", "127.0.0.1:8080", "0.0.0.0:9090", false},
		{"loopback both", "127.0.0.1:8080", "127.0.0.1:9090", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := dev()
			c.Server.Listen = tc.listen
			c.Metrics.Listen = tc.metric
			err := c.Validate()
			if tc.ok {
				require.NoError(t, err)
				return
			}
			ps := problemsOf(t, err)
			assert.True(t, hasProblem(ps, "admin.password_hash:"), "%v", ps)
			assert.True(t, hasProblem(ps, "crypto.keys:"), "%v", ps)
			for _, p := range ps {
				assert.NotContains(t, p, publishedDevBcrypt)
				assert.NotContains(t, p, publishedDevKey)
			}
		})
	}
	// Each published value is refused on its own, and your own values pass anywhere.
	c := validConfig(t)
	c.Admin.PasswordHash = publishedDevBcrypt
	assert.True(t, hasProblem(problemsOf(t, c.Validate()), "admin.password_hash:"))
	c = validConfig(t)
	c.Crypto.Keys["k2"] = publishedDevKey
	assert.True(t, hasProblem(problemsOf(t, c.Validate()), "crypto.keys:"), "a retired key counts too")
	require.NoError(t, validConfig(t).Validate())
}

func TestDevConfigFileValuesMatchTheRefusedDigests(t *testing.T) {
	t.Parallel()
	// The digests in devcreds.go must be those of deploy/config.dev.yaml.
	assert.True(t, digestEqual(publishedDevBcrypt, devAdminHashDigest))
	assert.True(t, digestEqual(publishedDevKey, devCryptoKeyDigest))
	assert.False(t, digestEqual("", devAdminHashDigest))
}
