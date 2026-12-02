package commands

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Edu963/kith/internal/budget"
	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/policy"
	"github.com/Edu963/kith/internal/store"
)

func (r *Router) registerBudget() {
	r.Register(Command{Name: "usage", Usage: "usage", Summary: "Show token use and cost for this room (today and the last 7 days).", Run: r.usage})
	r.Register(Command{
		Name: "budget", Usage: "budget [set usd|tokens <value|default|unlimited>]",
		Summary: "Show or change this room's daily budget (room admins can lower it; raising it above the default needs a global admin).", Run: r.budget,
	})
}

func (r *Router) now() time.Time { return time.Now() }

func (r *Router) usage(ctx context.Context, req *Request) (string, error) {
	room := string(req.Msg.RoomID)
	now := r.now()
	day := budget.DayStart(now)
	rows, err := r.Store.UsageBreakdown(ctx, room, day.AddDate(0, 0, -6))
	if err != nil {
		return "", err
	}
	var today, week store.UsageSummary
	byPurpose := map[string]int64{}
	byModel := map[string]int64{}
	todayKey := day.Format("2006-01-02")
	for _, row := range rows {
		add(&week, row.UsageSummary)
		if row.Day == todayKey {
			add(&today, row.UsageSummary)
			byPurpose[row.Purpose] += row.CostMicros
			byModel[row.Model] += row.CostMicros
		}
	}
	rc, err := r.RoomConfig(ctx, req.Msg.RoomID)
	if err != nil {
		return "", err
	}
	lim := policy.RoomLimit(r.Cfg, rc)
	var b strings.Builder
	b.WriteString("**Usage in this room today (UTC)**\n\n")
	fmt.Fprintf(&b, "- %s · %s tokens · %s\n", plural(today.Calls, "model call"), budget.FormatTokens(today.Tokens), budget.FormatUSD(today.CostMicros))
	if len(byPurpose) > 0 {
		fmt.Fprintf(&b, "- By purpose: %s\n", joinCosts(byPurpose))
		fmt.Fprintf(&b, "- By model: %s\n", joinCosts(byModel))
	}
	fmt.Fprintf(&b, "- Budget: %s%s\n", budget.FormatLimit(lim), percentUsed(lim, today))
	fmt.Fprintf(&b, "\n**Last 7 days:** %s · %s tokens · %s\n", plural(week.Calls, "call"), budget.FormatTokens(week.Tokens), budget.FormatUSD(week.CostMicros))
	if r.Cfg.IsAdmin(string(req.Msg.Sender)) {
		all, err := r.Store.UsageSince(ctx, "", day)
		if err == nil {
			fmt.Fprintf(&b, "\n**All rooms today:** %s tokens · %s (global budget: %s%s)\n",
				budget.FormatTokens(all.Tokens), budget.FormatUSD(all.CostMicros), budget.FormatLimit(r.Cfg.Budget.Global), percentUsed(r.Cfg.Budget.Global, all))
		}
	}
	return b.String(), nil
}

func add(dst *store.UsageSummary, s store.UsageSummary) {
	dst.Calls += s.Calls
	dst.Tokens += s.Tokens
	dst.CostMicros += s.CostMicros
}

func joinCosts(m map[string]int64) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s %s", k, budget.FormatUSD(m[k])))
	}
	return strings.Join(parts, ", ")
}

func percentUsed(l config.Limit, u store.UsageSummary) string {
	pct := -1.0
	if l.DailyUSD > 0 {
		pct = float64(u.CostMicros) / (l.DailyUSD * 1e6) * 100
	}
	if l.DailyTokens > 0 {
		pct = max(pct, float64(u.Tokens)/float64(l.DailyTokens)*100)
	}
	if pct < 0 {
		return ""
	}
	return fmt.Sprintf(" — %.0f%% used", pct)
}

func (r *Router) budget(ctx context.Context, req *Request) (string, error) {
	m := req.Msg
	rc, err := r.RoomConfig(ctx, m.RoomID)
	if err != nil {
		return "", err
	}
	if sub := strings.ToLower(req.Arg(0)); sub == "" || sub == "show" {
		lim := policy.RoomLimit(r.Cfg, rc)
		return fmt.Sprintf("**Daily budget for this room:** %s%s\n**Default for rooms:** %s\n**Global (all rooms):** %s\n\nDays are UTC. See `%s usage` for today's spend.",
			budget.FormatLimit(lim), defaultMark(rc.DailyUSD == nil && rc.DailyTokens == nil), budget.FormatLimit(r.Cfg.Budget.RoomDefault),
			budget.FormatLimit(r.Cfg.Budget.Global), r.Cfg.Matrix.CommandPrefix), nil
	} else if sub != "set" {
		return "", Errorf("Usage: `budget [set usd|tokens <value|default|unlimited>]`")
	}
	if err := r.RequireRoomAdmin(ctx, m, "change the room budget"); err != nil {
		return "", err
	}
	unit, val := strings.ToLower(req.Arg(1)), strings.ToLower(req.Arg(2))
	def := r.Cfg.Budget.RoomDefault
	switch unit {
	case "usd", "$", "dollars":
		var v *float64
		switch val {
		case "default":
		case "unlimited", "none":
			z := 0.0
			v = &z
		default:
			f, err := strconv.ParseFloat(strings.TrimPrefix(val, "$"), 64)
			if err != nil || f <= 0 || f > 1e6 {
				return "", Errorf("Give an amount in USD, e.g. `budget set usd 2.50`, or `default` / `unlimited`.")
			}
			v = &f
		}
		if v != nil && raises(*v, def.DailyUSD) {
			if err := r.RequireGlobalAdmin(m, fmt.Sprintf("raise a room's budget above the default (%s)", budget.FormatLimit(config.Limit{DailyUSD: def.DailyUSD}))); err != nil {
				return "", err
			}
		}
		rc.DailyUSD = v
	case "tokens", "token":
		var v *int64
		switch val {
		case "default":
		case "unlimited", "none":
			z := int64(0)
			v = &z
		default:
			n, err := parseTokens(val)
			if err != nil {
				return "", err
			}
			v = &n
		}
		if v != nil && raises(float64(*v), float64(def.DailyTokens)) {
			if err := r.RequireGlobalAdmin(m, fmt.Sprintf("raise a room's token budget above the default (%s)", budget.FormatLimit(config.Limit{DailyTokens: def.DailyTokens}))); err != nil {
				return "", err
			}
		}
		rc.DailyTokens = v
	default:
		return "", Errorf("Usage: `budget set usd <amount|default|unlimited>` or `budget set tokens <count|default|unlimited>`")
	}
	if err := r.SaveRoomConfig(ctx, m, rc); err != nil {
		return "", err
	}
	lim := policy.RoomLimit(r.Cfg, rc)
	r.Audit(ctx, m, "budget.set", unit, map[string]any{"daily_usd": lim.DailyUSD, "daily_tokens": lim.DailyTokens})
	return fmt.Sprintf("✅ This room's daily budget is now %s.", budget.FormatLimit(lim)), nil
}

// raises reports whether v (0 = unlimited) is more permissive than def (0 = unlimited).
func raises(v, def float64) bool {
	if def == 0 {
		return false // default already unlimited
	}
	return v == 0 || v > def
}

func parseTokens(s string) (int64, error) {
	mult := 1.0
	switch {
	case strings.HasSuffix(s, "k"):
		mult, s = 1e3, strings.TrimSuffix(s, "k")
	case strings.HasSuffix(s, "m"):
		mult, s = 1e6, strings.TrimSuffix(s, "m")
	}
	f, err := strconv.ParseFloat(strings.ReplaceAll(s, ",", ""), 64)
	if err != nil || f <= 0 || f*mult > 1e12 {
		return 0, Errorf("Give a token count, e.g. `budget set tokens 200k`, or `default` / `unlimited`.")
	}
	return int64(f * mult), nil
}

func plural(n int64, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
