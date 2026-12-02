// Package matrix wraps mautrix-go: login, end-to-end encryption, the sync
// loop, event parsing and the send/edit/react operations kith needs.
package matrix

import (
	"context"
	"time"

	"maunium.net/go/mautrix/id"
)

// Message is a parsed, decrypted m.room.message.
type Message struct {
	RoomID      id.RoomID
	EventID     id.EventID
	Sender      id.UserID
	SenderName  string
	Body        string // plain text, reply fallback stripped
	ThreadRoot  id.EventID
	InReplyTo   id.EventID
	MentionsBot bool
	// RepliesToBot is set when the message is a direct (non-fallback) reply
	// to a message the bot sent.
	RepliesToBot bool
	IsNotice     bool
	Timestamp    time.Time
	Encrypted    bool
}

// Reaction is a parsed m.reaction.
type Reaction struct {
	RoomID    id.RoomID
	EventID   id.EventID
	Sender    id.UserID
	Target    id.EventID
	Key       string
	Timestamp time.Time
}

// Outgoing describes a message the bot sends.
type Outgoing struct {
	Markdown   string
	Notice     bool       // m.notice instead of m.text (status/system messages)
	ThreadRoot id.EventID // reply inside this thread
	ReplyTo    id.EventID // in-reply-to target (inside the thread when ThreadRoot is set)
	Mentions   []id.UserID
}

// HistoryEntry is one message in a room's recent history.
type HistoryEntry struct {
	EventID    id.EventID
	Sender     id.UserID
	SenderName string
	Body       string
	ThreadRoot id.EventID
	Timestamp  time.Time
	FromBot    bool
}

// Handler receives events from the sync loop. Implementations must return
// quickly; long work belongs in a goroutine.
type Handler interface {
	HandleMessage(ctx context.Context, m *Message)
	HandleReaction(ctx context.Context, r *Reaction)
}

// Chat is the subset of operations the rest of kith uses. It is an interface
// so the agent and commands can be unit-tested with a fake.
type Chat interface {
	BotUserID() id.UserID
	Send(ctx context.Context, room id.RoomID, out Outgoing) (id.EventID, error)
	Edit(ctx context.Context, room id.RoomID, target id.EventID, out Outgoing) error
	React(ctx context.Context, room id.RoomID, target id.EventID, key string) (id.EventID, error)
	PowerLevel(ctx context.Context, room id.RoomID, user id.UserID) (int, error)
	IsDirect(ctx context.Context, room id.RoomID) bool
	RoomHistory(ctx context.Context, room id.RoomID, limit int) []HistoryEntry
	ThreadHistory(ctx context.Context, room id.RoomID, root id.EventID, limit int) []HistoryEntry
	SetTyping(ctx context.Context, room id.RoomID, typing bool)
}
