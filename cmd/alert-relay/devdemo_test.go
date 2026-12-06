package main

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/config"
)

func TestDevDemoCommand(t *testing.T) {
	dir, err := tempDir(t)
	require.NoError(t, err)
	args := []string{
		"dev", "demo", "--config", devConfig,
		"--database.path", filepath.Join(dir, "relay.db"),
		"--log.output=stderr", "--log.level=warn",
	}

	// Refused without the explicit development switch, like dev seed.
	t.Setenv(config.EnvAllowDev, "")
	code, _, errOut := runCmd(t, "", args...)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "ALERT_RELAY_ALLOW_DEV")

	t.Setenv(config.EnvAllowDev, "1")
	code, out, errOut := runCmd(t, "", args...)
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, errOut, "DEV ONLY")
	for _, want := range []string{"Seeded the demo data", "Demo: Production Grafana", "Demo: Infrastructure Alertmanager",
		"Demo: Staging (auto-detect)", "Demo: Billing", "Demo: Old test endpoint", "Demo: On-call WhatsApp",
		"url:    http://localhost:8080/webhook/telegram/", "secret: ", "admin / dev-password", "Deliveries (", "Requests: "} {
		assert.Contains(t, out, want)
	}

	code, out, errOut = runCmd(t, "", args...)
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "already present (nothing changed)")

	code, out, errOut = runCmd(t, "", append(args, "--reset")...)
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "Removed 6 demo endpoints and 1 demo connections")

	// Not loopback: refused (the configuration already rejects the published dev credentials there).
	code, _, errOut = runCmd(t, "", append(args, "--server.listen=0.0.0.0:8080")...)
	assert.Equal(t, 1, code)
	assert.NotEmpty(t, errOut)
}
