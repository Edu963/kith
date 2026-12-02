// Package bot wires kith's components together and routes Matrix events.
package bot

import (
	"context"
	"log/slog"

	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/observability"
)

// Options carries build-time information.
type Options struct {
	Version string
}

// Run starts kith and blocks until ctx is cancelled.
func Run(ctx context.Context, cfg *config.Config, log *slog.Logger, opts Options) error {
	_ = opts
	metrics := observability.NewMetrics()
	health := observability.NewHealth()
	return observability.Serve(ctx, cfg.HTTP.Listen, observability.Handler(health, metrics), log)
}
