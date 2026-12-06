package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// redisCanary is a fake Redis password; it must never appear in any error,
// dump, warning or flag help.
const redisCanary = "canary-redis-password-0123456789"

func redisConfig(t *testing.T, mut func(*Config)) *Config {
	t.Helper()
	c := validConfig(t)
	c.Queue.Driver = "redis"
	c.Queue.Redis.Addr = "redis:6379"
	if mut != nil {
		mut(c)
	}
	return c
}

func TestQueueDriver_DefaultsToLocalAndRedisKeysAreAtTheirDefaults(t *testing.T) {
	t.Parallel()
	c := DefaultConfig()
	assert.Equal(t, "local", c.Queue.Driver)
	r := c.Queue.Redis
	assert.Empty(t, r.Addr)
	assert.Empty(t, r.Username)
	assert.Empty(t, r.Password)
	assert.Zero(t, r.DB)
	assert.False(t, r.TLS.Enabled)
	assert.Equal(t, "alert-relay:", r.KeyPrefix)
	assert.Equal(t, 2*time.Second, r.DialTimeout)
	assert.Equal(t, 5*time.Second, r.ReconcileInterval)
	assert.Equal(t, 3*time.Minute, r.LeaseTimeout)
	assert.Greater(t, r.LeaseTimeout, c.Queue.LeaseDuration)
	require.NoError(t, validConfig(t).Validate())
}

func TestQueueDriver_RejectsUnknownDriver(t *testing.T) {
	t.Parallel()
	c := validConfig(t)
	c.Queue.Driver = "kafka"
	ps := problemsOf(t, c.Validate())
	assert.True(t, hasProblem(ps, "queue.driver: must be one of: local, redis"), "%v", ps)
}

func TestRedisKeysWithLocalDriverAreErrors(t *testing.T) {
	t.Parallel()
	// The same rule as database.path with postgres: a key for the other driver
	// is an error, not a silently ignored value.
	tests := []struct {
		key string
		mut func(*Config)
	}{
		{"queue.redis.addr", func(c *Config) { c.Queue.Redis.Addr = "redis:6379" }},
		{"queue.redis.username", func(c *Config) { c.Queue.Redis.Username = "relay" }},
		{"queue.redis.password", func(c *Config) { c.Queue.Redis.Password = redisCanary }},
		{"queue.redis.db", func(c *Config) { c.Queue.Redis.DB = 3 }},
		{"queue.redis.tls.enabled", func(c *Config) { c.Queue.Redis.TLS.Enabled = true }},
		{"queue.redis.tls.ca_file", func(c *Config) { c.Queue.Redis.TLS.CAFile = "/ca.pem" }},
		{"queue.redis.tls.server_name", func(c *Config) { c.Queue.Redis.TLS.ServerName = "redis.internal" }},
		{"queue.redis.key_prefix", func(c *Config) { c.Queue.Redis.KeyPrefix = "other:" }},
		{"queue.redis.dial_timeout", func(c *Config) { c.Queue.Redis.DialTimeout = time.Second }},
		{"queue.redis.read_timeout", func(c *Config) { c.Queue.Redis.ReadTimeout = time.Second }},
		{"queue.redis.write_timeout", func(c *Config) { c.Queue.Redis.WriteTimeout = time.Second }},
		{"queue.redis.reconcile_interval", func(c *Config) { c.Queue.Redis.ReconcileInterval = 10 * time.Second }},
		{"queue.redis.lease_timeout", func(c *Config) { c.Queue.Redis.LeaseTimeout = 5 * time.Minute }},
	}
	for _, tc := range tests {
		t.Run(tc.key, func(t *testing.T) {
			t.Parallel()
			c := validConfig(t)
			tc.mut(c)
			err := c.Validate()
			require.Error(t, err)
			ps := problemsOf(t, err)
			assert.True(t, hasProblem(ps, tc.key+": applies to queue.driver=redis only"), "%v", ps)
			assert.NotContains(t, err.Error(), redisCanary)
		})
	}
}

func TestRedisDriverValidation(t *testing.T) {
	t.Parallel()
	ca := writeSelfSignedCA(t)
	garbage := writeFile(t, "ca.pem", "not a certificate")
	tests := []struct {
		name string
		mut  func(*Config)
		want string // problem prefix, "" = valid
	}{
		{"valid minimal", nil, ""},
		{"addr required", func(c *Config) { c.Queue.Redis.Addr = "" }, "queue.redis.addr: is required"},
		{"addr without port", func(c *Config) { c.Queue.Redis.Addr = "redis" }, "queue.redis.addr:"},
		{"addr bad port", func(c *Config) { c.Queue.Redis.Addr = "redis:99999" }, "queue.redis.addr:"},
		{"addr without host", func(c *Config) { c.Queue.Redis.Addr = ":6379" }, "queue.redis.addr:"},
		{"addr ipv6", func(c *Config) { c.Queue.Redis.Addr = "[::1]:6379" }, ""},
		{"username needs password", func(c *Config) { c.Queue.Redis.Username = "relay" }, "queue.redis.username:"},
		{"username with password", func(c *Config) { c.Queue.Redis.Username, c.Queue.Redis.Password = "relay", redisCanary }, ""},
		{"password alone", func(c *Config) { c.Queue.Redis.Password = redisCanary }, ""},
		{"db range", func(c *Config) { c.Queue.Redis.DB = 256 }, "queue.redis.db:"},
		{"db negative", func(c *Config) { c.Queue.Redis.DB = -1 }, "queue.redis.db:"},
		{"prefix empty", func(c *Config) { c.Queue.Redis.KeyPrefix = "" }, "queue.redis.key_prefix:"},
		{"prefix space", func(c *Config) { c.Queue.Redis.KeyPrefix = "a b:" }, "queue.redis.key_prefix:"},
		{"prefix newline", func(c *Config) { c.Queue.Redis.KeyPrefix = "a\n:" }, "queue.redis.key_prefix:"},
		{"prefix non-ascii", func(c *Config) { c.Queue.Redis.KeyPrefix = "ключ:" }, "queue.redis.key_prefix:"},
		{"prefix too long", func(c *Config) { c.Queue.Redis.KeyPrefix = strings.Repeat("k", 65) }, "queue.redis.key_prefix:"},
		{"prefix 64 ok", func(c *Config) { c.Queue.Redis.KeyPrefix = strings.Repeat("k", 64) }, ""},
		{"tls ca without tls", func(c *Config) { c.Queue.Redis.TLS.CAFile = ca }, "queue.redis.tls.ca_file: requires queue.redis.tls.enabled"},
		{"tls server name without tls", func(c *Config) { c.Queue.Redis.TLS.ServerName = "r" }, "queue.redis.tls.server_name: requires"},
		{"tls enabled", func(c *Config) { c.Queue.Redis.TLS.Enabled = true }, ""},
		{"tls with ca", func(c *Config) { c.Queue.Redis.TLS.Enabled, c.Queue.Redis.TLS.CAFile = true, ca }, ""},
		{"tls ca missing", func(c *Config) { c.Queue.Redis.TLS.Enabled, c.Queue.Redis.TLS.CAFile = true, "/no/such/ca.pem" }, "queue.redis.tls.ca_file: file is not readable"},
		{"tls ca garbage", func(c *Config) { c.Queue.Redis.TLS.Enabled, c.Queue.Redis.TLS.CAFile = true, garbage }, "queue.redis.tls.ca_file: file contains no PEM"},
		{"tls server name", func(c *Config) { c.Queue.Redis.TLS.Enabled, c.Queue.Redis.TLS.ServerName = true, "redis.internal" }, ""},
		{"dial timeout low", func(c *Config) { c.Queue.Redis.DialTimeout = 10 * time.Millisecond }, "queue.redis.dial_timeout:"},
		{"read timeout high", func(c *Config) { c.Queue.Redis.ReadTimeout = 2 * time.Minute }, "queue.redis.read_timeout:"},
		{"write timeout low", func(c *Config) { c.Queue.Redis.WriteTimeout = 0 }, "queue.redis.write_timeout:"},
		{"reconcile too fast", func(c *Config) { c.Queue.Redis.ReconcileInterval = 100 * time.Millisecond }, "queue.redis.reconcile_interval:"},
		{"lease timeout not above lease duration", func(c *Config) { c.Queue.Redis.LeaseTimeout = c.Queue.LeaseDuration }, "queue.redis.lease_timeout: must be greater than queue.lease_duration"},
		{"lease timeout above", func(c *Config) { c.Queue.Redis.LeaseTimeout = c.Queue.LeaseDuration + time.Second }, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := redisConfig(t, tc.mut)
			err := c.Validate()
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			ps := problemsOf(t, err)
			assert.True(t, hasProblem(ps, tc.want), "want %q in %v", tc.want, ps)
			assert.NotContains(t, err.Error(), redisCanary, "no error may echo the password")
		})
	}
}

func TestRedisPasswordNeverAppearsInErrorsDumpsOrFlagHelp(t *testing.T) {
	t.Parallel()
	// A config that is invalid in several ways at once, with the canary set.
	c := redisConfig(t, func(c *Config) {
		c.Queue.Redis.Password = redisCanary
		c.Queue.Redis.Addr = "bad address"
		c.Queue.Redis.TLS.CAFile = "/no/such/file"
		c.Queue.Redis.KeyPrefix = ""
	})
	err := c.Validate()
	require.Error(t, err)
	assert.NotContains(t, err.Error(), redisCanary)

	dump, derr := redisConfig(t, func(c *Config) { c.Queue.Redis.Password = redisCanary }).DumpYAML()
	require.NoError(t, derr)
	assert.NotContains(t, string(dump), redisCanary)
	assert.Contains(t, string(dump), "[REDACTED]")
	for _, form := range []string{"%v", "%+v", "%#v"} {
		assert.NotContains(t, fmt.Sprintf(form, c.Queue.Redis), redisCanary, "formatting with %s redacts the secret", form)
	}
	assert.NotContains(t, fmt.Sprintf("%+v", c), redisCanary)

	fs := NewFlagSet("t")
	assert.Nil(t, fs.Lookup("queue.redis.password"), "the password has no flag")
	assert.NotContains(t, fs.FlagUsages(), redisCanary)

	assert.Contains(t, redisConfig(t, func(c *Config) { c.Queue.Redis.Password = redisCanary }).SecretValues(), redisCanary,
		"the password is registered with the log redactor")
}

func TestRedisEnvAndFlagOverrides(t *testing.T) {
	t.Parallel()
	env := baseEnv(map[string]string{
		"ALERT_RELAY_QUEUE__DRIVER":                    "redis",
		"ALERT_RELAY_QUEUE__REDIS__ADDR":               "cache.internal:6380",
		"ALERT_RELAY_QUEUE__REDIS__USERNAME":           "relay",
		"ALERT_RELAY_QUEUE__REDIS__PASSWORD":           redisCanary,
		"ALERT_RELAY_QUEUE__REDIS__DB":                 "2",
		"ALERT_RELAY_QUEUE__REDIS__TLS__ENABLED":       "true",
		"ALERT_RELAY_QUEUE__REDIS__TLS__SERVER_NAME":   "cache.internal",
		"ALERT_RELAY_QUEUE__REDIS__KEY_PREFIX":         "prod:",
		"ALERT_RELAY_QUEUE__REDIS__RECONCILE_INTERVAL": "10s",
		"ALERT_RELAY_REQUIRE_REDIS":                    "1", // reserved test switch, not a key
		"ALERT_RELAY_TEST_REDIS_ADDR":                  "127.0.0.1:1",
	})
	cfg, err := loadWith(t, []string{"--queue.redis.lease_timeout=4m", "--queue.redis.dial_timeout=1s"}, env, "")
	require.NoError(t, err)
	r := cfg.Queue.Redis
	assert.Equal(t, "redis", cfg.Queue.Driver)
	assert.Equal(t, "cache.internal:6380", r.Addr)
	assert.Equal(t, "relay", r.Username)
	assert.Equal(t, redisCanary, r.Password.Reveal())
	assert.Equal(t, 2, r.DB)
	assert.True(t, r.TLS.Enabled)
	assert.Equal(t, "cache.internal", r.TLS.ServerName)
	assert.Equal(t, "prod:", r.KeyPrefix)
	assert.Equal(t, 10*time.Second, r.ReconcileInterval)
	assert.Equal(t, 4*time.Minute, r.LeaseTimeout, "flag")
	assert.Equal(t, time.Second, r.DialTimeout, "flag")

	assert.Equal(t, "ALERT_RELAY_QUEUE__REDIS__TLS__CA_FILE", EnvName("queue.redis.tls.ca_file"))
}

func TestRedisFromFileAndPrecedence(t *testing.T) {
	t.Parallel()
	file := "queue:\n  driver: redis\n  redis:\n    addr: file-host:6379\n    key_prefix: \"file:\"\n"
	cfg, err := loadWith(t, nil, baseEnv(map[string]string{"ALERT_RELAY_QUEUE__REDIS__KEY_PREFIX": "env:"}), file)
	require.NoError(t, err)
	assert.Equal(t, "file-host:6379", cfg.Queue.Redis.Addr)
	assert.Equal(t, "env:", cfg.Queue.Redis.KeyPrefix, "environment beats the file")

	// A password in the file is read too (the example file never carries one).
	cfg, err = loadWith(t, nil, baseEnv(nil), "queue:\n  driver: redis\n  redis:\n    addr: h:1\n    password: "+redisCanary+"\n")
	require.NoError(t, err)
	assert.Equal(t, redisCanary, cfg.Queue.Redis.Password.Reveal())

	_, err = loadWith(t, nil, baseEnv(nil), "queue:\n  redis:\n    adr: typo:6379\n")
	require.Error(t, err, "unknown keys stay errors")
}

func TestRedisWarnings(t *testing.T) {
	t.Parallel()
	joined := func(c *Config) string { return strings.Join(c.Warnings(), "\n") }

	assert.NotContains(t, joined(validConfig(t)), "queue.", "local driver: no queue warnings")

	loop := redisConfig(t, func(c *Config) { c.Queue.Redis.Addr = "127.0.0.1:6379" })
	assert.Contains(t, joined(loop), "SQLite is a single-process database")
	assert.NotContains(t, joined(loop), "clear text", "loopback needs no TLS")

	remote := redisConfig(t, nil)
	w := joined(remote)
	assert.Contains(t, w, "queue.redis.tls.enabled=false on a non-loopback address")
	assert.Contains(t, w, "queue.redis.password is empty on a non-loopback address")

	secure := redisConfig(t, func(c *Config) { c.Queue.Redis.TLS.Enabled, c.Queue.Redis.Password = true, redisCanary })
	assert.NotContains(t, joined(secure), "non-loopback")
	assert.NotContains(t, joined(secure), redisCanary)

	pg := redisConfig(t, func(c *Config) {
		c.Database.Driver, c.Database.DSN, c.Database.Path = "postgres", "postgres://h/db", ""
		c.Database.SQLite = DefaultConfig().Database.SQLite
	})
	assert.NotContains(t, joined(pg), "SQLite is a single-process database")
}

// writeSelfSignedCA writes a throwaway PEM certificate and returns its path.
func writeSelfSignedCA(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "alert-relay test ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	p := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	return p
}
