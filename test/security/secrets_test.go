package security

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/test/e2e"
)

// Secrets at rest and in logs.

func newBox(t *testing.T, active string, ids ...string) (secrets.Box, map[string][]byte) {
	t.Helper()
	keys := map[string][]byte{}
	for _, id := range ids {
		k := make([]byte, secrets.KeySize)
		_, _ = rand.Read(k)
		keys[id] = k
	}
	b, err := secrets.NewBox(active, keys)
	require.NoError(t, err)
	return b, keys
}

func TestAESGCMEnvelope(t *testing.T) {
	box, _ := newBox(t, "k1", "k1")
	aad := secrets.SecretAAD("connections", "secret_blob", "row-A")

	// Nonces never repeat (random 96-bit, AES-GCM safe far below 2^32 messages).
	seen := map[string]bool{}
	for range 5000 {
		_, blob, err := box.Seal([]byte("same plaintext"), aad)
		require.NoError(t, err)
		n := string(blob[:12])
		require.False(t, seen[n], "nonce reuse")
		seen[n] = true
	}

	keyID, blob, err := box.Seal([]byte("telegram-token"), aad)
	require.NoError(t, err)
	require.Equal(t, "k1", keyID)
	got, err := box.Open(keyID, blob, aad)
	require.NoError(t, err)
	assert.Equal(t, "telegram-token", string(got))

	// Binding: the blob is useless in another row, table or column.
	for _, other := range []string{
		secrets.SecretAAD("connections", "secret_blob", "row-B"),
		secrets.SecretAAD("endpoint_secrets", "secret_blob", "row-A"),
		secrets.SecretAAD("connections", "other_col", "row-A"),
		"",
	} {
		_, err := box.Open(keyID, blob, other)
		assert.ErrorIs(t, err, secrets.ErrOpen, other)
	}
	// Tampering, truncation, wrong key id.
	for i := range blob {
		bad := bytes.Clone(blob)
		bad[i] ^= 0x01
		_, err := box.Open(keyID, bad, aad)
		require.Error(t, err, "bit flip at %d must be detected", i)
	}
	for _, n := range []int{0, 1, 11, 12, 27, len(blob) - 1} {
		_, err := box.Open(keyID, blob[:n], aad)
		require.Error(t, err, "truncated to %d", n)
	}
	_, err = box.Open("k9", blob, aad)
	assert.ErrorIs(t, err, secrets.ErrUnknownKey)
	// Errors carry no detail.
	_, err = box.Open(keyID, blob[:20], aad)
	assert.Equal(t, "secrets: cannot open blob", err.Error())
}

func TestKeyRotationKeepsOldKeysReadable(t *testing.T) {
	_, keys := newBox(t, "k1", "k1", "k2")
	oldOnly, err := secrets.NewBox("k1", map[string][]byte{"k1": keys["k1"]})
	require.NoError(t, err)
	both, err := secrets.NewBox("k2", keys)
	require.NoError(t, err)
	aad := secrets.SecretAAD("connections", "secret_blob", "r")
	id, blob, err := oldOnly.Seal([]byte("v"), aad)
	require.NoError(t, err)
	got, err := both.Open(id, blob, aad)
	require.NoError(t, err)
	assert.Equal(t, "v", string(got))
	id2, _, err := both.Seal([]byte("v"), aad)
	require.NoError(t, err)
	assert.Equal(t, "k2", id2, "new writes use the active key")
	// Key validation never echoes key material.
	_, err = secrets.NewBoxFromBase64("k1", map[string]string{"k1": "c2VjcmV0LWtleS1tYXRlcmlhbA=="})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "c2VjcmV0")
	_, err = secrets.NewBox("k1", map[string][]byte{"K1;drop": make([]byte, 32)})
	assert.Error(t, err)
}

func TestSecretTypeNeverPrintsItself(t *testing.T) {
	s := secrets.Secret("hunter2-hunter2")
	for _, out := range []string{
		s.String(), fmt.Sprint(s), fmt.Sprintf("%v %+v %#v %s %q", s, s, s, s, s),
		fmt.Sprint(struct{ S secrets.Secret }{s}), fmt.Sprintf("%+v", map[string]secrets.Secret{"k": s}),
	} {
		assert.NotContains(t, out, "hunter2")
	}
	b, _ := json.Marshal(struct{ S secrets.Secret }{s})
	assert.NotContains(t, string(b), "hunter2")
}

func TestSanitizeErrorScrubsTokensAndURLs(t *testing.T) {
	tok := "123456789:AAH-fake_bot_token_for_tests_0123456789"
	secrets.ResetRegistered()
	defer secrets.ResetRegistered()
	secrets.RegisterSecret("registered-secret-value")
	for _, in := range []error{
		fmt.Errorf(`Post "https://api.telegram.org/bot%s/sendMessage": dial tcp: i/o timeout`, tok),
		errors.New("dsn postgres://relay:pa55w0rd-pa55w0rd@db:5432/relay?sslmode=disable failed"),
		errors.New("auth Bearer abcdefghijklmnop123 rejected; password=hunter2-hunter2"),
		errors.New("boom registered-secret-value boom"),
		errors.New("qr 2@Zm9vYmFyYmF6cXV4Zm9vYmFy,Zm9vYmFyYmF6,Zm9vYmFyYmF6cXV4,Zm9vYmFy"),
	} {
		out := secrets.SanitizeError(in).Error()
		for _, leak := range []string{tok, "AAH-fake", "pa55w0rd", "abcdefghijklmnop123", "hunter2", "registered-secret-value", "Zm9vYmFyYmF6"} {
			assert.NotContains(t, out, leak, in.Error())
		}
	}
}

// What is on disk: the SQLite file holds neither the bot token nor the endpoint
// secret in clear (they are AES-GCM sealed), and no log line contains them.
func TestSecretsAbsentFromDatabaseFileAndLogs(t *testing.T) {
	env := startEnv(t)
	require.Equal(t, 202, env.Post(amBody(t)).Status)
	env.OnlyDelivery()
	s := login(t, env, "admin", "dev-password", nil)
	_ = s.api(t, "GET", "/api/v1/endpoints", "", nil)
	_ = env.Send(e2e.Webhook{Secret: "wrong-wrong-wrong-secret"})
	logs := env.Logs.String()
	require.NoError(t, env.Stop())

	dir := filepath.Dir(env.Cfg.Database.Path)
	ents, err := os.ReadDir(dir)
	require.NoError(t, err)
	var scanned int
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), "relay.db") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		require.NoError(t, err)
		scanned += len(raw)
		for _, leak := range []string{e2e.BotToken, strings.Split(e2e.BotToken, ":")[1], env.Seed.Secret, "dev-password"} {
			assert.False(t, bytes.Contains(raw, []byte(leak)), "%s contains %q in clear", e.Name(), leak)
		}
	}
	require.Positive(t, scanned)
	for _, leak := range []string{e2e.BotToken, strings.Split(e2e.BotToken, ":")[1], env.Seed.Secret, "dev-password", "wrong-wrong-wrong-secret", s.cookie.Value, s.csrf, "$2a$10$"} {
		assert.NotContains(t, logs, leak, "log contains %q", leak)
	}
}
