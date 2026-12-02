package budget

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/store"
	"github.com/Edu963/kith/internal/store/sqlstore"
)

func setup(t *testing.T) (*Guard, *sqlstore.Store, time.Time) {
	cfg := config.Defaults()
	cfg.Budget.Global = config.Limit{DailyUSD: 10}
	cfg.Budget.RoomDefault = config.Limit{DailyUSD: 1, DailyTokens: 100_000}
	st, err := sqlstore.OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "b.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Date(2026, 12, 2, 21, 30, 0, 0, time.UTC)
	return &Guard{Cfg: &cfg, Store: st, Now: func() time.Time { return now }}, st, now
}

func use(t *testing.T, st store.Store, room string, at time.Time, tokens, micros int64) {
	t.Helper()
	if err := st.RecordUsage(context.Background(), store.UsageRecord{RoomID: room, Model: "m", Purpose: "task", InputTokens: tokens, CostMicros: micros, At: at}); err != nil {
		t.Fatal(err)
	}
}

func TestRoomCapUSDAndTokens(t *testing.T) {
	g, st, now := setup(t)
	ctx := context.Background()
	if err := g.Check(ctx, "!a", store.RoomConfig{}); err != nil {
		t.Fatal(err)
	}
	use(t, st, "!a", now.Add(-25*time.Hour), 1, 5_000_000) // yesterday: ignored
	use(t, st, "!a", now.Add(-time.Hour), 10, 999_999)
	if err := g.Check(ctx, "!a", store.RoomConfig{}); err != nil {
		t.Fatalf("under cap: %v", err)
	}
	use(t, st, "!a", now.Add(-time.Minute), 10, 1)
	var ex *ExceededError
	if err := g.Check(ctx, "!a", store.RoomConfig{}); !errors.As(err, &ex) || ex.Scope != ScopeRoom {
		t.Fatalf("want room cap, got %v", err)
	}
	msg := ex.Message(now, "!agent")
	for _, want := range []string{"this room's daily budget", "$1.00 and 100.0k tokens per day", "used $1.00 and 20 tokens", "in 2h 30m", "`!agent budget`"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q missing %q", msg, want)
		}
	}
	// Other rooms are unaffected; a room override can lift the cap.
	if err := g.Check(ctx, "!b", store.RoomConfig{}); err != nil {
		t.Fatal(err)
	}
	two := 2.0
	if err := g.Check(ctx, "!a", store.RoomConfig{DailyUSD: &two}); err != nil {
		t.Fatalf("override: %v", err)
	}
	use(t, st, "!b", now, 100_000, 0)
	if err := g.Check(ctx, "!b", store.RoomConfig{}); !errors.As(err, &ex) {
		t.Fatal("token cap not enforced")
	}
}

func TestGlobalCap(t *testing.T) {
	g, st, now := setup(t)
	zero := 0.0
	unl := int64(0)
	rc := store.RoomConfig{DailyUSD: &zero, DailyTokens: &unl} // room unlimited
	use(t, st, "!a", now, 1, 6_000_000)
	use(t, st, "!b", now, 1, 4_000_000)
	var ex *ExceededError
	if err := g.Check(context.Background(), "!c", rc); !errors.As(err, &ex) || ex.Scope != ScopeGlobal {
		t.Fatalf("want global cap, got %v", err)
	}
	if !strings.Contains(ex.Message(now, "!agent"), "overall daily budget") {
		t.Fatal(ex.Message(now, "!agent"))
	}
	g.Cfg.Budget.Global = config.Limit{}
	if err := g.Check(context.Background(), "!c", rc); err != nil {
		t.Fatal("unlimited global must pass")
	}
}

func TestFormat(t *testing.T) {
	if FormatLimit(config.Limit{}) != "unlimited" || FormatUSD(1234) != "$0.0012" || FormatUSD(2_500_000) != "$2.50" || FormatTokens(1_234_567) != "1.23M" {
		t.Fatal("formatting")
	}
	if DayStart(time.Date(2026, 1, 2, 23, 0, 0, 0, time.FixedZone("x", -3600))) != time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC) {
		t.Fatal("DayStart must use UTC")
	}
}
