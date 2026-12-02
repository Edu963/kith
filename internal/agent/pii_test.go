package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/llm/fakeapi"
	"github.com/Edu963/kith/internal/matrix"
	"github.com/Edu963/kith/internal/pii"
	"github.com/Edu963/kith/internal/testutil/piisidecar"
)

func withPII(t *testing.T, h *harness) *piisidecar.Server {
	t.Helper()
	sc := piisidecar.New("Alice Martin")
	t.Cleanup(sc.Close)
	h.runner.d.PII = pii.New(config.PII{Provider: "http", HTTP: config.PIIHTTP{URL: sc.URL, RedactPath: "/redact", Timeout: 2 * time.Second}}, config.Secret{})
	return sc
}

func TestPIIRedactedBeforeModelAndRestoredInChat(t *testing.T) {
	h := newHarness(t, nil)
	withPII(t, h)
	h.chat.AddHistory(room, matrix.HistoryEntry{EventID: "$h", Sender: "@bob:x", Body: "Alice Martin (alice.martin@example.org) owns billing"})
	h.api.Script(fakeapi.Reply{Text: "Billing is owned by [PERSON_1]; you can reach them at [EMAIL_1]. That's all I know about it for now.", ChunkDelay: 3 * time.Millisecond})
	out := h.runner.Run(context.Background(), h.task("who owns billing? cc alice.martin@example.org"))
	if out.Outcome != "ok" {
		t.Fatalf("%+v", out)
	}
	sent := h.api.Requests()[0].AllText()
	if strings.Contains(sent, "Alice Martin") || strings.Contains(sent, "example.org") || !strings.Contains(sent, "[PERSON_1]") {
		t.Fatalf("PII reached the model:\n%s", sent)
	}
	msg := h.chat.Messages(room)[0]
	if msg.Body != "Billing is owned by Alice Martin; you can reach them at alice.martin@example.org. That's all I know about it for now." {
		t.Fatalf("final = %q", msg.Body)
	}
	for _, e := range append([]string{msg.Out.Markdown}, msg.Edits...) {
		if strings.Contains(e, "[PERSON_") || strings.Contains(e, "[EMAIL_") {
			t.Fatalf("placeholder shown in chat: %q", e)
		}
	}
}

func TestPIIToolArgsRestoredAndResultsRedacted(t *testing.T) {
	h := newHarness(t, nil)
	withPII(t, h)
	rec := withTools(t, h, "gh")
	h.api.Script(
		fakeapi.Reply{ToolUses: []fakeapi.ToolUse{{Name: "gh__search_issues", Input: map[string]any{"query": "[PERSON_1]"}}}},
		fakeapi.Reply{Text: "No issues mention them."},
	)
	h.runner.Run(context.Background(), h.task("any issues about Alice Martin?"))
	if got := rec.List(); len(got) != 1 || got[0] != "search_issues:Alice Martin" {
		t.Fatalf("tool got %v (args must be restored)", got)
	}
	second := h.api.Requests()[1].AllText()
	if strings.Contains(second, "Alice Martin") || !strings.Contains(second, `match "[PERSON_1]"`) {
		t.Fatalf("tool output not redacted:\n%s", second)
	}
}

func TestPIIFailsClosed(t *testing.T) {
	h := newHarness(t, nil)
	sc := withPII(t, h)
	sc.SetFail(true)
	out := h.runner.Run(context.Background(), h.task("hello Alice Martin"))
	if out.Outcome != "pii_error" || len(h.api.Requests()) != 0 {
		t.Fatalf("outcome=%s model calls=%d", out.Outcome, len(h.api.Requests()))
	}
	if msgs := h.chat.Messages(room); len(msgs) != 1 || !strings.Contains(msgs[0].Body, "privacy filter is unavailable") {
		t.Fatalf("notice: %+v", msgs)
	}
	audit, _ := h.store.ListAudit(context.Background(), string(room), 5)
	if len(audit) == 0 || audit[0].Action != "pii.unavailable" {
		t.Fatalf("audit: %+v", audit)
	}
}

func TestPIIFailureMidTaskStops(t *testing.T) {
	h := newHarness(t, nil)
	sc := withPII(t, h)
	withTools(t, h, "gh")
	h.api.SetHandler(func(fakeapi.Request) fakeapi.Reply {
		sc.SetFail(true) // the sidecar dies after the first model call
		return fakeapi.Reply{ToolUses: []fakeapi.ToolUse{{Name: "gh__search_issues", Input: map[string]any{"query": "x"}}}}
	})
	out := h.runner.Run(context.Background(), h.task("search"))
	if out.Outcome != "pii_error" || len(h.api.Requests()) != 1 {
		t.Fatalf("outcome=%s calls=%d: tool output must not be sent unredacted", out.Outcome, len(h.api.Requests()))
	}
}
