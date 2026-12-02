package commands

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/Edu963/kith/internal/policy"
)

var modelRe = regexp.MustCompile(`^claude-[a-z0-9][a-z0-9.\-]{1,60}$`)

// MaxInstructionChars bounds room instructions.
const MaxInstructionChars = 2000

func (r *Router) registerConfig() {
	r.Register(Command{
		Name: "config", Usage: "config [show | model <name|default> | instructions <text|clear> | approval-level <n|default>]",
		Summary: "Show or change this room's settings (changes need room admin).", Run: r.config,
	})
}

func (r *Router) config(ctx context.Context, req *Request) (string, error) {
	m := req.Msg
	rc, err := r.RoomConfig(ctx, m.RoomID)
	if err != nil {
		return "", err
	}
	sub := strings.ToLower(req.Arg(0))
	if sub == "" || sub == "show" {
		return r.showConfig(ctx, req)
	}
	if err := r.RequireRoomAdmin(ctx, m, "change room settings"); err != nil {
		return "", err
	}
	val := req.RestAfter(1)
	switch sub {
	case "model":
		switch {
		case val == "":
			return "", Errorf("Usage: `config model <name|default>`")
		case strings.EqualFold(val, "default"):
			rc.Model = ""
		case modelRe.MatchString(val):
			rc.Model = val
		default:
			return "", Errorf("`%s` doesn't look like a Claude model ID (e.g. `claude-sonnet-5-5`).", escape(val))
		}
		if err := r.SaveRoomConfig(ctx, m, rc); err != nil {
			return "", err
		}
		r.Audit(ctx, m, "config.set", "model", map[string]any{"value": rc.Model})
		return fmt.Sprintf("✅ Model for this room: `%s`.", policy.Model(r.Cfg, rc)), nil
	case "instructions":
		if val == "" {
			return "", Errorf("Usage: `config instructions <text>` or `config instructions clear`")
		}
		if strings.EqualFold(val, "clear") {
			rc.SystemAddendum = ""
		} else {
			if len([]rune(val)) > MaxInstructionChars {
				return "", Errorf("Instructions are limited to %d characters.", MaxInstructionChars)
			}
			rc.SystemAddendum = val
		}
		if err := r.SaveRoomConfig(ctx, m, rc); err != nil {
			return "", err
		}
		r.Audit(ctx, m, "config.set", "instructions", map[string]any{"chars": len(rc.SystemAddendum)})
		if rc.SystemAddendum == "" {
			return "✅ Room instructions cleared.", nil
		}
		return "✅ Room instructions saved.", nil
	case "approval-level", "approval_level":
		if strings.EqualFold(val, "default") {
			rc.ApprovalPowerLevel = nil
		} else {
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 || n > 100 {
				return "", Errorf("Usage: `config approval-level <0-100|default>`")
			}
			rc.ApprovalPowerLevel = &n
		}
		if err := r.SaveRoomConfig(ctx, m, rc); err != nil {
			return "", err
		}
		lvl := policy.ApprovalLevel(r.Cfg, rc)
		r.Audit(ctx, m, "config.set", "approval_level", map[string]any{"value": lvl})
		return fmt.Sprintf("✅ Write tools now need approval from someone with power level ≥ %d.", lvl), nil
	default:
		return "", Errorf("Unknown setting `%s`. Try `%s help`.", escape(sub), r.Cfg.Matrix.CommandPrefix)
	}
}

func (r *Router) showConfig(ctx context.Context, req *Request) (string, error) {
	rc, err := r.RoomConfig(ctx, req.Msg.RoomID)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("**Room settings**\n\n")
	fmt.Fprintf(&b, "- Model: `%s`%s\n", policy.Model(r.Cfg, rc), defaultMark(rc.Model == ""))
	fmt.Fprintf(&b, "- Write-tool approval: power level ≥ %d%s\n", policy.ApprovalLevel(r.Cfg, rc), defaultMark(rc.ApprovalPowerLevel == nil))
	onoff := "off"
	if rc.AmbientEnabled {
		onoff = "on"
	}
	fmt.Fprintf(&b, "- Ambient mode: %s\n", onoff)
	if len(rc.AllowedTools) == 0 {
		b.WriteString("- Tools: none enabled\n")
	} else {
		fmt.Fprintf(&b, "- Tools: `%s`\n", strings.Join(rc.AllowedTools, "`, `"))
	}
	lim := policy.RoomLimit(r.Cfg, rc)
	fmt.Fprintf(&b, "- Daily budget: %s\n", FormatLimit(lim.DailyUSD, lim.DailyTokens))
	if links, err := r.Store.ListLinks(ctx, string(req.Msg.RoomID)); err == nil && len(links) > 0 {
		var ids []string
		for _, l := range links {
			ids = append(ids, l.ToRoom)
		}
		fmt.Fprintf(&b, "- Reads memory from linked rooms: `%s`\n", strings.Join(ids, "`, `"))
	}
	if rc.SystemAddendum != "" {
		fmt.Fprintf(&b, "- Room instructions:\n\n> %s\n", strings.ReplaceAll(rc.SystemAddendum, "\n", "\n> "))
	}
	return b.String(), nil
}

func defaultMark(isDefault bool) string {
	if isDefault {
		return " _(default)_"
	}
	return ""
}

// FormatLimit renders a daily limit.
func FormatLimit(usd float64, tokens int64) string {
	var parts []string
	if usd > 0 {
		parts = append(parts, fmt.Sprintf("$%.2f", usd))
	}
	if tokens > 0 {
		parts = append(parts, fmt.Sprintf("%s tokens", FormatTokens(tokens)))
	}
	if len(parts) == 0 {
		return "unlimited"
	}
	return strings.Join(parts, " and ") + " per day (UTC)"
}

// FormatTokens renders 1234567 as 1.23M.
func FormatTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.2fM", float64(n)/1e6)
	case n >= 10_000:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	default:
		return strconv.FormatInt(n, 10)
	}
}
