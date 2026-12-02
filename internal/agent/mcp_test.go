package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"maunium.net/go/mautrix/id"

	"github.com/Edu963/kith/internal/approval"
	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/llm/fakeapi"
	"github.com/Edu963/kith/internal/matrix"
	"github.com/Edu963/kith/internal/store"
	"github.com/Edu963/kith/internal/testutil/fakechat"
	"github.com/Edu963/kith/internal/testutil/mcptest"
	"github.com/Edu963/kith/internal/tools"
)

func withTools(t *testing.T, h *harness, allow ...string) *mcptest.Recorder {
	t.Helper()
	rec := &mcptest.Recorder{}
	cfg := config.Tools{CallTimeout: 5 * time.Second, Servers: []config.ToolServer{{Name: "gh", Transport: "stdio"}}}
	mgr := tools.NewWithConnectors(cfg, map[string]tools.Connector{"gh": func(ctx context.Context) (mcp.Transport, error) {
		ct, st := mcp.NewInMemoryTransports()
		_, err := mcptest.NewServer(rec).Connect(ctx, st, nil)
		return ct, err
	}}, "test", nil)
	mgr.Start(context.Background())
	t.Cleanup(func() { _ = mgr.Close() })
	for mgr.Ready() != nil {
		time.Sleep(5 * time.Millisecond)
	}
	h.chat.Levels["@mod:x"] = 50
	h.runner.d.Tools = mgr
	h.runner.d.Approvals = approval.New(h.chat, nil, nil)
	_ = h.store.PutRoomConfig(context.Background(), store.RoomConfig{RoomID: string(room), AllowedTools: allow})
	return rec
}

// approveWhenAsked reacts to the approval prompt with key from sender.
func approveWhenAsked(t *testing.T, h *harness, sender id.UserID, key string) {
	go func() {
		var evt id.EventID
		h.chat.WaitFor(5*time.Second, func(s []fakechat.Sent) bool {
			for _, m := range s {
				if strings.Contains(m.Body, "Approval needed") {
					evt = m.ID
					return true
				}
			}
			return false
		})
		if evt == "" {
			t.Error("no approval prompt")
			return
		}
		for h.runner.d.Approvals.Pending() == 0 {
			time.Sleep(5 * time.Millisecond)
		}
		h.runner.d.Approvals.HandleReaction(context.Background(), &matrix.Reaction{RoomID: room, Sender: sender, Target: evt, Key: key})
	}()
}

func TestReadToolRunsWithoutApproval(t *testing.T) {
	h := newHarness(t, nil)
	rec := withTools(t, h, "gh")
	h.api.Script(
		fakeapi.Reply{ToolUses: []fakeapi.ToolUse{{Name: "gh__search_issues", Input: map[string]any{"query": "login"}}}},
		fakeapi.Reply{Text: "Two issues mention login: #12 and #15."},
	)
	out := h.runner.Run(context.Background(), h.task("any login bugs?"))
	if out.Outcome != "ok" {
		t.Fatalf("%+v", out)
	}
	if got := rec.List(); len(got) != 1 || got[0] != "search_issues:login" {
		t.Fatalf("tool calls: %v", got)
	}
	reqs := h.api.Requests()
	names := strings.Join(reqs[0].ToolNames(), ",")
	if !strings.Contains(names, "gh__search_issues") || !strings.Contains(names, "gh__create_issue") || !strings.Contains(names, ChecklistTool) {
		t.Fatalf("tools offered: %s", names)
	}
	if !strings.Contains(reqs[1].AllText(), "#12 login bug") {
		t.Fatal("tool result not returned to model")
	}
	if !strings.Contains(reqs[0].SystemText(), "write tools") {
		t.Fatal("system prompt lacks tool guidance")
	}
	status := h.chat.Messages(room)[0]
	if !strings.Contains(status.Body, "✅ 🔧 `gh/search_issues`") {
		t.Fatalf("checklist = %q", status.Body)
	}
	audit, _ := h.store.ListAudit(context.Background(), string(room), 10)
	found := false
	for _, a := range audit {
		if a.Action == "tool.call" && a.Details["tool"] == "gh/search_issues" && a.Details["outcome"] == "ok" {
			found = true
			if _, ok := a.Details["arguments"]; ok {
				t.Fatal("arguments audited without log_content")
			}
		}
	}
	if !found {
		t.Fatalf("tool call not audited: %+v", audit)
	}
}

func TestWriteToolNeedsApproval(t *testing.T) {
	h := newHarness(t, nil)
	rec := withTools(t, h, "gh")
	h.api.Script(
		fakeapi.Reply{ToolUses: []fakeapi.ToolUse{{Name: "gh__create_issue", Input: map[string]any{"title": "Fix login"}}}},
		fakeapi.Reply{Text: "Created issue #99."},
	)
	approveWhenAsked(t, h, "@mod:x", "✅")
	out := h.runner.Run(context.Background(), h.task("file an issue"))
	if out.Outcome != "ok" {
		t.Fatalf("%+v", out)
	}
	if got := rec.List(); len(got) != 1 || got[0] != "create_issue:Fix login" {
		t.Fatalf("tool calls: %v", got)
	}
	var prompt string
	for _, m := range h.chat.Messages(room) {
		if strings.Contains(m.Body, "Approval needed") {
			prompt = m.Body
		}
	}
	if !strings.Contains(prompt, `"title": "Fix login"`) || !strings.Contains(prompt, "Approved by @mod:x") {
		t.Fatalf("approval prompt = %q", prompt)
	}
	audit, _ := h.store.ListAudit(context.Background(), string(room), 20)
	var approved bool
	for _, a := range audit {
		if a.Action == "approval.approved" && a.Actor == "@mod:x" {
			approved = true
		}
	}
	if !approved {
		t.Fatal("approval not audited")
	}
}

func TestWriteToolDeniedIsNotRun(t *testing.T) {
	h := newHarness(t, nil)
	rec := withTools(t, h, "gh")
	h.api.Script(
		fakeapi.Reply{ToolUses: []fakeapi.ToolUse{{Name: "gh__create_issue", Input: map[string]any{"title": "x"}}}},
		fakeapi.Reply{Text: "OK, I did not create it."},
	)
	approveWhenAsked(t, h, "@bob:x", "❌")
	h.runner.Run(context.Background(), h.task("file an issue"))
	if len(rec.List()) != 0 {
		t.Fatal("denied tool ran")
	}
	if !strings.Contains(h.api.Requests()[1].AllText(), "NOT run: denied by @bob:x") {
		t.Fatal("model not told about denial")
	}
	if !strings.Contains(h.chat.Messages(room)[0].Body, "⏭️ 🔧 `gh/create_issue` — _denied by @bob:x_") {
		t.Fatalf("checklist = %q", h.chat.Messages(room)[0].Body)
	}
}

func TestWriteToolTimesOut(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.Tools.ApprovalTimeout = 100 * time.Millisecond })
	rec := withTools(t, h, "gh")
	h.api.Script(
		fakeapi.Reply{ToolUses: []fakeapi.ToolUse{{Name: "gh__create_issue", Input: map[string]any{"title": "x"}}}},
		fakeapi.Reply{Text: "Nobody approved."},
	)
	h.runner.Run(context.Background(), h.task("file an issue"))
	if len(rec.List()) != 0 || !strings.Contains(h.api.Requests()[1].AllText(), "nobody approved in time") {
		t.Fatal("timeout must cancel the call")
	}
}

func TestToolAllowlistEnforced(t *testing.T) {
	h := newHarness(t, nil)
	rec := withTools(t, h, "gh/search_issues")
	h.api.Script(
		fakeapi.Reply{ToolUses: []fakeapi.ToolUse{{Name: "gh__create_issue", Input: map[string]any{"title": "x"}}}},
		fakeapi.Reply{Text: "done"},
	)
	h.runner.Run(context.Background(), h.task("file an issue"))
	if names := h.api.Requests()[0].ToolNames(); strings.Contains(strings.Join(names, ","), "create_issue") {
		t.Fatalf("non-allowlisted tool offered: %v", names)
	}
	if len(rec.List()) != 0 || !strings.Contains(h.api.Requests()[1].AllText(), "unknown tool") {
		t.Fatal("non-allowlisted tool must not run")
	}
}

func TestNoToolsWithoutAllowlist(t *testing.T) {
	h := newHarness(t, nil)
	withTools(t, h)
	h.runner.Run(context.Background(), h.task("hi"))
	if names := h.api.Requests()[0].ToolNames(); len(names) != 1 || names[0] != ChecklistTool {
		t.Fatalf("tools offered without allowlist: %v", names)
	}
}
