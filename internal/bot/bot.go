// Package bot wires kith's components together and routes Matrix events.
package bot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
	"maunium.net/go/mautrix/id"

	"github.com/Edu963/kith/internal/agent"
	"github.com/Edu963/kith/internal/ambient"
	"github.com/Edu963/kith/internal/approval"
	"github.com/Edu963/kith/internal/budget"
	"github.com/Edu963/kith/internal/commands"
	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/dbopen"
	"github.com/Edu963/kith/internal/llm"
	"github.com/Edu963/kith/internal/matrix"
	"github.com/Edu963/kith/internal/memory"
	"github.com/Edu963/kith/internal/observability"
	"github.com/Edu963/kith/internal/pii"
	"github.com/Edu963/kith/internal/scheduler"
	"github.com/Edu963/kith/internal/store"
	"github.com/Edu963/kith/internal/store/sqlstore"
	"github.com/Edu963/kith/internal/tools"
)

// Options carries build-time information and test hooks.
type Options struct {
	Version string
	// OnReady is called once the bot is logged in and about to sync.
	OnReady func(b *Bot)
}

// Bot is a running kith instance.
type Bot struct {
	cfg       *config.Config
	log       *slog.Logger
	metrics   *observability.Metrics
	health    *observability.Health
	chat      *matrix.Client
	store     store.Store
	llm       llm.Client
	pricer    *llm.Pricer
	runner    *agent.Runner
	commands  *commands.Router
	tools     *tools.Manager
	approvals *approval.Registry
	ambient   *ambient.Service
	scheduler *scheduler.Scheduler
	closers   []func() error

	// inflight tracks handler goroutines so shutdown can wait for their
	// final writes (reply, usage, audit) before the databases close.
	inflightMu sync.Mutex
	inflight   sync.WaitGroup
	draining   bool
}

// drainTimeout bounds how long shutdown waits for in-flight handlers.
const drainTimeout = 15 * time.Second

// Run starts kith and blocks until ctx is cancelled.
func Run(ctx context.Context, cfg *config.Config, log *slog.Logger, opts Options) error {
	b, err := New(ctx, cfg, log, opts)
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
func New(ctx context.Context, cfg *config.Config, log *slog.Logger, opts Options) (*Bot, error) {
	version := opts.Version
	if version == "" {
		version = "dev"
	}
	b := &Bot{cfg: cfg, log: log, metrics: observability.NewMetrics(), health: observability.NewHealth()}
	ok := false
	defer func() {
		if !ok {
			b.Close()
		}
	}()

	st, err := b.openStore(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	b.store = st
	b.closers = append(b.closers, st.Close)
	b.health.Register("database", st.Ping)

	operator := ""
	if p := cfg.Agent.SystemPromptFile; p != "" {
		raw, err := os.ReadFile(p) //nolint:gosec // operator-provided path
		if err != nil {
			return nil, fmt.Errorf("read agent.system_prompt_file: %w", err)
		}
		operator = string(raw)
	}
	b.pricer = llm.PricerFor(cfg)
	b.llm = newModelClient(cfg, b.pricer, log)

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
	filter := pii.New(cfg.PII, cfg.Secrets.PIIToken)
	if filter.Enabled() {
		log.Info("privacy filter enabled; model calls fail closed if it is unreachable", "url", cfg.PII.HTTP.URL)
	}
	oneShot := &pii.Client{Inner: b.llm, Filter: filter, OnError: func() { b.metrics.PIIFilterErrors.Inc() }}
	mem := &memory.Updater{
		LLM: oneShot, Store: st, Model: cfg.LLM().CheapModel, Effort: cfg.LLM().CheapEffort,
		MaxItems: cfg.Agent.MemoryMaxItems, Log: log.With("component", "memory"),
	}
	b.tools = tools.New(cfg.Tools, version, log.With("component", "tools"))
	b.closers = append(b.closers, b.tools.Close)
	if len(cfg.Tools.Servers) > 0 {
		b.health.Register("tool_servers", func(context.Context) error { return b.tools.Ready() })
	}
	guard := &budget.Guard{Cfg: cfg, Store: st}
	b.approvals = approval.New(chat, func(u id.UserID) bool { return cfg.IsAdmin(string(u)) }, log.With("component", "approval"))
	b.runner = agent.New(agent.Deps{
		Cfg: cfg, Chat: chat, LLM: b.llm, Store: st, Pricer: b.pricer, Metrics: b.metrics,
		Log: log.With("component", "agent"), OperatorInstructions: operator, Memory: mem,
		Tools: b.tools, Approvals: b.approvals, Budget: guard, PII: filter,
	})
	b.ambient = &ambient.Service{
		Cfg: cfg, Store: st, Chat: chat, LLM: oneShot, Runner: b.runner, Budget: guard,
		Metrics: b.metrics, Log: log.With("component", "ambient"),
	}
	cmdDeps := commands.Deps{Cfg: cfg, Chat: chat, Store: st, Log: log.With("component", "commands"), Tools: b.tools}
	if cfg.Scheduler.Enabled {
		loc, err := time.LoadLocation(cfg.Scheduler.Timezone)
		if err != nil {
			return nil, fmt.Errorf("scheduler.timezone: %w", err)
		}
		b.scheduler = scheduler.New(st, loc, b.runSchedule, nil, log.With("component", "scheduler"))
		if err := b.scheduler.Load(ctx); err != nil {
			return nil, fmt.Errorf("load schedules: %w", err)
		}
		cmdDeps.Scheduler = b.scheduler
	}
	b.commands = commands.New(cmdDeps)
	b.health.Register("matrix_sync", chat.Ready)
	chat.SetHandler(b)
	ok = true
	return b, nil
}

func (b *Bot) openStore(ctx context.Context) (store.Store, error) {
	if b.cfg.Storage.Driver == "postgres" {
		return sqlstore.OpenPostgres(ctx, b.cfg.Secrets.PostgresDSN.Reveal())
	}
	return sqlstore.OpenSQLite(ctx, b.cfg.Storage.SQLitePath)
}

// Store returns the store.
func (b *Bot) Store() store.Store { return b.store }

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
	b.tools.Start(gctx)
	if b.scheduler != nil {
		g.Go(func() error { return b.scheduler.Run(gctx) })
	}
	g.Go(func() error { return b.chat.Run(gctx) })
	err := g.Wait()
	b.drain(drainTimeout)
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// track registers a handler goroutine. It returns false once shutdown has
// started; the caller then skips the work.
func (b *Bot) track() bool {
	b.inflightMu.Lock()
	defer b.inflightMu.Unlock()
	if b.draining {
		return false
	}
	b.inflight.Add(1)
	return true
}

// untrack ends a tracked goroutine, turning a panic into a log line instead
// of a crash of the whole process. Call it deferred.
func (b *Bot) untrack(name string) {
	defer b.inflight.Done()
	if r := recover(); r != nil {
		b.log.Error("handler panicked", "handler", name, "panic", r, "stack", string(debug.Stack()))
	}
}

// spawn runs fn in a tracked goroutine.
func (b *Bot) spawn(name string, fn func()) {
	if !b.track() {
		return
	}
	go func() {
		defer b.untrack(name)
		fn()
	}()
}

// drain stops new handlers and waits up to timeout for running ones.
func (b *Bot) drain(timeout time.Duration) {
	b.inflightMu.Lock()
	b.draining = true
	b.inflightMu.Unlock()
	done := make(chan struct{})
	go func() {
		b.inflight.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		b.log.Warn("shutdown: in-flight handlers still running; closing anyway", "waited", timeout.String())
	}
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
	if req, ok := b.commands.Parse(m); ok {
		b.spawn("command", func() { b.commands.Exec(ctx, req) })
		return
	}
	trigger := ""
	switch {
	case m.MentionsBot || m.RepliesToBot:
		trigger = agent.TriggerMention
	case b.chat.IsDirect(ctx, m.RoomID):
		trigger = agent.TriggerDM
	default:
		if b.ambient.Eligible(m) {
			b.spawn("ambient", func() { b.ambient.Consider(ctx, m) })
		}
		return
	}
	task := agent.Task{
		RoomID: m.RoomID, ThreadRoot: threadRootFor(m), ReplyTo: m.EventID,
		Requester: m.Sender, RequesterName: m.SenderName, Text: m.Body, Trigger: trigger,
	}
	b.spawn("task", func() { b.runner.Run(ctx, task) })
}

// runSchedule posts a header for a scheduled task and answers in its thread.
func (b *Bot) runSchedule(ctx context.Context, sch store.Schedule) {
	if !b.track() {
		return
	}
	defer b.untrack("schedule")
	room := id.RoomID(sch.RoomID)
	header := fmt.Sprintf("⏰ **Scheduled task #%d:** %s", sch.ID, sch.Task)
	evt, err := b.chat.Send(ctx, room, matrix.Outgoing{Markdown: header, Notice: true})
	if err != nil {
		b.log.Warn("scheduled task: post header failed", "schedule_id", sch.ID, "room_id", room, "err", err)
		b.metrics.ScheduledRuns.WithLabelValues("error").Inc()
		return
	}
	out := b.runner.Run(ctx, agent.Task{
		RoomID: room, ThreadRoot: evt, ReplyTo: evt, Requester: id.UserID(sch.CreatedBy),
		Text: sch.Task, Trigger: agent.TriggerSchedule,
	})
	b.metrics.ScheduledRuns.WithLabelValues(out.Outcome).Inc()
}

// threadRootFor returns the thread to answer in: the existing thread, or a
// new thread rooted at the triggering message.
func threadRootFor(m *matrix.Message) id.EventID {
	if m.ThreadRoot != "" {
		return m.ThreadRoot
	}
	return m.EventID
}

// HandleReaction implements matrix.Handler.
func (b *Bot) HandleReaction(ctx context.Context, re *matrix.Reaction) {
	b.metrics.EventsReceived.WithLabelValues("reaction").Inc()
	// Off the sync loop: it may look up power levels and post a notice.
	b.spawn("reaction", func() { b.approvals.HandleReaction(ctx, re) })
}

// RunScheduleNow runs a stored schedule immediately (operations and tests;
// cron timing itself is covered by the scheduler's fake-clock tests).
func (b *Bot) RunScheduleNow(ctx context.Context, roomID id.RoomID, scheduleID int64) error {
	list, err := b.store.ListSchedules(ctx, string(roomID))
	if err != nil {
		return err
	}
	for _, s := range list {
		if s.ID == scheduleID {
			b.runSchedule(ctx, s)
			return nil
		}
	}
	return store.ErrNotFound
}
