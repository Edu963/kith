package commands

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Edu963/kith/internal/memory"
	"github.com/Edu963/kith/internal/store"
)

// MaxMemoryShow bounds how many items "memory show" lists.
const MaxMemoryShow = 60

func (r *Router) registerMemory() {
	r.Register(Command{
		Name: "memory", Usage: "memory [show | add [fact|decision|note] <text> | edit <id> <text> | forget <id> | wipe]",
		Summary: "View or edit what I remember about this room.", Run: r.memory,
	})
}

func (r *Router) memory(ctx context.Context, req *Request) (string, error) {
	m := req.Msg
	room := string(m.RoomID)
	sub := strings.ToLower(req.Arg(0))
	if sub != "wipe" {
		if err := r.Require(ctx, m, r.Cfg.Permissions.MemoryPowerLevel, "use room memory"); err != nil {
			return "", err
		}
	}
	switch sub {
	case "", "show", "list":
		items, err := r.Store.ListMemory(ctx, room)
		if err != nil {
			return "", err
		}
		return renderMemory(items), nil
	case "add":
		kind := strings.ToLower(req.Arg(1))
		text := req.RestAfter(2)
		switch kind {
		case store.KindFact, store.KindDecision, store.KindNote:
		default:
			kind, text = store.KindNote, req.RestAfter(1)
		}
		text = strings.TrimSpace(text)
		if text == "" {
			return "", Errorf("Usage: `memory add [fact|decision|note] <text>`")
		}
		if len([]rune(text)) > memory.MaxItemChars {
			return "", Errorf("Memory items are limited to %d characters.", memory.MaxItemChars)
		}
		id, err := r.Store.AddMemory(ctx, store.MemoryItem{RoomID: room, Kind: kind, Content: text, CreatedBy: string(m.Sender)})
		if err != nil {
			return "", err
		}
		r.Audit(ctx, m, "memory.add", strconv.FormatInt(id, 10), map[string]any{"kind": kind})
		return fmt.Sprintf("✅ Remembered as #%d (%s).", id, kind), nil
	case "edit":
		id, err := parseID(req.Arg(1))
		if err != nil {
			return "", err
		}
		text := strings.TrimSpace(req.RestAfter(2))
		if text == "" {
			return "", Errorf("Usage: `memory edit <id> <text>`")
		}
		if len([]rune(text)) > memory.MaxItemChars {
			return "", Errorf("Memory items are limited to %d characters.", memory.MaxItemChars)
		}
		if err := r.Store.UpdateMemory(ctx, room, id, text); err != nil {
			return "", notFound(err, "memory item", id)
		}
		r.Audit(ctx, m, "memory.edit", strconv.FormatInt(id, 10), nil)
		return fmt.Sprintf("✅ Updated #%d.", id), nil
	case "forget", "delete", "rm":
		id, err := parseID(req.Arg(1))
		if err != nil {
			return "", err
		}
		if err := r.Store.DeleteMemory(ctx, room, id); err != nil {
			return "", notFound(err, "memory item", id)
		}
		r.Audit(ctx, m, "memory.forget", strconv.FormatInt(id, 10), nil)
		return fmt.Sprintf("✅ Forgot #%d.", id), nil
	case "wipe":
		if err := r.RequireRoomAdmin(ctx, m, "wipe room memory"); err != nil {
			return "", err
		}
		if !strings.EqualFold(req.Arg(1), "confirm") {
			return fmt.Sprintf("This deletes **everything** I remember about this room, including the summary. Send `%s memory wipe confirm` to go ahead.", r.Cfg.Matrix.CommandPrefix), nil
		}
		n, err := r.Store.WipeMemory(ctx, room)
		if err != nil {
			return "", err
		}
		r.Audit(ctx, m, "memory.wipe", room, map[string]any{"items": n})
		return fmt.Sprintf("🧹 Wiped %d memory items for this room.", n), nil
	default:
		return "", Errorf("Unknown memory command `%s`. Try `%s help`.", escape(sub), r.Cfg.Matrix.CommandPrefix)
	}
}

func renderMemory(items []store.MemoryItem) string {
	if len(items) == 0 {
		return "I don't remember anything about this room yet. Add something with `memory add <text>`."
	}
	var b strings.Builder
	b.WriteString("**What I remember about this room**\n\n")
	var rest []store.MemoryItem
	for _, it := range items {
		if it.Kind == store.KindSummary {
			fmt.Fprintf(&b, "_Summary:_ %s\n\n", it.Content)
		} else {
			rest = append(rest, it)
		}
	}
	skipped := 0
	if len(rest) > MaxMemoryShow {
		skipped = len(rest) - MaxMemoryShow
		rest = rest[skipped:]
	}
	for _, it := range rest {
		by := "added by " + it.CreatedBy
		if it.CreatedBy == memory.Author {
			by = "learned"
		}
		fmt.Fprintf(&b, "- **#%d** [%s] %s _(%s)_\n", it.ID, it.Kind, it.Content, by)
	}
	if skipped > 0 {
		fmt.Fprintf(&b, "\n…and %d older items.\n", skipped)
	}
	return b.String()
}

func parseID(s string) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimPrefix(s, "#"), 10, 64)
	if err != nil || id <= 0 {
		return 0, Errorf("Give the item number, e.g. `#12` (see `memory show`).")
	}
	return id, nil
}

func notFound(err error, noun string, id int64) error {
	if errors.Is(err, store.ErrNotFound) {
		return Errorf("There is no %s #%d in this room.", noun, id)
	}
	return err
}
