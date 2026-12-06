package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/config"
)

const devConfig = "../../deploy/config.dev.yaml"

func runCmd(t *testing.T, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(context.Background(), args, strings.NewReader(stdin), &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestVersion(t *testing.T) {
	t.Parallel()
	code, out, _ := runCmd(t, "", "version")
	assert.Equal(t, 0, code)
	assert.Equal(t, "alert-relay "+version+"\n", out)
	code, out, _ = runCmd(t, "", "serve", "--version")
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "alert-relay")
}

func TestGenKey(t *testing.T) {
	t.Parallel()
	code, out, errOut := runCmd(t, "", "gen-key")
	require.Equal(t, 0, code)
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(out))
	require.NoError(t, err)
	assert.Len(t, b, 32)
	assert.Contains(t, errOut, "ALERT_RELAY_CRYPTO__KEYS__")
	assert.NotContains(t, errOut, strings.TrimSpace(out), "the key goes to stdout only")
	code, _, _ = runCmd(t, "", "gen-key", "extra")
	assert.Equal(t, 2, code)
}

func TestHashPassword(t *testing.T) {
	t.Parallel()
	code, out, errOut := runCmd(t, "correct horse battery\r\n", "hash-password")
	require.Equal(t, 0, code, errOut)
	hash := strings.TrimSpace(out)
	require.NoError(t, config.ParsePasswordHash(hash))
	assert.NotContains(t, out+errOut, "correct horse")

	code, _, errOut = runCmd(t, "", "hash-password")
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "empty")
	code, _, _ = runCmd(t, strings.Repeat("x", 2000), "hash-password")
	assert.Equal(t, 1, code)
}

func TestUsageErrors(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"bogus"},
		{"config"},
		{"config", "validate"},
		{"migrate"},
		{"migrate", "down"},
		{"secrets"},
		{"serve", "--no.such.flag=1"},
		{"serve", "stray-argument"},
		{"serve", "--database.dsn=postgres://x"}, // secrets have no flag
	} {
		code, _, errOut := runCmd(t, "", args...)
		assert.Equal(t, 2, code, "%v: %s", args, errOut)
		assert.Contains(t, errOut, "Usage:")
	}
	code, out, _ := runCmd(t, "", "--help")
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "Usage:")
}

func TestConfigCheck_DevConfig(t *testing.T) {
	code, out, errOut := runCmd(t, "", "config", "check", "--config", devConfig)
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "[REDACTED]")
	for _, leak := range []string{"qERKHVTg", "YWxlcnQtcmVsYXktZGV2", "$2a$10$"} {
		assert.NotContains(t, out, leak)
	}
	assert.Contains(t, out, "driver: sqlite")
}

func TestConfigCheck_Failures(t *testing.T) {
	code, _, errOut := runCmd(t, "", "config", "check", "--config", devConfig, "--queue.workers=0", "--server.listen=nope")
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "queue.workers:")
	assert.Contains(t, errOut, "server.listen:")

	code, _, errOut = runCmd(t, "", "config", "check", "--config", "does-not-exist.yaml")
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "config file")
}

func TestConfigCheck_EnvOverridesAndUnknownEnv(t *testing.T) {
	t.Setenv("ALERT_RELAY_QUEUE__WORKERS", "9")
	code, out, errOut := runCmd(t, "", "config", "check", "--config", devConfig)
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "workers: 9")

	t.Setenv("ALERT_RELAY_NOT_A_KEY", "1")
	code, _, errOut = runCmd(t, "", "config", "check", "--config", devConfig)
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "ALERT_RELAY_NOT_A_KEY: unknown environment variable")
}

func TestSecretsStatusAndRotateOnEmptyDB(t *testing.T) {
	dir, err := tempDir(t)
	require.NoError(t, err)
	db := dir + "/s.db"
	code, _, errOut := runCmd(t, "", "migrate", "up", "--config", devConfig, "--database.path", db)
	require.Equal(t, 0, code, errOut)

	code, out, errOut := runCmd(t, "", "secrets", "status", "--config", devConfig, "--database.path", db)
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "key k1: 0 values (active)")
	code, out, errOut = runCmd(t, "", "secrets", "rotate", "--dry-run", "--config", devConfig, "--database.path", db)
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "dry run: 0 values")
	code, out, errOut = runCmd(t, "", "secrets", "rotate", "--config", devConfig, "--database.path", db)
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "re-encrypted 0 values")
}

func TestMigrate_StatusOnTempDB(t *testing.T) {
	dir, err := tempDir(t)
	require.NoError(t, err)
	code, out, errOut := runCmd(t, "", "migrate", "up", "--config", devConfig, "--database.path", dir+"/m.db")
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "schema version: ")
	code, out, errOut = runCmd(t, "", "migrate", "status", "--config", devConfig, "--database.path", dir+"/m.db")
	require.Equal(t, 0, code, errOut)
	assert.NotContains(t, out, "schema version: 0")
}

func TestHealthcheck_FailsWhenNothingListens(t *testing.T) {
	code, _, errOut := runCmd(t, "", "healthcheck", "--config", devConfig, "--server.listen=127.0.0.1:1")
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "healthz")
}

func TestServe_StartsHealthcheckPassesStopsCleanly(t *testing.T) {
	port := freePort(t)
	args := []string{"--config", devConfig, "--server.listen=127.0.0.1:" + port, "--log.output=stderr", "--log.level=warn"}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	var out, errOut syncBuffer
	go func() { done <- run(ctx, append([]string{"serve"}, args...), strings.NewReader(""), &out, &errOut) }()

	var hcCode int
	require.Eventually(t, func() bool {
		hcCode, _, _ = runCmd(t, "", append([]string{"healthcheck"}, args...)...)
		return hcCode == 0
	}, 15*time.Second, 100*time.Millisecond, "healthcheck never passed: %s", errOut.String())

	cancel()
	select {
	case code := <-done:
		assert.Equal(t, 0, code)
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not stop after the context was cancelled")
	}
}
