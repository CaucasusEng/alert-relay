package config

import (
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"
)

const (
	// devBcrypt is a throwaway hash of "config-test-password". It is NOT the
	// published development hash (see publishedDevBcrypt), which startup refuses
	// on non-loopback listeners.
	devBcrypt = "$2a$10$q7HBv3H0Z/za6bRH1b9kxORnVaFuted9bmPQG1.Cmtkm7yU7F6Dxa"
	// devKey is 32 ASCII bytes in base64 (a throwaway test value, not the published one).
	devKey = "dGVzdC1vbmx5LWtleS1mb3ItY29uZmlnLXRlc3RzISE="

	// publishedDevBcrypt and publishedDevKey are the public values of
	// deploy/config.dev.yaml.
	publishedDevBcrypt = "$2a$10$qERKHVTgYoUAV9007ybrfuBT02TaupTTE.cxdeo28/diWRBlcVs4q"
	publishedDevKey    = "YWxlcnQtcmVsYXktZGV2LW9ubHkta2V5LTAwMDAwMCE="
)

// envOf builds an Environ function from a map.
func envOf(m map[string]string) func() []string {
	return func() []string {
		out := make([]string, 0, len(m))
		for k, v := range m {
			out = append(out, k+"="+v)
		}
		sort.Strings(out)
		return out
	}
}

// baseEnv is the minimum environment that makes DefaultConfig valid.
func baseEnv(extra map[string]string) map[string]string {
	m := map[string]string{
		"ALERT_RELAY_ADMIN__USERNAME":       "admin",
		"ALERT_RELAY_ADMIN__PASSWORD_HASH":  devBcrypt,
		"ALERT_RELAY_CRYPTO__KEYS__K1":      devKey,
		"ALERT_RELAY_CRYPTO__ACTIVE_KEY_ID": "k1",
	}
	maps.Copy(m, extra)
	return m
}

// validConfig returns a Config that passes Validate.
func validConfig(t *testing.T) *Config {
	t.Helper()
	c := DefaultConfig()
	c.Admin.Username = "admin"
	c.Admin.PasswordHash = devBcrypt
	c.Crypto.ActiveKeyID = "k1"
	c.Crypto.Keys["k1"] = devKey
	require.NoError(t, c.Validate())
	return c
}

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	return p
}

// loadWith loads with a parsed flag set, env map and optional file content.
func loadWith(t *testing.T, args []string, env map[string]string, fileContent string) (*Config, error) {
	t.Helper()
	fs := NewFlagSet("test")
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	o := LoadOptions{Environ: envOf(env)}
	if fileContent != "" {
		o.ConfigFile = writeFile(t, "config.yaml", fileContent)
	}
	return Load(fs, o)
}

func problemsOf(t *testing.T, err error) []string {
	t.Helper()
	var ce *Error
	require.ErrorAs(t, err, &ce)
	return ce.Problems
}

func hasProblem(problems []string, prefix string) bool {
	for _, p := range problems {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

var _ = pflag.ContinueOnError
