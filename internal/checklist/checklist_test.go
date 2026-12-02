package checklist

import (
	"context"
	"strings"
	"testing"

	"github.com/Edu963/kith/internal/testutil/fakechat"
)

func TestRenderAndLifecycle(t *testing.T) {
	chat := fakechat.New("@kith:x")
	tr := New(chat, "!r:x", "$root", nil)
	ctx := context.Background()

	tr.Flush(ctx) // nothing to show yet
	if len(chat.Sent()) != 0 || tr.Active() {
		t.Fatal("empty checklist must not post")
	}
	tr.SetPlan([]Step{{Title: "Find open issues", Status: InProgress}, {Title: "Summarise", Status: Pending}, {Title: "  ", Status: Pending}})
	tr.Flush(ctx)
	msgs := chat.Messages("!r:x")
	if len(msgs) != 1 || !msgs[0].Out.Notice || msgs[0].Out.ThreadRoot != "$root" {
		t.Fatalf("status message: %+v", msgs)
	}
	if want := "**Working on it**\n\n⏳ Find open issues\n☐ Summarise"; msgs[0].Body != want {
		t.Fatalf("render:\n%s\nwant:\n%s", msgs[0].Body, want)
	}
	tr.Flush(ctx) // unchanged → no edit
	if len(chat.Messages("!r:x")[0].Edits) != 0 {
		t.Fatal("unchanged flush must not edit")
	}
	i := tr.AddActivity("🔧 `github.search_issues`", InProgress)
	tr.UpdateActivity(i, Done, "12 results")
	tr.Finish(true, "Done")
	tr.Flush(ctx)
	m := chat.Messages("!r:x")[0]
	if len(m.Edits) != 1 {
		t.Fatalf("edits = %d", len(m.Edits))
	}
	for _, want := range []string{"**Done**", "✅ Find open issues", "☐ Summarise", "✅ 🔧 `github.search_issues` — _12 results_"} {
		if !strings.Contains(m.Body, want) {
			t.Errorf("final render missing %q:\n%s", want, m.Body)
		}
	}
}

func TestFinishFailureMarksRunningFailed(t *testing.T) {
	chat := fakechat.New("@kith:x")
	tr := New(chat, "!r:x", "$root", nil)
	tr.SetPlan([]Step{{Title: "a", Status: Done}, {Title: "b", Status: InProgress}})
	tr.Finish(false, "Stopped")
	if r := tr.Render(); !strings.Contains(r, "✅ a") || !strings.Contains(r, "❌ b") || !strings.Contains(r, "**Stopped**") {
		t.Fatalf("render = %s", r)
	}
}

func TestParseStatusAndLimits(t *testing.T) {
	for in, want := range map[string]Status{"in_progress": InProgress, "Completed": Done, "error": Failed, "whatever": Pending, "skipped": Skipped} {
		if got := ParseStatus(in); got != want {
			t.Errorf("ParseStatus(%q) = %s", in, got)
		}
	}
	tr := New(fakechat.New("@k:x"), "!r:x", "", nil)
	var many []Step
	for range 40 {
		many = append(many, Step{Title: strings.Repeat("x", 500)})
	}
	tr.SetPlan(many)
	if strings.Count(tr.Render(), "☐") != MaxSteps {
		t.Fatal("plan not capped")
	}
	if strings.Contains(tr.Render(), strings.Repeat("x", 201)) {
		t.Fatal("titles not truncated")
	}
}
