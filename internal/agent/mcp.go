package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Edu963/kith/internal/approval"
	"github.com/Edu963/kith/internal/checklist"
	"github.com/Edu963/kith/internal/llm"
	"github.com/Edu963/kith/internal/policy"
	"github.com/Edu963/kith/internal/store"
	"github.com/Edu963/kith/internal/tools"
)

func describeTool(t tools.Tool) string {
	desc := strings.TrimSpace(t.Description)
	if len(desc) > 1000 {
		desc = desc[:1000] + "…"
	}
	tag := "[read-only]"
	if t.Class == tools.Write {
		tag = "[write: a person in the room must approve each call before it runs]"
	}
	return fmt.Sprintf("%s From MCP server %q. %s", tag, t.Server, desc)
}

// runMCPTool executes one MCP tool call, with approval for write tools.
func (r *Runner) runMCPTool(ctx context.Context, st *taskState, t tools.Tool, u llm.Block) llm.Block {
	cfg := r.d.Cfg
	log := r.d.Log.With("task_id", st.taskID, "room_id", st.task.RoomID, "tool", t.ID())
	input := st.pii.RestoreJSON(ctx, u.Input) // the model works with placeholders; tools get real values
	idx := st.tracker.AddActivity(fmt.Sprintf("🔧 `%s`", t.ID()), checklist.InProgress)
	st.tracker.Flush(ctx)

	details := map[string]any{"tool": t.ID(), "class": string(t.Class)}
	if cfg.Audit.LogContent {
		details["arguments"] = string(input)
	}
	finish := func(status checklist.Status, detail, outcome string) {
		st.tracker.UpdateActivity(idx, status, detail)
		st.tracker.Flush(ctx)
		r.d.Metrics.ToolCalls.WithLabelValues(t.Server, string(t.Class), outcome).Inc()
	}

	if t.Class == tools.Write {
		if r.d.Approvals == nil {
			finish(checklist.Failed, "approvals unavailable", "refused")
			return toolError(u, "This write tool can't run because approvals are not available. Do not retry.")
		}
		st.tracker.UpdateActivity(idx, checklist.InProgress, "waiting for approval")
		st.tracker.Flush(ctx)
		level := policy.ApprovalLevel(cfg, st.roomCfg)
		d, err := r.d.Approvals.Request(ctx, approval.Ask{
			Room: st.task.RoomID, ThreadRoot: st.task.ThreadRoot, Requester: st.task.Requester,
			Tool: t.ID(), Arguments: prettyJSON(string(input)), MinLevel: level, Timeout: cfg.Tools.ApprovalTimeout,
		})
		r.d.Metrics.Approvals.WithLabelValues(string(d.Outcome)).Inc()
		actor := string(d.By)
		if actor == "" {
			actor = "kith"
		}
		r.audit(ctx, store.AuditEvent{RoomID: string(st.task.RoomID), Actor: actor, Action: "approval." + string(d.Outcome), Target: st.taskID,
			Details: map[string]any{"tool": t.ID(), "requester": string(st.task.Requester), "min_level": level}})
		if err != nil || !d.Approved() {
			reason := map[approval.Outcome]string{
				approval.Denied:    fmt.Sprintf("denied by %s", d.By),
				approval.TimedOut:  "nobody approved in time",
				approval.Cancelled: "cancelled",
			}[d.Outcome]
			if err != nil {
				reason = "approval request failed"
				log.Warn("approval request failed", "err", err)
			}
			finish(checklist.Skipped, reason, "not_approved")
			return toolError(u, fmt.Sprintf("The call was NOT run: %s. Do not retry it. Tell the requester what you would have done instead.", reason))
		}
		details["approved_by"] = string(d.By)
	}

	start := time.Now()
	res, err := r.d.Tools.Call(ctx, t, input)
	details["duration_ms"] = time.Since(start).Milliseconds()
	switch {
	case err != nil:
		log.Warn("tool call failed", "err", err)
		details["outcome"] = "error"
		r.audit(ctx, store.AuditEvent{RoomID: string(st.task.RoomID), Actor: string(st.task.Requester), Action: "tool.call", Target: st.taskID, Details: details})
		finish(checklist.Failed, "unavailable", "error")
		return toolError(u, "The tool could not be reached: "+truncateText(err.Error(), 300))
	case res.IsError:
		details["outcome"] = "tool_error"
		finish(checklist.Failed, "", "tool_error")
	default:
		details["outcome"] = "ok"
		finish(checklist.Done, "", "ok")
	}
	if cfg.Audit.LogContent {
		details["result"] = truncateText(res.Text, 2000)
	}
	r.audit(ctx, store.AuditEvent{RoomID: string(st.task.RoomID), Actor: string(st.task.Requester), Action: "tool.call", Target: st.taskID, Details: details})
	return llm.Block{Type: llm.BlockToolResult, ToolUseID: u.ToolUseID, Result: res.Text, IsError: res.IsError}
}

func prettyJSON(s string) string {
	var b bytes.Buffer
	if err := json.Indent(&b, []byte(s), "", "  "); err != nil {
		return s
	}
	return b.String()
}

func truncateText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
