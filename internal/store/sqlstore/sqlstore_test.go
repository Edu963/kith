package sqlstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Edu963/kith/internal/store"
)

// openStores returns a fresh SQLite store and, when KITH_TEST_POSTGRES_DSN is
// set, a Postgres store on a clean schema.
func openStores(t *testing.T) map[string]*Store {
	t.Helper()
	ctx := context.Background()
	out := map[string]*Store{}
	s, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "kith.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	out["sqlite"] = s

	if dsn := os.Getenv("KITH_TEST_POSTGRES_DSN"); dsn != "" {
		pg, err := OpenPostgres(ctx, dsn)
		if err != nil {
			t.Fatalf("postgres: %v", err)
		}
		// Isolate each test in its own schema.
		schema := "t_" + strings.ToLower(strings.NewReplacer("/", "_", "-", "_").Replace(t.Name()))
		_ = pg.Close()
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		admin, err := OpenPostgres(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := admin.db.ExecContext(ctx, `DROP SCHEMA IF EXISTS `+schema+` CASCADE; CREATE SCHEMA `+schema); err != nil {
			t.Fatal(err)
		}
		_ = admin.Close()
		pg, err = OpenPostgres(ctx, dsn+sep+"search_path="+schema)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pg.Close() })
		out["postgres"] = pg
	}
	return out
}

func forEach(t *testing.T, fn func(t *testing.T, s *Store)) {
	for name, s := range openStores(t) {
		t.Run(name, func(t *testing.T) { fn(t, s) })
	}
}

func TestRebind(t *testing.T) {
	s := &Store{dialect: postgres}
	if got := s.rebind("a = ? AND b = ?"); got != "a = $1 AND b = $2" {
		t.Fatal(got)
	}
	s.dialect = sqlite
	if got := s.rebind("a = ?"); got != "a = ?" {
		t.Fatal(got)
	}
}

func TestMigrateIdempotent(t *testing.T) {
	forEach(t, func(t *testing.T, s *Store) {
		if err := s.migrate(context.Background()); err != nil {
			t.Fatalf("second migrate: %v", err)
		}
	})
}

func TestRoomConfig(t *testing.T) {
	forEach(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		cfg, err := s.GetRoomConfig(ctx, "!r:x")
		if err != nil || cfg.RoomID != "!r:x" || cfg.Model != "" {
			t.Fatalf("empty config: %+v %v", cfg, err)
		}
		usd, pl := 2.5, 75
		cfg.Model, cfg.AmbientEnabled, cfg.AllowedTools, cfg.DailyUSD, cfg.ApprovalPowerLevel = "claude-haiku-5-5", true, []string{"github", "docs/search"}, &usd, &pl
		cfg.UpdatedBy = "@a:x"
		if err := s.PutRoomConfig(ctx, cfg); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetRoomConfig(ctx, "!r:x")
		if err != nil {
			t.Fatal(err)
		}
		if got.Model != "claude-haiku-5-5" || !got.AmbientEnabled || len(got.AllowedTools) != 2 || *got.DailyUSD != 2.5 || *got.ApprovalPowerLevel != 75 || got.DailyTokens != nil {
			t.Fatalf("roundtrip: %+v", got)
		}
		rooms, _ := s.ListAmbientRooms(ctx)
		if len(rooms) != 1 || rooms[0] != "!r:x" {
			t.Fatalf("ambient rooms = %v", rooms)
		}
		got.AmbientEnabled = false
		if err := s.PutRoomConfig(ctx, got); err != nil {
			t.Fatal(err)
		}
		if rooms, _ := s.ListAmbientRooms(ctx); len(rooms) != 0 {
			t.Fatalf("ambient rooms after off = %v", rooms)
		}
	})
}

func TestMemory(t *testing.T) {
	forEach(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		id1, err := s.AddMemory(ctx, store.MemoryItem{RoomID: "!a:x", Kind: store.KindFact, Content: "deploys on Fridays are banned", CreatedBy: "@a:x"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddMemory(ctx, store.MemoryItem{RoomID: "!b:x", Kind: store.KindFact, Content: "other room", CreatedBy: "@a:x"}); err != nil {
			t.Fatal(err)
		}
		if err := s.SetSummary(ctx, "!a:x", "summary v1"); err != nil {
			t.Fatal(err)
		}
		if err := s.SetSummary(ctx, "!a:x", "summary v2"); err != nil {
			t.Fatal(err)
		}
		items, _ := s.ListMemory(ctx, "!a:x")
		if len(items) != 2 || items[1].Kind != store.KindSummary || items[1].Content != "summary v2" {
			t.Fatalf("items = %+v", items)
		}
		// Room isolation: can't edit or delete another room's item.
		if err := s.UpdateMemory(ctx, "!b:x", id1, "hijack"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("cross-room update err = %v", err)
		}
		if err := s.DeleteMemory(ctx, "!b:x", id1); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("cross-room delete err = %v", err)
		}
		if err := s.UpdateMemory(ctx, "!a:x", id1, "deploys on Fridays need approval"); err != nil {
			t.Fatal(err)
		}
		items, _ = s.ListMemory(ctx, "!a:x")
		if items[0].Content != "deploys on Fridays need approval" {
			t.Fatalf("update: %+v", items[0])
		}
		n, err := s.WipeMemory(ctx, "!a:x")
		if err != nil || n != 2 {
			t.Fatalf("wipe = %d %v", n, err)
		}
		if items, _ := s.ListMemory(ctx, "!b:x"); len(items) != 1 {
			t.Fatalf("wipe crossed rooms")
		}
	})
}

func TestLinks(t *testing.T) {
	forEach(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		if err := s.AddLink(ctx, store.RoomLink{FromRoom: "!a:x", ToRoom: "!b:x", CreatedBy: "@admin:x"}); err != nil {
			t.Fatal(err)
		}
		if err := s.AddLink(ctx, store.RoomLink{FromRoom: "!a:x", ToRoom: "!b:x", CreatedBy: "@admin:x"}); err != nil {
			t.Fatalf("duplicate link should be a no-op: %v", err)
		}
		links, _ := s.ListLinks(ctx, "!a:x")
		if len(links) != 1 || links[0].ToRoom != "!b:x" {
			t.Fatalf("links = %+v", links)
		}
		if links, _ := s.ListLinks(ctx, "!b:x"); len(links) != 0 {
			t.Fatalf("links must be one-way: %+v", links)
		}
		if err := s.RemoveLink(ctx, "!a:x", "!b:x"); err != nil {
			t.Fatal(err)
		}
		if err := s.RemoveLink(ctx, "!a:x", "!b:x"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("remove missing = %v", err)
		}
	})
}

func TestUsage(t *testing.T) {
	forEach(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		now := time.Now()
		recs := []store.UsageRecord{
			{RoomID: "!a:x", Model: "m1", Purpose: store.PurposeTask, InputTokens: 100, OutputTokens: 50, CostMicros: 1000, At: now},
			{RoomID: "!a:x", Model: "m2", Purpose: store.PurposeMemory, InputTokens: 10, OutputTokens: 5, CacheRead: 5, CostMicros: 10, At: now},
			{RoomID: "!b:x", Model: "m1", Purpose: store.PurposeTask, InputTokens: 1, OutputTokens: 1, CostMicros: 7, At: now},
			{RoomID: "!a:x", Model: "m1", Purpose: store.PurposeTask, InputTokens: 999, CostMicros: 999, At: now.Add(-48 * time.Hour)},
		}
		for _, r := range recs {
			if err := s.RecordUsage(ctx, r); err != nil {
				t.Fatal(err)
			}
		}
		since := now.Add(-time.Hour)
		a, _ := s.UsageSince(ctx, "!a:x", since)
		if a.Calls != 2 || a.Tokens != 170 || a.CostMicros != 1010 {
			t.Fatalf("room a = %+v", a)
		}
		all, _ := s.UsageSince(ctx, "", since)
		if all.Calls != 3 || all.CostMicros != 1017 {
			t.Fatalf("global = %+v", all)
		}
		rows, err := s.UsageBreakdown(ctx, "!a:x", now.Add(-72*time.Hour))
		if err != nil || len(rows) != 3 {
			t.Fatalf("breakdown = %+v %v", rows, err)
		}
	})
}

func TestAuditAppendOnly(t *testing.T) {
	forEach(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		if err := s.AppendAudit(ctx, store.AuditEvent{RoomID: "!a:x", Actor: "@a:x", Action: "config.set", Target: "model", Details: map[string]any{"value": "x"}}); err != nil {
			t.Fatal(err)
		}
		if err := s.AppendAudit(ctx, store.AuditEvent{RoomID: "!b:x", Actor: "kith", Action: "model.call", Tokens: 10, CostMicros: 5}); err != nil {
			t.Fatal(err)
		}
		evs, _ := s.ListAudit(ctx, "!a:x", 10)
		if len(evs) != 1 || evs[0].Details["value"] != "x" {
			t.Fatalf("audit = %+v", evs)
		}
		if all, _ := s.ListAudit(ctx, "", 10); len(all) != 2 || all[0].Action != "model.call" {
			t.Fatalf("audit order = %+v", all)
		}
		if _, err := s.exec(ctx, `UPDATE kith_audit_log SET actor = 'evil'`); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Fatalf("UPDATE must be rejected, got %v", err)
		}
		if _, err := s.exec(ctx, `DELETE FROM kith_audit_log`); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Fatalf("DELETE must be rejected, got %v", err)
		}
		if all, _ := s.ListAudit(ctx, "", 10); len(all) != 2 {
			t.Fatalf("rows changed")
		}
	})
}

func TestSchedulesAndAmbient(t *testing.T) {
	forEach(t, func(t *testing.T, s *Store) {
		ctx := context.Background()
		id, err := s.AddSchedule(ctx, store.Schedule{RoomID: "!a:x", Cron: "0 9 * * 1", Task: "weekly summary", CreatedBy: "@a:x"})
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().Truncate(time.Millisecond)
		if err := s.MarkScheduleRun(ctx, id, now); err != nil {
			t.Fatal(err)
		}
		all, _ := s.ListSchedules(ctx, "")
		if len(all) != 1 || !all[0].LastRunAt.Equal(now) || all[0].Task != "weekly summary" {
			t.Fatalf("schedules = %+v", all)
		}
		if err := s.DeleteSchedule(ctx, "!other:x", id); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("cross-room delete = %v", err)
		}
		if err := s.DeleteSchedule(ctx, "!a:x", id); err != nil {
			t.Fatal(err)
		}

		for i := range 3 {
			if err := s.RecordAmbient(ctx, "!a:x", now.Add(-time.Duration(i)*40*time.Minute)); err != nil {
				t.Fatal(err)
			}
		}
		n, _ := s.CountAmbientSince(ctx, "!a:x", now.Add(-time.Hour))
		if n != 2 {
			t.Fatalf("ambient count = %d", n)
		}
	})
}
