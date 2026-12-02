//go:build integration

package integration

import (
	"strings"
	"testing"
	"time"

	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/llm/fakeapi"
)

func TestRoomBudgetRefusalAndUsage(t *testing.T) {
	e := newEnv(t)
	b := e.startBot(t, func(c *config.Config) {
		c.Budget.RoomDefault = config.Limit{DailyTokens: 1500}
		c.Agent.MemoryUpdateEnabled = false
	})
	b.api.SetHandler(func(fakeapi.Request) fakeapi.Reply {
		return fakeapi.Reply{Text: "Here is a fairly expensive answer.", InputToks: 1200, OutputToks: 400}
	})
	alice := e.newClient(t, "alice")
	room := alice.createRoom(true, b.userID)
	alice.waitJoined(room, b.userID)

	first := alice.mention(room, b.userID, "first question")
	alice.waitReply(room, b.userID, first, "fairly expensive answer", 60*time.Second)

	second := alice.mention(room, b.userID, "second question")
	alice.waitReply(room, b.userID, second, "reached this room's daily budget", 60*time.Second)
	if n := len(b.api.Requests()); n != 1 {
		t.Fatalf("model called %d times; the second task must be refused before calling it", n)
	}
	out := alice.command(room, b.userID, "!agent usage", "1 model call · 1600 tokens")
	if !strings.Contains(out, "107% used") {
		t.Fatalf("usage = %q", out)
	}
	audit := alice.command(room, b.userID, "!agent audit", "budget.refused")
	if !strings.Contains(audit, "task.mention") || strings.Contains(audit, "first question") {
		t.Fatalf("audit = %q", audit)
	}
}
