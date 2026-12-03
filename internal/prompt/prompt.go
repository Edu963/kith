// Package prompt assembles model requests from room context. Everything that
// comes from the room (history, memory, tool output) is wrapped as untrusted
// data inside blocks tagged with a per-request random nonce, so content cannot
// forge the closing tag and "escape" into instructions.
package prompt

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Edu963/kith/internal/store"
)

// Message is one room or thread message.
type Message struct {
	ID         string
	Sender     string
	SenderName string
	Body       string
	At         time.Time
	FromBot    bool
}

// LinkedMemory is memory from a room an admin linked to this one.
type LinkedMemory struct {
	RoomID string
	Items  []store.MemoryItem
}

// Input is everything the builder needs.
type Input struct {
	BotName       string
	BotUserID     string
	RoomID        string
	Trigger       string // mention, dm, ambient, schedule
	Requester     string
	RequesterName string
	Request       string
	Now           time.Time

	Memory        []store.MemoryItem
	Linked        []LinkedMemory
	Thread        []Message // thread messages (oldest first), excluding the request
	Room          []Message // recent room messages (oldest first), excluding thread and request
	HistoryBudget int       // tokens for thread+room history
	MemoryBudget  int       // tokens for memory

	OperatorInstructions string // from agent.system_prompt_file
	PoweredBy            string // "Claude" or the self-hosted model name; "" omits it
	NoChecklist          bool   // the update_checklist tool is not offered
	RoomInstructions     string // room addendum set by admins
	HasTools             bool
}

// Built is the assembled prompt.
type Built struct {
	System   string
	User     string
	Nonce    string
	Included int // history messages included
	Dropped  int // history messages dropped for budget
}

// MaxMessageChars bounds any single history message.
const MaxMessageChars = 4000

// EstimateTokens is a deliberately conservative estimate (≈3 bytes/token).
func EstimateTokens(s string) int { return len(s)/3 + 1 }

// NewNonce returns a random tag suffix.
func NewNonce() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Build assembles the system prompt and the first user message.
func Build(in Input) Built {
	nonce := NewNonce()
	return BuildWithNonce(in, nonce)
}

// BuildWithNonce is Build with a fixed nonce (tests).
func BuildWithNonce(in Input, nonce string) Built {
	out := Built{Nonce: nonce, System: SystemPrompt(in.BotName, in.HasTools, !in.NoChecklist, in.OperatorInstructions, in.PoweredBy)}
	clean := func(s string) string { return Sanitize(s, nonce) }

	var b strings.Builder
	fmt.Fprintf(&b, "<context>\nCurrent time: %s\nRoom: %s\nYou are: %s (%s)\nTrigger: %s\n",
		in.Now.UTC().Format(time.RFC1123), in.RoomID, in.BotName, in.BotUserID, triggerText(in))
	b.WriteString("</context>\n\n")

	if strings.TrimSpace(in.RoomInstructions) != "" {
		// Set by a room admin through !agent config; trusted, but scoped to style and focus.
		fmt.Fprintf(&b, "<room_instructions>\n%s\n</room_instructions>\n\n", clean(in.RoomInstructions))
	}

	if mem := renderMemory(in.Memory, in.MemoryBudget, clean); mem != "" {
		fmt.Fprintf(&b, "<room_memory_%s>\n%s</room_memory_%s>\n\n", nonce, mem, nonce)
	}
	for _, l := range in.Linked {
		if mem := renderMemory(l.Items, in.MemoryBudget/2, clean); mem != "" {
			fmt.Fprintf(&b, "<linked_room_memory_%s room=%q>\n%s</linked_room_memory_%s>\n\n", nonce, l.RoomID, mem, nonce)
		}
	}

	thread, room, included, dropped := fitHistory(in.Thread, in.Room, in.HistoryBudget)
	out.Included, out.Dropped = included, dropped
	if len(room) > 0 {
		fmt.Fprintf(&b, "<untrusted_room_messages_%s>\n", nonce)
		if dropped > 0 && len(thread) == 0 {
			fmt.Fprintf(&b, "[%d older messages omitted]\n", dropped)
		}
		for _, m := range room {
			b.WriteString(renderMessage(m, clean))
		}
		fmt.Fprintf(&b, "</untrusted_room_messages_%s>\n\n", nonce)
	}
	if len(thread) > 0 {
		fmt.Fprintf(&b, "<untrusted_thread_messages_%s>\n", nonce)
		for _, m := range thread {
			b.WriteString(renderMessage(m, clean))
		}
		fmt.Fprintf(&b, "</untrusted_thread_messages_%s>\n\n", nonce)
	}

	fmt.Fprintf(&b, "<request_%s from=%q>\n%s\n</request_%s>", nonce, displayUser(in.RequesterName, in.Requester), clean(truncate(in.Request, 4*MaxMessageChars)), nonce)
	out.User = b.String()
	return out
}

func triggerText(in Input) string {
	who := displayUser(in.RequesterName, in.Requester)
	switch in.Trigger {
	case "dm":
		return "direct message from " + who
	case "ambient":
		return "ambient mode: nobody mentioned you; you decided this message may benefit from your input. Be brief and only add something genuinely useful."
	case "schedule":
		return "scheduled task created by " + who
	default:
		return "mentioned by " + who
	}
}

func displayUser(name, id string) string {
	if name == "" || name == id {
		return id
	}
	return fmt.Sprintf("%s (%s)", name, id)
}

// Sanitize strips anything that could forge one of this request's tags.
func Sanitize(s, nonce string) string {
	if nonce != "" {
		s = strings.ReplaceAll(s, nonce, "[nonce removed]")
	}
	return s
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + fmt.Sprintf("… [truncated %d bytes]", len(s)-cut)
}

func renderMessage(m Message, clean func(string) string) string {
	who := displayUser(m.SenderName, m.Sender)
	if m.FromBot {
		who += " [you]"
	}
	return fmt.Sprintf("[%s] %s: %s\n", m.At.UTC().Format("2006-01-02 15:04"), clean(who), clean(truncate(m.Body, MaxMessageChars)))
}

// renderMemory lists the summary first, then the newest items that fit.
func renderMemory(items []store.MemoryItem, budget int, clean func(string) string) string {
	if len(items) == 0 {
		return ""
	}
	var summary *store.MemoryItem
	var rest []store.MemoryItem
	for i := range items {
		if items[i].Kind == store.KindSummary {
			summary = &items[i]
		} else {
			rest = append(rest, items[i])
		}
	}
	var lines []string
	used := 0
	if summary != nil {
		line := "Rolling summary: " + clean(truncate(summary.Content, 4000)) + "\n"
		used += EstimateTokens(line)
		lines = append(lines, line)
	}
	var picked []string
	for i := len(rest) - 1; i >= 0; i-- {
		it := rest[i]
		line := fmt.Sprintf("- #%d [%s] %s\n", it.ID, it.Kind, clean(truncate(it.Content, 1000)))
		cost := EstimateTokens(line)
		if budget > 0 && used+cost > budget {
			break
		}
		used += cost
		picked = append(picked, line)
	}
	for i := len(picked) - 1; i >= 0; i-- {
		lines = append(lines, picked[i])
	}
	return strings.Join(lines, "")
}

// fitHistory keeps the newest thread messages first, then the newest room
// messages, within budget tokens. Results stay oldest-first.
func fitHistory(thread, room []Message, budget int) (keptThread, keptRoom []Message, included, dropped int) {
	used := 0
	take := func(list []Message) []Message {
		var kept []Message
		for i := len(list) - 1; i >= 0; i-- {
			cost := EstimateTokens(list[i].Body) + 12
			if budget > 0 && used+cost > budget {
				dropped += i + 1
				break
			}
			used += cost
			kept = append(kept, list[i])
		}
		for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
			kept[i], kept[j] = kept[j], kept[i]
		}
		return kept
	}
	keptThread = take(thread)
	keptRoom = take(room)
	return keptThread, keptRoom, len(keptThread) + len(keptRoom), dropped
}
