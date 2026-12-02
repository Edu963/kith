// Package store defines kith's persistence interface and its data types.
// The sqlstore subpackage implements it for SQLite and Postgres.
package store

import (
	"context"
	"errors"
	"time"
)

// ErrNotFound is returned when a row does not exist (in that room).
var ErrNotFound = errors.New("not found")

// RoomConfig is per-room configuration, managed with !agent commands.
// Nil pointer fields mean "use the global default".
type RoomConfig struct {
	RoomID             string
	Model              string
	AmbientEnabled     bool
	AllowedTools       []string // "server" (all its tools) or "server/tool"
	DailyUSD           *float64
	DailyTokens        *int64
	ApprovalPowerLevel *int
	SystemAddendum     string
	UpdatedAt          time.Time
	UpdatedBy          string
}

// Memory kinds.
const (
	KindFact     = "fact"
	KindDecision = "decision"
	KindSummary  = "summary"
	KindNote     = "note"
)

// MemoryItem is one durable piece of room memory.
type MemoryItem struct {
	ID        int64
	RoomID    string
	Kind      string
	Content   string
	CreatedBy string // user ID, or "kith" for model-written items
	CreatedAt time.Time
	UpdatedAt time.Time
}

// RoomLink lets FromRoom read ToRoom's memory.
type RoomLink struct {
	FromRoom  string
	ToRoom    string
	CreatedBy string
	CreatedAt time.Time
}

// Usage purposes.
const (
	PurposeTask     = "task"
	PurposeMemory   = "memory"
	PurposeAmbient  = "ambient"
	PurposeSchedule = "schedule"
)

// UsageRecord is one model call.
type UsageRecord struct {
	RoomID       string
	TaskID       string
	Model        string
	Purpose      string
	InputTokens  int64
	OutputTokens int64
	CacheRead    int64
	CacheWrite   int64
	CostMicros   int64 // micro-USD
	At           time.Time
}

// TotalTokens sums every token kind.
func (u UsageRecord) TotalTokens() int64 {
	return u.InputTokens + u.OutputTokens + u.CacheRead + u.CacheWrite
}

// UsageSummary aggregates usage.
type UsageSummary struct {
	Calls      int64
	Tokens     int64
	CostMicros int64
}

// UsageRow is one line of a usage breakdown.
type UsageRow struct {
	Day     string // YYYY-MM-DD (UTC)
	Model   string
	Purpose string
	UsageSummary
}

// AuditEvent is one entry in the append-only audit log.
type AuditEvent struct {
	ID         int64
	At         time.Time
	RoomID     string
	Actor      string // user ID, "kith", or "scheduler"
	Action     string // e.g. model.call, tool.call, approval.granted, config.set
	Target     string
	Details    map[string]any
	Tokens     int64
	CostMicros int64
}

// Schedule is a recurring task.
type Schedule struct {
	ID        int64
	RoomID    string
	Cron      string
	Task      string
	CreatedBy string
	CreatedAt time.Time
	LastRunAt time.Time // zero if never run
}

// Store is kith's persistence interface.
type Store interface {
	Ping(ctx context.Context) error
	Close() error

	GetRoomConfig(ctx context.Context, roomID string) (RoomConfig, error)
	PutRoomConfig(ctx context.Context, cfg RoomConfig) error
	ListAmbientRooms(ctx context.Context) ([]string, error)

	AddMemory(ctx context.Context, item MemoryItem) (int64, error)
	ListMemory(ctx context.Context, roomID string) ([]MemoryItem, error)
	UpdateMemory(ctx context.Context, roomID string, id int64, content string) error
	DeleteMemory(ctx context.Context, roomID string, id int64) error
	WipeMemory(ctx context.Context, roomID string) (int64, error)
	// SetSummary replaces the room's rolling summary.
	SetSummary(ctx context.Context, roomID, content string) error

	AddLink(ctx context.Context, link RoomLink) error
	RemoveLink(ctx context.Context, fromRoom, toRoom string) error
	ListLinks(ctx context.Context, fromRoom string) ([]RoomLink, error)

	RecordUsage(ctx context.Context, rec UsageRecord) error
	// UsageSince sums usage for a room ("" = all rooms) since t.
	UsageSince(ctx context.Context, roomID string, since time.Time) (UsageSummary, error)
	UsageBreakdown(ctx context.Context, roomID string, since time.Time) ([]UsageRow, error)

	AppendAudit(ctx context.Context, ev AuditEvent) error
	ListAudit(ctx context.Context, roomID string, limit int) ([]AuditEvent, error)

	AddSchedule(ctx context.Context, s Schedule) (int64, error)
	ListSchedules(ctx context.Context, roomID string) ([]Schedule, error) // "" = all rooms
	DeleteSchedule(ctx context.Context, roomID string, id int64) error
	MarkScheduleRun(ctx context.Context, id int64, at time.Time) error

	RecordAmbient(ctx context.Context, roomID string, at time.Time) error
	CountAmbientSince(ctx context.Context, roomID string, since time.Time) (int, error)
}
