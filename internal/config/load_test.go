package config

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoad_DefaultsOnly(t *testing.T) {
	t.Parallel()
	cfg, err := loadWith(t, nil, baseEnv(nil), "")
	require.NoError(t, err)
	want := DefaultConfig()
	want.Admin.Username = "admin"
	want.Admin.PasswordHash = devBcrypt
	want.Crypto.ActiveKeyID = "k1"
	want.Crypto.Keys["k1"] = devKey
	assert.Equal(t, want, cfg)
}

func TestLoad_UnknownKeyRejected(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		file string
		env  map[string]string
		args []string
		want string // problem prefix
	}{
		{name: "file top-level", file: "bogus: 1\n", want: "bogus: unknown key"},
		{name: "file nested", file: "server:\n  lisen: \":9\"\n", want: "server.lisen: unknown key"},
		{name: "file deeply nested", file: "queue:\n  backoff:\n    bogus_leaf: 1s\n", want: "queue.backoff.bogus_leaf: unknown key"},
		{name: "env unknown", env: map[string]string{"ALERT_RELAY_BOGUS": "1"}, want: "ALERT_RELAY_BOGUS: unknown environment variable"},
		{name: "env single underscore", env: map[string]string{"ALERT_RELAY_QUEUE_MAX_ATTEMPTS": "5"}, want: "ALERT_RELAY_QUEUE_MAX_ATTEMPTS: unknown environment variable"},
		{name: "env unknown nested", env: map[string]string{"ALERT_RELAY_SERVER__NOPE": "x"}, want: "ALERT_RELAY_SERVER__NOPE: unknown environment variable"},
		{name: "env bad key id", env: map[string]string{"ALERT_RELAY_CRYPTO__KEYS__BAD_ID": "x"}, want: "ALERT_RELAY_CRYPTO__KEYS__BAD_ID: invalid crypto key id"},
		{name: "env map directly", env: map[string]string{"ALERT_RELAY_CRYPTO__KEYS": "x"}, want: "ALERT_RELAY_CRYPTO__KEYS: crypto.keys is a map"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadWith(t, tc.args, baseEnv(tc.env), tc.file)
			require.Error(t, err)
			assert.True(t, hasProblem(problemsOf(t, err), tc.want), "%v", problemsOf(t, err))
		})
	}
}

func TestLoad_UnknownFlagRejected(t *testing.T) {
	t.Parallel()
	for _, arg := range []string{"--bogus.key=1", "--server.nope=x", "--database.dsn=postgres://x", "--admin.password_hash=x", "--metrics.token=x", "--crypto.keys=x", "--queue.redis.password=x"} {
		fs := NewFlagSet("test")
		fs.SetOutput(&strings.Builder{})
		require.Error(t, fs.Parse([]string{arg}), arg)
	}
}

func TestLoad_ReservedEnvIgnored(t *testing.T) {
	t.Parallel()
	env := baseEnv(map[string]string{
		"ALERT_RELAY_TEST_PG_DSN":   "postgres://x",
		"ALERT_RELAY_REQUIRE_PG":    "1",
		"ALERT_RELAY_TEST_ANYTHING": "y",
		"ALERT_RELAY_DEV_BOT_TOKEN": "fake",
		"ALERT_RELAY_DEV_CHAT_ID":   "1",
		"UNRELATED":                 "z",
	})
	_, err := loadWith(t, nil, env, "")
	require.NoError(t, err)
}

func TestLoad_Precedence(t *testing.T) {
	t.Parallel()
	const fileYAML = "queue:\n  workers: 11\n"
	tests := []struct {
		name string
		file string
		env  map[string]string
		args []string
		want int
	}{
		{"default", "", nil, nil, 4},
		{"file over default", fileYAML, nil, nil, 11},
		{"env over default", "", map[string]string{"ALERT_RELAY_QUEUE__WORKERS": "22"}, nil, 22},
		{"flag over default", "", nil, []string{"--queue.workers=33"}, 33},
		{"env over file", fileYAML, map[string]string{"ALERT_RELAY_QUEUE__WORKERS": "22"}, nil, 22},
		{"flag over file", fileYAML, nil, []string{"--queue.workers=33"}, 33},
		{"flag over env", "", map[string]string{"ALERT_RELAY_QUEUE__WORKERS": "22"}, []string{"--queue.workers=33"}, 33},
		{"flag over env over file", fileYAML, map[string]string{"ALERT_RELAY_QUEUE__WORKERS": "22"}, []string{"--queue.workers=33"}, 33},
		{"unset flag does not override file", fileYAML, nil, []string{"--queue.max_attempts=5"}, 11},
		{"unset flag does not override env", "", map[string]string{"ALERT_RELAY_QUEUE__WORKERS": "22"}, []string{"--queue.max_attempts=5"}, 22},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := loadWith(t, tc.args, baseEnv(tc.env), tc.file)
			require.NoError(t, err)
			assert.Equal(t, tc.want, cfg.Queue.Workers)
		})
	}
}

func TestLoad_FlagSettingEqualToDefaultStillOverrides(t *testing.T) {
	t.Parallel()
	cfg, err := loadWith(t, []string{"--queue.workers=4"}, baseEnv(map[string]string{"ALERT_RELAY_QUEUE__WORKERS": "9"}), "")
	require.NoError(t, err)
	assert.Equal(t, 4, cfg.Queue.Workers)
}

func TestLoad_DurationsDecode(t *testing.T) {
	t.Parallel()
	file := "server:\n  read_timeout: 90s\nretention:\n  requests: 400h\n  payloads: 100h\n  deliveries: 1h\nqueue:\n  poll_interval: 250ms\n"
	t.Run("file", func(t *testing.T) {
		t.Parallel()
		cfg, err := loadWith(t, nil, baseEnv(nil), file)
		require.NoError(t, err)
		assert.Equal(t, 90*time.Second, cfg.Server.ReadTimeout)
		assert.Equal(t, 400*time.Hour, cfg.Retention.Requests)
		assert.Equal(t, 250*time.Millisecond, cfg.Queue.PollInterval)
	})
	t.Run("env", func(t *testing.T) {
		t.Parallel()
		cfg, err := loadWith(t, nil, baseEnv(map[string]string{"ALERT_RELAY_SERVER__IDLE_TIMEOUT": "3m", "ALERT_RELAY_QUEUE__BACKOFF__INITIAL": "1500ms"}), "")
		require.NoError(t, err)
		assert.Equal(t, 3*time.Minute, cfg.Server.IdleTimeout)
		assert.Equal(t, 1500*time.Millisecond, cfg.Queue.Backoff.Initial)
	})
	t.Run("flag", func(t *testing.T) {
		t.Parallel()
		cfg, err := loadWith(t, []string{"--server.shutdown_timeout=45s"}, baseEnv(nil), "")
		require.NoError(t, err)
		assert.Equal(t, 45*time.Second, cfg.Server.ShutdownTimeout)
	})
	t.Run("invalid duration names the key", func(t *testing.T) {
		t.Parallel()
		_, err := loadWith(t, nil, baseEnv(nil), "server:\n  read_timeout: soon\n")
		require.Error(t, err)
		assert.True(t, hasProblem(problemsOf(t, err), "server.read_timeout:"), "%v", problemsOf(t, err))
	})
}

func TestLoad_EnvCoercionAndLists(t *testing.T) {
	t.Parallel()
	cfg, err := loadWith(t, nil, baseEnv(map[string]string{
		"ALERT_RELAY_SERVER__HSTS":                 "1",
		"ALERT_RELAY_DATABASE__MIGRATE":            "false",
		"ALERT_RELAY_INGEST__REQUIRE_CONTENT_TYPE": "0",
		"ALERT_RELAY_QUEUE__BACKOFF__MULTIPLIER":   "3.5",
		"ALERT_RELAY_SERVER__TRUSTED_PROXIES":      "10.0.0.0/8,192.168.1.1",
		"ALERT_RELAY_ADMIN__ALLOWED_ORIGINS":       "https://a.example.com",
		"ALERT_RELAY_CRYPTO__KEYS__K2":             devKey,
		"ALERT_RELAY_LOG__OUTPUT":                  "stderr",
	}), "")
	require.NoError(t, err)
	assert.True(t, cfg.Server.HSTS)
	assert.False(t, cfg.Database.Migrate)
	assert.False(t, cfg.Ingest.RequireContentType)
	assert.InDelta(t, 3.5, cfg.Queue.Backoff.Multiplier, 0)
	assert.Equal(t, []string{"10.0.0.0/8", "192.168.1.1"}, cfg.Server.TrustedProxies)
	assert.Equal(t, []string{"https://a.example.com"}, cfg.Admin.AllowedOrigins)
	assert.Contains(t, cfg.Crypto.Keys, "k1")
	assert.Contains(t, cfg.Crypto.Keys, "k2")
}

func TestLoad_EnvCoercionErrors(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, key, val, want string }{
		{"bad bool", "ALERT_RELAY_SERVER__HSTS", "yes", "ALERT_RELAY_SERVER__HSTS: invalid boolean"},
		{"bad int", "ALERT_RELAY_QUEUE__WORKERS", "four", "ALERT_RELAY_QUEUE__WORKERS: invalid integer"},
		{"bad float", "ALERT_RELAY_QUEUE__BACKOFF__JITTER", "x", "ALERT_RELAY_QUEUE__BACKOFF__JITTER: invalid number"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadWith(t, nil, baseEnv(map[string]string{tc.key: tc.val}), "")
			require.Error(t, err)
			assert.True(t, hasProblem(problemsOf(t, err), tc.want), "%v", problemsOf(t, err))
			assert.NotContains(t, err.Error(), tc.val+"\n")
		})
	}
}

func TestLoad_WrongTypeInFile(t *testing.T) {
	t.Parallel()
	for name, file := range map[string]string{
		"string into int":   "queue:\n  workers: many\n",
		"bool string":       "server:\n  hsts: \"true\"\n",
		"scalar for struct": "queue: 5\n",
	} {
		_, err := loadWith(t, nil, baseEnv(nil), file)
		require.Error(t, err, name)
		assert.NotContains(t, err.Error(), "many", name)
	}
}

func TestLoad_ConfigFileSelection(t *testing.T) {
	t.Parallel()
	t.Run("missing explicit file is an error", func(t *testing.T) {
		t.Parallel()
		_, err := Load(nil, LoadOptions{Environ: envOf(baseEnv(nil)), ConfigFile: "/definitely/not/here.yaml"})
		require.Error(t, err)
		assert.True(t, hasProblem(problemsOf(t, err), "config file "), "%v", err)
	})
	t.Run("missing default file is fine", func(t *testing.T) {
		t.Parallel()
		_, err := Load(nil, LoadOptions{Environ: envOf(baseEnv(nil))})
		require.NoError(t, err)
	})
	t.Run("env path", func(t *testing.T) {
		t.Parallel()
		p := writeFile(t, "c.yaml", "queue:\n  workers: 7\n")
		cfg, err := Load(nil, LoadOptions{Environ: envOf(baseEnv(map[string]string{EnvConfigFile: p}))})
		require.NoError(t, err)
		assert.Equal(t, 7, cfg.Queue.Workers)
	})
	t.Run("missing env path is an error", func(t *testing.T) {
		t.Parallel()
		_, err := Load(nil, LoadOptions{Environ: envOf(baseEnv(map[string]string{EnvConfigFile: "/nope.yaml"}))})
		require.Error(t, err)
	})
	t.Run("flag path beats env path", func(t *testing.T) {
		t.Parallel()
		envFile := writeFile(t, "e.yaml", "queue:\n  workers: 7\n")
		flagFile := writeFile(t, "f.yaml", "queue:\n  workers: 8\n")
		fs := NewFlagSet("t")
		require.NoError(t, fs.Parse([]string{"--config", flagFile}))
		cfg, err := Load(fs, LoadOptions{Environ: envOf(baseEnv(map[string]string{EnvConfigFile: envFile}))})
		require.NoError(t, err)
		assert.Equal(t, 8, cfg.Queue.Workers)
	})
	t.Run("broken yaml", func(t *testing.T) {
		t.Parallel()
		_, err := loadWith(t, nil, baseEnv(nil), "server: [unclosed\n")
		require.Error(t, err)
	})
}

func TestLoad_AllProblemsReportedTogether(t *testing.T) {
	t.Parallel()
	_, err := loadWith(t, nil, nil, "queue:\n  workers: 0\nserver:\n  listen: nonsense\n")
	require.Error(t, err)
	ps := problemsOf(t, err)
	assert.True(t, hasProblem(ps, "queue.workers:"), "%v", ps)
	assert.True(t, hasProblem(ps, "server.listen:"), "%v", ps)
	assert.True(t, hasProblem(ps, "admin.username:"), "%v", ps)
	assert.True(t, hasProblem(ps, "crypto.keys:"), "%v", ps)
}

func TestLoad_SecretsNeverInErrors(t *testing.T) {
	t.Parallel()
	const sentinel = "sentinel-secret-value-9f8e7d"
	env := baseEnv(map[string]string{
		"ALERT_RELAY_DATABASE__DRIVER": "postgres",
		"ALERT_RELAY_DATABASE__DSN":    "not a dsn " + sentinel,
		"ALERT_RELAY_METRICS__TOKEN":   sentinel[:10],
		"ALERT_RELAY_CRYPTO__KEYS__K2": sentinel,
	})
	env["ALERT_RELAY_ADMIN__PASSWORD_HASH"] = sentinel
	_, err := loadWith(t, nil, env, "")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), sentinel)
	assert.NotContains(t, err.Error(), sentinel[:10])
	ps := problemsOf(t, err)
	assert.True(t, hasProblem(ps, "database.dsn:"))
	assert.True(t, hasProblem(ps, "admin.password_hash:"))
	assert.True(t, hasProblem(ps, "crypto.keys.k2:"))
	assert.True(t, hasProblem(ps, "metrics.token:"))
}

func TestLoad_DSNCheckHook(t *testing.T) {
	t.Parallel()
	env := baseEnv(map[string]string{
		"ALERT_RELAY_DATABASE__DRIVER": "postgres",
		"ALERT_RELAY_DATABASE__DSN":    "postgres://u:pw@h/db",
	})
	fs := NewFlagSet("t")
	require.NoError(t, fs.Parse(nil))
	_, err := Load(fs, LoadOptions{Environ: envOf(env)})
	require.NoError(t, err)
	_, err = Load(fs, LoadOptions{Environ: envOf(env), DSNCheck: func(string) error { return assert.AnError }})
	require.Error(t, err)
	assert.True(t, hasProblem(problemsOf(t, err), "database.dsn:"))
	assert.NotContains(t, err.Error(), "pw")
}

func TestFlagSet_CoversEveryNonSecretKey(t *testing.T) {
	t.Parallel()
	fs := NewFlagSet("t")
	secret := map[string]bool{}
	for _, k := range SecretKeys() {
		secret[k] = true
	}
	assert.ElementsMatch(t, []string{"database.dsn", "admin.password_hash", "crypto.keys", "metrics.token", "queue.redis.password"}, SecretKeys())
	for _, k := range Keys() {
		if secret[k] {
			assert.Nil(t, fs.Lookup(k), "secret key %s must have no flag", k)
			continue
		}
		assert.NotNil(t, fs.Lookup(k), "missing flag for %s", k)
	}
	assert.NotNil(t, fs.Lookup(FlagConfig))
}

func TestFlagSet_TypedValues(t *testing.T) {
	t.Parallel()
	cfg, err := loadWith(t, []string{
		"--metrics.enabled", "--metrics.listen=127.0.0.1:9090", "--database.driver=sqlite", "--queue.backoff.multiplier=2.5",
		"--server.trusted_proxies=10.0.0.0/8,127.0.0.1", "--ratelimits.telegram.bot_per_sec=10",
		"--log.level=debug", "--render.emoji=false",
	}, baseEnv(nil), "")
	require.NoError(t, err)
	assert.True(t, cfg.Metrics.Enabled)
	assert.InDelta(t, 2.5, cfg.Queue.Backoff.Multiplier, 0)
	assert.Equal(t, []string{"10.0.0.0/8", "127.0.0.1"}, cfg.Server.TrustedProxies)
	assert.InDelta(t, 10, cfg.RateLimits.Telegram.BotPerSec, 0)
	assert.Equal(t, "debug", cfg.Log.Level)
	assert.False(t, cfg.Render.Emoji)
}
