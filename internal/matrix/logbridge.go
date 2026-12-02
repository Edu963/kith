package matrix

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/rs/zerolog"
)

// zerologBridge forwards mautrix's zerolog output into slog, so the process
// has one structured log stream.
type zerologBridge struct{ log *slog.Logger }

func (b zerologBridge) Write(p []byte) (int, error) {
	var fields map[string]any
	if err := json.Unmarshal(p, &fields); err != nil {
		b.log.Info(string(p))
		return len(p), nil
	}
	msg, _ := fields["message"].(string)
	lvlStr, _ := fields["level"].(string)
	delete(fields, "message")
	delete(fields, "level")
	delete(fields, "time")
	lvl := slog.LevelInfo
	switch lvlStr {
	case "trace", "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error", "fatal", "panic":
		lvl = slog.LevelError
	}
	attrs := make([]slog.Attr, 0, len(fields))
	for k, v := range fields {
		attrs = append(attrs, slog.Any(k, v))
	}
	b.log.LogAttrs(context.Background(), lvl, msg, attrs...)
	return len(p), nil
}

// newZerolog returns a zerolog logger that writes through slog. mautrix is
// chatty at debug level, so its minimum level is info unless slog is at debug.
func newZerolog(log *slog.Logger) zerolog.Logger {
	lvl := zerolog.InfoLevel
	if log.Enabled(context.Background(), slog.LevelDebug) {
		lvl = zerolog.DebugLevel
	}
	return zerolog.New(zerologBridge{log: log.With("component", "mautrix")}).Level(lvl).With().Timestamp().Logger()
}
