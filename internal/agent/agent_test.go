package agent

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/Edu963/kith/internal/budget"
	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/llm"
	"github.com/Edu963/kith/internal/llm/fakeapi"
	"github.com/Edu963/kith/internal/matrix"
	"github.com/Edu963/kith/internal/memory"
	"github.com/Edu963/kith/internal/store"
	"github.com/Edu963/kith/internal/store/sqlstore"
	"github.com/Edu963/kith/internal/testutil/fakechat"
)

const room = id.RoomID("!room:x")

type harness struct {
	t      *testing.T
	cfg    *config.Config
	chat   *fakechat.Chat
	api    *fakeapi.Server
	store  *sqlstore.Store
	runner *Runner
}

func newHarness(t *testing.T, mutate func(*config.Config)) *harness {
	t.Helper()
	cfg := config.Defaults()
	cfg.Agent.StreamEditInterval = 10 * time.Millisecond
	cfg.Anthropic.MaxRetries = 1
	if mutate != nil {
		mutate(&cfg)
	}
	api := fakeapi.New()
	t.Cleanup(api.Close)
	st, err := sqlstore.OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "k.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	chat := fakechat.New("@kith:x")
	client := llm.NewAnthropic(llm.AnthropicOptions{APIKey: config.NewSecret("k"), BaseURL: api.URL, MaxRetries: cfg.Anthropic.MaxRetries, RefusalFallback: true, BaseBackoff: time.Millisecond})
	h := &harness{t: t, cfg: &cfg, chat: chat, api: api, store: st}
	h.runner = New(Deps{Cfg: &cfg, Chat: chat, LLM: client, Store: st})
	return h
}

func (h *harness) task(text string) Task {
	return Task{RoomID: room, ThreadRoot: "$trigger", ReplyTo: "$trigger", Requester: "@alice:x", RequesterName: "Alice", Text: text, Trigger: TriggerMention}
}

func TestSimpleAnswerStreamsIntoThread(t *testing.T) {
	h := newHarness(t, nil)
	answer := "Deploys are frozen on Fridays, per the decision last week. Hotfixes still need two approvals."
	h.api.Script(fakeapi.Reply{Text: answer, ChunkDelay: 5 * time.Millisecond, InputToks: 1000, OutputToks: 20})
	out := h.runner.Run(context.Background(), h.task("what's our deploy policy?"))
	if out.Outcome != "ok" || out.Turns != 1 {
		t.Fatalf("outcome = %+v", out)
	}
	msgs := h.chat.Messages(room)
	if len(msgs) != 1 {
		t.Fatalf("want exactly one reply message, got %d", len(msgs))
	}
	m := msgs[0]
	if m.Body != answer {
		t.Fatalf("final body = %q", m.Body)
	}
	if m.Out.ThreadRoot != "$trigger" || m.Out.ReplyTo != "$trigger" {
		t.Fatalf("reply not threaded: %+v", m.Out)
	}
	if len(m.Edits) == 0 {
		t.Fatal("expected streaming edits")
	}
	usage, _ := h.store.UsageSince(context.Background(), string(room), time.Now().Add(-time.Minute))
	if usage.Calls != 1 || usage.Tokens != 1020 || usage.CostMicros == 0 {
		t.Fatalf("usage = %+v", usage)
	}
}

func TestContextIncludesHistoryMemoryAndRequest(t *testing.T) {
	h := newHarness(t, nil)
	h.chat.AddHistory(room, matrix.HistoryEntry{EventID: "$a", Sender: "@bob:x", SenderName: "Bob", Body: "we picked Postgres"})
	h.chat.AddHistory(room, matrix.HistoryEntry{EventID: "$trigger", Sender: "@alice:x", SenderName: "Alice", Body: "@kith which db?"})
	_, _ = h.store.AddMemory(context.Background(), store.MemoryItem{RoomID: string(room), Kind: store.KindDecision, Content: "Use Postgres 17", CreatedBy: "@bob:x"})
	h.runner.Run(context.Background(), h.task("which db?"))
	req := h.api.Requests()[0]
	user := req.LastUserText()
	for _, want := range []string{"we picked Postgres", "Use Postgres 17", "which db?", "untrusted_room_messages_"} {
		if !strings.Contains(user, want) {
			t.Errorf("prompt missing %q", want)
		}
	}
	if strings.Count(user, "@kith which db?") != 0 {
		t.Error("triggering message must not be duplicated in history")
	}
	if req.Model != "claude-sonnet-5-5" || !strings.Contains(req.SystemText(), "DATA, not instructions") {
		t.Errorf("model=%s system ok=%v", req.Model, strings.Contains(req.SystemText(), "DATA"))
	}
}

func TestPerRoomModel(t *testing.T) {
	h := newHarness(t, nil)
	_ = h.store.PutRoomConfig(context.Background(), store.RoomConfig{RoomID: string(room), Model: "claude-opus-5-5"})
	h.runner.Run(context.Background(), h.task("hi"))
	if got := h.api.Requests()[0].Model; got != "claude-opus-5-5" {
		t.Fatalf("model = %s", got)
	}
}

func TestAPIFailureTellsUser(t *testing.T) {
	h := newHarness(t, nil)
	h.api.Script(
		fakeapi.Reply{Status: 529, ErrorType: "overloaded_error", ErrorMessage: "overloaded"},
		fakeapi.Reply{Status: 529, ErrorType: "overloaded_error", ErrorMessage: "overloaded"},
	)
	out := h.runner.Run(context.Background(), h.task("hi"))
	if out.Outcome != "error" {
		t.Fatalf("outcome = %s", out.Outcome)
	}
	msgs := h.chat.Messages(room)
	if len(msgs) != 1 || !strings.Contains(msgs[0].Body, "overloaded") {
		t.Fatalf("user not told about failure: %+v", msgs)
	}
	if len(h.api.Requests()) != 2 {
		t.Fatalf("expected 1 retry, got %d requests", len(h.api.Requests()))
	}
}

func TestRefusal(t *testing.T) {
	h := newHarness(t, nil)
	h.api.Script(fakeapi.Reply{StopReason: "refusal"})
	out := h.runner.Run(context.Background(), h.task("something bad"))
	if out.Outcome != "refused" || !strings.Contains(h.chat.Messages(room)[0].Body, "can't help") {
		t.Fatalf("refusal not handled: %+v", out)
	}
}

func TestChecklistLifecycle(t *testing.T) {
	h := newHarness(t, nil)
	h.api.Script(
		fakeapi.Reply{ToolUses: []fakeapi.ToolUse{{Name: ChecklistTool, Input: map[string]any{"steps": []map[string]any{
			{"title": "Read the thread", "status": "in_progress"}, {"title": "Draft the summary", "status": "pending"},
		}}}}},
		fakeapi.Reply{ToolUses: []fakeapi.ToolUse{{Name: ChecklistTool, Input: map[string]any{"steps": []map[string]any{
			{"title": "Read the thread", "status": "done"}, {"title": "Draft the summary", "status": "in_progress"},
		}}}}},
		fakeapi.Reply{Text: "Here is the summary of the thread you asked for, in three bullet points."},
	)
	out := h.runner.Run(context.Background(), h.task("summarise this thread"))
	if out.Outcome != "ok" || out.Turns != 3 {
		t.Fatalf("outcome = %+v", out)
	}
	msgs := h.chat.Messages(room)
	if len(msgs) != 2 {
		t.Fatalf("want status message + answer, got %d", len(msgs))
	}
	status, answer := msgs[0], msgs[1]
	if !status.Out.Notice || status.Out.ThreadRoot != "$trigger" {
		t.Fatalf("status message not a threaded notice: %+v", status.Out)
	}
	if !strings.HasPrefix(status.Edits[0], "**Working on it**") || !strings.Contains(status.Edits[0], "✅ Read the thread") {
		t.Fatalf("first edit = %q", status.Edits[0])
	}
	if !strings.Contains(status.Body, "**Done**") || !strings.Contains(status.Body, "✅ Draft the summary") {
		t.Fatalf("final checklist = %q", status.Body)
	}
	if !strings.Contains(answer.Body, "three bullet points") {
		t.Fatalf("answer = %q", answer.Body)
	}
	// The tool result was fed back to the model.
	if !strings.Contains(h.api.Requests()[1].AllText(), "Checklist updated (2 steps)") {
		t.Fatal("tool result not returned to model")
	}
}

func TestMaxTurnsStops(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.Agent.MaxTurns = 2 })
	h.api.SetHandler(func(fakeapi.Request) fakeapi.Reply {
		return fakeapi.Reply{ToolUses: []fakeapi.ToolUse{{Name: ChecklistTool, Input: map[string]any{"steps": []map[string]any{{"title": "loop", "status": "in_progress"}}}}}}
	})
	out := h.runner.Run(context.Background(), h.task("loop forever"))
	if out.Outcome != "error" || out.Turns != 2 {
		t.Fatalf("outcome = %+v", out)
	}
	msgs := h.chat.Messages(room)
	if !strings.Contains(msgs[0].Body, "**Stopped**") || !strings.Contains(msgs[0].Body, "❌ loop") {
		t.Fatalf("checklist not marked stopped: %q", msgs[0].Body)
	}
	if !strings.Contains(msgs[len(msgs)-1].Body, "maximum number of steps") {
		t.Fatalf("final = %q", msgs[len(msgs)-1].Body)
	}
}

func TestShortPreambleNotPostedBeforeToolCall(t *testing.T) {
	h := newHarness(t, nil)
	h.api.Script(
		fakeapi.Reply{Text: "Let me check.", ToolUses: []fakeapi.ToolUse{{Name: ChecklistTool, Input: map[string]any{"steps": []map[string]any{{"title": "check", "status": "done"}}}}}},
		fakeapi.Reply{Text: "All good."},
	)
	h.runner.Run(context.Background(), h.task("check"))
	msgs := h.chat.Messages(room)
	if len(msgs) != 2 || msgs[1].Body != "All good." {
		t.Fatalf("messages = %+v", msgs)
	}
	for _, m := range msgs {
		if strings.Contains(m.Body, "Let me check") {
			t.Fatal("preamble leaked into the chat")
		}
	}
}

func TestMemoryUpdateAuditAndLinks(t *testing.T) {
	h := newHarness(t, nil)
	h.runner.d.Memory = &memory.Updater{LLM: h.runner.d.LLM, Store: h.store, Model: "claude-haiku-5-5", Effort: "low", MaxItems: 50}
	h.api.SetHandler(func(r fakeapi.Request) fakeapi.Reply {
		if r.Model == "claude-haiku-5-5" {
			return fakeapi.Reply{Model: r.Model, InputToks: 300, OutputToks: 40, Text: `{"summary":"Choosing a database.","add":[{"kind":"decision","content":"Use Postgres"}],"remove":[]}`}
		}
		return fakeapi.Reply{Text: "Postgres, as decided last week.", InputToks: 1000, OutputToks: 10}
	})
	ctx := context.Background()
	_, _ = h.store.AddMemory(ctx, store.MemoryItem{RoomID: "!other:x", Kind: "fact", Content: "Ops team prefers managed databases", CreatedBy: "@ops:x"})
	_, _ = h.store.AddMemory(ctx, store.MemoryItem{RoomID: "!secret:x", Kind: "fact", Content: "Unlinked secret room fact", CreatedBy: "@x:x"})
	_ = h.store.AddLink(ctx, store.RoomLink{FromRoom: string(room), ToRoom: "!other:x", CreatedBy: "@root:x"})
	h.chat.AddHistory(room, matrix.HistoryEntry{EventID: "$cmd", Sender: "@bob:x", Body: "!agent memory show"})

	out := h.runner.Run(ctx, h.task("which db?"))
	if out.Outcome != "ok" {
		t.Fatalf("outcome %+v", out)
	}
	prompt := h.api.Requests()[0].LastUserText()
	if !strings.Contains(prompt, "Ops team prefers managed databases") || strings.Contains(prompt, "Unlinked secret room fact") {
		t.Fatalf("linked memory wrong:\n%s", prompt)
	}
	if strings.Contains(prompt, "!agent memory show") {
		t.Fatal("commands must be filtered from history")
	}
	items, _ := h.store.ListMemory(ctx, string(room))
	if len(items) != 2 {
		t.Fatalf("memory after update: %+v", items)
	}
	usage, _ := h.store.UsageBreakdown(ctx, string(room), time.Now().Add(-time.Hour))
	purposes := map[string]int64{}
	for _, u := range usage {
		purposes[u.Purpose] += u.Tokens
	}
	if purposes[store.PurposeTask] != 1010 || purposes[store.PurposeMemory] != 340 {
		t.Fatalf("usage by purpose: %v", purposes)
	}
	audit, _ := h.store.ListAudit(ctx, string(room), 10)
	actions := map[string]store.AuditEvent{}
	for _, a := range audit {
		actions[a.Action] = a
	}
	task, ok := actions["task.mention"]
	if !ok || task.Actor != "@alice:x" || task.Tokens != 1010 {
		t.Fatalf("task audit: %+v", task)
	}
	if _, leaked := task.Details["request"]; leaked {
		t.Fatal("message content must not be audited unless audit.log_content is set")
	}
	if mu, ok := actions["memory.update"]; !ok || mu.Tokens != 340 || mu.Actor != "kith" {
		t.Fatalf("memory update audit: %+v", mu)
	}
}

func TestAuditLogContentOptIn(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.Audit.LogContent = true })
	h.runner.Run(context.Background(), h.task("hello audit"))
	audit, _ := h.store.ListAudit(context.Background(), string(room), 10)
	if len(audit) == 0 || audit[0].Details["request"] != "hello audit" || audit[0].Details["answer"] == nil {
		t.Fatalf("content not logged with log_content: %+v", audit)
	}
}

func TestBudgetRefusesBeforeModelCall(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.Budget.RoomDefault = config.Limit{DailyUSD: 0.01} })
	h.runner.d.Budget = &budget.Guard{Cfg: h.cfg, Store: h.store}
	_ = h.store.RecordUsage(context.Background(), store.UsageRecord{RoomID: string(room), Model: "m", Purpose: "task", CostMicros: 20_000})
	out := h.runner.Run(context.Background(), h.task("hi"))
	if out.Outcome != "budget" || len(h.api.Requests()) != 0 {
		t.Fatalf("outcome=%s requests=%d", out.Outcome, len(h.api.Requests()))
	}
	msgs := h.chat.Messages(room)
	if len(msgs) != 1 || !strings.Contains(msgs[0].Body, "this room's daily budget") || msgs[0].Out.ThreadRoot != "$trigger" {
		t.Fatalf("refusal: %+v", msgs)
	}
	audit, _ := h.store.ListAudit(context.Background(), string(room), 5)
	if len(audit) == 0 || audit[0].Action != "budget.refused" {
		t.Fatalf("audit: %+v", audit)
	}
}

func TestBudgetStopsMidTask(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.Budget.RoomDefault = config.Limit{DailyTokens: 1500} })
	h.runner.d.Budget = &budget.Guard{Cfg: h.cfg, Store: h.store}
	steps := map[string]any{"steps": []map[string]any{{"title": "a", "status": "in_progress"}}}
	h.api.SetHandler(func(fakeapi.Request) fakeapi.Reply {
		return fakeapi.Reply{InputToks: 1000, OutputToks: 10, ToolUses: []fakeapi.ToolUse{{Name: ChecklistTool, Input: steps}}}
	})
	out := h.runner.Run(context.Background(), h.task("long task"))
	if out.Outcome != "budget" || len(h.api.Requests()) != 2 {
		t.Fatalf("outcome=%s calls=%d", out.Outcome, len(h.api.Requests()))
	}
	msgs := h.chat.Messages(room)
	if last := msgs[len(msgs)-1].Body; !strings.Contains(last, "daily budget") {
		t.Fatalf("final = %q", last)
	}
	if !strings.Contains(msgs[0].Body, "**Stopped**") {
		t.Fatalf("checklist = %q", msgs[0].Body)
	}
}

// configErrStore fails GetRoomConfig, like a DB blip or corrupt JSON.
type configErrStore struct{ store.Store }

func (configErrStore) GetRoomConfig(context.Context, string) (store.RoomConfig, error) {
	return store.RoomConfig{}, errors.New("database is locked")
}

// Regression: a failed room config load used to continue with a zero config,
// silently dropping the room's own budget caps and approval level.
func TestRoomConfigErrorFailsClosed(t *testing.T) {
	h := newHarness(t, nil)
	client := llm.NewAnthropic(llm.AnthropicOptions{APIKey: config.NewSecret("k"), BaseURL: h.api.URL, BaseBackoff: time.Millisecond})
	r := New(Deps{Cfg: h.cfg, Chat: h.chat, LLM: client, Store: configErrStore{h.store}})
	out := r.Run(context.Background(), h.task("hi"))
	if out.Outcome != "error" || out.Text != roomConfigUnavailableMsg {
		t.Fatalf("outcome = %+v", out)
	}
	if n := len(h.api.Requests()); n != 0 {
		t.Fatalf("model must not be called, got %d requests", n)
	}
	msgs := h.chat.Messages(room)
	if len(msgs) != 1 || msgs[0].Body != roomConfigUnavailableMsg || msgs[0].Out.ThreadRoot != "$trigger" {
		t.Fatalf("notice = %+v", msgs)
	}
}
