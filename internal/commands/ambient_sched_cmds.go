package commands

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Edu963/kith/internal/scheduler"
	"github.com/Edu963/kith/internal/store"
)

// Scheduler is what the schedule command needs.
type Scheduler interface {
	Add(s store.Schedule) error
	Remove(id int64)
	Next(id int64) time.Time
	Location() *time.Location
}

// MaxScheduleTaskChars bounds a scheduled task's text.
const MaxScheduleTaskChars = 1000

func (r *Router) registerAmbientAndSchedule() {
	r.Register(Command{
		Name: "ambient", Usage: "ambient [on|off]",
		Summary: fmt.Sprintf("Let me reply without being mentioned when I can clearly help (at most %d times per hour; room admins).", r.Cfg.Ambient.MaxPerHour),
		Run:     r.ambient,
	})
	r.Register(Command{
		Name: "schedule", Usage: `schedule ["<cron>" <task> | list | remove <id>]`,
		Summary: "Run a task on a schedule, e.g. `schedule \"0 9 * * 1\" summarise last week` (room admins). Counts against the room budget.",
		Run:     r.schedule,
	})
}

func (r *Router) ambient(ctx context.Context, req *Request) (string, error) {
	m := req.Msg
	rc, err := r.RoomConfig(ctx, m.RoomID)
	if err != nil {
		return "", err
	}
	switch strings.ToLower(req.Arg(0)) {
	case "":
		if rc.AmbientEnabled {
			return fmt.Sprintf("Ambient mode is **on**: I may reply without a mention, at most %d times per hour.", r.Cfg.Ambient.MaxPerHour), nil
		}
		return "Ambient mode is **off**: I only reply when mentioned or in a DM.", nil
	case "on":
		rc.AmbientEnabled = true
	case "off":
		rc.AmbientEnabled = false
	default:
		return "", Errorf("Usage: `ambient on` or `ambient off`")
	}
	if err := r.RequireRoomAdmin(ctx, m, "change ambient mode"); err != nil {
		return "", err
	}
	if err := r.SaveRoomConfig(ctx, m, rc); err != nil {
		return "", err
	}
	r.Audit(ctx, m, "config.set", "ambient", map[string]any{"value": rc.AmbientEnabled})
	if rc.AmbientEnabled {
		return fmt.Sprintf("👂 Ambient mode on. I'll read along and only speak up when I can clearly help (at most %d times per hour). Each check is a small model call that counts against the room budget.", r.Cfg.Ambient.MaxPerHour), nil
	}
	return "🔇 Ambient mode off. I'll only reply when mentioned.", nil
}

func (r *Router) schedule(ctx context.Context, req *Request) (string, error) {
	m := req.Msg
	room := string(m.RoomID)
	if r.Scheduler == nil || !r.Cfg.Scheduler.Enabled {
		return "", Errorf("Scheduled tasks are disabled on this deployment.")
	}
	sub := strings.ToLower(req.Arg(0))
	switch sub {
	case "", "list":
		return r.listSchedules(ctx, room)
	case "remove", "rm", "delete":
		if err := r.RequireRoomAdmin(ctx, m, "remove scheduled tasks"); err != nil {
			return "", err
		}
		id, err := parseID(req.Arg(1))
		if err != nil {
			return "", err
		}
		if err := r.Store.DeleteSchedule(ctx, room, id); err != nil {
			return "", notFound(err, "scheduled task", id)
		}
		r.Scheduler.Remove(id)
		r.Audit(ctx, m, "schedule.remove", strconv.FormatInt(id, 10), nil)
		return fmt.Sprintf("🗑️ Removed scheduled task #%d.", id), nil
	}
	if err := r.RequireRoomAdmin(ctx, m, "schedule tasks"); err != nil {
		return "", err
	}
	expr, task := splitCron(req)
	if expr == "" || strings.TrimSpace(task) == "" {
		return "", Errorf("Usage: `schedule \"<cron>\" <task>`, e.g. `schedule \"0 9 * * 1-5\" summarise yesterday's discussion` or `schedule @daily check open PRs`.")
	}
	if len([]rune(task)) > MaxScheduleTaskChars {
		return "", Errorf("Scheduled tasks are limited to %d characters.", MaxScheduleTaskChars)
	}
	if _, err := scheduler.Parse(expr, r.Scheduler.Location()); err != nil {
		return "", Errorf("%s", err.Error())
	}
	existing, err := r.Store.ListSchedules(ctx, room)
	if err != nil {
		return "", err
	}
	if len(existing) >= r.Cfg.Scheduler.MaxPerRoom {
		return "", Errorf("This room already has %d scheduled tasks (the maximum). Remove one first.", len(existing))
	}
	sch := store.Schedule{RoomID: room, Cron: expr, Task: strings.TrimSpace(task), CreatedBy: string(m.Sender)}
	id, err := r.Store.AddSchedule(ctx, sch)
	if err != nil {
		return "", err
	}
	sch.ID = id
	if err := r.Scheduler.Add(sch); err != nil {
		_ = r.Store.DeleteSchedule(ctx, room, id)
		return "", err
	}
	r.Audit(ctx, m, "schedule.add", strconv.FormatInt(id, 10), map[string]any{"cron": expr})
	return fmt.Sprintf("⏰ Scheduled task #%d (`%s`, %s). Next run: %s.", id, expr, r.Scheduler.Location(), formatNext(r.Scheduler.Next(id), r.Scheduler.Location())), nil
}

// splitCron extracts the cron expression: a quoted first argument, a
// descriptor (@daily, @every 2h), or five bare fields.
func splitCron(req *Request) (expr, task string) {
	a := req.Args
	switch {
	case len(a) == 0:
		return "", ""
	case strings.ContainsAny(a[0], " \t"):
		return a[0], req.RestAfter(1)
	case a[0] == "@every" && len(a) > 1:
		return a[0] + " " + a[1], req.RestAfter(2)
	case strings.HasPrefix(a[0], "@"):
		return a[0], req.RestAfter(1)
	case len(a) > 5:
		return strings.Join(a[:5], " "), req.RestAfter(5)
	default:
		return "", ""
	}
}

func (r *Router) listSchedules(ctx context.Context, room string) (string, error) {
	list, err := r.Store.ListSchedules(ctx, room)
	if err != nil {
		return "", err
	}
	if len(list) == 0 {
		return fmt.Sprintf("No scheduled tasks in this room. Add one with `%s schedule \"0 9 * * 1\" <task>`.", r.Cfg.Matrix.CommandPrefix), nil
	}
	loc := r.Scheduler.Location()
	var b strings.Builder
	fmt.Fprintf(&b, "**Scheduled tasks** (times in %s)\n\n", loc)
	for _, s := range list {
		fmt.Fprintf(&b, "- **#%d** `%s` — %s _(by %s; next %s", s.ID, s.Cron, s.Task, s.CreatedBy, formatNext(r.Scheduler.Next(s.ID), loc))
		if !s.LastRunAt.IsZero() {
			fmt.Fprintf(&b, "; last %s", s.LastRunAt.In(loc).Format("2006-01-02 15:04"))
		}
		b.WriteString(")_\n")
	}
	return b.String(), nil
}

func formatNext(t time.Time, loc *time.Location) string {
	if t.IsZero() {
		return "unknown"
	}
	return t.In(loc).Format("Mon 2006-01-02 15:04")
}
