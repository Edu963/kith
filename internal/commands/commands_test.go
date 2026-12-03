package commands

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/matrix"
	"github.com/Edu963/kith/internal/policy"
	"github.com/Edu963/kith/internal/store"
	"github.com/Edu963/kith/internal/store/sqlstore"
	"github.com/Edu963/kith/internal/testutil/fakechat"
	"github.com/Edu963/kith/internal/tools"
)

const room = id.RoomID("!r:x")

type h struct {
	t     *testing.T
	r     *Router
	chat  *fakechat.Chat
	store *sqlstore.Store
	n     int
}

func newH(t *testing.T) *h {
	cfg := config.Defaults()
	cfg.Admins = []string{"@root:x"}
	st, err := sqlstore.OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	chat := fakechat.New("@kith:x")
	chat.Levels["@admin:x"] = 100
	chat.Levels["@mod:x"] = 50
	return &h{t: t, r: New(Deps{Cfg: &cfg, Chat: chat, Store: st}), chat: chat, store: st}
}

// run sends body as sender and returns the bot's reply.
func (h *h) run(sender id.UserID, body string) string {
	h.t.Helper()
	h.n++
	m := &matrix.Message{RoomID: room, EventID: id.EventID("$c" + string(rune('a'+h.n))), Sender: sender, Body: body}
	req, ok := h.r.Parse(m)
	if !ok {
		h.t.Fatalf("not a command: %q", body)
	}
	h.r.Exec(context.Background(), req)
	msgs := h.chat.Messages(room)
	last := msgs[len(msgs)-1]
	if !last.Out.Notice || last.Out.ReplyTo != m.EventID {
		h.t.Fatalf("reply must be a notice replying to the command: %+v", last.Out)
	}
	return last.Body
}

func expect(t *testing.T, got string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Fatalf("reply %q does not contain %q", got, w)
		}
	}
}

func TestParse(t *testing.T) {
	r := newH(t).r
	cases := []struct {
		body, name string
		args       []string
		mentions   bool
		ok         bool
	}{
		{"!agent memory add fact hi there", "memory", []string{"add", "fact", "hi", "there"}, false, true},
		{"!agent", "", nil, false, true},
		{"!agentx memory", "", nil, false, false},
		{"hello !agent memory", "", nil, false, false},
		{"kith: !agent help", "help", nil, true, true},
		{`!agent schedule "0 9 * * 1" weekly digest`, "schedule", []string{"0 9 * * 1", "weekly", "digest"}, false, true},
		{"!agent schedule “0 9 * * 1” x", "schedule", []string{"0 9 * * 1", "x"}, false, true},
		{"!agent CONFIG Show", "config", []string{"Show"}, false, true},
	}
	for _, c := range cases {
		req, ok := r.Parse(&matrix.Message{Body: c.body, MentionsBot: c.mentions})
		if ok != c.ok {
			t.Errorf("%q: ok=%v", c.body, ok)
			continue
		}
		if !ok {
			continue
		}
		if req.Name != c.name || strings.Join(req.Args, "|") != strings.Join(c.args, "|") {
			t.Errorf("%q: name=%q args=%q", c.body, req.Name, req.Args)
		}
	}
	req, _ := r.Parse(&matrix.Message{Body: "!agent memory edit 3   new  text here"})
	if got := req.RestAfter(2); got != "new  text here" {
		t.Errorf("RestAfter = %q", got)
	}
}

func TestMemoryCommands(t *testing.T) {
	h := newH(t)
	expect(t, h.run("@bob:x", "!agent memory"), "don't remember anything")
	expect(t, h.run("@bob:x", "!agent memory add decision Ship on Tuesdays"), "#1", "decision")
	expect(t, h.run("@bob:x", "!agent memory add just a note"), "#2", "note")
	_ = h.store.SetSummary(context.Background(), string(room), "Release planning")
	_, _ = h.store.AddMemory(context.Background(), store.MemoryItem{RoomID: string(room), Kind: "fact", Content: "Learned thing", CreatedBy: "kith"})
	expect(t, h.run("@bob:x", "!agent memory show"), "_Summary:_ Release planning", "**#1** [decision] Ship on Tuesdays _(added by @bob:x)_", "Learned thing _(learned)_")
	expect(t, h.run("@bob:x", "!agent memory edit #1 Ship on Wednesdays"), "Updated #1")
	expect(t, h.run("@bob:x", "!agent memory forget 2"), "Forgot #2")
	expect(t, h.run("@bob:x", "!agent memory forget 2"), "no memory item #2")
	expect(t, h.run("@bob:x", "!agent memory edit abc x"), "item number")
	expect(t, h.run("@bob:x", "!agent memory add "+strings.Repeat("x", 600)), "limited to 500")

	// Wipe needs room admin and confirmation.
	expect(t, h.run("@bob:x", "!agent memory wipe confirm"), "power level 50")
	expect(t, h.run("@mod:x", "!agent memory wipe"), "wipe confirm")
	expect(t, h.run("@mod:x", "!agent memory wipe confirm"), "Wiped")
	items, _ := h.store.ListMemory(context.Background(), string(room))
	if len(items) != 0 {
		t.Fatalf("wipe left %d items", len(items))
	}
	audit, _ := h.store.ListAudit(context.Background(), string(room), 50)
	actions := map[string]bool{}
	for _, a := range audit {
		actions[a.Action] = true
	}
	for _, want := range []string{"memory.add", "memory.edit", "memory.forget", "memory.wipe"} {
		if !actions[want] {
			t.Errorf("audit missing %s", want)
		}
	}
}

func TestMemoryPowerLevel(t *testing.T) {
	h := newH(t)
	h.r.Cfg.Permissions.MemoryPowerLevel = 10
	expect(t, h.run("@bob:x", "!agent memory"), "power level 10")
	expect(t, h.run("@root:x", "!agent memory"), "don't remember") // global admin bypasses
}

func TestConfigCommands(t *testing.T) {
	h := newH(t)
	expect(t, h.run("@bob:x", "!agent config"), "claude-sonnet-5-5` _(default)_", "power level ≥ 50", "Ambient mode: off", "$5.00")
	expect(t, h.run("@bob:x", "!agent config model claude-opus-5-5"), "power level 50")
	expect(t, h.run("@admin:x", "!agent config model gpt-4"), "doesn't look like")
	expect(t, h.run("@admin:x", "!agent config model claude-opus-5-5"), "claude-opus-5-5")
	expect(t, h.run("@admin:x", "!agent config approval-level 75"), "≥ 75")
	expect(t, h.run("@admin:x", "!agent config instructions Answer in French, briefly."), "saved")
	out := h.run("@bob:x", "!agent config show")
	expect(t, out, "claude-opus-5-5", "≥ 75", "> Answer in French, briefly.")
	rc, _ := h.store.GetRoomConfig(context.Background(), string(room))
	if rc.Model != "claude-opus-5-5" || rc.UpdatedBy != "@admin:x" || *rc.ApprovalPowerLevel != 75 {
		t.Fatalf("stored config: %+v", rc)
	}
	expect(t, h.run("@admin:x", "!agent config model default"), "claude-sonnet-5-5")
	expect(t, h.run("@admin:x", "!agent config bogus 1"), "Unknown setting")
}

func TestLinkCommands(t *testing.T) {
	h := newH(t)
	expect(t, h.run("@bob:x", "!agent link"), "No context crosses rooms")
	expect(t, h.run("@admin:x", "!agent link add !other:x"), "administrators")
	expect(t, h.run("@root:x", "!agent link add other"), "room ID")
	expect(t, h.run("@root:x", "!agent link add !r:x"), "itself")
	expect(t, h.run("@root:x", "!agent link add !other:x"), "can now read the memory of `!other:x`")
	expect(t, h.run("@bob:x", "!agent link list"), "!other:x", "@root:x")
	expect(t, h.run("@root:x", "!agent link remove !other:x"), "Unlinked")
	expect(t, h.run("@root:x", "!agent link remove !other:x"), "isn't linked")
}

func TestHelpAndUnknown(t *testing.T) {
	h := newH(t)
	expect(t, h.run("@bob:x", "!agent"), "`!agent memory", "`!agent config", "`!agent link")
	expect(t, h.run("@bob:x", "!agent frobnicate"), "Unknown command `frobnicate`")
}

func newHWithTools(t *testing.T) *h {
	h := newH(t)
	h.r.Tools = fakeCatalog{}
	return h
}

type fakeCatalog struct{}

func (fakeCatalog) Tools() []tools.Tool {
	return []tools.Tool{
		{Server: "gh", Name: "search_issues", Class: tools.Read, Description: "Search issues.\nMore."},
		{Server: "gh", Name: "create_issue", Class: tools.Write},
	}
}
func (fakeCatalog) HasServer(n string) bool { return n == "gh" || n == "down" }
func (fakeCatalog) Servers() map[string]error {
	return map[string]error{"gh": nil, "down": errors.New("connection refused")}
}

func TestToolsCommands(t *testing.T) {
	h := newHWithTools(t)
	out := h.run("@bob:x", "!agent tools")
	expect(t, out, "**down** — ⚠️ unavailable", "▫️ `gh/search_issues` — read — Search issues.", "▫️ `gh/create_issue` — write")
	if strings.Contains(out, "More.") {
		t.Fatal("only first description line expected")
	}
	expect(t, h.run("@bob:x", "!agent tools enable gh"), "power level 50")
	expect(t, h.run("@admin:x", "!agent tools enable nope"), "Unknown tool server")
	expect(t, h.run("@admin:x", "!agent tools enable gh/nope"), "has no tool")
	expect(t, h.run("@admin:x", "!agent tools enable gh/search_issues"), "enabled")
	expect(t, h.run("@admin:x", "!agent tools enable gh"), "Write tools (1) will still ask for approval", "≥ 50")
	expect(t, h.run("@bob:x", "!agent tools"), "✅ `gh/search_issues`", "✅ `gh/create_issue`")
	expect(t, h.run("@admin:x", "!agent tools disable gh"), "disabled")
	rc, _ := h.store.GetRoomConfig(context.Background(), string(room))
	if len(rc.AllowedTools) != 0 {
		t.Fatalf("disabling a server must remove its tool entries too: %v", rc.AllowedTools)
	}
	expect(t, h.run("@admin:x", "!agent tools disable gh"), "isn't enabled")
	expect(t, newH(t).run("@bob:x", "!agent tools"), "No tool servers")
}

func TestUsageAndBudget(t *testing.T) {
	h := newH(t)
	ctx := context.Background()
	now := time.Now()
	_ = h.store.RecordUsage(ctx, store.UsageRecord{RoomID: string(room), Model: "claude-sonnet-5-5", Purpose: "task", InputTokens: 20000, OutputTokens: 500, CostMicros: 1_250_000, At: now})
	_ = h.store.RecordUsage(ctx, store.UsageRecord{RoomID: string(room), Model: "claude-haiku-5-5", Purpose: "memory", InputTokens: 1000, CostMicros: 10_000, At: now})
	_ = h.store.RecordUsage(ctx, store.UsageRecord{RoomID: string(room), Model: "claude-sonnet-5-5", Purpose: "task", InputTokens: 5000, CostMicros: 500_000, At: now.AddDate(0, 0, -3)})
	_ = h.store.RecordUsage(ctx, store.UsageRecord{RoomID: "!other:x", Model: "m", Purpose: "task", InputTokens: 1, CostMicros: 3_000_000, At: now})

	out := h.run("@bob:x", "!agent usage")
	expect(t, out, "2 model calls · 21.5k tokens · $1.26", "memory $0.01, task $1.25", "claude-haiku-5-5 $0.01", "$5.00 per day — 25% used", "Last 7 days:** 3 calls", "$1.76")
	if strings.Contains(out, "All rooms") {
		t.Fatal("global usage is for global admins only")
	}
	expect(t, h.run("@root:x", "!agent usage"), "All rooms today:** ", "$4.26", "global budget: $50.00 per day")

	expect(t, h.run("@bob:x", "!agent budget"), "this room:** $5.00 per day _(default)_", "Global (all rooms):** $50.00")
	expect(t, h.run("@bob:x", "!agent budget set usd 1"), "power level 50")
	expect(t, h.run("@admin:x", "!agent budget set usd 2.5"), "now $2.50 per day")
	expect(t, h.run("@admin:x", "!agent budget set usd 20"), "Only kith administrators")
	expect(t, h.run("@admin:x", "!agent budget set usd unlimited"), "Only kith administrators")
	expect(t, h.run("@root:x", "!agent budget set usd 20"), "now $20.00 per day")
	expect(t, h.run("@admin:x", "!agent budget set tokens 200k"), "$20.00 and 200.0k tokens per day")
	expect(t, h.run("@admin:x", "!agent budget set tokens lots"), "token count")
	expect(t, h.run("@admin:x", "!agent budget set usd default"), "now $5.00 and 200.0k tokens per day")
	rc, _ := h.store.GetRoomConfig(ctx, string(room))
	if rc.DailyUSD != nil || rc.DailyTokens == nil || *rc.DailyTokens != 200_000 {
		t.Fatalf("stored: %+v", rc)
	}
	expect(t, h.run("@admin:x", "!agent budget bogus"), "Usage:")
}

func TestAuditCommand(t *testing.T) {
	h := newH(t)
	expect(t, h.run("@admin:x", "!agent audit"), "No audit events")
	h.run("@bob:x", "!agent memory add fact hello")
	_ = h.store.AppendAudit(context.Background(), store.AuditEvent{RoomID: string(room), Actor: "@alice:x", Action: "task.mention", Target: "t_1", Tokens: 1200, CostMicros: 3000, Details: map[string]any{"outcome": "ok", "request": "secret text"}})
	expect(t, h.run("@bob:x", "!agent audit"), "power level 50")
	out := h.run("@admin:x", "!agent audit 5")
	expect(t, out, "**task.mention** by @alice:x → `t_1` · 1200 tokens · $0.0030 · outcome=ok", "**memory.add** by @bob:x")
	if strings.Contains(out, "secret text") {
		t.Fatal("content must not be echoed into chat")
	}
	expect(t, h.run("@admin:x", "!agent audit 1000"), "Usage")
}

type fakeSched struct {
	added   []store.Schedule
	removed []int64
}

func (f *fakeSched) Add(s store.Schedule) error { f.added = append(f.added, s); return nil }
func (f *fakeSched) Remove(id int64)            { f.removed = append(f.removed, id) }
func (f *fakeSched) Next(int64) time.Time       { return time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC) }
func (f *fakeSched) Location() *time.Location   { return time.UTC }

func TestAmbientCommand(t *testing.T) {
	h := newH(t)
	expect(t, h.run("@bob:x", "!agent ambient"), "**off**")
	expect(t, h.run("@bob:x", "!agent ambient on"), "power level 50")
	expect(t, h.run("@admin:x", "!agent ambient on"), "Ambient mode on", "at most 3 times per hour")
	expect(t, h.run("@bob:x", "!agent ambient"), "**on**")
	rc, _ := h.store.GetRoomConfig(context.Background(), string(room))
	if !rc.AmbientEnabled {
		t.Fatal("not stored")
	}
	expect(t, h.run("@admin:x", "!agent ambient off"), "off")
	expect(t, h.run("@admin:x", "!agent ambient maybe"), "Usage")
}

func TestScheduleCommand(t *testing.T) {
	h := newH(t)
	expect(t, h.run("@admin:x", "!agent schedule list"), "disabled")
	fs := &fakeSched{}
	h.r.Scheduler = fs
	h.r.Cfg.Scheduler.MaxPerRoom = 2
	expect(t, h.run("@bob:x", "!agent schedule list"), "No scheduled tasks")
	expect(t, h.run("@bob:x", `!agent schedule "0 9 * * 1" weekly digest`), "power level 50")
	expect(t, h.run("@admin:x", `!agent schedule "0 9 * * 1" summarise last week's decisions`), "Scheduled task #1", "Next run: Mon 2026-12-07 08:00")
	expect(t, h.run("@admin:x", `!agent schedule @every 2h check the build`), "#2")
	expect(t, h.run("@admin:x", `!agent schedule @daily one too many`), "maximum")
	expect(t, h.run("@admin:x", `!agent schedule "* * * * *" spam`), "too often")
	expect(t, h.run("@admin:x", `!agent schedule just words`), "Usage")
	if len(fs.added) != 2 || fs.added[0].Task != "summarise last week's decisions" || fs.added[1].Cron != "@every 2h" || fs.added[0].CreatedBy != "@admin:x" {
		t.Fatalf("added: %+v", fs.added)
	}
	expect(t, h.run("@bob:x", "!agent schedule"), "**#1** `0 9 * * 1` — summarise last week's decisions", "**#2** `@every 2h`")
	expect(t, h.run("@admin:x", "!agent schedule remove 1"), "Removed scheduled task #1")
	expect(t, h.run("@admin:x", "!agent schedule remove 1"), "no scheduled task #1")
	if len(fs.removed) != 1 || fs.removed[0] != 1 {
		t.Fatalf("removed: %v", fs.removed)
	}
	expect(t, h.run("@admin:x", "!agent schedule 0 9 * * 1-5 five bare fields work"), "#3")
}

func TestConfigModelWithSelfHostedProvider(t *testing.T) {
	h := newH(t)
	h.r.Cfg.Provider = config.ProviderOpenAI
	h.r.Cfg.OpenAI.Model = "llama3.1:8b"
	h.r.Cfg.OpenAI.AllowedModels = []string{"qwen2.5:32b"}
	expect(t, h.run("@admin:x", "!agent config"), "`llama3.1:8b`", "Available here: `llama3.1:8b`, `qwen2.5:32b`")
	expect(t, h.run("@admin:x", "!agent config model claude-opus-5-5"), "isn't one of the models", "`qwen2.5:32b`")
	expect(t, h.run("@admin:x", "!agent config model qwen2.5:32b"), "Model for this room: `qwen2.5:32b`")

	// A leftover override that the provider can't serve falls back to the default.
	rc, _ := h.r.RoomConfig(context.Background(), room)
	rc.Model = "claude-opus-5-5"
	if got := policy.Model(h.r.Cfg, rc); got != "llama3.1:8b" {
		t.Fatalf("leftover override used: %q", got)
	}
}
