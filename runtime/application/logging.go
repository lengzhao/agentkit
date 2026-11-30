package application

import (
	"io"
	"log/slog"
	"os"
	"strings"
)

// NewLogger binds application diagnostics to this invocation only.
func NewLogger(level string, stderr io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: parseLogLevel(level)}))
}

// ConfigureProcessLogging is reserved for the executable's process composition.
// Borrowed invocation streams must never be installed in the global logger.
func ConfigureProcessLogging(level string) { slog.SetDefault(NewLogger(level, os.Stderr)) }

func parseLogLevel(level string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
