package agent

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/llm"
	"github.com/Edu963/kith/internal/llm/fakeapi"
	"github.com/Edu963/kith/internal/matrix"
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
	h.api.Script(fakeapi.Reply{Text: "Deploys are frozen on Fridays, per the decision last week.", ChunkDelay: 5 * time.Millisecond, InputToks: 1000, OutputToks: 20})
	out := h.runner.Run(context.Background(), h.task("what's our deploy policy?"))
	if out.Outcome != "ok" || out.Turns != 1 {
		t.Fatalf("outcome = %+v", out)
	}
	msgs := h.chat.Messages(room)
	if len(msgs) != 1 {
		t.Fatalf("want exactly one reply message, got %d", len(msgs))
	}
	m := msgs[0]
	if m.Body != "Deploys are frozen on Fridays, per the decision last week." {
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
