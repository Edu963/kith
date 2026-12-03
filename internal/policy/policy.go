// Package policy resolves effective per-room settings: room overrides from
// the store layered over the global configuration.
package policy

import (
	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/store"
)

// Model is the model used for tasks in the room.
func Model(cfg *config.Config, rc store.RoomConfig) string {
	// A room override that doesn't fit the active provider (e.g. a Claude
	// model left over after switching to a local server) is ignored.
	if rc.Model != "" && cfg.RoomModelAllowed(rc.Model) {
		return rc.Model
	}
	return cfg.LLM().Model
}

// ApprovalLevel is the power level needed to approve write tools in the room.
func ApprovalLevel(cfg *config.Config, rc store.RoomConfig) int {
	if rc.ApprovalPowerLevel != nil {
		return *rc.ApprovalPowerLevel
	}
	return cfg.Permissions.ApprovalPowerLevel
}

// RoomLimit is the room's daily budget: room overrides, else the default.
func RoomLimit(cfg *config.Config, rc store.RoomConfig) config.Limit {
	l := cfg.Budget.RoomDefault
	if rc.DailyUSD != nil {
		l.DailyUSD = *rc.DailyUSD
	}
	if rc.DailyTokens != nil {
		l.DailyTokens = *rc.DailyTokens
	}
	return l
}
