package secrets

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testKey(t *testing.T, fill byte) []byte {
	t.Helper()
	return bytes.Repeat([]byte{fill}, KeySize)
}

func newTestBox(t *testing.T) Box {
	t.Helper()
	b, err := NewBox("k1", map[string][]byte{"k1": testKey(t, 1), "old": testKey(t, 2)})
	require.NoError(t, err)
	return b
}

func TestBox_RoundTrip(t *testing.T) {
	t.Parallel()
	box := newTestBox(t)
	aad := SecretAAD("endpoint_secrets", "secret_blob", "row-1")

	keyID, blob, err := box.Seal([]byte("fake-secret-value"), aad)
	require.NoError(t, err)
	assert.Equal(t, "k1", keyID)
	assert.Equal(t, "k1", box.ActiveKeyID())
	assert.Len(t, blob, nonceSize+len("fake-secret-value")+tagSize)

	plain, err := box.Open(keyID, blob, aad)
	require.NoError(t, err)
	assert.Equal(t, "fake-secret-value", string(plain))

	// Empty plaintext is legal.
	keyID, blob, err = box.Seal(nil, aad)
	require.NoError(t, err)
	plain, err = box.Open(keyID, blob, aad)
	require.NoError(t, err)
	assert.Empty(t, plain)
}

func TestBox_NonceIsFresh(t *testing.T) {
	t.Parallel()
	box := newTestBox(t)
	_, a, err := box.Seal([]byte("same"), "aad")
	require.NoError(t, err)
	_, b, err := box.Seal([]byte("same"), "aad")
	require.NoError(t, err)
	assert.NotEqual(t, a, b)
	assert.NotEqual(t, a[:nonceSize], b[:nonceSize])
}

func TestBox_OpenFailures(t *testing.T) {
	t.Parallel()
	box := newTestBox(t)
	aad := SecretAAD("connections", "secret_blob", "c1")
	keyID, blob, err := box.Seal([]byte("fake-secret-value"), aad)
	require.NoError(t, err)

	tamper := func(i int) []byte {
		c := bytes.Clone(blob)
		c[i] ^= 0x01
		return c
	}

	tests := []struct {
		name    string
		keyID   string
		blob    []byte
		aad     string
		wantErr error
	}{
		{"wrong aad row", keyID, blob, SecretAAD("connections", "secret_blob", "c2"), ErrOpen},
		{"wrong aad column", keyID, blob, SecretAAD("connections", "other", "c1"), ErrOpen},
		{"wrong aad table", keyID, blob, SecretAAD("other", "secret_blob", "c1"), ErrOpen},
		{"wrong key (other configured)", "old", blob, aad, ErrOpen},
		{"unknown key id", "nope", blob, aad, ErrUnknownKey},
		{"tampered nonce", keyID, tamper(0), aad, ErrOpen},
		{"tampered ciphertext", keyID, tamper(nonceSize + 1), aad, ErrOpen},
		{"tampered tag", keyID, tamper(len(blob) - 1), aad, ErrOpen},
		{"truncated", keyID, blob[:len(blob)-1], aad, ErrOpen},
		{"too short", keyID, blob[:nonceSize], aad, ErrOpen},
		{"nil blob", keyID, nil, aad, ErrOpen},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plain, err := box.Open(tc.keyID, tc.blob, tc.aad)
			require.ErrorIs(t, err, tc.wantErr)
			assert.Nil(t, plain)
			assert.NotContains(t, err.Error(), "fake-secret-value")
		})
	}
}

func TestBox_RetiredKeyStillOpens(t *testing.T) {
	t.Parallel()
	oldOnly, err := NewBox("old", map[string][]byte{"old": testKey(t, 2)})
	require.NoError(t, err)
	keyID, blob, err := oldOnly.Seal([]byte("fake-secret-value"), "aad")
	require.NoError(t, err)
	assert.Equal(t, "old", keyID)

	box := newTestBox(t)
	assert.True(t, box.HasKey("old"))
	assert.True(t, box.HasKey("k1"))
	assert.False(t, box.HasKey("zzz"))
	plain, err := box.Open("old", blob, "aad")
	require.NoError(t, err)
	assert.Equal(t, "fake-secret-value", string(plain))
}

func TestNewBox_Validation(t *testing.T) {
	t.Parallel()
	good := testKey(t, 1)
	tests := []struct {
		name   string
		active string
		keys   map[string][]byte
	}{
		{"no keys", "k1", nil},
		{"short key", "k1", map[string][]byte{"k1": good[:31]}},
		{"long key", "k1", map[string][]byte{"k1": append(bytes.Clone(good), 0)}},
		{"bad id upper", "K1", map[string][]byte{"K1": good}},
		{"bad id too long", "abcdefghijklmnopq", map[string][]byte{"abcdefghijklmnopq": good}},
		{"bad id dash", "k-1", map[string][]byte{"k-1": good}},
		{"active missing", "k2", map[string][]byte{"k1": good}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := NewBox(tc.active, tc.keys)
			require.ErrorIs(t, err, ErrInvalidKey)
		})
	}
}

func TestParseKey(t *testing.T) {
	t.Parallel()
	raw := make([]byte, KeySize)
	_, err := rand.Read(raw)
	require.NoError(t, err)
	gen, err := GenerateKey()
	require.NoError(t, err)
	_, err = ParseKey(gen)
	require.NoError(t, err)

	tests := []struct {
		name  string
		input string
		ok    bool
	}{
		{"std padded", "YWxlcnQtcmVsYXktZGV2LW9ubHkta2V5LTAwMDAwMCE=", true},
		{"std raw", "YWxlcnQtcmVsYXktZGV2LW9ubHkta2V5LTAwMDAwMCE", true},
		{"url with dash", strings.NewReplacer("+", "-", "/", "_").Replace(gen), true},
		{"empty", "", false},
		{"not base64", "!!!not base64!!!", false},
		{"31 bytes", "YWxlcnQtcmVsYXktZGV2LW9ubHkta2V5LTAwMDAw", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, err := ParseKey(tc.input)
			if tc.ok {
				require.NoError(t, err)
				assert.Len(t, b, KeySize)
				return
			}
			require.ErrorIs(t, err, ErrInvalidKey)
			if tc.input != "" {
				assert.NotContains(t, err.Error(), tc.input)
			}
		})
	}
}

func TestNewBoxFromBase64(t *testing.T) {
	t.Parallel()
	k, err := GenerateKey()
	require.NoError(t, err)
	box, err := NewBoxFromBase64("a", map[string]string{"a": k})
	require.NoError(t, err)
	assert.Equal(t, "a", box.ActiveKeyID())
	_, err = NewBoxFromBase64("a", map[string]string{"a": "short"})
	require.ErrorIs(t, err, ErrInvalidKey)
}

func TestSecretAAD(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "t|c|r", SecretAAD("t", "c", "r"))
}

func TestSecret_NeverPrints(t *testing.T) {
	t.Parallel()
	s := Secret("fake-plain-secret")
	assert.Equal(t, "[REDACTED]", s.String())
	assert.Equal(t, "[REDACTED]", fmt.Sprintf("%v %+v %s %#v", s, s, s, s)[:10])
	j, err := json.Marshal(struct{ S Secret }{s})
	require.NoError(t, err)
	assert.NotContains(t, string(j), "fake-plain-secret")
	var buf bytes.Buffer
	slog.New(slog.NewTextHandler(&buf, nil)).Info("x", "s", s)
	assert.NotContains(t, buf.String(), "fake-plain-secret")
	assert.Equal(t, "fake-plain-secret", s.Reveal())
}

func TestSanitizeError(t *testing.T) {
	// Not parallel: touches the global registry.
	ResetRegistered()
	t.Cleanup(ResetRegistered)

	const token = "123456789:AAH-fake_telegram_bot_token_value_abcdefg"
	urlErr := &url.Error{Op: "Post", URL: "https://api.telegram.org/bot" + token + "/sendMessage", Err: io.ErrUnexpectedEOF}
	RegisterSecret("registered-secret-value")
	RegisterSecret("short") // ignored: too short

	tests := []struct {
		name     string
		err      error
		contains []string
		absent   []string
	}{
		{
			name:     "url error keeps op and cause, drops url and token",
			err:      urlErr,
			contains: []string{"Post", "unexpected EOF"},
			absent:   []string{token, "api.telegram.org/bot", "sendMessage"},
		},
		{
			name:   "wrapped url error",
			err:    fmt.Errorf("telegram send: %w", urlErr),
			absent: []string{token, "sendMessage"},
			contains: []string{
				"telegram send",
			},
		},
		{
			name:   "bot token in a plain message",
			err:    errors.New("bad url /bot" + token + "/getMe"),
			absent: []string{token},
		},
		{
			name:     "bearer header",
			err:      errors.New("request failed: Authorization: Bearer abcdefghijklmnop.qrstuvwxyz"),
			absent:   []string{"abcdefghijklmnop"},
			contains: []string{"Bearer [REDACTED]"},
		},
		{
			name:   "basic header",
			err:    errors.New("sent basic dXNlcjpwYXNzd29yZA== to host"),
			absent: []string{"dXNlcjpwYXNzd29yZA"},
		},
		{
			name:     "dsn with userinfo",
			err:      errors.New("dial postgres://relay:s3cretpw@db:5432/relay failed"),
			absent:   []string{"s3cretpw", "relay:s3"},
			contains: []string{"postgres://[REDACTED]@db"},
		},
		{
			name:   "keyword dsn password",
			err:    errors.New("host=db password=hunter22 dbname=x"),
			absent: []string{"hunter22"},
		},
		{
			name:   "registered secret",
			err:    errors.New("echoed registered-secret-value back"),
			absent: []string{"registered-secret-value"},
		},
		{
			name:     "short value is not registered",
			err:      errors.New("a short thing"),
			contains: []string{"a short thing"},
		},
		{
			name:     "whatsapp qr payload",
			err:      errors.New("code 2@AbCdEfGhIjKlMnOpQrSt,UVWXYZabcdef==,ghijklmnop12==,qrstuv12345= end"),
			absent:   []string{"AbCdEfGhIjKlMnOp", "ghijklmnop12"},
			contains: []string{"end"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeError(tc.err)
			require.Error(t, got)
			for _, a := range tc.absent {
				assert.NotContains(t, got.Error(), a)
			}
			for _, c := range tc.contains {
				assert.Contains(t, got.Error(), c)
			}
		})
	}
}

func TestSanitizeError_IsAsAndNil(t *testing.T) {
	assert.NoError(t, SanitizeError(nil))

	urlErr := &url.Error{Op: "Get", URL: "https://x.example/secret-path-token", Err: io.EOF}
	got := SanitizeError(fmt.Errorf("outer: %w", urlErr))
	require.ErrorIs(t, got, io.EOF)
	var ue *url.Error
	require.ErrorAs(t, got, &ue)
	assert.NotContains(t, got.Error(), "secret-path-token")

	// Idempotent: sanitizing twice does not stack wrappers.
	again := SanitizeError(got)
	assert.Equal(t, got.Error(), again.Error())

	joined := SanitizeError(errors.Join(urlErr, errors.New("second")))
	assert.NotContains(t, joined.Error(), "secret-path-token")
	assert.Contains(t, joined.Error(), "second")
}

func TestRegisterSecret_EvictionAndOverlap(t *testing.T) {
	ResetRegistered()
	t.Cleanup(ResetRegistered)
	RegisterSecret("abcdefgh")
	RegisterSecret("abcdefghijkl")
	got := SanitizeError(errors.New("v=abcdefghijkl end")).Error()
	assert.Equal(t, "v=[REDACTED] end", got)
	for i := range maxRegistered + 10 {
		RegisterSecret(fmt.Sprintf("evict-me-%06d", i))
	}
	registry.mu.RLock()
	n := len(registry.values)
	registry.mu.RUnlock()
	assert.Equal(t, maxRegistered, n)
}
