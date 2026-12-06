package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	fakeBotToken = "123456789:AAH-fake_telegram_bot_token_value_abcdefg"
	fakeQR       = "2@AbCdEfGhIjKlMnOpQrSt,UVWXYZabcdef==,ghijklmnop12==,qrstuv12345="
)

func TestScrub_Table(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		in     string
		want   string // exact result; empty means only check absent
		absent []string
	}{
		{name: "postgres dsn", in: "dial postgres://relay:s3cretpw@db:5432/relay", want: "dial postgres://[REDACTED]@db:5432/relay"},
		{name: "http basic url", in: "GET https://user:pass1234@example.com/x", want: "GET https://[REDACTED]@example.com/x"},
		{name: "bearer", in: "got Bearer abcdefghij.klmnop-qrs", want: "got Bearer [REDACTED]"},
		{name: "bearer lower", in: "header bearer abcdefghij12345", want: "header bearer [REDACTED]"},
		{name: "basic", in: "Basic dXNlcjpwYXNzd29yZA==", want: "Basic [REDACTED]"},
		{name: "telegram token", in: "token " + fakeBotToken + " end", want: "token [REDACTED] end"},
		{name: "telegram token in api url", in: "POST https://api.telegram.org/bot" + fakeBotToken + "/sendMessage", want: "POST https://api.telegram.org/bot[REDACTED]/sendMessage"},
		{name: "whatsapp qr", in: "qr=" + fakeQR + " tail", want: "qr=[REDACTED] tail"},
		{name: "set-cookie line", in: "resp Set-Cookie: __Host-ar_session=abc123; Path=/\nnext", want: "resp Set-Cookie: [REDACTED]\nnext"},
		{name: "cookie line", in: "Cookie: a=1; b=2", want: "Cookie: [REDACTED]"},
		{name: "authorization line", in: "Authorization: Token xyz123456", want: "Authorization: [REDACTED]"},
		{name: "keyword password", in: "host=db password=hunter22 dbname=x", want: "host=db password=[REDACTED] dbname=x"},
		{name: "plain text untouched", in: "queue depth 12 for endpoint abc", want: "queue depth 12 for endpoint abc"},
		{name: "short number colon untouched", in: "ratio 1234:5678", want: "ratio 1234:5678"},
		{name: "empty", in: "", want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, Scrub(tc.in))
		})
	}
}

func TestSensitiveKey(t *testing.T) {
	t.Parallel()
	for _, k := range []string{
		"password", "Password", "passwd", "client_secret", "bot_token", "Authorization", "cookie", "Set-Cookie",
		"api_key", "apikey", "dsn", "database_dsn", "qr", "qr_code", "x-signature", "private_key", "TOKEN",
	} {
		assert.True(t, SensitiveKey(k), k)
	}
	for _, k := range []string{
		"request_id", "endpoint_id", "delivery_id", "rule_id", "provider", "service", "source", "source_detected",
		"attempt", "outcome", "status", "duration_ms", "err", "remote_ip", "component", "msg",
	} {
		assert.False(t, SensitiveKey(k), k)
	}
}

type valuer struct{ v string }

func (v valuer) LogValue() slog.Value { return slog.StringValue(v.v) }

type plainStruct struct {
	Name string
	URL  string
}

func newRedactingJSON(buf *bytes.Buffer) *slog.Logger {
	return slog.New(NewRedactHandler(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
}

func decodeLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &m), line)
		out = append(out, m)
	}
	return out
}

func TestRedactHandler_Attributes(t *testing.T) {
	ResetSecrets()
	t.Cleanup(ResetSecrets)

	var buf bytes.Buffer
	l := newRedactingJSON(&buf)
	l.Info("msg with "+fakeBotToken,
		"password", "hunter22",
		"Authorization", "Bearer abcdefghijkl",
		"database_dsn", "postgres://u:p@h/db",
		"qr", fakeQR,
		"empty_token", "",
		"note", "dial postgres://relay:s3cretpw@db/x",
		"valuer", valuer{"Bearer abcdefghijklmnop"},
		"err", errors.New("failed with "+fakeBotToken),
		"obj", plainStruct{Name: "n", URL: "https://api.telegram.org/bot" + fakeBotToken + "/x"},
		slog.Group("grp", slog.String("token", "zzzzzzzzzz"), slog.String("ok", "fine"), slog.String("nested", "Basic dXNlcjpwYXNzd29yZA==")),
		slog.Group("secret_group", slog.String("a", "b")),
		"count", 42,
	)
	require.Len(t, decodeLines(t, &buf), 1)
	raw := buf.String()
	for _, leak := range []string{"hunter22", "abcdefghijkl", "u:p@h", fakeQR, "s3cretpw", fakeBotToken, "zzzzzzzzzz", "dXNlcjpwYXNzd29yZA"} {
		assert.NotContains(t, raw, leak)
	}
	m := decodeLines(t, bytes.NewBufferString(raw))[0]
	assert.Equal(t, "msg with [REDACTED]", m["msg"])
	assert.Equal(t, Redacted, m["password"])
	assert.Equal(t, Redacted, m["Authorization"])
	assert.Equal(t, Redacted, m["database_dsn"])
	assert.Equal(t, Redacted, m["qr"])
	assert.Equal(t, "", m["empty_token"])
	assert.Equal(t, Redacted, m["secret_group"])
	assert.Equal(t, float64(42), m["count"])
	assert.Equal(t, "Bearer [REDACTED]", m["valuer"])
	grp := m["grp"].(map[string]any)
	assert.Equal(t, Redacted, grp["token"])
	assert.Equal(t, "fine", grp["ok"])
	assert.Equal(t, "Basic [REDACTED]", grp["nested"])
}

func TestRedactHandler_WithAttrsAndGroups(t *testing.T) {
	ResetSecrets()
	t.Cleanup(ResetSecrets)

	var buf bytes.Buffer
	l := newRedactingJSON(&buf).With("component", "queue", "api_key", "abcdefgh12345").WithGroup("req").With("auth_header", "Bearer abcdefghijklmnop")
	l.Info("hello", "token", "tttttttttt")
	raw := buf.String()
	for _, leak := range []string{"abcdefgh12345", "abcdefghijklmnop", "tttttttttt"} {
		assert.NotContains(t, raw, leak)
	}
	assert.Contains(t, raw, `"component":"queue"`)
}

func TestRegisterSecret(t *testing.T) {
	ResetSecrets()
	t.Cleanup(ResetSecrets)

	var buf bytes.Buffer
	l := newRedactingJSON(&buf)
	RegisterSecret("short") // ignored
	RegisterSecret("my-registered-endpoint-secret")
	RegisterSecret("my-registered-endpoint-secret-with-suffix")
	l.Info("value my-registered-endpoint-secret-with-suffix and my-registered-endpoint-secret and short",
		"attr", "x my-registered-endpoint-secret y")
	raw := buf.String()
	assert.NotContains(t, raw, "my-registered-endpoint-secret")
	assert.Contains(t, raw, "and short")
	assert.Contains(t, raw, "x [REDACTED] y")
}

func TestRegisterSecret_Sink(t *testing.T) {
	ResetSecrets()
	t.Cleanup(ResetSecrets)

	var got []string
	RegisterSecret("registered-before-sink")
	AddSecretSink(func(s string) { got = append(got, s) })
	RegisterSecret("registered-after-sink")
	RegisterSecret("tiny")
	assert.Equal(t, []string{"registered-before-sink", "registered-after-sink"}, got)
}

func TestNewRedactHandler_NoDoubleWrap(t *testing.T) {
	t.Parallel()
	h := NewRedactHandler(slog.NewTextHandler(&bytes.Buffer{}, nil))
	assert.Same(t, h, NewRedactHandler(h))
}

func TestNew_FormatSwitch(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		format string
		check  func(t *testing.T, out string)
	}{
		{"default is text", "", func(t *testing.T, out string) {
			assert.Contains(t, out, "level=INFO")
			assert.Contains(t, out, `msg="hello world"`)
			assert.Contains(t, out, "request_id=r1")
		}},
		{"text", "text", func(t *testing.T, out string) {
			assert.Contains(t, out, "level=INFO")
			assert.False(t, strings.HasPrefix(out, "{"))
		}},
		{"json", "json", func(t *testing.T, out string) {
			var m map[string]any
			require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(out)), &m))
			assert.Equal(t, "INFO", m["level"])
			assert.Equal(t, "hello world", m["msg"])
			assert.Equal(t, "r1", m["request_id"])
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			l, closer, err := New(Options{Format: tc.format, Stdout: &buf})
			require.NoError(t, err)
			defer closer.Close()
			l.Info("hello world", "request_id", "r1")
			tc.check(t, buf.String())
		})
	}
}

func TestNew_RedactsInBothFormats(t *testing.T) {
	ResetSecrets()
	t.Cleanup(ResetSecrets)
	RegisterSecret("canary-registered-secret")
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			var buf bytes.Buffer
			l, closer, err := New(Options{Format: format, Stdout: &buf})
			require.NoError(t, err)
			defer closer.Close()
			l.Error("dial failed", "err", fmt.Errorf("x: %w", errors.New("postgres://u:pw12345@h/db canary-registered-secret")), "password", "p4ssw0rd!")
			assert.NotContains(t, buf.String(), "pw12345")
			assert.NotContains(t, buf.String(), "canary-registered-secret")
			assert.NotContains(t, buf.String(), "p4ssw0rd")
		})
	}
}

func TestNew_Levels(t *testing.T) {
	t.Parallel()
	tests := []struct {
		level string
		want  []string
	}{
		{"debug", []string{"d", "i", "w", "e"}},
		{"info", []string{"i", "w", "e"}},
		{"", []string{"i", "w", "e"}},
		{"warn", []string{"w", "e"}},
		{"error", []string{"e"}},
	}
	for _, tc := range tests {
		t.Run("level "+tc.level, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			l, _, err := New(Options{Format: "json", Level: tc.level, Stdout: &buf})
			require.NoError(t, err)
			l.Debug("d")
			l.Info("i")
			l.Warn("w")
			l.Error("e")
			var got []string
			for _, m := range decodeLines(t, &buf) {
				got = append(got, m["msg"].(string))
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestNew_Errors(t *testing.T) {
	t.Parallel()
	_, _, err := New(Options{Level: "loud"})
	require.Error(t, err)
	_, _, err = New(Options{Format: "xml"})
	require.Error(t, err)
	_, _, err = New(Options{Output: filepath.Join(t.TempDir(), "missing-dir", "x.log")})
	require.Error(t, err)
}

func TestNew_OutputSelection(t *testing.T) {
	t.Parallel()
	var out, errBuf bytes.Buffer
	l, _, err := New(Options{Output: "stderr", Stdout: &out, Stderr: &errBuf})
	require.NoError(t, err)
	l.Info("to stderr")
	assert.Empty(t, out.String())
	assert.Contains(t, errBuf.String(), "to stderr")
}

func TestNew_FileOutputAppendsAndClosesWithMode0600(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "relay.log")
	for i := range 2 {
		l, closer, err := New(Options{Format: "json", Output: path})
		require.NoError(t, err)
		l.Info("line", "n", i)
		require.NoError(t, closer.Close())
	}
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, 2, strings.Count(string(data), "\n"))
	if runtime.GOOS != "windows" {
		st, err := os.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), st.Mode().Perm())
	}
}

func TestRequestContextHelpers(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	base, _, err := New(Options{Format: "json", Stdout: &buf})
	require.NoError(t, err)

	ctx := NewContext(context.Background(), base)
	assert.Same(t, base, FromContext(ctx))
	assert.Equal(t, "", RequestID(ctx))
	assert.Same(t, slog.Default(), FromContext(context.Background()))
	assert.Equal(t, "", RequestID(nil)) //nolint:staticcheck // nil context is handled on purpose

	ctx = WithRequestID(ctx, "req-1")
	assert.Equal(t, "req-1", RequestID(ctx))
	FromContext(ctx).Info("hi")
	assert.Equal(t, "req-1", decodeLines(t, &buf)[0]["request_id"])
}

func TestNewRequestID(t *testing.T) {
	t.Parallel()
	a, b := NewRequestID(), NewRequestID()
	assert.Len(t, a, 32)
	assert.NotEqual(t, a, b)
}

func TestParseLevel(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]slog.Level{"debug": slog.LevelDebug, "INFO": slog.LevelInfo, "warn": slog.LevelWarn, "warning": slog.LevelWarn, "error": slog.LevelError, "": slog.LevelInfo} {
		got, err := ParseLevel(in)
		require.NoError(t, err)
		assert.Equal(t, want, got, in)
	}
	_, err := ParseLevel("trace")
	require.Error(t, err)
}
