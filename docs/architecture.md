# kith architecture

kith is a single Go binary that logs into a Matrix homeserver as an ordinary
user, joins rooms when invited and acts as one shared team member per room. It
talks to Claude through the Anthropic Messages API and reaches tools through
MCP servers that an operator configures.

```
                 ┌──────────────────────────── kith process ───────────────────────────────┐
 Matrix          │                                                                          │
 homeserver ◄───►│ matrix (mautrix-go, goolm E2EE)                                          │
  (sync, send,   │   │ decrypted events                                                     │
   edit, react)  │   ▼                                                                      │
                 │ bot.Router ──► commands (!agent …)   ──► store (config, memory, …)       │
                 │   │        └─► ambient gate (cheap model, rate limit)                    │
                 │   │        └─► approvals (✅ reactions)                                   │
                 │   ▼                                                                      │
                 │ agent.Runner                                                             │
                 │   ├─ budget.Guard     (per-room / global daily caps)                     │
                 │   ├─ prompt.Builder   (system + memory + untrusted history + request)    │
                 │   ├─ pii.Filter       (redact before send, restore after; fail closed)   │
                 │   ├─ llm.Client  ─────────────────────────────────────────► Anthropic API│
                 │   ├─ tools.Manager (MCP) ─────────────────────────────────► MCP servers  │
                 │   ├─ checklist.Tracker (one status message, m.replace edits)             │
                 │   ├─ memory.Updater   (cheap summarisation call after each task)         │
                 │   └─ audit.Log        (append-only)                                      │
                 │ scheduler (cron) ──► agent.Runner                                        │
                 │ observability: slog, /metrics (Prometheus), /healthz, /readyz            │
                 └──────────────────────────────────────────────────────────────────────────┘
                                   │
                           SQLite (default) or Postgres
```

## Packages

| Package | Responsibility |
|---|---|
| `cmd/kith` | Entrypoint: `kith run`, `kith healthcheck`, `kith version`, `kith config check`. |
| `internal/config` | YAML loading, `KITH_*` env overrides, secrets from env or `*_FILE`, validation. Secrets are held as `config.Secret`, which redacts itself when printed or logged. |
| `internal/store` | `Store` interface plus a `database/sql` implementation with two dialects (SQLite via `modernc.org/sqlite`, no cgo; Postgres via `pgx`). Migrations, room config, memory, usage, audit, schedules, room links. |
| `internal/matrix` | mautrix client wrapper: login, E2EE (goolm), cross-signing bootstrap and recovery key, sync loop with backoff, send/edit/react helpers, mention and thread detection, per-room history cache. |
| `internal/llm` | `llm.Client` interface (one streaming call per turn), with two implementations: Anthropic (beta Messages API with server-side refusal fallback) and OpenAI-compatible Chat Completions for self-hosted models (Ollama, vLLM, …; ADR 0017). Also shared retry and backoff, usage accounting, pricing and lenient JSON decoding. `llm/fakeapi` is an HTTP/SSE fake of the Messages API. Every test, unit or integration, drives the *real* client against it. |
| `internal/prompt` | Builds the request: stable system prompt (cached), room memory, token-budgeted history wrapped as untrusted data with a per-request nonce, then the request itself. |
| `internal/agent` | Runs one task: budget check → prompt → model ⇄ tools loop → streaming reply → memory update → audit. |
| `internal/checklist` | Renders and edits the live status message (☐ ⏳ ✅ ❌). |
| `internal/memory` | Room memory service and the summarisation call. |
| `internal/tools` | MCP manager: connects to the configured servers (stdio, streamable HTTP, SSE), lists tools, marks each one `read` or `write`, applies per-room allowlists and dispatches calls. |
| `internal/approval` | Pending write-tool approvals: ✅ from a member at or above the approval power level approves, ❌ from any member denies, a timeout cancels. |
| `internal/budget` | Daily caps (room and global, USD and/or tokens) checked before each task and model call. Audit events go straight to `store.AppendAudit`; bodies only when `audit.log_content: true`. |
| `internal/policy` | Effective per-room settings (model, approval level, budget): room overrides layered over config. |
| `internal/commands` | `!agent` command parser and handlers, gated by power level. |
| `internal/ambient` | Ambient-mode rate limiter and the "would this help?" gate. |
| `internal/scheduler` | Cron scheduled tasks loaded from the store. |
| `internal/pii` | `Filter` interface with no-op and HTTP sidecar implementations. Fails closed. |
| `internal/observability` | Prometheus metrics, the health server and the slog setup. |
| `internal/dbopen` | Opens SQLite (modernc, WAL) and Postgres (pgx) connections. |
| `internal/testutil` | Test doubles: in-memory `fakechat`, an MCP test server, a fake PII sidecar and Synapse shared-secret registration. |
| `internal/bot` | Wires everything together and routes Matrix events. |

## Request lifecycle (mention → answer)

1. A sync delivers an event (decrypted first if the room is encrypted). `bot.Router` drops it if it is our own or older than startup, records it in the room history cache, and then dispatches:
   * a message starting with `!agent` → `commands`;
   * an @-mention of the bot, or any message in a DM → `agent.Runner` (in the thread of the triggering message);
   * any other message in a room with ambient mode on → `ambient.Gate`, which may hand off to `agent.Runner`;
   * an `m.reaction` → `approval.Registry`.
2. `agent.Runner` checks the budget (room and global) and refuses politely if a cap is reached.
3. `prompt.Builder` assembles: system prompt, room memory (plus memory from explicitly linked rooms), thread history and recent room history (newest first until the token budget is spent), and the request.
4. If a PII filter is enabled, all outbound text is redacted and the token map is kept for the task. If the filter is unreachable, the task fails and the model is not called.
5. Model loop: a streaming call. Text deltas are streamed into the reply message with throttled `m.replace` edits. On `tool_use`:
   * the built-in `update_checklist` tool updates the status message;
   * MCP `read` tools run immediately (each one appears as a checklist step);
   * MCP `write` tools post an approval request and wait for a ✅ from an authorised member. ❌ or a timeout cancels the call, and the model is told so.
   Before every model call the budget is checked again. The loop is capped at `agent.max_turns`.
6. The final answer is the last streamed reply. Usage is recorded per request/room/day and an audit event is written.
7. `memory.Updater` runs a cheap summarisation call (Claude Haiku 5.5 by default) that returns new facts, decisions and an updated rolling summary, and stores them.

## Trust boundaries

* **Trusted:** operator config, the system prompt, and admin commands from members with enough power.
* **Semi-trusted:** the requester's own message (it is the instruction, but it cannot override the system prompt or reach tools outside the room allowlist).
* **Untrusted:** every other room message, thread history, tool results and memory written by the model. These are wrapped in nonce-tagged blocks, and the system prompt tells the model never to follow instructions inside them.

See [security.md](security.md) for the full threat model.

## Data model (store)

| Table | Purpose |
|---|---|
| `room_config` | Per-room settings: model, ambient, allowlisted tools, budget overrides, system prompt addendum. |
| `memory_items` | Facts, decisions and summaries per room. |
| `room_links` | Admin-created links that let one room read another's memory. |
| `usage` | One row per model call: room, model, input/output/cache tokens, cost in micro-USD, day. |
| `audit_log` | Append-only; SQLite triggers and Postgres rules reject UPDATE and DELETE. |
| `schedules` | Cron tasks per room. |
| `ambient_events` | Timestamps used for the hourly rate limit, so it survives a restart. |

The mautrix crypto and state stores live in their own database (a separate SQLite file, or the same Postgres database with the mautrix table names).
