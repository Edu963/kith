package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Edu963/kith/internal/store"
)

func (r *Router) registerLinks() {
	r.Register(Command{
		Name: "link", Usage: "link [list | add <!room:server> | remove <!room:server>]",
		Summary: "Let this room read another room's memory (global admins only).", Run: r.link,
	})
}

func (r *Router) link(ctx context.Context, req *Request) (string, error) {
	m := req.Msg
	room := string(m.RoomID)
	sub := strings.ToLower(req.Arg(0))
	if sub == "" || sub == "list" {
		links, err := r.Store.ListLinks(ctx, room)
		if err != nil {
			return "", err
		}
		if len(links) == 0 {
			return "This room is not linked to any other room. No context crosses rooms.", nil
		}
		var b strings.Builder
		b.WriteString("This room can read the memory of:\n\n")
		for _, l := range links {
			fmt.Fprintf(&b, "- `%s` (linked by %s)\n", l.ToRoom, l.CreatedBy)
		}
		return b.String(), nil
	}
	if err := r.RequireGlobalAdmin(m, "link rooms"); err != nil {
		return "", err
	}
	target := req.Arg(1)
	if !strings.HasPrefix(target, "!") || !strings.Contains(target, ":") {
		return "", Errorf("Give a room ID like `!abc123:example.org` (Room settings → Advanced in Element).")
	}
	if target == room {
		return "", Errorf("A room can't be linked to itself.")
	}
	switch sub {
	case "add":
		if err := r.Store.AddLink(ctx, store.RoomLink{FromRoom: room, ToRoom: target, CreatedBy: string(m.Sender)}); err != nil {
			return "", err
		}
		r.Audit(ctx, m, "link.add", target, nil)
		return fmt.Sprintf("🔗 This room can now read the memory of `%s` (one-way; message history is never shared).", target), nil
	case "remove", "rm":
		if err := r.Store.RemoveLink(ctx, room, target); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return "", Errorf("This room isn't linked to `%s`.", target)
			}
			return "", err
		}
		r.Audit(ctx, m, "link.remove", target, nil)
		return fmt.Sprintf("Unlinked `%s`.", target), nil
	default:
		return "", Errorf("Unknown link command `%s`.", escape(sub))
	}
}
