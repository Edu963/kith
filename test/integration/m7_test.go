//go:build integration

package integration

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix/event"

	"github.com/Edu963/kith/internal/llm/fakeapi"
)

func TestAmbientModeRepliesWhenGateSaysSo(t *testing.T) {
	e := newEnv(t)
	b := e.startBot(t, nil)
	b.api.SetHandler(func(r fakeapi.Request) fakeapi.Reply {
		if r.Model == b.cfg.Anthropic.CheapModel {
			if strings.Contains(r.LastUserText(), "where is the runbook") {
				return fakeapi.Reply{Model: r.Model, Text: `{"respond": true, "reason": "unanswered question"}`}
			}
			return fakeapi.Reply{Model: r.Model, Text: `{"respond": false, "reason": "n/a"}`} // memory updates etc.
		}
		return fakeapi.Reply{Text: "The runbook is linked in the room topic."}
	})
	alice := e.newClient(t, "alice")
	bob := e.newClient(t, "bob")
	room := alice.createRoom(true, b.userID, bob.cli.UserID)
	alice.waitJoined(room, b.userID)
	bob.join(room)
	alice.waitJoined(room, bob.cli.UserID)
	bob.waitJoined(room, bob.cli.UserID) // bob's client knows the members, so it shares keys with the bot

	// Off by default: a question gets no reply and no gate call.
	bob.say(room, "hey does anyone know where is the runbook for deploys?")
	time.Sleep(2 * time.Second)
	if len(b.api.Requests()) != 0 || countFrom(alice, room, b.userID) != 0 {
		t.Fatal("ambient must be off by default")
	}

	alice.command(room, b.userID, "!agent ambient on", "Ambient mode on")
	q := bob.say(room, "hey does anyone know where is the runbook for deploys?")
	bob.waitReply(room, b.userID, q, "runbook is linked", 60*time.Second)
	if !strings.Contains(b.api.Requests()[1].LastUserText(), "ambient mode") {
		t.Fatal("agent should know it was not mentioned")
	}
}

func TestScheduledTaskPostsInThread(t *testing.T) {
	e := newEnv(t)
	b := e.startBot(t, nil)
	b.api.SetHandler(func(r fakeapi.Request) fakeapi.Reply {
		if r.Model == b.cfg.Anthropic.CheapModel {
			return fakeapi.Reply{Model: r.Model, Text: `{"summary":"","add":[],"remove":[]}`}
		}
		return fakeapi.Reply{Text: "Weekly digest: 3 decisions, 2 open questions."}
	})
	alice := e.newClient(t, "alice")
	room := alice.createRoom(true, b.userID)
	alice.waitJoined(room, b.userID)

	alice.command(room, b.userID, `!agent schedule "0 9 * * 1" post the weekly digest`, "Scheduled task #")
	alice.command(room, b.userID, "!agent schedule list", "post the weekly digest")

	scheds, err := b.bot.Store().ListSchedules(context.Background(), string(room))
	if err != nil || len(scheds) != 1 {
		t.Fatalf("schedules: %v %v", scheds, err)
	}
	go func() { _ = b.bot.RunScheduleNow(context.Background(), room, scheds[0].ID) }()
	header := alice.waitFor(60*time.Second, "schedule header", func(evt *event.Event) bool {
		return evt.RoomID == room && evt.Sender == b.userID && strings.Contains(evt.Content.AsMessage().Body, fmt.Sprintf("Scheduled task #%d:", scheds[0].ID))
	})
	alice.waitReply(room, b.userID, header.ID, "Weekly digest: 3 decisions", 60*time.Second)
	if p := b.api.Requests()[0].LastUserText(); !strings.Contains(p, "scheduled task created by "+string(alice.cli.UserID)) {
		t.Fatalf("prompt context: %s", p)
	}
}
