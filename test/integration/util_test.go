//go:build integration

package integration

import (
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
