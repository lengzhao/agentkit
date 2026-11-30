package application

import (
	"io"
	"log/slog"
	"strings"
)

// ConfigureLogging preserves the process-wide startup logging policy on borrowed stderr.
func ConfigureLogging(level string, stderr io.Writer) {
	lvl := parseLogLevel(level)
	handler := slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: lvl})
	slog.SetDefault(slog.New(handler))
}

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
