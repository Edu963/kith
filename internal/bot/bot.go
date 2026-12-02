// Package bot wires kith's components together and routes Matrix events.
package bot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"golang.org/x/sync/errgroup"
	"maunium.net/go/mautrix/id"

	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/dbopen"
	"github.com/Edu963/kith/internal/matrix"
	"github.com/Edu963/kith/internal/observability"
)

// Options carries build-time information and test hooks.
type Options struct {
	Version string
	// OnReady is called once the bot is logged in and about to sync.
	OnReady func(b *Bot)
}

// Bot is a running kith instance.
type Bot struct {
	cfg     *config.Config
	log     *slog.Logger
	metrics *observability.Metrics
	health  *observability.Health
	chat    *matrix.Client
	closers []func() error
}

// Run starts kith and blocks until ctx is cancelled.
func Run(ctx context.Context, cfg *config.Config, log *slog.Logger, opts Options) error {
	b, err := New(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer b.Close()
	if opts.OnReady != nil {
		opts.OnReady(b)
	}
	return b.Run(ctx)
}

// New builds every component and logs in to Matrix.
func New(ctx context.Context, cfg *config.Config, log *slog.Logger) (*Bot, error) {
	b := &Bot{cfg: cfg, log: log, metrics: observability.NewMetrics(), health: observability.NewHealth()}
	ok := false
	defer func() {
		if !ok {
			b.Close()
		}
	}()

	mdb, dialect, err := b.openMatrixDB(ctx)
	if err != nil {
		return nil, err
	}
	b.closers = append(b.closers, mdb.Close)

	chat, err := matrix.New(ctx, matrix.Options{
		Homeserver:      cfg.Matrix.Homeserver,
		UserID:          cfg.Matrix.UserID,
		DeviceName:      cfg.Matrix.DeviceName,
		DisplayName:     cfg.Matrix.DisplayName,
		Password:        cfg.Secrets.MatrixPassword,
		AccessToken:     cfg.Secrets.MatrixAccessToken,
		PickleKey:       cfg.Secrets.PickleKey,
		RecoveryKey:     cfg.Secrets.RecoveryKey,
		E2EE:            cfg.Matrix.E2EE.Enabled,
		Bootstrap:       cfg.Matrix.E2EE.BootstrapCrossSigning,
		RecoveryKeyFile: cfg.Matrix.E2EE.RecoveryKeyFile,
		ShareKeysTrust:  cfg.Matrix.E2EE.ShareKeysMinTrust,
		InvitePolicy:    cfg.Matrix.InvitePolicy,
		AllowedInviters: cfg.Matrix.AllowedInviters,
		DB:              mdb,
		DBDialect:       dialect,
		Log:             log.With("component", "matrix"),
		OnSyncError:     func(error) { b.metrics.SyncFailures.Inc() },
		OnDecryptError:  func() { b.metrics.DecryptFailures.Inc() },
	})
	if err != nil {
		return nil, fmt.Errorf("matrix: %w", err)
	}
	b.chat = chat
	b.closers = append(b.closers, chat.Close)
	b.health.Register("matrix_sync", chat.Ready)
	chat.SetHandler(b)
	ok = true
	return b, nil
}

func (b *Bot) openMatrixDB(ctx context.Context) (*sql.DB, string, error) {
	if b.cfg.Storage.Driver == "postgres" {
		db, err := dbopen.Postgres(ctx, b.cfg.Secrets.PostgresDSN.Reveal())
		return db, "postgres", err
	}
	db, err := dbopen.SQLite(ctx, filepath.Join(b.cfg.DataDir, "matrix.db"))
	return db, "sqlite", err
}

// Chat returns the Matrix client.
func (b *Bot) Chat() *matrix.Client { return b.chat }

// Metrics returns the metrics registry.
func (b *Bot) Metrics() *observability.Metrics { return b.metrics }

// Run syncs and serves HTTP until ctx is cancelled.
func (b *Bot) Run(ctx context.Context) error {
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		return observability.Serve(gctx, b.cfg.HTTP.Listen, observability.Handler(b.health, b.metrics), b.log)
	})
	g.Go(func() error { return b.chat.Run(gctx) })
	err := g.Wait()
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// Close releases resources in reverse order.
func (b *Bot) Close() {
	for i := len(b.closers) - 1; i >= 0; i-- {
		if err := b.closers[i](); err != nil {
			b.log.Debug("close", "err", err)
		}
	}
	b.closers = nil
}

// HandleMessage implements matrix.Handler.
func (b *Bot) HandleMessage(ctx context.Context, m *matrix.Message) {
	b.metrics.EventsReceived.WithLabelValues("message").Inc()
	if m.IsNotice {
		return // never react to other bots' notices
	}
	if !b.isTrigger(ctx, m) {
		return
	}
	go b.echo(context.WithoutCancel(ctx), m)
}

func (b *Bot) isTrigger(ctx context.Context, m *matrix.Message) bool {
	return m.MentionsBot || m.RepliesToBot || b.chat.IsDirect(ctx, m.RoomID)
}

// threadRootFor returns the thread to answer in: the existing thread, or a
// new thread rooted at the triggering message.
func threadRootFor(m *matrix.Message) id.EventID {
	if m.ThreadRoot != "" {
		return m.ThreadRoot
	}
	return m.EventID
}

func (b *Bot) echo(ctx context.Context, m *matrix.Message) {
	text := strings.TrimSpace(m.Body)
	_, err := b.chat.Send(ctx, m.RoomID, matrix.Outgoing{
		Markdown: "echo: " + text, ThreadRoot: threadRootFor(m), ReplyTo: m.EventID,
	})
	if err != nil {
		b.log.Warn("send failed", "room_id", m.RoomID, "err", err)
	}
}

// HandleReaction implements matrix.Handler.
func (b *Bot) HandleReaction(_ context.Context, _ *matrix.Reaction) {
	b.metrics.EventsReceived.WithLabelValues("reaction").Inc()
}
