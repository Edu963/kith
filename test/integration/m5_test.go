//go:build integration

package integration

import (
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix/event"

	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/llm/fakeapi"
	"github.com/Edu963/kith/internal/testutil/mcptest"
)

func TestWriteToolApprovedByReaction(t *testing.T) {
	rec := &mcptest.Recorder{}
	mcpSrv := mcptest.HTTP(rec)
	t.Cleanup(mcpSrv.Close) // registered before the bot so it runs after the bot stops

	e := newEnv(t)
	b := e.startBot(t, func(c *config.Config) {
		c.Tools.Servers = []config.ToolServer{{Name: "issues", Transport: "http", URL: mcpSrv.URL}}
	})
	b.api.Script(
		fakeapi.Reply{ToolUses: []fakeapi.ToolUse{{Name: "issues__search_issues", Input: map[string]any{"query": "login"}}}},
		fakeapi.Reply{ToolUses: []fakeapi.ToolUse{{Name: "issues__create_issue", Input: map[string]any{"title": "Login fails on Safari"}}}},
		fakeapi.Reply{Text: "I searched existing issues and filed #99: Login fails on Safari."},
	)
	alice := e.newClient(t, "alice")
	bob := e.newClient(t, "bob")
	room := alice.createRoom(true, b.userID, bob.cli.UserID)
	alice.waitJoined(room, b.userID)
	bob.join(room)
	alice.waitJoined(room, bob.cli.UserID)
	bob.waitJoined(room, bob.cli.UserID)

	alice.command(room, b.userID, "!agent tools", "issues/create_issue` — write")
	bob.command(room, b.userID, "!agent tools enable issues", "power level 50")
	alice.command(room, b.userID, "!agent tools enable issues", "will still ask for approval")

	trigger := alice.mention(room, b.userID, "file a bug: login fails on Safari")
	prompt := bob.waitFor(60*time.Second, "approval prompt", func(evt *event.Event) bool {
		return threadReply(room, b.userID, trigger, "Approval needed")(evt)
	})
	if body := prompt.Content.AsMessage().Body; !strings.Contains(body, "Login fails on Safari") || !strings.Contains(body, "issues/create_issue") {
		t.Fatalf("approval prompt = %q", body)
	}
	if got := rec.List(); len(got) != 1 || got[0] != "search_issues:login" {
		t.Fatalf("read tool should already have run without approval: %v", got)
	}

	bob.react(room, prompt.ID, "✅") // PL 0: not enough
	bob.waitFor(30*time.Second, "power-level warning", threadReply(room, b.userID, trigger, "needs power level 50"))
	if len(rec.List()) != 1 {
		t.Fatal("write tool ran without a qualified approval")
	}

	alice.react(room, prompt.ID, "✅")
	alice.waitReply(room, b.userID, trigger, "filed #99", 60*time.Second)
	if got := rec.List(); len(got) != 2 || got[1] != "create_issue:Login fails on Safari" {
		t.Fatalf("tool calls = %v", got)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(alice.latestBody(prompt.ID), "Approved by "+string(alice.cli.UserID)) {
		if time.Now().After(deadline) {
			t.Fatalf("approval prompt not updated: %q", alice.latestBody(prompt.ID))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func TestWriteToolDeniedByReaction(t *testing.T) {
	rec := &mcptest.Recorder{}
	mcpSrv := mcptest.HTTP(rec)
	t.Cleanup(mcpSrv.Close) // registered before the bot so it runs after the bot stops
	e := newEnv(t)
	b := e.startBot(t, func(c *config.Config) {
		c.Tools.Servers = []config.ToolServer{{Name: "issues", Transport: "http", URL: mcpSrv.URL}}
	})
	b.api.Script(
		fakeapi.Reply{ToolUses: []fakeapi.ToolUse{{Name: "issues__create_issue", Input: map[string]any{"title": "spam"}}}},
		fakeapi.Reply{Text: "Understood, I did not create the issue."},
	)
	alice := e.newClient(t, "alice")
	room := alice.createRoom(false, b.userID)
	alice.waitJoined(room, b.userID)
	alice.command(room, b.userID, "!agent tools enable issues/create_issue", "enabled")
	trigger := alice.mention(room, b.userID, "create an issue")
	prompt := alice.waitFor(60*time.Second, "approval prompt", threadReply(room, b.userID, trigger, "Approval needed"))
	alice.react(room, prompt.ID, "❌")
	alice.waitReply(room, b.userID, trigger, "did not create", 60*time.Second)
	if len(rec.List()) != 0 {
		t.Fatal("denied tool ran")
	}
}
