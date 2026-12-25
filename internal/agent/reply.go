package agent

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/Edu963/kith/internal/matrix"
)

// minFirstPost is the minimum length of streamed text before the reply is
// first posted.
const minFirstPost = 60

// replyStreamer turns streamed model text into one chat message: it posts the
// message when the first text arrives and then edits it (m.replace) at most
// once per interval. The final text is always written by finish.
type replyStreamer struct {
	chat       matrix.Chat
	room       id.RoomID
	threadRoot id.EventID
	replyTo    id.EventID
	interval   time.Duration
	log        *slog.Logger
	// transform is applied to text before display (e.g. PII restore).
	transform func(string) string

	mu      sync.Mutex
	text    strings.Builder // current turn's text
	dirty   bool
	sent    string     // last text written to the chat
	eventID id.EventID // the reply message, once posted
	wake    chan struct{}
	done    chan struct{}
	stopped chan struct{}
	edits   int
}

func newReplyStreamer(ctx context.Context, chat matrix.Chat, room id.RoomID, threadRoot, replyTo id.EventID, interval time.Duration, log *slog.Logger) *replyStreamer {
	if interval <= 0 {
		interval = 1500 * time.Millisecond
	}
	s := &replyStreamer{
		chat: chat, room: room, threadRoot: threadRoot, replyTo: replyTo, interval: interval, log: log,
		transform: func(s string) string { return s },
		wake:      make(chan struct{}, 1), done: make(chan struct{}), stopped: make(chan struct{}),
	}
	go s.loop(ctx)
	return s
}

// onText receives a streamed delta.
func (s *replyStreamer) onText(delta string) {
	s.mu.Lock()
	s.text.WriteString(delta)
	s.dirty = true
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// newTurn starts a new model turn: the next turn's text replaces this one's
// (a short preamble before a tool call is superseded by the answer).
func (s *replyStreamer) newTurn() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.text.Reset()
	s.dirty = false
}

func (s *replyStreamer) loop(ctx context.Context) {
	defer close(s.stopped)
	var last time.Time
	for {
		select {
		case <-s.done:
			return
		case <-ctx.Done():
			return
		case <-s.wake:
		}
		if wait := s.interval - time.Since(last); wait > 0 && !last.IsZero() {
			select {
			case <-s.done:
				return
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
		s.flush(ctx, false)
		last = time.Now()
	}
}

// flush writes the current text if it changed. With final, a trailing
// "typing" marker is not added.
func (s *replyStreamer) flush(ctx context.Context, final bool) {
	s.flushText(ctx, final, true)
}

// flushText is flush; with transform false the text is already display-ready.
func (s *replyStreamer) flushText(ctx context.Context, final, transform bool) {
	s.mu.Lock()
	if !s.dirty && !final {
		s.mu.Unlock()
		return
	}
	raw := strings.TrimSpace(s.text.String())
	s.dirty = false
	s.mu.Unlock()
	text := raw
	if transform {
		text = s.transform(raw) // may call the PII sidecar: outside the lock
	}
	s.mu.Lock()
	display := text
	if !final && display != "" {
		display += " …"
	}
	if display == "" || display == s.sent {
		s.mu.Unlock()
		return
	}
	// Don't post a tiny preamble ("Let me check…") that a tool call is about
	// to supersede; wait until the text is substantial or final.
	if s.eventID == "" && !final && len([]rune(text)) < minFirstPost {
		s.dirty = true
		s.mu.Unlock()
		return
	}
	eventID := s.eventID
	s.mu.Unlock()

	out := matrix.Outgoing{Markdown: display, ThreadRoot: s.threadRoot, ReplyTo: s.replyTo}
	if eventID == "" {
		evt, err := s.chat.Send(ctx, s.room, out)
		if err != nil {
			s.log.Warn("send reply failed", "err", err)
			return
		}
		s.mu.Lock()
		s.eventID = evt
		s.sent = display
		s.mu.Unlock()
		return
	}
	if err := s.chat.Edit(ctx, s.room, eventID, out); err != nil {
		s.log.Warn("edit reply failed", "err", err)
		return
	}
	s.mu.Lock()
	s.sent = display
	s.edits++
	s.mu.Unlock()
}

// finish stops streaming and writes text as the final reply. text is
// display-ready (already restored), so transform is not applied to it again.
// If text is empty, whatever was streamed in the current turn is transformed
// and finalised.
func (s *replyStreamer) finish(ctx context.Context, text string) id.EventID {
	close(s.done)
	<-s.stopped
	s.mu.Lock()
	if text != "" {
		s.text.Reset()
		s.text.WriteString(text)
	}
	s.dirty = true
	s.mu.Unlock()
	s.flushText(ctx, true, text == "")
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.eventID
}
