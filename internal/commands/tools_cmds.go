package commands

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/Edu963/kith/internal/tools"
)

// ToolCatalog is what the tools command needs from the MCP manager.
type ToolCatalog interface {
	Tools() []tools.Tool
	HasServer(name string) bool
	Servers() map[string]error
}

func (r *Router) registerTools() {
	r.Register(Command{
		Name: "tools", Usage: "tools [list | enable <server|server/tool> | disable <server|server/tool>]",
		Summary: "See available tools and choose which this room may use (changes need room admin).", Run: r.tools,
	})
}

func (r *Router) tools(ctx context.Context, req *Request) (string, error) {
	m := req.Msg
	if r.Tools == nil {
		return "No tool servers are configured for this deployment.", nil
	}
	rc, err := r.RoomConfig(ctx, m.RoomID)
	if err != nil {
		return "", err
	}
	sub := strings.ToLower(req.Arg(0))
	if sub == "" || sub == "list" {
		return r.listTools(rc.AllowedTools), nil
	}
	if sub != "enable" && sub != "disable" {
		return "", Errorf("Unknown tools command `%s`. Try `%s help`.", escape(sub), r.Cfg.Matrix.CommandPrefix)
	}
	if err := r.RequireRoomAdmin(ctx, m, "change which tools this room can use"); err != nil {
		return "", err
	}
	entry := req.Arg(1)
	server, tool, hasTool := strings.Cut(entry, "/")
	if entry == "" || !r.Tools.HasServer(server) {
		return "", Errorf("Unknown tool server `%s`. See `%s tools`.", escape(server), r.Cfg.Matrix.CommandPrefix)
	}
	if hasTool && r.Tools.Servers()[server] == nil {
		if !slices.ContainsFunc(r.Tools.Tools(), func(t tools.Tool) bool { return t.Server == server && t.Name == tool }) {
			return "", Errorf("Server `%s` has no tool `%s`.", escape(server), escape(tool))
		}
	}
	if sub == "enable" {
		if slices.Contains(rc.AllowedTools, entry) {
			return fmt.Sprintf("`%s` is already enabled here.", entry), nil
		}
		rc.AllowedTools = append(rc.AllowedTools, entry)
	} else {
		before := len(rc.AllowedTools)
		rc.AllowedTools = slices.DeleteFunc(rc.AllowedTools, func(a string) bool {
			return a == entry || (!hasTool && strings.HasPrefix(a, server+"/"))
		})
		if len(rc.AllowedTools) == before {
			return "", Errorf("`%s` isn't enabled in this room.", escape(entry))
		}
	}
	sort.Strings(rc.AllowedTools)
	if err := r.SaveRoomConfig(ctx, m, rc); err != nil {
		return "", err
	}
	r.Audit(ctx, m, "tools."+sub, entry, map[string]any{"allowed": rc.AllowedTools})
	var writes []string
	for _, t := range r.Tools.Tools() {
		if tools.Allowed(rc.AllowedTools, t) && t.Class == tools.Write {
			writes = append(writes, t.ID())
		}
	}
	msg := fmt.Sprintf("✅ Tools %sd: `%s`.", sub, entry)
	if sub == "enable" && len(writes) > 0 {
		msg += fmt.Sprintf(" Write tools (%d) will still ask for approval from someone with power level ≥ %d each time.", len(writes), r.approvalLevel(ctx, req))
	}
	return msg, nil
}

func (r *Router) approvalLevel(ctx context.Context, req *Request) int {
	rc, _ := r.RoomConfig(ctx, req.Msg.RoomID)
	if rc.ApprovalPowerLevel != nil {
		return *rc.ApprovalPowerLevel
	}
	return r.Cfg.Permissions.ApprovalPowerLevel
}

func (r *Router) listTools(allow []string) string {
	servers := r.Tools.Servers()
	names := make([]string, 0, len(servers))
	for n := range servers {
		names = append(names, n)
	}
	sort.Strings(names)
	byServer := map[string][]tools.Tool{}
	for _, t := range r.Tools.Tools() {
		byServer[t.Server] = append(byServer[t.Server], t)
	}
	var b strings.Builder
	b.WriteString("**Tools** (✅ = enabled in this room; write tools always need approval)\n\n")
	if len(names) == 0 {
		b.WriteString("No tool servers are configured.\n")
	}
	for _, n := range names {
		if err := servers[n]; err != nil {
			fmt.Fprintf(&b, "**%s** — ⚠️ unavailable\n", n)
		} else {
			fmt.Fprintf(&b, "**%s**\n", n)
		}
		for _, t := range byServer[n] {
			mark := "▫️"
			if tools.Allowed(allow, t) {
				mark = "✅"
			}
			desc := strings.TrimSpace(strings.SplitN(t.Description, "\n", 2)[0])
			if len(desc) > 90 {
				desc = desc[:90] + "…"
			}
			fmt.Fprintf(&b, "- %s `%s` — %s", mark, t.ID(), t.Class)
			if desc != "" {
				fmt.Fprintf(&b, " — %s", desc)
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}
