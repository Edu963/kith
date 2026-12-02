// Package sqlstore implements store.Store on database/sql for SQLite and
// Postgres. Queries are written with '?' placeholders and rebound for
// Postgres; the few DDL differences live in the migrations.
package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Edu963/kith/internal/dbopen"
	"github.com/Edu963/kith/internal/store"
)

type dialect int

const (
	sqlite dialect = iota
	postgres
)

// Store is the SQL implementation of store.Store.
type Store struct {
	db      *sql.DB
	dialect dialect
}

var _ store.Store = (*Store)(nil)

// OpenSQLite opens (creating if needed) a SQLite store and migrates it.
func OpenSQLite(ctx context.Context, path string) (*Store, error) {
	db, err := dbopen.SQLite(ctx, path)
	if err != nil {
		return nil, err
	}
	return newStore(ctx, db, sqlite)
}

// OpenPostgres opens a Postgres store and migrates it.
func OpenPostgres(ctx context.Context, dsn string) (*Store, error) {
	db, err := dbopen.Postgres(ctx, dsn)
	if err != nil {
		return nil, err
	}
	return newStore(ctx, db, postgres)
}

func newStore(ctx context.Context, db *sql.DB, d dialect) (*Store, error) {
	s := &Store{db: db, dialect: d}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// DB exposes the handle (tests only).
func (s *Store) DB() *sql.DB { return s.db }

// rebind converts '?' placeholders to '$n' for Postgres.
func (s *Store) rebind(q string) string {
	if s.dialect != postgres {
		return q
	}
	var b strings.Builder
	n := 0
	for _, r := range q {
		if r == '?' {
			n++
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(n))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (s *Store) exec(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return s.db.ExecContext(ctx, s.rebind(q), args...)
}

func (s *Store) query(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return s.db.QueryContext(ctx, s.rebind(q), args...)
}

func (s *Store) queryRow(ctx context.Context, q string, args ...any) *sql.Row {
	return s.db.QueryRowContext(ctx, s.rebind(q), args...)
}

// insertID runs an INSERT … RETURNING id.
func (s *Store) insertID(ctx context.Context, q string, args ...any) (int64, error) {
	var id int64
	err := s.queryRow(ctx, q+" RETURNING id", args...).Scan(&id)
	return id, err
}

func ms(t time.Time) int64 { return t.UnixMilli() }

func fromMS(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.UnixMilli(v).UTC()
}

// Ping checks the connection.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// --- room config ---

type roomConfigJSON struct {
	AllowedTools       []string `json:"allowed_tools,omitempty"`
	DailyUSD           *float64 `json:"daily_usd,omitempty"`
	DailyTokens        *int64   `json:"daily_tokens,omitempty"`
	ApprovalPowerLevel *int     `json:"approval_power_level,omitempty"`
	SystemAddendum     string   `json:"system_addendum,omitempty"`
}

// GetRoomConfig returns the room's config, or an empty one if none is stored.
func (s *Store) GetRoomConfig(ctx context.Context, roomID string) (store.RoomConfig, error) {
	cfg := store.RoomConfig{RoomID: roomID}
	var ambient int
	var extra string
	var updated int64
	err := s.queryRow(ctx, `SELECT model, ambient, extra, updated_at, updated_by FROM kith_room_config WHERE room_id = ?`, roomID).
		Scan(&cfg.Model, &ambient, &extra, &updated, &cfg.UpdatedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	var x roomConfigJSON
	if err := json.Unmarshal([]byte(extra), &x); err != nil {
		return cfg, fmt.Errorf("decode room config: %w", err)
	}
	cfg.AmbientEnabled = ambient != 0
	cfg.AllowedTools = x.AllowedTools
	cfg.DailyUSD, cfg.DailyTokens, cfg.ApprovalPowerLevel = x.DailyUSD, x.DailyTokens, x.ApprovalPowerLevel
	cfg.SystemAddendum = x.SystemAddendum
	cfg.UpdatedAt = fromMS(updated)
	return cfg, nil
}

// PutRoomConfig upserts a room's config.
func (s *Store) PutRoomConfig(ctx context.Context, cfg store.RoomConfig) error {
	extra, err := json.Marshal(roomConfigJSON{
		AllowedTools: cfg.AllowedTools, DailyUSD: cfg.DailyUSD, DailyTokens: cfg.DailyTokens,
		ApprovalPowerLevel: cfg.ApprovalPowerLevel, SystemAddendum: cfg.SystemAddendum,
	})
	if err != nil {
		return err
	}
	ambient := 0
	if cfg.AmbientEnabled {
		ambient = 1
	}
	if cfg.UpdatedAt.IsZero() {
		cfg.UpdatedAt = time.Now()
	}
	_, err = s.exec(ctx, `INSERT INTO kith_room_config (room_id, model, ambient, extra, updated_at, updated_by)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (room_id) DO UPDATE SET model = excluded.model, ambient = excluded.ambient,
		extra = excluded.extra, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
		cfg.RoomID, cfg.Model, ambient, string(extra), ms(cfg.UpdatedAt), cfg.UpdatedBy)
	return err
}

// ListAmbientRooms lists rooms with ambient mode on.
func (s *Store) ListAmbientRooms(ctx context.Context) ([]string, error) {
	rows, err := s.query(ctx, `SELECT room_id FROM kith_room_config WHERE ambient = 1 ORDER BY room_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// --- memory ---

// AddMemory inserts an item and returns its ID.
func (s *Store) AddMemory(ctx context.Context, item store.MemoryItem) (int64, error) {
	now := time.Now()
	if item.CreatedAt.IsZero() {
		item.CreatedAt = now
	}
	return s.insertID(ctx, `INSERT INTO kith_memory (room_id, kind, content, created_by, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
		item.RoomID, item.Kind, item.Content, item.CreatedBy, ms(item.CreatedAt), ms(item.CreatedAt))
}

// ListMemory lists a room's memory, oldest first.
func (s *Store) ListMemory(ctx context.Context, roomID string) ([]store.MemoryItem, error) {
	rows, err := s.query(ctx, `SELECT id, room_id, kind, content, created_by, created_at, updated_at FROM kith_memory WHERE room_id = ? ORDER BY id`, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.MemoryItem
	for rows.Next() {
		var it store.MemoryItem
		var c, u int64
		if err := rows.Scan(&it.ID, &it.RoomID, &it.Kind, &it.Content, &it.CreatedBy, &c, &u); err != nil {
			return nil, err
		}
		it.CreatedAt, it.UpdatedAt = fromMS(c), fromMS(u)
		out = append(out, it)
	}
	return out, rows.Err()
}

func affected(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

// UpdateMemory changes an item's content (only within its room).
func (s *Store) UpdateMemory(ctx context.Context, roomID string, id int64, content string) error {
	return affected(s.exec(ctx, `UPDATE kith_memory SET content = ?, updated_at = ? WHERE room_id = ? AND id = ?`, content, ms(time.Now()), roomID, id))
}

// DeleteMemory removes an item (only within its room).
func (s *Store) DeleteMemory(ctx context.Context, roomID string, id int64) error {
	return affected(s.exec(ctx, `DELETE FROM kith_memory WHERE room_id = ? AND id = ?`, roomID, id))
}

// WipeMemory removes all of a room's memory.
func (s *Store) WipeMemory(ctx context.Context, roomID string) (int64, error) {
	res, err := s.exec(ctx, `DELETE FROM kith_memory WHERE room_id = ?`, roomID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// SetSummary replaces the room's single rolling summary.
func (s *Store) SetSummary(ctx context.Context, roomID, content string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := ms(time.Now())
	if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM kith_memory WHERE room_id = ? AND kind = ?`), roomID, store.KindSummary); err != nil {
		return err
	}
	if content != "" {
		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO kith_memory (room_id, kind, content, created_by, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`),
			roomID, store.KindSummary, content, "kith", now, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// --- links ---

// AddLink creates (or keeps) a one-way memory link.
func (s *Store) AddLink(ctx context.Context, l store.RoomLink) error {
	if l.CreatedAt.IsZero() {
		l.CreatedAt = time.Now()
	}
	_, err := s.exec(ctx, `INSERT INTO kith_room_links (from_room, to_room, created_by, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (from_room, to_room) DO NOTHING`, l.FromRoom, l.ToRoom, l.CreatedBy, ms(l.CreatedAt))
	return err
}

// RemoveLink deletes a link.
func (s *Store) RemoveLink(ctx context.Context, fromRoom, toRoom string) error {
	return affected(s.exec(ctx, `DELETE FROM kith_room_links WHERE from_room = ? AND to_room = ?`, fromRoom, toRoom))
}

// ListLinks lists the rooms fromRoom can read.
func (s *Store) ListLinks(ctx context.Context, fromRoom string) ([]store.RoomLink, error) {
	rows, err := s.query(ctx, `SELECT from_room, to_room, created_by, created_at FROM kith_room_links WHERE from_room = ? ORDER BY to_room`, fromRoom)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.RoomLink
	for rows.Next() {
		var l store.RoomLink
		var c int64
		if err := rows.Scan(&l.FromRoom, &l.ToRoom, &l.CreatedBy, &c); err != nil {
			return nil, err
		}
		l.CreatedAt = fromMS(c)
		out = append(out, l)
	}
	return out, rows.Err()
}

// --- usage ---

// RecordUsage stores one model call's usage.
func (s *Store) RecordUsage(ctx context.Context, r store.UsageRecord) error {
	if r.At.IsZero() {
		r.At = time.Now()
	}
	_, err := s.exec(ctx, `INSERT INTO kith_usage (room_id, task_id, model, purpose, input_tokens, output_tokens, cache_read, cache_write, cost_micros, at, day)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.RoomID, r.TaskID, r.Model, r.Purpose, r.InputTokens, r.OutputTokens, r.CacheRead, r.CacheWrite, r.CostMicros, ms(r.At), r.At.UTC().Format(time.DateOnly))
	return err
}

// UsageSince sums usage since t for one room, or all rooms when roomID is "".
func (s *Store) UsageSince(ctx context.Context, roomID string, since time.Time) (store.UsageSummary, error) {
	q := `SELECT COUNT(*), COALESCE(SUM(input_tokens + output_tokens + cache_read + cache_write), 0), COALESCE(SUM(cost_micros), 0) FROM kith_usage WHERE at >= ?`
	args := []any{ms(since)}
	if roomID != "" {
		q += ` AND room_id = ?`
		args = append(args, roomID)
	}
	var out store.UsageSummary
	err := s.queryRow(ctx, q, args...).Scan(&out.Calls, &out.Tokens, &out.CostMicros)
	return out, err
}

// UsageBreakdown groups usage by day, model and purpose.
func (s *Store) UsageBreakdown(ctx context.Context, roomID string, since time.Time) ([]store.UsageRow, error) {
	q := `SELECT day, model, purpose, COUNT(*), SUM(input_tokens + output_tokens + cache_read + cache_write), SUM(cost_micros)
		FROM kith_usage WHERE at >= ?`
	args := []any{ms(since)}
	if roomID != "" {
		q += ` AND room_id = ?`
		args = append(args, roomID)
	}
	q += ` GROUP BY day, model, purpose ORDER BY day DESC, model, purpose`
	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.UsageRow
	for rows.Next() {
		var r store.UsageRow
		if err := rows.Scan(&r.Day, &r.Model, &r.Purpose, &r.Calls, &r.Tokens, &r.CostMicros); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// --- audit ---

// AppendAudit adds an audit event. The table rejects UPDATE and DELETE.
func (s *Store) AppendAudit(ctx context.Context, ev store.AuditEvent) error {
	if ev.At.IsZero() {
		ev.At = time.Now()
	}
	details := "{}"
	if len(ev.Details) > 0 {
		b, err := json.Marshal(ev.Details)
		if err != nil {
			return err
		}
		details = string(b)
	}
	_, err := s.exec(ctx, `INSERT INTO kith_audit_log (at, room_id, actor, action, target, details, tokens, cost_micros) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		ms(ev.At), ev.RoomID, ev.Actor, ev.Action, ev.Target, details, ev.Tokens, ev.CostMicros)
	return err
}

// ListAudit returns the newest events (room "" = all rooms).
func (s *Store) ListAudit(ctx context.Context, roomID string, limit int) ([]store.AuditEvent, error) {
	q := `SELECT id, at, room_id, actor, action, target, details, tokens, cost_micros FROM kith_audit_log`
	var args []any
	if roomID != "" {
		q += ` WHERE room_id = ?`
		args = append(args, roomID)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.AuditEvent
	for rows.Next() {
		var ev store.AuditEvent
		var at int64
		var details string
		if err := rows.Scan(&ev.ID, &at, &ev.RoomID, &ev.Actor, &ev.Action, &ev.Target, &details, &ev.Tokens, &ev.CostMicros); err != nil {
			return nil, err
		}
		ev.At = fromMS(at)
		_ = json.Unmarshal([]byte(details), &ev.Details)
		out = append(out, ev)
	}
	return out, rows.Err()
}

// --- schedules ---

// AddSchedule inserts a schedule.
func (s *Store) AddSchedule(ctx context.Context, sc store.Schedule) (int64, error) {
	if sc.CreatedAt.IsZero() {
		sc.CreatedAt = time.Now()
	}
	return s.insertID(ctx, `INSERT INTO kith_schedules (room_id, cron, task, created_by, created_at, last_run_at) VALUES (?, ?, ?, ?, ?, 0)`,
		sc.RoomID, sc.Cron, sc.Task, sc.CreatedBy, ms(sc.CreatedAt))
}

// ListSchedules lists schedules in a room, or all when roomID is "".
func (s *Store) ListSchedules(ctx context.Context, roomID string) ([]store.Schedule, error) {
	q := `SELECT id, room_id, cron, task, created_by, created_at, last_run_at FROM kith_schedules`
	var args []any
	if roomID != "" {
		q += ` WHERE room_id = ?`
		args = append(args, roomID)
	}
	q += ` ORDER BY id`
	rows, err := s.query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.Schedule
	for rows.Next() {
		var sc store.Schedule
		var c, l int64
		if err := rows.Scan(&sc.ID, &sc.RoomID, &sc.Cron, &sc.Task, &sc.CreatedBy, &c, &l); err != nil {
			return nil, err
		}
		sc.CreatedAt, sc.LastRunAt = fromMS(c), fromMS(l)
		out = append(out, sc)
	}
	return out, rows.Err()
}

// DeleteSchedule removes a schedule (only within its room).
func (s *Store) DeleteSchedule(ctx context.Context, roomID string, id int64) error {
	return affected(s.exec(ctx, `DELETE FROM kith_schedules WHERE room_id = ? AND id = ?`, roomID, id))
}

// MarkScheduleRun records a run time.
func (s *Store) MarkScheduleRun(ctx context.Context, id int64, at time.Time) error {
	return affected(s.exec(ctx, `UPDATE kith_schedules SET last_run_at = ? WHERE id = ?`, ms(at), id))
}

// --- ambient ---

// RecordAmbient records an unprompted reply for rate limiting.
func (s *Store) RecordAmbient(ctx context.Context, roomID string, at time.Time) error {
	if _, err := s.exec(ctx, `INSERT INTO kith_ambient_events (room_id, at) VALUES (?, ?)`, roomID, ms(at)); err != nil {
		return err
	}
	// Keep the table small: drop entries older than a day.
	_, err := s.exec(ctx, `DELETE FROM kith_ambient_events WHERE at < ?`, ms(at.Add(-24*time.Hour)))
	return err
}

// CountAmbientSince counts unprompted replies in a room since t.
func (s *Store) CountAmbientSince(ctx context.Context, roomID string, since time.Time) (int, error) {
	var n int
	err := s.queryRow(ctx, `SELECT COUNT(*) FROM kith_ambient_events WHERE room_id = ? AND at >= ?`, roomID, ms(since)).Scan(&n)
	return n, err
}
