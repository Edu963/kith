//go:build integration

package integration

import (
	"context"
	"strings"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

func countFrom(tc *testClient, room id.RoomID, sender id.UserID) int {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	n := 0
	for _, evt := range tc.events {
		if evt.RoomID == room && evt.Sender == sender && evt.Type == event.EventMessage {
			c := evt.Content.AsMessage()
			if c.RelatesTo != nil && c.RelatesTo.Type == event.RelReplace {
				continue
			}
			n++
		}
	}
	return n
}

func dumpFrom(tc *testClient, room id.RoomID, sender id.UserID) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	for _, evt := range tc.events {
		if evt.RoomID == room && evt.Sender == sender && evt.Type == event.EventMessage {
			tc.t.Logf("bot event %s body=%q encrypted=%v", evt.ID, evt.Content.AsMessage().Body, evt.Mautrix.WasEncrypted)
		}
	}
}

// waitReply waits for a bot reply in the thread whose latest (edited) body
// contains want, and returns that body.
func (tc *testClient) waitReply(room id.RoomID, bot id.UserID, root id.EventID, want string, timeout time.Duration) string {
	tc.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		tc.mu.Lock()
		var candidates []id.EventID
		for _, evt := range tc.events {
			if threadReply(room, bot, root, "")(evt) {
				candidates = append(candidates, evt.ID)
			}
		}
		tc.mu.Unlock()
		for _, c := range candidates {
			if body := tc.latestBody(c); strings.Contains(body, want) {
				return body
			}
		}
		if time.Now().After(deadline) {
			var bodies []string
			for _, c := range candidates {
				bodies = append(bodies, tc.latestBody(c))
			}
			tc.t.Fatalf("timed out waiting for reply containing %q; replies so far: %q", want, bodies)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func countEdits(tc *testClient, target id.EventID) int {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	n := 0
	for _, evt := range tc.events {
		if evt.Type != event.EventMessage {
			continue
		}
		if c := evt.Content.AsMessage(); c.RelatesTo != nil && c.RelatesTo.Type == event.RelReplace && c.RelatesTo.EventID == target {
			n++
		}
	}
	return n
}

// join makes the client join room.
func (tc *testClient) join(room id.RoomID) {
	tc.t.Helper()
	if _, err := tc.cli.JoinRoomByID(context.Background(), room); err != nil {
		tc.t.Fatalf("join: %v", err)
	}
}

// command sends a command and waits for the bot's notice replying to it.
func (tc *testClient) command(room id.RoomID, bot id.UserID, text, want string) string {
	tc.t.Helper()
	target := tc.say(room, text)
	evt := tc.waitFor(60*time.Second, "reply to "+text, func(evt *event.Event) bool {
		if evt.RoomID != room || evt.Sender != bot || evt.Type != event.EventMessage {
			return false
		}
		c := evt.Content.AsMessage()
		return c.MsgType == event.MsgNotice && c.RelatesTo != nil && c.RelatesTo.GetReplyTo() == target
	})
	body := evt.Content.AsMessage().Body
	if !strings.Contains(body, want) {
		tc.t.Fatalf("reply to %q = %q, want %q", text, body, want)
	}
	return body
}
