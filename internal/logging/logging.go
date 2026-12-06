package logging

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
)

// Output names accepted by Options.Output besides a file path.
const (
	OutputStdout = "stdout"
	OutputStderr = "stderr"
)

// Format names accepted by Options.Format.
const (
	FormatText = "text"
	FormatJSON = "json"
)

// Options configures New and NewHandler. The zero value logs text at info level
// to stdout.
type Options struct {
	// Format is "text" (default) or "json".
	Format string
	// Level is "debug", "info" (default), "warn" or "error".
	Level string
	// Output is "stdout" (default), "stderr" or a file path (opened in append
	// mode with permissions 0600).
	Output string
	// AddSource adds the source file and line to records.
	AddSource bool
	// Stdout and Stderr override os.Stdout and os.Stderr (tests).
	Stdout, Stderr io.Writer
}

// ParseLevel converts a level name to a slog.Level.
func ParseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug, nil
	case "", "info":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return slog.LevelInfo, fmt.Errorf("unknown log level %q", s)
}

// New builds the process logger: the configured slog handler wrapped in the
// redaction layer. The returned closer releases the log file (a no-op for
// stdout and stderr); call it as the last shutdown step.
func New(o Options) (*slog.Logger, io.Closer, error) {
	h, c, err := NewHandler(o)
	if err != nil {
		return nil, nil, err
	}
	return slog.New(h), c, nil
}

// NewHandler is New without the *slog.Logger, for adapters (the WhatsApp
// logger) that need a handler of their own.
func NewHandler(o Options) (slog.Handler, io.Closer, error) {
	level, err := ParseLevel(o.Level)
	if err != nil {
		return nil, nil, err
	}
	w, closer, err := openOutput(o)
	if err != nil {
		return nil, nil, err
	}
	hopts := &slog.HandlerOptions{Level: level, AddSource: o.AddSource}
	var inner slog.Handler
	switch strings.ToLower(o.Format) {
	case "", FormatText:
		inner = slog.NewTextHandler(w, hopts)
	case FormatJSON:
		inner = slog.NewJSONHandler(w, hopts)
	default:
		_ = closer.Close()
		return nil, nil, fmt.Errorf("unknown log format %q", o.Format)
	}
	return NewRedactHandler(inner), closer, nil
}

type nopCloser struct{}

func (nopCloser) Close() error { return nil }

func openOutput(o Options) (io.Writer, io.Closer, error) {
	switch o.Output {
	case "", OutputStdout:
		if o.Stdout != nil {
			return o.Stdout, nopCloser{}, nil
		}
		return os.Stdout, nopCloser{}, nil
	case OutputStderr:
		if o.Stderr != nil {
			return o.Stderr, nopCloser{}, nil
		}
		return os.Stderr, nopCloser{}, nil
	}
	// The path comes from operator configuration, never from input.
	f, err := os.OpenFile(o.Output, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) // #nosec G304
	if err != nil {
		return nil, nil, fmt.Errorf("open log file: %w", pathError(err))
	}
	return f, f, nil
}

// pathError drops the path from *fs.PathError so the message stays short; the
// operator knows which file they configured.
func pathError(err error) error {
	type unwrapper interface{ Unwrap() error }
	if u, ok := err.(unwrapper); ok { //nolint:errorlint // PathError never wraps further layers we care about
		return u.Unwrap()
	}
	return err
}

type ctxKey int

const (
	loggerKey ctxKey = iota
	requestIDKey
)

// NewContext returns ctx carrying l as its request-scoped logger.
func NewContext(ctx context.Context, l *slog.Logger) context.Context {
	return context.WithValue(ctx, loggerKey, l)
}

// FromContext returns the logger stored by NewContext or WithRequestID, or
// slog.Default() when there is none.
func FromContext(ctx context.Context) *slog.Logger {
	if ctx != nil {
		if l, ok := ctx.Value(loggerKey).(*slog.Logger); ok && l != nil {
			return l
		}
	}
	return slog.Default()
}

// WithRequestID stores id in the context and replaces the context logger with
// one that carries a request_id attribute (derived from the logger already in
// ctx, or slog.Default()).
func WithRequestID(ctx context.Context, id string) context.Context {
	ctx = context.WithValue(ctx, requestIDKey, id)
	return NewContext(ctx, FromContext(ctx).With("request_id", id))
}

// RequestID returns the request id stored by WithRequestID, or "".
func RequestID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(requestIDKey).(string)
	return id
}

// NewRequestID returns a random 16-byte request id as 32 lower-case hex
// characters.
func NewRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand does not fail on supported platforms; a constant keeps the
		// request flowing if it ever does.
		return "00000000000000000000000000000000"
	}
	return hex.EncodeToString(b[:])
}
