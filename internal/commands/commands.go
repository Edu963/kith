// Package commands implements the "!agent …" chat commands and their
// permission checks (power levels in the room, plus global admins from config).
package commands

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"unicode"

	"maunium.net/go/mautrix/id"

	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/matrix"
	"github.com/Edu963/kith/internal/store"
)

// Request is one parsed command.
type Request struct {
	Msg  *matrix.Message
	Name string   // subcommand, lower-cased ("" for bare prefix)
	Args []string // tokens after the subcommand (quotes respected)
	Rest string   // raw text after the subcommand
}

// Arg returns the i-th argument or "".
func (r *Request) Arg(i int) string {
	if i < len(r.Args) {
		return r.Args[i]
	}
	return ""
}

// RestAfter returns the raw text after the first n arguments.
func (r *Request) RestAfter(n int) string {
	s := strings.TrimSpace(r.Rest)
	for range n {
		_, after, ok := cutToken(s)
		if !ok {
			return ""
		}
		s = strings.TrimSpace(after)
	}
	return s
}

// Handler runs a command and returns Markdown to post.
type Handler func(ctx context.Context, r *Request) (string, error)

// Command is a registered subcommand.
type Command struct {
	Name    string
	Usage   string // e.g. "memory [show|add|edit|forget|wipe]"
	Summary string
	Run     Handler
}

// UserError is shown to the user verbatim.
type UserError struct{ Msg string }

func (e *UserError) Error() string { return e.Msg }

// Errorf creates a UserError.
func Errorf(format string, args ...any) error { return &UserError{Msg: fmt.Sprintf(format, args...)} }

// Deps are the router's collaborators.
type Deps struct {
	Cfg   *config.Config
	Chat  matrix.Chat
	Store store.Store
	Log   *slog.Logger
	// Tools is the MCP tool catalog (optional).
	Tools ToolCatalog
	// Scheduler manages scheduled tasks (optional).
	Scheduler Scheduler
}

// Router dispatches commands.
type Router struct {
	Deps
	cmds map[string]*Command
}

// New creates a router with the built-in commands.
func New(d Deps) *Router {
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	r := &Router{Deps: d, cmds: map[string]*Command{}}
	r.Register(Command{Name: "help", Usage: "help", Summary: "Show this help.", Run: r.help})
	r.registerConfig()
	r.registerMemory()
	r.registerLinks()
	r.registerTools()
	r.registerBudget()
	r.registerAudit()
	r.registerAmbientAndSchedule()
	return r
}

// Register adds or replaces a command.
func (r *Router) Register(c Command) { r.cmds[c.Name] = &c }

// Parse recognises a command message. A command starts with the prefix,
// optionally after a leading mention of the bot ("kith: !agent help").
func (r *Router) Parse(m *matrix.Message) (*Request, bool) {
	prefix := r.Cfg.Matrix.CommandPrefix
	body := strings.TrimSpace(m.Body)
	if !hasPrefixWord(body, prefix) && m.MentionsBot {
		if i := strings.Index(body, prefix); i > 0 && i < 80 && strings.ContainsAny(body[:i], ":,") {
			body = body[i:]
		}
	}
	if !hasPrefixWord(body, prefix) {
		return nil, false
	}
	rest := strings.TrimSpace(body[len(prefix):])
	name, after, _ := cutToken(rest)
	return &Request{Msg: m, Name: strings.ToLower(name), Args: Tokenize(after), Rest: after}, true
}

// IsCommand reports whether text is a command.
func IsCommand(prefix, text string) bool { return hasPrefixWord(strings.TrimSpace(text), prefix) }

func hasPrefixWord(s, prefix string) bool {
	if !strings.HasPrefix(s, prefix) {
		return false
	}
	return len(s) == len(prefix) || unicode.IsSpace(rune(s[len(prefix)]))
}

// Exec runs a parsed command and posts the reply as a notice.
func (r *Router) Exec(ctx context.Context, req *Request) {
	reply := r.dispatch(ctx, req)
	thread := req.Msg.ThreadRoot
	_, err := r.Chat.Send(ctx, req.Msg.RoomID, matrix.Outgoing{Markdown: reply, Notice: true, ThreadRoot: thread, ReplyTo: req.Msg.EventID})
	if err != nil {
		r.Log.Warn("send command reply", "room_id", req.Msg.RoomID, "err", err)
	}
}

func (r *Router) dispatch(ctx context.Context, req *Request) string {
	name := req.Name
	if name == "" {
		name = "help"
	}
	c, ok := r.cmds[name]
	if !ok {
		return fmt.Sprintf("Unknown command `%s`. Try `%s help`.", escape(req.Name), r.Cfg.Matrix.CommandPrefix)
	}
	out, err := c.Run(ctx, req)
	if err != nil {
		var ue *UserError
		if errors.As(err, &ue) {
			return "⚠️ " + ue.Msg
		}
		r.Log.Error("command failed", "command", name, "room_id", req.Msg.RoomID, "err", err)
		return "⚠️ Something went wrong running that command. The error was logged."
	}
	r.Log.Info("command", "command", name, "room_id", req.Msg.RoomID, "sender", req.Msg.Sender)
	return out
}

func (r *Router) help(_ context.Context, _ *Request) (string, error) {
	names := make([]string, 0, len(r.cmds))
	for n := range r.cmds {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	fmt.Fprintf(&b, "**%s commands**\n\n", r.Cfg.Agent.Name)
	for _, n := range names {
		c := r.cmds[n]
		fmt.Fprintf(&b, "- `%s %s` — %s\n", r.Cfg.Matrix.CommandPrefix, c.Usage, c.Summary)
	}
	fmt.Fprintf(&b, "\nMention me (or DM me) to ask for help with anything.")
	return b.String(), nil
}

// --- permissions ---

// Level returns the sender's power level in the room.
func (r *Router) Level(ctx context.Context, m *matrix.Message) int {
	pl, err := r.Chat.PowerLevel(ctx, m.RoomID, m.Sender)
	if err != nil {
		r.Log.Warn("power level lookup failed", "room_id", m.RoomID, "err", err)
		return -1 // fail closed
	}
	return pl
}

// Require checks the sender has at least level (global admins always pass).
func (r *Router) Require(ctx context.Context, m *matrix.Message, level int, what string) error {
	if r.Cfg.IsAdmin(string(m.Sender)) {
		return nil
	}
	if have := r.Level(ctx, m); have < level {
		return Errorf("You need power level %d in this room to %s (you have %d).", level, what, max(have, 0))
	}
	return nil
}

// RequireRoomAdmin checks the sender can change room settings.
func (r *Router) RequireRoomAdmin(ctx context.Context, m *matrix.Message, what string) error {
	return r.Require(ctx, m, r.Cfg.Permissions.AdminPowerLevel, what)
}

// RequireGlobalAdmin checks the sender is listed in config admins.
func (r *Router) RequireGlobalAdmin(m *matrix.Message, what string) error {
	if r.Cfg.IsAdmin(string(m.Sender)) {
		return nil
	}
	return Errorf("Only %s administrators (listed in its config) can %s.", r.Cfg.Agent.Name, what)
}

// Audit appends an audit event for a command.
func (r *Router) Audit(ctx context.Context, m *matrix.Message, action, target string, details map[string]any) {
	err := r.Store.AppendAudit(context.WithoutCancel(ctx), store.AuditEvent{
		RoomID: string(m.RoomID), Actor: string(m.Sender), Action: action, Target: target, Details: details,
	})
	if err != nil {
		r.Log.Error("audit append failed", "action", action, "err", err)
	}
}

// RoomConfig loads the room's config, filling in the room ID.
func (r *Router) RoomConfig(ctx context.Context, room id.RoomID) (store.RoomConfig, error) {
	rc, err := r.Store.GetRoomConfig(ctx, string(room))
	rc.RoomID = string(room)
	return rc, err
}

// SaveRoomConfig stores rc, stamped with the sender.
func (r *Router) SaveRoomConfig(ctx context.Context, m *matrix.Message, rc store.RoomConfig) error {
	rc.RoomID = string(m.RoomID)
	rc.UpdatedBy = string(m.Sender)
	return r.Store.PutRoomConfig(ctx, rc)
}

// --- parsing helpers ---

// Tokenize splits on whitespace, keeping "double quoted" (or “curly”) spans.
func Tokenize(s string) []string {
	var out []string
	for {
		s = strings.TrimSpace(s)
		tok, rest, ok := cutToken(s)
		if !ok {
			return out
		}
		out = append(out, tok)
		s = rest
	}
}

func cutToken(s string) (tok, rest string, ok bool) {
	s = strings.TrimLeftFunc(s, unicode.IsSpace)
	if s == "" {
		return "", "", false
	}
	r := []rune(s)
	if r[0] == '"' || r[0] == '“' {
		for i := 1; i < len(r); i++ {
			if r[i] == '"' || r[i] == '”' {
				return string(r[1:i]), string(r[i+1:]), true
			}
		}
		return string(r[1:]), "", true // unterminated: take the rest
	}
	for i, c := range r {
		if unicode.IsSpace(c) {
			return string(r[:i]), string(r[i:]), true
		}
	}
	return s, "", true
}

// escape neutralises Markdown in user-supplied text echoed back.
func escape(s string) string {
	return strings.NewReplacer("`", "'", "\n", " ").Replace(s)
}
