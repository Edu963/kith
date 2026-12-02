package approval

import (
	"context"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/Edu963/kith/internal/matrix"
	"github.com/Edu963/kith/internal/testutil/fakechat"
)

const room = id.RoomID("!r:x")

func setup() (*Registry, *fakechat.Chat) {
	chat := fakechat.New("@kith:x")
	chat.Levels["@mod:x"] = 50
	chat.Levels["@bob:x"] = 0
	return New(chat, func(u id.UserID) bool { return u == "@root:x" }, nil), chat
}

// start runs Request in the background and returns the prompt event and the result channel.
func start(t *testing.T, r *Registry, chat *fakechat.Chat, timeout time.Duration) (id.EventID, chan Decision) {
	t.Helper()
	out := make(chan Decision, 1)
	go func() {
		d, err := r.Request(context.Background(), Ask{Room: room, ThreadRoot: "$root", Requester: "@alice:x", Tool: "gh/create_issue", Arguments: `{"title":"x"}`, MinLevel: 50, Timeout: timeout})
		if err != nil {
			t.Error(err)
		}
		out <- d
	}()
	var evt id.EventID
	if !chat.WaitFor(2*time.Second, func(s []fakechat.Sent) bool {
		for _, m := range s {
			if strings.Contains(m.Body, "Approval needed") {
				evt = m.ID
			}
		}
		return evt != "" && r.Pending() == 1
	}) {
		t.Fatal("approval prompt not posted")
	}
	return evt, out
}

func react(r *Registry, evt id.EventID, sender id.UserID, key string) bool {
	return r.HandleReaction(context.Background(), &matrix.Reaction{RoomID: room, EventID: "$re", Sender: sender, Target: evt, Key: key})
}

func wait(t *testing.T, ch chan Decision) Decision {
	t.Helper()
	select {
	case d := <-ch:
		return d
	case <-time.After(3 * time.Second):
		t.Fatal("no decision")
		return Decision{}
	}
}

func finalBody(chat *fakechat.Chat, evt id.EventID) string {
	for _, m := range chat.Sent() {
		if m.ID == evt {
			return m.Body
		}
	}
	return ""
}

func TestApproveByPowerLevel(t *testing.T) {
	r, chat := setup()
	evt, ch := start(t, r, chat, time.Minute)
	if !strings.Contains(finalBody(chat, evt), "```json\n{\"title\":\"x\"}") || !strings.Contains(finalBody(chat, evt), "power level ≥ 50") {
		t.Fatalf("prompt = %q", finalBody(chat, evt))
	}
	react(r, evt, "@kith:x", "✅")     // bot's own reaction: ignored
	react(r, evt, "@bob:x", "✅")      // too low: ignored, warned once
	react(r, evt, "@bob:x", "✅")      // no second warning
	react(r, "$other", "@mod:x", "✅") // other event: ignored
	select {
	case d := <-ch:
		t.Fatalf("decided too early: %+v", d)
	case <-time.After(50 * time.Millisecond):
	}
	react(r, evt, "@mod:x", "✅️")
	d := wait(t, ch)
	if !d.Approved() || d.By != "@mod:x" {
		t.Fatalf("decision %+v", d)
	}
	if !strings.Contains(finalBody(chat, evt), "✅ Approved by @mod:x") {
		t.Fatalf("final = %q", finalBody(chat, evt))
	}
	warnings := 0
	reactions := 0
	for _, m := range chat.Sent() {
		if strings.Contains(m.Body, "needs power level 50") {
			warnings++
		}
		if m.Reaction != "" {
			reactions++
		}
	}
	if warnings != 1 || reactions != 2 {
		t.Fatalf("warnings=%d bot reactions=%d", warnings, reactions)
	}
	if r.Pending() != 0 {
		t.Fatal("pending not cleaned up")
	}
}

func TestAnyMemberCanDeny(t *testing.T) {
	r, chat := setup()
	evt, ch := start(t, r, chat, time.Minute)
	react(r, evt, "@bob:x", "👎")
	if d := wait(t, ch); d.Outcome != Denied || d.By != "@bob:x" {
		t.Fatalf("decision %+v", d)
	}
	if !strings.Contains(finalBody(chat, evt), "❌ Denied by @bob:x") {
		t.Fatal("prompt not updated")
	}
}

func TestGlobalAdminApproves(t *testing.T) {
	r, chat := setup()
	evt, ch := start(t, r, chat, time.Minute)
	react(r, evt, "@root:x", "✔️")
	if d := wait(t, ch); !d.Approved() {
		t.Fatalf("decision %+v", d)
	}
}

func TestTimeoutCancels(t *testing.T) {
	r, chat := setup()
	evt, ch := start(t, r, chat, 150*time.Millisecond)
	if d := wait(t, ch); d.Outcome != TimedOut {
		t.Fatalf("decision %+v", d)
	}
	if !strings.Contains(finalBody(chat, evt), "Nobody approved") {
		t.Fatal("timeout not shown")
	}
	// A late approval does nothing.
	if react(r, evt, "@mod:x", "✅") {
		t.Fatal("late reaction should not match a pending approval")
	}
}

func TestContextCancel(t *testing.T) {
	r, chat := setup()
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan Decision, 1)
	go func() {
		d, _ := r.Request(ctx, Ask{Room: room, Tool: "a/b", MinLevel: 50, Timeout: time.Minute})
		out <- d
	}()
	chat.WaitFor(time.Second, func([]fakechat.Sent) bool { return r.Pending() == 1 })
	cancel()
	if d := wait(t, out); d.Outcome != Cancelled {
		t.Fatalf("decision %+v", d)
	}
}
