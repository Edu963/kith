package agent

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/Edu963/kith/internal/checklist"
	"github.com/Edu963/kith/internal/llm"
)

// ChecklistTool is the built-in tool the model uses to show its plan.
const ChecklistTool = "update_checklist"

var checklistSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "steps": {
      "type": "array",
      "description": "The full, ordered plan. Each call replaces the previous plan.",
      "items": {
        "type": "object",
        "properties": {
          "title":  {"type": "string", "description": "Short step description (under 80 characters)."},
          "status": {"type": "string", "enum": ["pending", "in_progress", "done", "failed", "skipped"]}
        },
        "required": ["title", "status"],
        "additionalProperties": false
      }
    }
  },
  "required": ["steps"],
  "additionalProperties": false
}`)

func checklistToolDef() llm.Tool {
	return llm.Tool{
		Name:        ChecklistTool,
		Description: "Show or update a short checklist of the steps you are taking, visible to everyone in the room as a live status message. Use it for multi-step tasks only; pass the whole plan each time with updated statuses.",
		InputSchema: checklistSchema,
	}
}

type checklistInput struct {
	Steps []struct {
		Title  string `json:"title"`
		Status string `json:"status"`
	} `json:"steps"`
}

func (r *Runner) runChecklistTool(ctx context.Context, st *taskState, u llm.Block) llm.Block {
	var in checklistInput
	if err := json.Unmarshal(u.Input, &in); err != nil || len(in.Steps) == 0 {
		return toolError(u, "invalid input: expected {\"steps\": [{\"title\": …, \"status\": …}]}")
	}
	steps := make([]checklist.Step, 0, len(in.Steps))
	for _, s := range in.Steps {
		steps = append(steps, checklist.Step{Title: st.restore(s.Title), Status: checklist.ParseStatus(s.Status)})
	}
	st.tracker.SetPlan(steps)
	st.tracker.Flush(ctx)
	return llm.Block{Type: llm.BlockToolResult, ToolUseID: u.ToolUseID, Result: fmt.Sprintf("Checklist updated (%d steps).", len(steps))}
}

func toolError(u llm.Block, msg string) llm.Block {
	return llm.Block{Type: llm.BlockToolResult, ToolUseID: u.ToolUseID, Result: msg, IsError: true}
}
