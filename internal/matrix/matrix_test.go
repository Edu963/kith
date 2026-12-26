package matrix

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

const bot = id.UserID("@kith:example.org")

func TestMentionsUser(t *testing.T) {
	cases := []struct {
		name    string
		content event.MessageEventContent
		want    bool
	}{
		{"intentional mention", event.MessageEventContent{Body: "hey", Mentions: &event.Mentions{UserIDs: []id.UserID{bot}}}, true},
		{"intentional mention of someone else", event.MessageEventContent{Body: "kith hey", Mentions: &event.Mentions{UserIDs: []id.UserID{"@bob:x"}}}, false},
		{"pill link", event.MessageEventContent{Body: "kith: hi", FormattedBody: `<a href="https://matrix.to/#/@kith:example.org">kith</a>: hi`}, true},
		{"raw user id", event.MessageEventContent{Body: "@kith:example.org do it"}, true},
		{"legacy display name", event.MessageEventContent{Body: "Kith, what's up?"}, true},
		{"display name inside word", event.MessageEventContent{Body: "the kithara is an instrument"}, false},
		{"no mention", event.MessageEventContent{Body: "hello world"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.content
			if got := MentionsUser(&c, bot, "kith"); got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}

func TestHistoryCache(t *testing.T) {
	h := newHistoryCache(3)
	room := id.RoomID("!r:x")
	base := time.Now()
	for i, body := range []string{"a", "b", "c", "d"} {
		h.add(room, HistoryEntry{EventID: id.EventID(body), Body: body, Timestamp: base.Add(time.Duration(i) * time.Second)})
	}
	got := h.recent(room, 10, nil)
	if len(got) != 3 || got[0].Body != "b" || got[2].Body != "d" {
		t.Fatalf("ring buffer/order wrong: %+v", got)
	}
	// Out-of-order insert is re-sorted.
	h.add(room, HistoryEntry{EventID: "early", Body: "early", Timestamp: base.Add(1500 * time.Millisecond)})
	got = h.recent(room, 10, nil)
	if got[0].Body != "early" && got[1].Body != "early" {
		t.Fatalf("out-of-order insert not sorted: %+v", got)
	}
	h.edit(room, "d", "d2")
	if e, ok := h.get(room, "d"); !ok || e.Body != "d2" {
		t.Fatalf("edit not applied")
	}
	if !h.markBackfilled(room) || h.markBackfilled(room) {
		t.Fatalf("markBackfilled should be true once")
	}
	last := h.recent(room, 1, func(e HistoryEntry) bool { return e.Body != "d2" })
	if len(last) != 1 || last[0].Body != "c" {
		t.Fatalf("filtered recent = %+v", last)
	}
}

func TestInvitePolicy(t *testing.T) {
	c := &Client{cli: &mautrix.Client{UserID: bot}}
	c.opts.InvitePolicy = "same_server"
	if !c.inviteAllowed("@alice:example.org") || c.inviteAllowed("@mallory:evil.org") {
		t.Fatal("same_server policy wrong")
	}
	c.opts.InvitePolicy = "list"
	c.opts.AllowedInviters = []string{"@mallory:evil.org"}
	if c.inviteAllowed("@alice:example.org") || !c.inviteAllowed("@mallory:evil.org") {
		t.Fatal("list policy wrong")
	}
	c.opts.InvitePolicy = "any"
	if !c.inviteAllowed("@anyone:anywhere") {
		t.Fatal("any policy wrong")
	}
}

func msgEvent(id_ string) *event.Event {
	return &event.Event{ID: id.EventID(id_), Type: event.EventMessage}
}

func TestFilterOldEvents(t *testing.T) {
	c := &Client{cli: &mautrix.Client{UserID: bot}}
	sk := ""
	powerLevels := &event.Event{ID: "$pl", Type: event.StatePowerLevels, StateKey: &sk}
	botKey := string(bot)
	join := &event.Event{ID: "$join", Type: event.StateMember, StateKey: &botKey,
		Content: event.Content{Raw: map[string]any{"membership": "join"}}}

	// Initial sync: drop every non-state timeline event.
	resp := &mautrix.RespSync{}
	resp.Rooms.Join = map[id.RoomID]*mautrix.SyncJoinedRoom{
		"!a:x": {Timeline: mautrix.SyncTimeline{SyncEventsList: mautrix.SyncEventsList{Events: []*event.Event{msgEvent("$old"), powerLevels}}}},
	}
	c.filterOldEvents(context.Background(), resp, "")
	if evs := resp.Rooms.Join["!a:x"].Timeline.Events; len(evs) != 1 || evs[0].ID != "$pl" {
		t.Fatalf("initial sync filter: %v", evs)
	}

	// Later sync containing our join: drop history before the join, keep after.
	resp.Rooms.Join = map[id.RoomID]*mautrix.SyncJoinedRoom{
		"!b:x": {Timeline: mautrix.SyncTimeline{SyncEventsList: mautrix.SyncEventsList{Events: []*event.Event{msgEvent("$before"), join, msgEvent("$after")}}}},
		"!c:x": {Timeline: mautrix.SyncTimeline{SyncEventsList: mautrix.SyncEventsList{Events: []*event.Event{msgEvent("$normal")}}}},
	}
	c.filterOldEvents(context.Background(), resp, "s1")
	var ids []id.EventID
	for _, e := range resp.Rooms.Join["!b:x"].Timeline.Events {
		ids = append(ids, e.ID)
	}
	if len(ids) != 2 || ids[0] != "$join" || ids[1] != "$after" {
		t.Fatalf("join filter: %v", ids)
	}
	if len(resp.Rooms.Join["!c:x"].Timeline.Events) != 1 {
		t.Fatalf("unrelated room was filtered")
	}
}

func TestRenderAlwaysSetsMentions(t *testing.T) {
	c := render(Outgoing{Markdown: "hello @room **bold**", Notice: true})
	if c.Mentions == nil || len(c.Mentions.UserIDs) != 0 || c.Mentions.Room {
		t.Fatalf("mentions must be explicit and empty: %+v", c.Mentions)
	}
	if c.MsgType != event.MsgNotice || c.FormattedBody == "" {
		t.Fatalf("render: %+v", c)
	}
	raw := render(Outgoing{Markdown: "<script>alert(1)</script>"})
	if strings.Contains(raw.FormattedBody, "<script>") {
		t.Fatalf("raw HTML must not pass through: %q", raw.FormattedBody)
	}
}

func TestHistoryCacheFailedBackfillCanRetry(t *testing.T) {
	h := newHistoryCache(3)
	room := id.RoomID("!r:x")
	if !h.markBackfilled(room) {
		t.Fatal("first mark")
	}
	h.unmarkBackfilled(room)
	if !h.markBackfilled(room) {
		t.Fatal("a failed backfill must be retried")
	}
}

func TestHistoryCacheTrimDropsReferences(t *testing.T) {
	h := newHistoryCache(2)
	room := id.RoomID("!r:x")
	base := time.Now()
	for i, body := range []string{"a", "b", "c", "d", "e"} {
		h.add(room, HistoryEntry{EventID: id.EventID(body), Body: body, Timestamp: base.Add(time.Duration(i) * time.Second)})
	}
	list := h.rooms[room]
	if len(list) != 2 || list[0].Body != "d" || list[1].Body != "e" {
		t.Fatalf("kept %+v", list)
	}
	for _, e := range list[len(list):cap(list)] {
		if e.Body != "" {
			t.Fatalf("dropped entry %q still referenced by the backing array", e.Body)
		}
	}
}

func TestEventSetIsBounded(t *testing.T) {
	s := newEventSet(3)
	for _, e := range []id.EventID{"$1", "$2", "$3", "$2", "$4"} {
		s.add(e)
	}
	if s.has("$1") || !s.has("$2") || !s.has("$3") || !s.has("$4") || len(s.items) != 3 {
		t.Fatalf("items = %v", s.items)
	}
	var nilSet *eventSet
	if nilSet.has("$1") {
		t.Fatal("nil set must be empty")
	}
}

func TestZerologBridgeDowngradesRequestCanceledOnlyAfterShutdown(t *testing.T) {
	canceled := []byte(`{"level":"warn","method":"GET","url":"http://synapse:8008/_matrix/client/v3/sync?timeout=30000","message":"Request canceled"}`)
	failed := []byte(`{"level":"warn","method":"GET","message":"Request parsing failed"}`)

	logAt := func(ctx context.Context, line []byte, level slog.Level) string {
		var buf bytes.Buffer
		log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: level}))
		if _, err := (zerologBridge{log: log.With("component", "mautrix"), runCtx: ctx}).Write(line); err != nil {
			t.Fatalf("write: %v", err)
		}
		return buf.String()
	}

	running := context.Background()
	if out := logAt(running, canceled, slog.LevelDebug); !strings.Contains(out, "level=WARN") || !strings.Contains(out, "Request canceled") {
		t.Errorf("while running, Request canceled should stay a warning, got %q", out)
	}

	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	if out := logAt(stopped, canceled, slog.LevelDebug); !strings.Contains(out, "level=DEBUG") || strings.Contains(out, "level=WARN") {
		t.Errorf("after shutdown, Request canceled should be debug, got %q", out)
	}
	if out := logAt(stopped, canceled, slog.LevelInfo); out != "" {
		t.Errorf("after shutdown at info level, Request canceled should not be logged, got %q", out)
	}
	if out := logAt(stopped, failed, slog.LevelDebug); !strings.Contains(out, "level=WARN") {
		t.Errorf("after shutdown, other warnings should stay warnings, got %q", out)
	}
	if out := logAt(nil, canceled, slog.LevelDebug); !strings.Contains(out, "level=WARN") {
		t.Errorf("without a run context, Request canceled should stay a warning, got %q", out)
	}
}

func TestNewZerologKeepsRequestCanceledWarningUntilContextEnds(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, cancel := context.WithCancel(context.Background())
	zl := newZerolog(log, ctx)

	zl.Warn().Str("method", "GET").Msg("Request canceled")
	if !strings.Contains(buf.String(), "level=WARN") {
		t.Fatalf("before shutdown: got %q", buf.String())
	}
	buf.Reset()
	cancel()
	zl.Warn().Str("method", "GET").Msg("Request canceled")
	if buf.Len() != 0 {
		t.Fatalf("after shutdown at info level: got %q", buf.String())
	}
}
