package matrix

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/rs/zerolog"
)

// zerologBridge forwards mautrix's zerolog output into slog, so the process
// has one structured log stream.
//
// runCtx is the context that ends when kith shuts down. Cancelling it aborts
// the open /sync long-poll, and mautrix logs that as "Request canceled" at
// warn level. Once runCtx is done, that line is logged at debug instead, so a
// clean shutdown leaves no warning. While kith is running, a cancelled
// request is still logged as a warning.
type zerologBridge struct {
	log    *slog.Logger
	runCtx context.Context
}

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
	if lvl == slog.LevelWarn && msg == requestCanceledMsg && b.runCtx != nil && b.runCtx.Err() != nil {
		lvl = slog.LevelDebug
	}
	attrs := make([]slog.Attr, 0, len(fields))
	for k, v := range fields {
		attrs = append(attrs, slog.Any(k, v))
	}
	b.log.LogAttrs(context.Background(), lvl, msg, attrs...)
	return len(p), nil
}

// requestCanceledMsg is the message mautrix logs at warn level when a
// request's context is canceled: see (*Client).LogRequestDone in mautrix's
// client.go (v0.34.0). If a mautrix upgrade rewords it, the downgrade above
// stops matching and the shutdown warning comes back.
const requestCanceledMsg = "Request canceled"

// newZerolog returns a zerolog logger that writes through slog. mautrix is
// chatty at debug level, so its minimum level is info unless slog is at debug.
// runCtx should be the context that is canceled when kith shuts down; with
// one that is never canceled, such as context.Background(), every warning is
// kept.
func newZerolog(runCtx context.Context, log *slog.Logger) zerolog.Logger {
	lvl := zerolog.InfoLevel
	if log.Enabled(context.Background(), slog.LevelDebug) {
		lvl = zerolog.DebugLevel
	}
	bridge := zerologBridge{log: log.With("component", "mautrix"), runCtx: runCtx}
	return zerolog.New(bridge).Level(lvl).With().Timestamp().Logger()
}
