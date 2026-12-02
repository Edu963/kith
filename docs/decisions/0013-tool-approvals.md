# 0013: Approving write tools by reaction

* Status: accepted
* Date: 2026-12-02

## Decision
* Every call to a `write` tool (ADR 0007) posts a notice in the task's thread: tool ID, the arguments (pretty JSON, truncated), the power level needed, and the expiry. kith adds ✅ and ❌ reactions as buttons. **Reactions from kith itself never count.**
* **Approve** (✅ ✔️ ☑️ 👍): needs power level ≥ the room's approval level (`!agent config approval-level`, default `permissions.approval_power_level` = 50) or a global admin. The requester may approve their own request if their level is high enough. Under-level approvers get one short notice explaining why.
* **Deny** (❌ ✖️ 🚫 👎 ❎): **any room member**. Stopping a write is the safe direction, so it gets the lowest bar.
* No decision within `tools.approval_timeout` (default 10 minutes) cancels the call. The task ending also cancels it. The notice is edited to show the outcome.
* When a call isn't approved, the model receives a tool error saying the call was NOT run and must not be retried. Calls go one at a time, so a single prompt never covers several calls.
* With no approval registry wired up, write tools are refused (fail closed).
* Each outcome is audited (`approval.approved|denied|timeout|cancelled`, actor = decider) and so is each tool call (`tool.call`, with outcome, class, approver and duration; arguments and results only with `audit.log_content`).

## Tool exposure
* A room sees no tools until a room admin enables a server or single tools (`!agent tools enable gh` or `gh/search_issues`). The model only sees tools in the room's allowlist, and calls to other names are rejected even if the model invents them.
* stdio servers get a minimal environment (PATH, HOME, locale, TZ, TMPDIR, CA paths) plus only the variables named in `env`. kith's own secrets (API key, Matrix credentials) never reach tool processes. HTTP and SSE headers come from named environment variables.
* Tool names shown to the model are `server__tool` (API-safe, at most 64 characters, hash-suffixed when long). Tool output is capped at `tools.max_result_chars` and handled as untrusted data.
