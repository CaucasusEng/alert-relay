package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/config"
)

const (
	cmdBotToken = "123456789:AAH-fake_bot_token_for_cmd_tests_012345"
	cmdChatID   = "-100987654321"
)

// TestDevSeedThenServeDelivers drives the documented manual flow end to end:
// dev seed -> serve -> curl the fixture -> the (fake) Telegram receives it ->
// context cancellation (SIGTERM equivalent) drains and exits 0.
func TestDevSeedThenServeDelivers(t *testing.T) {
	var sent atomic.Int32
	var gotPath atomic.Value
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		gotPath.Store(r.URL.Path)
		sent.Add(1)
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":7}}`)
	}))
	defer stub.Close()

	dir, err := tempDir(t)
	require.NoError(t, err)
	port := freePort(t)
	common := []string{
		"--config", devConfig,
		"--database.path", filepath.Join(dir, "relay.db"),
		"--server.listen=127.0.0.1:" + port,
		"--telegram.api_base_url", stub.URL,
		"--queue.poll_interval=50ms",
		"--log.output=stderr", "--log.level=warn",
	}

	// dev seed is refused unless explicitly allowed.
	code, _, errOut := runCmd(t, "", append([]string{"dev", "seed", "--chat-id", cmdChatID}, common...)...)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "ALERT_RELAY_ALLOW_DEV")
	t.Setenv(config.EnvAllowDev, "1")

	// dev seed needs the token and a chat id; without them it is a usage error.
	code, _, errOut = runCmd(t, "", append([]string{"dev", "seed"}, common...)...)
	assert.Equal(t, 2, code, errOut)
	assert.Contains(t, errOut, "ALERT_RELAY_DEV_BOT_TOKEN")

	t.Setenv(envDevBotToken, cmdBotToken)
	code, out, errOut := runCmd(t, "", append([]string{"dev", "seed", "--chat-id", cmdChatID}, common...)...)
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, errOut, "DEV ONLY")
	assert.NotContains(t, out+errOut, cmdBotToken, "the bot token must never be printed")
	m := regexp.MustCompile(`secret:\s+(\S+)`).FindStringSubmatch(out)
	require.Len(t, m, 2, out)
	secret := m[1]
	u := regexp.MustCompile(`url:\s+(\S+)`).FindStringSubmatch(out)
	require.Len(t, u, 2, out)
	_, path, found := strings.Cut(u[1], "/webhook/")
	require.True(t, found)
	path = "/webhook/" + path
	assert.Contains(t, out, "curl -i -X POST")

	// A second seed with the same name refuses instead of duplicating.
	code, _, errOut = runCmd(t, "", append([]string{"dev", "seed", "--chat-id", cmdChatID}, common...)...)
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "already exists")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	var sOut, sErr syncBuffer
	go func() { done <- run(ctx, append([]string{"serve"}, common...), strings.NewReader(""), &sOut, &sErr) }()

	base := "http://127.0.0.1:" + port
	require.Eventually(t, func() bool {
		resp, err := http.Get(base + "/readyz") //nolint:noctx // test
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == 200
	}, 15*time.Second, 50*time.Millisecond, "service never became ready: %s", sErr.String())

	body, err := os.ReadFile("../../testdata/alertmanager/v4_firing.json")
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, 202, resp.StatusCode)

	require.Eventually(t, func() bool { return sent.Load() == 1 }, 15*time.Second, 20*time.Millisecond, "nothing was delivered: %s", sErr.String())
	assert.Equal(t, "/bot"+cmdBotToken+"/sendMessage", gotPath.Load())

	cancel()
	select {
	case code := <-done:
		assert.Equal(t, 0, code, sErr.String())
	case <-time.After(20 * time.Second):
		t.Fatal("serve did not drain and exit")
	}
	assert.NotContains(t, sErr.String()+sOut.String(), secret)
	assert.NotContains(t, sErr.String()+sOut.String(), cmdBotToken)
}
