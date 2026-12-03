//go:build integration

package integration

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix/event"

	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/llm/fakeapi"
	"github.com/Edu963/kith/internal/testutil/mcptest"
)

// TestSelfHostedModel runs the full task path (tools, approval, streamed
// answer, memory update, per-room model) against an OpenAI-compatible model
// server instead of the Claude API.
func TestSelfHostedModel(t *testing.T) {
	rec := &mcptest.Recorder{}
	mcpSrv := mcptest.HTTP(rec)
	t.Cleanup(mcpSrv.Close)

	e := newEnv(t)
	b := e.startBot(t, func(c *config.Config) {
		c.Provider = config.ProviderOpenAI
		c.OpenAI.Model = "local-llama"
		c.OpenAI.AllowedModels = []string{"local-qwen"}
		c.Secrets.AnthropicAPIKey = config.Secret{}
		c.Tools.Servers = []config.ToolServer{{Name: "issues", Transport: "http", URL: mcpSrv.URL}}
	})
	b.api.Script(
		fakeapi.Reply{Text: "Checking existing issues first.", ToolUses: []fakeapi.ToolUse{{Name: "issues__search_issues", Input: map[string]any{"query": "safari"}}}},
		fakeapi.Reply{ToolUses: []fakeapi.ToolUse{{Name: "issues__create_issue", Input: map[string]any{"title": "Login fails on Safari"}}}},
		fakeapi.Reply{Text: "No duplicate found, so I filed #99: Login fails on Safari."},
		// Memory update from a small local model: JSON wrapped in prose.
		fakeapi.Reply{Text: "Sure, here is the update:\n{\"summary\": \"Tracking a Safari login bug.\", \"add\": [{\"kind\": \"decision\", \"content\": \"Safari login bug is tracked as #99\"}], \"remove\": []}\nLet me know!"},
	)

	alice := e.newClient(t, "alice")
	room := alice.createRoom(true, b.userID)
	alice.waitJoined(room, b.userID)
	alice.command(room, b.userID, "!agent tools enable issues", "will still ask for approval")

	trigger := alice.mention(room, b.userID, "file a bug: login fails on Safari")
	prompt := alice.waitFor(60*time.Second, "approval prompt", func(evt *event.Event) bool {
		return threadReply(room, b.userID, trigger, "Approval needed")(evt)
	})
	alice.react(room, prompt.ID, "✅")
	alice.waitReply(room, b.userID, trigger, "filed #99", 60*time.Second)
	if got := rec.List(); len(got) != 2 || got[0] != "search_issues:safari" || got[1] != "create_issue:Login fails on Safari" {
		t.Fatalf("tool calls = %v", got)
	}

	alice.command(room, b.userID, "!agent memory", "tracked as #99")

	reqs := b.api.Requests()
	if len(reqs) != 4 {
		t.Fatalf("model requests = %d", len(reqs))
	}
	for i, r := range reqs {
		if r.Format != "openai" || r.Model != "local-llama" {
			t.Fatalf("request %d: format=%s model=%s", i, r.Format, r.Model)
		}
	}
	first := reqs[0]
	if !strings.Contains(first.SystemText(), "`local-llama`, a model your organisation hosts itself") || strings.Contains(first.SystemText(), "powered by Claude") {
		t.Fatalf("system prompt does not name the local model: %.300q", first.SystemText())
	}
	if !strings.Contains(strings.Join(first.ToolNames(), ","), "issues__search_issues") {
		t.Fatalf("tools offered = %v", first.ToolNames())
	}
	// The second turn carries the first tool's result as an OpenAI "tool" message.
	if !reqs[1].HasToolResult() {
		t.Fatalf("second request has no tool result: %s", reqs[1].Raw)
	}
	if _, ok := reqs[3].OpenAI["response_format"]; !ok {
		t.Fatalf("memory update did not request structured output: %s", reqs[3].Raw)
	}

	// Rooms can switch to another model the operator allows, and only those.
	alice.command(room, b.userID, "!agent config model claude-opus-5-5", "isn't one of the models")
	alice.command(room, b.userID, "!agent config model local-qwen", "Model for this room: `local-qwen`")
	b.api.Script(fakeapi.Reply{Text: "Answered by the other local model."}, fakeapi.Reply{Text: `{"summary": "", "add": [], "remove": []}`})
	second := alice.mention(room, b.userID, "which model are you?")
	alice.waitReply(room, b.userID, second, "other local model", 60*time.Second)
	if got := b.api.Requests()[4].Model; got != "local-qwen" {
		t.Fatalf("room model not used: %s", got)
	}
	alice.command(room, b.userID, "!agent usage", "model call")
}

// TestSelfHostedModelLive drives a real OpenAI-compatible server end to end
// (e.g. Ollama). Set KITH_IT_OPENAI_URL and KITH_IT_OPENAI_MODEL to run it.
func TestSelfHostedModelLive(t *testing.T) {
	base, model := os.Getenv("KITH_IT_OPENAI_URL"), os.Getenv("KITH_IT_OPENAI_MODEL")
	if base == "" || model == "" {
		t.Skip("set KITH_IT_OPENAI_URL and KITH_IT_OPENAI_MODEL to test a live model server")
	}
	e := newEnv(t)
	b := e.startBot(t, func(c *config.Config) {
		c.Provider = config.ProviderOpenAI
		c.OpenAI.BaseURL = base
		c.OpenAI.Model = model
		c.OpenAI.RequestTimeout = 5 * time.Minute
		c.Agent.TaskTimeout = 10 * time.Minute
	})
	alice := e.newClient(t, "alice")
	room := alice.createRoom(true, b.userID)
	alice.waitJoined(room, b.userID)
	trigger := alice.mention(room, b.userID, "In one sentence: what is the Matrix protocol?")
	// CPU-only servers can take minutes per call: wait for the task's audit
	// event rather than guessing from the streamed text.
	deadline := time.Now().Add(15 * time.Minute)
	var outcome string
	for outcome == "" {
		if time.Now().After(deadline) {
			t.Fatal("task did not finish")
		}
		evs, _ := b.bot.Store().ListAudit(context.Background(), string(room), 20)
		for _, ev := range evs {
			if ev.Action == "task.mention" {
				outcome, _ = ev.Details["outcome"].(string)
			}
		}
		time.Sleep(2 * time.Second)
	}
	body := alice.waitReply(room, b.userID, trigger, "", time.Minute)
	t.Logf("outcome=%s live answer: %q", outcome, body)
	if outcome != "ok" || strings.Contains(body, `"name"`) || len(body) < 20 {
		t.Fatalf("unexpected result: outcome=%s body=%q", outcome, body)
	}
	// The memory update runs after the answer, on the same local model.
	for found := false; !found; {
		if time.Now().After(deadline) {
			t.Fatal("memory update did not finish")
		}
		evs, _ := b.bot.Store().ListAudit(context.Background(), string(room), 20)
		for _, ev := range evs {
			found = found || ev.Action == "memory.update"
		}
		time.Sleep(2 * time.Second)
	}
	mem := alice.command(room, b.userID, "!agent memory", "")
	t.Logf("memory after the task: %q", mem)
	alice.command(room, b.userID, "!agent usage", "model call")
}
