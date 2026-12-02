// Package budget enforces daily spend caps per room and globally (ADR 0008).
package budget

import (
	"context"
	"fmt"
	"time"

	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/policy"
	"github.com/Edu963/kith/internal/store"
)

// Scopes.
const (
	ScopeRoom   = "room"
	ScopeGlobal = "global"
)

// ExceededError says a cap is reached.
type ExceededError struct {
	Scope    string
	Limit    config.Limit
	Used     store.UsageSummary
	ResetsAt time.Time
}

func (e *ExceededError) Error() string {
	return fmt.Sprintf("%s daily budget reached", e.Scope)
}

// Message is the polite refusal shown in the room.
func (e *ExceededError) Message(now time.Time, prefix string) string {
	which := "this room's"
	if e.Scope == ScopeGlobal {
		which = "this deployment's overall"
	}
	wait := e.ResetsAt.Sub(now).Round(time.Minute)
	msg := fmt.Sprintf("💸 Sorry, I've reached %s daily budget (%s; used %s today). It resets at 00:00 UTC, in %s.",
		which, FormatLimit(e.Limit), FormatUsed(e.Limit, e.Used), formatDuration(wait))
	if e.Scope == ScopeRoom {
		msg += fmt.Sprintf(" See `%s usage`; a room admin can adjust the budget with `%s budget`.", prefix, prefix)
	} else {
		msg += " An administrator can raise the global budget in the configuration."
	}
	return msg
}

// Guard checks caps.
type Guard struct {
	Cfg   *config.Config
	Store store.Store
	Now   func() time.Time
}

func (g *Guard) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

// DayStart returns the start of the UTC day containing t.
func DayStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// Check returns an *ExceededError if the room or global cap is reached.
func (g *Guard) Check(ctx context.Context, room string, rc store.RoomConfig) error {
	day := DayStart(g.now())
	resets := day.Add(24 * time.Hour)
	if lim := g.Cfg.Budget.Global; !unlimited(lim) {
		used, err := g.Store.UsageSince(ctx, "", day)
		if err != nil {
			return fmt.Errorf("read global usage: %w", err)
		}
		if reached(lim, used) {
			return &ExceededError{Scope: ScopeGlobal, Limit: lim, Used: used, ResetsAt: resets}
		}
	}
	if lim := policy.RoomLimit(g.Cfg, rc); !unlimited(lim) {
		used, err := g.Store.UsageSince(ctx, room, day)
		if err != nil {
			return fmt.Errorf("read room usage: %w", err)
		}
		if reached(lim, used) {
			return &ExceededError{Scope: ScopeRoom, Limit: lim, Used: used, ResetsAt: resets}
		}
	}
	return nil
}

func unlimited(l config.Limit) bool { return l.DailyUSD <= 0 && l.DailyTokens <= 0 }

func reached(l config.Limit, u store.UsageSummary) bool {
	if l.DailyUSD > 0 && float64(u.CostMicros) >= l.DailyUSD*1e6 {
		return true
	}
	return l.DailyTokens > 0 && u.Tokens >= l.DailyTokens
}

// FormatLimit renders a limit ("$5.00/day", "200k tokens/day", "unlimited").
func FormatLimit(l config.Limit) string {
	switch {
	case l.DailyUSD > 0 && l.DailyTokens > 0:
		return fmt.Sprintf("$%.2f and %s tokens per day", l.DailyUSD, FormatTokens(l.DailyTokens))
	case l.DailyUSD > 0:
		return fmt.Sprintf("$%.2f per day", l.DailyUSD)
	case l.DailyTokens > 0:
		return fmt.Sprintf("%s tokens per day", FormatTokens(l.DailyTokens))
	default:
		return "unlimited"
	}
}

// FormatUsed renders usage in the units of the limit.
func FormatUsed(l config.Limit, u store.UsageSummary) string {
	usd := FormatUSD(u.CostMicros)
	tok := FormatTokens(u.Tokens) + " tokens"
	switch {
	case l.DailyUSD > 0 && l.DailyTokens > 0:
		return usd + " and " + tok
	case l.DailyTokens > 0:
		return tok
	default:
		return usd
	}
}

// FormatUSD renders micro-USD.
func FormatUSD(micros int64) string {
	if micros > 0 && micros < 10_000 {
		return fmt.Sprintf("$%.4f", float64(micros)/1e6)
	}
	return fmt.Sprintf("$%.2f", float64(micros)/1e6)
}

// FormatTokens renders 1234567 as 1.23M.
func FormatTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.2fM", float64(n)/1e6)
	case n >= 10_000:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	default:
		return fmt.Sprintf("%d", n)
	}
}

func formatDuration(d time.Duration) string {
	if d < time.Minute {
		return "under a minute"
	}
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	if h == 0 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dh %dm", h, m)
}
