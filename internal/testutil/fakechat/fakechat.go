// Package fakechat is an in-memory matrix.Chat for unit tests.
package fakechat

import (
	"context"
	"fmt"
	"sync"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/Edu963/kith/internal/matrix"
)

// Sent is one message posted by the bot, with its edits applied.
type Sent struct {
	ID       id.EventID
	Room     id.RoomID
	Out      matrix.Outgoing // the original send
	Body     string          // latest body (after edits)
	Edits    []string
	Reaction string // for React calls
	Target   id.EventID
}

// Chat implements matrix.Chat in memory.
type Chat struct {
	mu      sync.Mutex
	bot     id.UserID
	n       int
	sent    []*Sent
	byID    map[id.EventID]*Sent
	Levels  map[id.UserID]int
	Direct  map[id.RoomID]bool
	History map[id.RoomID][]matrix.HistoryEntry
	// FailSend makes Send/Edit fail (for error-path tests).
	FailSend bool
	notify   chan struct{}
}

// New returns an empty fake for bot.
func New(bot id.UserID) *Chat {
	return &Chat{bot: bot, byID: map[id.EventID]*Sent{}, Levels: map[id.UserID]int{}, Direct: map[id.RoomID]bool{},
		History: map[id.RoomID][]matrix.HistoryEntry{}, notify: make(chan struct{}, 100)}
}

func (c *Chat) BotUserID() id.UserID { return c.bot }

func (c *Chat) nextID() id.EventID {
	c.n++
	return id.EventID(fmt.Sprintf("$fake%d", c.n))
}

func (c *Chat) signal() {
	select {
	case c.notify <- struct{}{}:
	default:
	}
}

func (c *Chat) Send(_ context.Context, room id.RoomID, out matrix.Outgoing) (id.EventID, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.FailSend {
		return "", fmt.Errorf("send failed")
	}
	s := &Sent{ID: c.nextID(), Room: room, Out: out, Body: out.Markdown}
	c.sent = append(c.sent, s)
	c.byID[s.ID] = s
	c.History[room] = append(c.History[room], matrix.HistoryEntry{EventID: s.ID, Sender: c.bot, Body: out.Markdown, ThreadRoot: out.ThreadRoot, Timestamp: time.Now(), FromBot: true})
	c.signal()
	return s.ID, nil
}

func (c *Chat) Edit(_ context.Context, _ id.RoomID, target id.EventID, out matrix.Outgoing) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.FailSend {
		return fmt.Errorf("edit failed")
	}
	s, ok := c.byID[target]
	if !ok {
		return fmt.Errorf("edit of unknown event %s", target)
	}
	s.Body = out.Markdown
	s.Edits = append(s.Edits, out.Markdown)
	c.signal()
	return nil
}

func (c *Chat) React(_ context.Context, room id.RoomID, target id.EventID, key string) (id.EventID, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := &Sent{ID: c.nextID(), Room: room, Reaction: key, Target: target}
	c.sent = append(c.sent, s)
	c.signal()
	return s.ID, nil
}

func (c *Chat) PowerLevel(_ context.Context, _ id.RoomID, user id.UserID) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Levels[user], nil
}

func (c *Chat) IsDirect(_ context.Context, room id.RoomID) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Direct[room]
}

func (c *Chat) RoomHistory(_ context.Context, room id.RoomID, limit int) []matrix.HistoryEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	h := c.History[room]
	if len(h) > limit {
		h = h[len(h)-limit:]
	}
	return append([]matrix.HistoryEntry(nil), h...)
}

func (c *Chat) ThreadHistory(_ context.Context, room id.RoomID, root id.EventID, limit int) []matrix.HistoryEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []matrix.HistoryEntry
	for _, e := range c.History[room] {
		if e.EventID == root || e.ThreadRoot == root {
			out = append(out, e)
		}
	}
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

func (c *Chat) SetTyping(context.Context, id.RoomID, bool) {}

// AddHistory appends a message from someone in a room.
func (c *Chat) AddHistory(room id.RoomID, e matrix.HistoryEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now()
	}
	c.History[room] = append(c.History[room], e)
}

// Sent returns copies of everything the bot posted (messages and reactions).
func (c *Chat) Sent() []Sent {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Sent, len(c.sent))
	for i, s := range c.sent {
		out[i] = *s
		out[i].Edits = append([]string(nil), s.Edits...)
	}
	return out
}

// Messages returns only messages (not reactions) in room.
func (c *Chat) Messages(room id.RoomID) []Sent {
	var out []Sent
	for _, s := range c.Sent() {
		if s.Room == room && s.Reaction == "" {
			out = append(out, s)
		}
	}
	return out
}

// WaitFor polls until pred holds or the timeout expires.
func (c *Chat) WaitFor(timeout time.Duration, pred func([]Sent) bool) bool {
	deadline := time.After(timeout)
	for {
		if pred(c.Sent()) {
			return true
		}
		select {
		case <-c.notify:
		case <-time.After(20 * time.Millisecond):
		case <-deadline:
			return false
		}
	}
}

var _ matrix.Chat = (*Chat)(nil)
