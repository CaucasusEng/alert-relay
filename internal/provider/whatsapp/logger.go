package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	waLog "go.mau.fi/whatsmeow/util/log"

	"github.com/NoobforAl/alert-relay/internal/secrets"
)

// maxLogMessage bounds one whatsmeow log line.
const maxLogMessage = 400

// logAdapter implements waLog.Logger over slog. Every line is passed through
// secrets.SanitizeError (QR payloads, bot-token shapes, bearer credentials,
// registered secrets) before it is emitted, only lines at or above min are
// emitted, and the line is a single attribute (never a record message), so the
// redacting handler sees it as a value as well.
type logAdapter struct {
	log    *slog.Logger
	module string
	min    slog.Level
}

// newLogAdapter returns a waLog.Logger writing to l at min or above. A nil l
// discards everything.
func newLogAdapter(l *slog.Logger, min slog.Level) waLog.Logger {
	if l == nil {
		return waLog.Noop
	}
	return &logAdapter{log: l.With("component", "whatsmeow"), min: min}
}

func (a *logAdapter) emit(level slog.Level, msg string, args []any) {
	if level < a.min || !a.log.Enabled(context.Background(), level) {
		return
	}
	line := msg
	if len(args) > 0 {
		line = fmt.Sprintf(msg, args...)
	}
	line = scrubLine(line)
	if a.module != "" {
		a.log.Log(context.Background(), level, "whatsmeow log", "module", a.module, "line", line)
		return
	}
	a.log.Log(context.Background(), level, "whatsmeow log", "line", line)
}

// scrubLine removes secret-shaped material and bounds the length.
func scrubLine(s string) string {
	s = secrets.SanitizeError(errors.New(s)).Error()
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxLogMessage {
		s = s[:maxLogMessage] + "..."
	}
	return s
}

func (a *logAdapter) Warnf(msg string, args ...any)  { a.emit(slog.LevelWarn, msg, args) }
func (a *logAdapter) Errorf(msg string, args ...any) { a.emit(slog.LevelError, msg, args) }
func (a *logAdapter) Infof(msg string, args ...any)  { a.emit(slog.LevelInfo, msg, args) }
func (a *logAdapter) Debugf(msg string, args ...any) { a.emit(slog.LevelDebug, msg, args) }

// Sub returns a logger for a whatsmeow sub-module.
func (a *logAdapter) Sub(module string) waLog.Logger {
	name := module
	if a.module != "" {
		name = a.module + "/" + module
	}
	return &logAdapter{log: a.log, module: name, min: a.min}
}
