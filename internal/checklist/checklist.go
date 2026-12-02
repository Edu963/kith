// Package checklist maintains the live status message for multi-step tasks:
// one message in the thread, edited in place (m.replace) as steps progress.
package checklist

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"maunium.net/go/mautrix/id"

	"github.com/Edu963/kith/internal/matrix"
)

// Status of a step.
type Status string

// Step statuses (the values the model uses in update_checklist).
const (
	Pending    Status = "pending"
	InProgress Status = "in_progress"
	Done       Status = "done"
	Failed     Status = "failed"
	Skipped    Status = "skipped"
)

// ParseStatus maps model-supplied strings onto a Status.
func ParseStatus(s string) Status {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "in_progress", "in-progress", "running", "active":
		return InProgress
	case "done", "completed", "complete", "ok":
		return Done
	case "failed", "error":
		return Failed
	case "skipped", "cancelled", "canceled":
		return Skipped
	default:
		return Pending
	}
}

func (s Status) icon() string {
	switch s {
	case InProgress:
		return "⏳"
	case Done:
		return "✅"
	case Failed:
		return "❌"
	case Skipped:
		return "⏭️"
	default:
		return "☐"
	}
}

// Step is one line of the checklist.
type Step struct {
	Title  string
	Status Status
	Detail string
}

// Tracker owns one status message.
type Tracker struct {
	chat       matrix.Chat
	room       id.RoomID
	threadRoot id.EventID
	log        *slog.Logger

	mu       sync.Mutex
	header   string
	plan     []Step // set by the model (update_checklist)
	activity []Step // tool calls, appended by kith
	eventID  id.EventID
	rendered string
	edits    int
}

// New creates a tracker. Nothing is posted until the first Flush with steps.
func New(chat matrix.Chat, room id.RoomID, threadRoot id.EventID, log *slog.Logger) *Tracker {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Tracker{chat: chat, room: room, threadRoot: threadRoot, log: log, header: "Working on it"}
}

// MaxSteps bounds the plan size the model can set.
const MaxSteps = 15

// SetPlan replaces the model's plan.
func (t *Tracker) SetPlan(steps []Step) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(steps) > MaxSteps {
		steps = steps[:MaxSteps]
	}
	t.plan = make([]Step, 0, len(steps))
	for _, s := range steps {
		title := strings.TrimSpace(strings.ReplaceAll(s.Title, "\n", " "))
		if len(title) > 200 {
			title = title[:200] + "…"
		}
		if title != "" {
			t.plan = append(t.plan, Step{Title: title, Status: s.Status, Detail: s.Detail})
		}
	}
}

// AddActivity appends a kith-managed step and returns its index.
func (t *Tracker) AddActivity(title string, status Status) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.activity = append(t.activity, Step{Title: title, Status: status})
	return len(t.activity) - 1
}

// UpdateActivity changes a kith-managed step.
func (t *Tracker) UpdateActivity(i int, status Status, detail string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if i >= 0 && i < len(t.activity) {
		t.activity[i].Status = status
		t.activity[i].Detail = detail
	}
}

// Active reports whether the checklist has anything to show.
func (t *Tracker) Active() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.plan)+len(t.activity) > 0
}

// Finish marks remaining work and sets the header. With ok, in-progress
// steps become done; otherwise they become failed. Pending steps stay as
// they are (they were not reached).
func (t *Tracker) Finish(ok bool, header string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, list := range [][]Step{t.plan, t.activity} {
		for i := range list {
			if list[i].Status == InProgress {
				if ok {
					list[i].Status = Done
				} else {
					list[i].Status = Failed
				}
			}
		}
	}
	t.header = header
}

// Render returns the Markdown for the current state.
func (t *Tracker) Render() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.renderLocked()
}

func (t *Tracker) renderLocked() string {
	var b strings.Builder
	fmt.Fprintf(&b, "**%s**\n\n", t.header)
	for _, s := range append(append([]Step(nil), t.plan...), t.activity...) {
		fmt.Fprintf(&b, "%s %s", s.Status.icon(), s.Title)
		if s.Detail != "" {
			fmt.Fprintf(&b, " — _%s_", s.Detail)
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// Flush posts the status message, or edits it if the content changed.
func (t *Tracker) Flush(ctx context.Context) {
	t.mu.Lock()
	if len(t.plan)+len(t.activity) == 0 {
		t.mu.Unlock()
		return
	}
	text := t.renderLocked()
	if text == t.rendered {
		t.mu.Unlock()
		return
	}
	eventID := t.eventID
	t.mu.Unlock()

	out := matrix.Outgoing{Markdown: text, Notice: true, ThreadRoot: t.threadRoot}
	if eventID == "" {
		evt, err := t.chat.Send(ctx, t.room, out)
		if err != nil {
			t.log.Warn("post checklist failed", "err", err)
			return
		}
		t.mu.Lock()
		t.eventID, t.rendered = evt, text
		t.mu.Unlock()
		return
	}
	if err := t.chat.Edit(ctx, t.room, eventID, out); err != nil {
		t.log.Warn("edit checklist failed", "err", err)
		return
	}
	t.mu.Lock()
	t.rendered = text
	t.edits++
	t.mu.Unlock()
}

// EventID returns the status message's event ID ("" if never posted).
func (t *Tracker) EventID() id.EventID {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.eventID
}
