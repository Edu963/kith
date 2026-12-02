//go:build integration

package integration

import (
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix/event"

	"github.com/Edu963/kith/internal/agent"
	"github.com/Edu963/kith/internal/llm/fakeapi"
)

func TestLiveChecklistAndStreamedAnswer(t *testing.T) {
	e := newEnv(t)
	b := e.startBot(t, nil)
	steps := func(s1, s2 string) map[string]any {
		return map[string]any{"steps": []map[string]any{{"title": "Collect context", "status": s1}, {"title": "Write answer", "status": s2}}}
	}
	long := strings.Repeat("This answer streams in many small chunks. ", 6)
	b.api.Script(
		fakeapi.Reply{ToolUses: []fakeapi.ToolUse{{Name: agent.ChecklistTool, Input: steps("in_progress", "pending")}}},
		fakeapi.Reply{ToolUses: []fakeapi.ToolUse{{Name: agent.ChecklistTool, Input: steps("done", "in_progress")}}},
		fakeapi.Reply{Text: long, ChunkDelay: 60 * time.Millisecond},
	)
	alice := e.newClient(t, "alice")
	room := alice.createRoom(true, b.userID)
	alice.waitJoined(room, b.userID)
	trigger := alice.mention(room, b.userID, "please do a multi-step thing")

	status := alice.waitFor(60*time.Second, "status message", func(evt *event.Event) bool {
		return threadReply(room, b.userID, trigger, "Working on it")(evt) && evt.Content.AsMessage().MsgType == event.MsgNotice
	})
	alice.waitReply(room, b.userID, trigger, strings.TrimSpace(long), 60*time.Second)

	deadline := time.Now().Add(15 * time.Second)
	for !strings.Contains(alice.latestBody(status.ID), "**Done**") && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
	final := alice.latestBody(status.ID)
	if !strings.Contains(final, "✅ Collect context") || !strings.Contains(final, "✅ Write answer") {
		t.Fatalf("final checklist = %q", final)
	}
	// The checklist and the answer were edited in place (m.replace), not re-posted.
	if n := countFrom(alice, room, b.userID); n != 2 {
		t.Fatalf("bot posted %d messages, want 2 (status + answer)", n)
	}
	if edits := countEdits(alice, status.ID); edits < 2 {
		t.Fatalf("status message edits = %d, want >= 2", edits)
	}
}
