package config

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExampleConfig_LoadsAndEqualsDefaults(t *testing.T) {
	t.Parallel()
	path := filepath.Join(moduleRoot(t), "deploy", "config.example.yaml")
	env := map[string]string{
		"ALERT_RELAY_ADMIN__PASSWORD_HASH": devBcrypt,
		"ALERT_RELAY_CRYPTO__KEYS__K1":     devKey,
		"ALERT_RELAY_METRICS__TOKEN":       "0123456789abcdef-fake",
	}
	cfg, err := Load(nil, LoadOptions{ConfigFile: path, Environ: envOf(env)})
	require.NoError(t, err)

	// Equal to the defaults except for the values the example sets on purpose
	// and the injected secrets (database.dsn is not injected: with driver sqlite it is a validation error).
	want := DefaultConfig()
	want.Server.PublicURL = "https://relay.example.com"
	want.Admin.Username = "admin"
	want.Crypto.ActiveKeyID = "k1"
	want.Admin.PasswordHash = devBcrypt
	want.Crypto.Keys["k1"] = devKey
	want.Metrics.Token = "0123456789abcdef-fake"
	assert.Equal(t, want, cfg)
}

func TestExampleConfig_MentionsEveryKey(t *testing.T) {
	t.Parallel()
	data := readFileT(t, filepath.Join(moduleRoot(t), "deploy", "config.example.yaml"))
	// Every leaf name must appear at least once (secrets appear in comments).
	for _, key := range Keys() {
		parts := strings.Split(key, ".")
		leaf := parts[len(parts)-1]
		assert.Contains(t, data, leaf+":", "example config does not mention %s", key)
	}
}

func TestDevConfig_Loads(t *testing.T) {
	t.Parallel()
	path := filepath.Join(moduleRoot(t), "deploy", "config.dev.yaml")
	cfg, err := Load(nil, LoadOptions{ConfigFile: path, Environ: envOf(nil)})
	require.NoError(t, err)
	assert.Equal(t, "sqlite", cfg.Database.Driver)
	assert.True(t, cfg.WhatsApp.Enabled, "the UI shows WhatsApp in development")
	assert.False(t, cfg.WhatsApp.Pairing.Terminal, "no terminal QR: pairing starts from the web UI")
	assert.True(t, cfg.Metrics.Enabled)
	assert.NotEmpty(t, cfg.Metrics.Token.Reveal(), "metrics on the main listener need a token")
	assert.False(t, cfg.Admin.CookieSecure)
	// The file's published credentials are exactly the digests startup refuses
	// on non-loopback listeners.
	assert.True(t, digestEqual(cfg.Admin.PasswordHash.Reveal(), devAdminHashDigest))
	assert.True(t, digestEqual(cfg.Crypto.Keys["k1"].Reveal(), devCryptoKeyDigest))
}

func TestDevFullConfig_Loads(t *testing.T) {
	t.Parallel()
	path := filepath.Join(moduleRoot(t), "deploy", "config.dev.full.yaml")
	cfg, err := Load(nil, LoadOptions{ConfigFile: path, Environ: envOf(nil)})
	require.NoError(t, err)
	assert.Equal(t, "postgres", cfg.Database.Driver)
	assert.Equal(t, "redis", cfg.Queue.Driver)
	assert.Equal(t, "127.0.0.1:56379", cfg.Queue.Redis.Addr)
	assert.Contains(t, cfg.Database.DSN.Reveal(), "@127.0.0.1:55432/")
	assert.Equal(t, "127.0.0.1:8080", cfg.Server.Listen, "same address as the plain dev mode")
	assert.Equal(t, "http://localhost:8080", cfg.Server.PublicURL)
	assert.True(t, cfg.WhatsApp.Enabled)
	assert.False(t, cfg.WhatsApp.Pairing.Terminal)
	assert.True(t, cfg.LoopbackOnly())
	// The published dev credentials are refused as soon as the listener is not loopback.
	_, err = Load(nil, LoadOptions{ConfigFile: path, Environ: envOf(map[string]string{"ALERT_RELAY_SERVER__LISTEN": ":8080"})})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "published development value")
}

func TestRedactedDump_NeverContainsSecrets(t *testing.T) {
	t.Parallel()
	const dsn = "postgres://relay:fake-dsn-password@db:5432/relay"
	const tok = "fake-metrics-token-0123456789"
	env := baseEnv(map[string]string{
		"ALERT_RELAY_DATABASE__DRIVER": "postgres",
		"ALERT_RELAY_DATABASE__DSN":    dsn,
		"ALERT_RELAY_METRICS__TOKEN":   tok,
		"ALERT_RELAY_CRYPTO__KEYS__K2": devKey,
	})
	cfg, err := Load(nil, LoadOptions{Environ: envOf(env)})
	require.NoError(t, err)
	out, err := cfg.DumpYAML()
	require.NoError(t, err)
	s := string(out)
	for _, leak := range []string{"fake-dsn-password", dsn, tok, devBcrypt, devKey, "qERKHVTg"} {
		assert.NotContains(t, s, leak)
	}
	assert.Equal(t, 5, strings.Count(s, "[REDACTED]"), "dsn, token, password_hash and two keys:\n%s", s)
	assert.Contains(t, s, "read_timeout: 30s")
	assert.Contains(t, s, "listen: :8080")

	// Unset secrets stay visibly empty rather than "[REDACTED]".
	c2 := DefaultConfig()
	out, err = c2.DumpYAML()
	require.NoError(t, err)
	assert.NotContains(t, string(out), "[REDACTED]")

	// Formatting the struct itself also redacts.
	assert.NotContains(t, bytes.NewBufferString(strings.TrimSpace(cfgString(cfg))).String(), "fake-dsn-password")
}

func TestSecretValues(t *testing.T) {
	t.Parallel()
	c := validConfig(t)
	c.Metrics.Token = "0123456789abcdef"
	assert.ElementsMatch(t, []string{devBcrypt, devKey, "0123456789abcdef"}, c.SecretValues())
}

func TestKeysAndEnvName(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "ALERT_RELAY_QUEUE__MAX_ATTEMPTS", EnvName("queue.max_attempts"))
	assert.Equal(t, "ALERT_RELAY_CRYPTO__KEYS", EnvName("crypto.keys"))
	assert.Contains(t, Keys(), "whatsapp.reconnect.max")
	assert.Len(t, Keys(), 115)
}
