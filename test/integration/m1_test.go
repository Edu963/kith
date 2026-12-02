//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"maunium.net/go/mautrix/id"
)

func TestEchoInThread(t *testing.T) {
	e := newEnv(t)
	b := e.startBot(t, nil)
	alice := e.newClient(t, "alice")

	for _, encrypted := range []bool{false, true} {
		name := "plaintext"
		if encrypted {
			name = "encrypted"
		}
		t.Run(name, func(t *testing.T) {
			room := alice.createRoom(encrypted, b.userID)
			alice.waitJoined(room, b.userID)
			trigger := alice.mention(room, b.userID, "hello there")
			reply := alice.waitFor(60*time.Second, "echo reply in thread", threadReply(room, b.userID, trigger, "hello there"))
			if encrypted && !reply.Mautrix.WasEncrypted {
				t.Fatalf("reply in encrypted room was not encrypted")
			}
			// A message without a mention must not trigger a reply.
			alice.say(room, "just chatting, no mention")
			time.Sleep(3 * time.Second)
			if n := countFrom(alice, room, b.userID); n != 1 {
				dumpFrom(alice, room, b.userID)
				t.Fatalf("expected exactly 1 bot message, got %d", n)
			}
		})
	}
}

func TestDirectMessageTriggersWithoutMention(t *testing.T) {
	e := newEnv(t)
	b := e.startBot(t, nil)
	alice := e.newClient(t, "alice")
	room := alice.createRoomOpts(true, true, b.userID)
	alice.waitJoined(room, b.userID)
	trigger := alice.say(room, "ping in a DM")
	alice.waitFor(60*time.Second, "DM reply", threadReply(room, b.userID, trigger, "ping in a DM"))
}

// The bot cross-signs its own device on first start, and after a restart it
// reuses the same device (and therefore the same Olm identity).
func TestCrossSigningAndRestart(t *testing.T) {
	e := newEnv(t)
	acct := e.newBotAccount(t)
	b := e.startBotAs(t, acct, nil)
	device := b.bot.Chat().DeviceID()

	alice := e.newClient(t, "alice")
	mach := alice.crypto().Machine()
	ctx := context.Background()
	devices, err := mach.FetchKeys(ctx, []id.UserID{b.userID}, true)
	if err != nil {
		t.Fatal(err)
	}
	dev := devices[b.userID][device]
	if dev == nil {
		t.Fatalf("bot device %s not found", device)
	}
	if trust, _ := mach.ResolveTrustContext(ctx, dev); trust < id.TrustStateCrossSignedTOFU {
		t.Fatalf("bot device trust = %s, want cross-signed", trust)
	}

	b.stop()
	b2 := e.startBotAs(t, acct, nil)
	if got := b2.bot.Chat().DeviceID(); got != device {
		t.Fatalf("device changed across restart: %s → %s", device, got)
	}
	room := alice.createRoom(true, b2.userID)
	alice.waitJoined(room, b2.userID)
	trigger := alice.mention(room, b2.userID, "after restart")
	alice.waitFor(60*time.Second, "reply after restart", threadReply(room, b2.userID, trigger, "after restart"))
}
