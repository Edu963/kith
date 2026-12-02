//go:build integration

package integration

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Edu963/kith/internal/llm/fakeapi"
)

func TestRoomMemoryCommandsAndLearning(t *testing.T) {
	e := newEnv(t)
	b := e.startBot(t, nil)
	b.api.SetHandler(func(r fakeapi.Request) fakeapi.Reply {
		if r.Model == b.cfg.Anthropic.CheapModel {
			return fakeapi.Reply{Model: r.Model, Text: `{"summary":"Release cadence discussion.","add":[{"kind":"fact","content":"Release notes go in #releases"}],"remove":[]}`}
		}
		return fakeapi.Reply{Text: "We ship on Tuesdays (that's in this room's memory)."}
	})
	alice := e.newClient(t, "alice")
	bob := e.newClient(t, "bob")
	room := alice.createRoom(true, b.userID, bob.cli.UserID)
	alice.waitJoined(room, b.userID)
	bob.join(room)
	alice.waitJoined(room, bob.cli.UserID)
	bob.waitJoined(room, bob.cli.UserID)

	alice.command(room, b.userID, "!agent memory add decision We ship on Tuesdays", "Remembered as #")
	bob.command(room, b.userID, "!agent memory wipe confirm", "power level 50") // bob is PL 0

	trigger := alice.mention(room, b.userID, "when do we ship?")
	alice.waitReply(room, b.userID, trigger, "We ship on Tuesdays", 60*time.Second)
	if p := b.api.Requests()[0].LastUserText(); !strings.Contains(p, "[decision] We ship on Tuesdays") {
		t.Fatalf("memory missing from prompt:\n%s", p)
	}

	// Wait for the post-task memory update to land.
	deadline := time.Now().Add(30 * time.Second)
	for {
		items, _ := b.bot.Store().ListMemory(context.Background(), string(room))
		if len(items) >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("memory not updated: %+v", items)
		}
		time.Sleep(200 * time.Millisecond)
	}
	out := bob.command(room, b.userID, "!agent memory", "Release notes go in #releases")
	if !strings.Contains(out, "Release cadence discussion") || !strings.Contains(out, "We ship on Tuesdays") {
		t.Fatalf("memory show = %q", out)
	}
	alice.command(room, b.userID, "!agent memory wipe confirm", "Wiped 3")
	alice.command(room, b.userID, "!agent memory", "don't remember anything")
}
