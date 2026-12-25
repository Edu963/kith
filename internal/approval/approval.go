// Package approval asks the room to approve a write-tool call with a
// reaction. ✅ from a member at or above the required power level approves;
// ❌ from any member denies; no decision before the timeout cancels.
package approval

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"maunium.net/go/mautrix/id"

	"github.com/Edu963/kith/internal/matrix"
)

// Outcome of an approval request.
type Outcome string

// Outcomes.
const (
	Approved  Outcome = "approved"
	Denied    Outcome = "denied"
	TimedOut  Outcome = "timeout"
	Cancelled Outcome = "cancelled"
)

// Decision is the result of Request.
type Decision struct {
	Outcome Outcome
	By      id.UserID
}

// Approved reports whether the call may run.
func (d Decision) Approved() bool { return d.Outcome == Approved }

// Ask describes what needs approval.
type Ask struct {
	Room       id.RoomID
	ThreadRoot id.EventID
	Requester  id.UserID
	Tool       string // "server/tool"
	Arguments  string // pretty-printed JSON
	MinLevel   int
	Timeout    time.Duration
}

// Registry tracks pending approvals.
type Registry struct {
	chat    matrix.Chat
	isAdmin func(id.UserID) bool
	log     *slog.Logger

	mu      sync.Mutex
	pending map[id.EventID]*pending
}

type pending struct {
	ask    Ask
	done   chan Decision
	warned map[id.UserID]bool
}

// New creates a registry. isAdmin reports global admins (may be nil).
func New(chat matrix.Chat, isAdmin func(id.UserID) bool, log *slog.Logger) *Registry {
	if isAdmin == nil {
		isAdmin = func(id.UserID) bool { return false }
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Registry{chat: chat, isAdmin: isAdmin, log: log, pending: map[id.EventID]*pending{}}
}

// Approve and deny reaction keys (variation selectors are stripped first).
var (
	approveKeys = map[string]bool{"✅": true, "✔": true, "☑": true, "👍": true}
	denyKeys    = map[string]bool{"❌": true, "✖": true, "🚫": true, "👎": true, "❎": true}
)

func normalizeKey(k string) string {
	return strings.TrimSpace(strings.NewReplacer("️", "", "︎", "").Replace(k))
}

// Request posts the approval prompt and blocks until a decision, the
// timeout, or ctx ends.
func (r *Registry) Request(ctx context.Context, ask Ask) (Decision, error) {
	if ask.Timeout <= 0 {
		ask.Timeout = 10 * time.Minute
	}
	evt, err := r.chat.Send(ctx, ask.Room, matrix.Outgoing{Markdown: promptText(ask, ""), Notice: true, ThreadRoot: ask.ThreadRoot})
	if err != nil {
		return Decision{Outcome: Cancelled}, fmt.Errorf("post approval request: %w", err)
	}
	p := &pending{ask: ask, done: make(chan Decision, 1), warned: map[id.UserID]bool{}}
	r.mu.Lock()
	r.pending[evt] = p
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.pending, evt)
		r.mu.Unlock()
	}()
	// Convenience buttons; the bot's own reactions never count.
	for _, k := range []string{"✅", "❌"} {
		if _, err := r.chat.React(ctx, ask.Room, evt, k); err != nil {
			r.log.Debug("add reaction button", "err", err)
		}
	}

	timer := time.NewTimer(ask.Timeout)
	defer timer.Stop()
	var d Decision
	select {
	case d = <-p.done:
	case <-timer.C:
		d = Decision{Outcome: TimedOut}
	case <-ctx.Done():
		d = Decision{Outcome: Cancelled}
	}
	status := map[Outcome]string{
		Approved:  fmt.Sprintf("✅ Approved by %s", d.By),
		Denied:    fmt.Sprintf("❌ Denied by %s", d.By),
		TimedOut:  fmt.Sprintf("⌛ Nobody approved within %s, so the call was cancelled", ask.Timeout.Round(time.Second)),
		Cancelled: "🚫 Cancelled (the task ended)",
	}[d.Outcome]
	if err := r.chat.Edit(context.WithoutCancel(ctx), ask.Room, evt, matrix.Outgoing{Markdown: promptText(ask, status), Notice: true, ThreadRoot: ask.ThreadRoot}); err != nil {
		r.log.Warn("update approval message", "err", err)
	}
	return d, nil
}

func promptText(ask Ask, status string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "🔐 **Approval needed:** `%s` (requested for %s)\n\n", ask.Tool, ask.Requester)
	if args := strings.TrimSpace(ask.Arguments); args != "" && args != "{}" {
		if len(args) > 1500 {
			args = args[:1500] + "\n… (truncated)"
		}
		fmt.Fprintf(&b, "```json\n%s\n```\n", strings.ReplaceAll(args, "```", "'''"))
	}
	if status != "" {
		b.WriteString(status)
		return b.String()
	}
	fmt.Fprintf(&b, "React ✅ to approve (power level ≥ %d) or ❌ to deny. Expires in %s.", ask.MinLevel, ask.Timeout.Round(time.Second))
	return b.String()
}

// HandleReaction processes a reaction; it returns true if the reaction
// targeted a pending approval.
func (r *Registry) HandleReaction(ctx context.Context, re *matrix.Reaction) bool {
	r.mu.Lock()
	p, ok := r.pending[re.Target]
	r.mu.Unlock()
	if !ok || re.RoomID != p.ask.Room || re.Sender == r.chat.BotUserID() {
		return ok
	}
	key := normalizeKey(re.Key)
	switch {
	case denyKeys[key]:
		// Anyone in the room may stop a write: denial is the safe direction.
		r.decide(p, Decision{Outcome: Denied, By: re.Sender})
	case approveKeys[key]:
		if !r.isAdmin(re.Sender) {
			level, err := r.chat.PowerLevel(ctx, re.RoomID, re.Sender)
			if err != nil {
				// Not the same as "too low": say so, and don't mark the user
				// as warned, so a real shortfall is still explained later.
				r.log.Warn("approval: power level lookup failed", "room_id", re.RoomID, "sender", re.Sender, "err", err)
				msg := fmt.Sprintf("%s: I couldn't check your power level to approve `%s` just now. Please react again in a moment.", re.Sender, p.ask.Tool)
				if _, serr := r.chat.Send(ctx, p.ask.Room, matrix.Outgoing{Markdown: msg, Notice: true, ThreadRoot: p.ask.ThreadRoot}); serr != nil {
					r.log.Debug("send approval lookup notice", "err", serr)
				}
				return true
			}
			if level < p.ask.MinLevel {
				r.warn(ctx, p, re.Sender, level)
				return true
			}
		}
		r.decide(p, Decision{Outcome: Approved, By: re.Sender})
	}
	return true
}

func (r *Registry) decide(p *pending, d Decision) {
	select {
	case p.done <- d:
	default: // already decided
	}
}

func (r *Registry) warn(ctx context.Context, p *pending, user id.UserID, level int) {
	r.mu.Lock()
	already := p.warned[user]
	p.warned[user] = true
	r.mu.Unlock()
	if already {
		return
	}
	msg := fmt.Sprintf("%s: approving `%s` needs power level %d in this room (you have %d).", user, p.ask.Tool, p.ask.MinLevel, max(level, 0))
	if _, err := r.chat.Send(ctx, p.ask.Room, matrix.Outgoing{Markdown: msg, Notice: true, ThreadRoot: p.ask.ThreadRoot}); err != nil {
		r.log.Debug("send approval warning", "err", err)
	}
}

// Pending returns the number of open approvals.
func (r *Registry) Pending() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.pending)
}
