package commands

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/Edu963/kith/internal/budget"
)

func (r *Router) registerAudit() {
	r.Register(Command{Name: "audit", Usage: "audit [count]", Summary: "Show recent audit events for this room (room admins).", Run: r.audit})
}

func (r *Router) audit(ctx context.Context, req *Request) (string, error) {
	if err := r.RequireRoomAdmin(ctx, req.Msg, "read the audit log"); err != nil {
		return "", err
	}
	n := 20
	if a := req.Arg(0); a != "" {
		v, err := strconv.Atoi(a)
		if err != nil || v < 1 || v > 100 {
			return "", Errorf("Usage: `audit [1-100]`")
		}
		n = v
	}
	events, err := r.Store.ListAudit(ctx, string(req.Msg.RoomID), n)
	if err != nil {
		return "", err
	}
	if len(events) == 0 {
		return "No audit events for this room yet.", nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**Last %d audit events** (newest first)\n\n", len(events))
	for _, e := range events {
		fmt.Fprintf(&b, "- `%s` **%s** by %s", e.At.UTC().Format("2006-01-02 15:04:05"), e.Action, e.Actor)
		if e.Target != "" {
			fmt.Fprintf(&b, " → `%s`", e.Target)
		}
		if e.Tokens > 0 {
			fmt.Fprintf(&b, " · %s tokens · %s", budget.FormatTokens(e.Tokens), budget.FormatUSD(e.CostMicros))
		}
		if d := detailString(e.Details); d != "" {
			fmt.Fprintf(&b, " · %s", d)
		}
		b.WriteString("\n")
	}
	return b.String(), nil
}

// detailString shows non-content details compactly (content fields are
// omitted from chat even when audit.log_content stores them).
func detailString(d map[string]any) string {
	keys := make([]string, 0, len(d))
	for k := range d {
		switch k {
		case "request", "answer", "arguments", "result", "allowed":
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		v := fmt.Sprint(d[k])
		if len(v) > 60 {
			v = v[:60] + "…"
		}
		parts = append(parts, k+"="+escape(v))
	}
	return strings.Join(parts, " ")
}
