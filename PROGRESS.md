# Progress

Status of each milestone. "Tested" lists what is covered by automated tests.

## M0: scaffold ✅
* Done: Go module, `internal/config` (YAML + `KITH_*` env overrides + secrets from env or `*_FILE`, self-redacting `Secret`), `cmd/kith` (run / config check / config env / healthcheck / version), observability (slog, Prometheus registry, `/healthz` `/readyz` `/metrics`), Makefile, golangci-lint v2 config, distroless Dockerfile (11.7 MB, static, nonroot, built-in healthcheck), `dev/docker-compose.yml` (Synapse + optional Postgres + optional containerised bot), CI workflow (lint, unit + race, integration against Synapse, multi-arch image build).
* Tested: config defaults, env overrides, bad env values, secret files, rejection of both-set secrets and of inline secrets, redaction through fmt/json/slog, validation errors, example configs load; health and readiness endpoints; CLI exit codes.
* Notes: the Fedora-packaged golangci-lint was built with a Go RC and can't read the local stdlib export data. The Makefile prefers `$(go env GOPATH)/bin/golangci-lint` (install with `go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest`).

## M1: Matrix, E2EE, echo ✅
* Done: `internal/matrix`: password or access-token login; E2EE via goolm (pure Go) with the mautrix crypto and state stores on modernc SQLite (or Postgres); cross-signing bootstrap on first start (UIA with the bot's password), recovery key written to a 0600 file and never logged; later starts verify from `KITH_RECOVERY_KEY` or that file; configurable key-sharing trust; sync loop with exponential reconnect backoff; mautrix retries Matrix 429s and honours Retry-After (`DefaultHTTPRetries=4`); invite policy (same_server/any/list); DM detection through `is_direct` and `m.direct`; mention detection (m.mentions, pills, user ID, legacy display name); history-before-join and initial-sync filtering that still feeds state events into the state store; per-room in-memory history cache with backfill and decryption of fetched events; outgoing messages always carry explicit `m.mentions` and never pass raw HTML. zerolog is bridged into slog.
* Tested (unit): mention detection, history ring buffer, invite policy, old-event filtering, rendering (explicit empty mentions, raw HTML escaped).
* Tested (integration, Synapse): echo in thread in a plaintext and an encrypted room (reply arrives encrypted); no reply without a mention; DM triggers without a mention; the bot device is cross-signed as seen by another user; a restart reuses the same device and keeps working in an encrypted room.

## M2: Anthropic integration ✅
* Done: `internal/store` interface plus `sqlstore` (SQLite and Postgres, migrations, append-only audit triggers, every table the later milestones need); `internal/llm` (neutral types, Anthropic SDK v2 beta streaming client with server-side refusal fallback, effort, prompt caching on the system prompt plus automatic caching, kith-level retries with Retry-After, user-facing error texts, pricing table with conservative pricing for unknown models); `llm/fakeapi` (SSE fake of the Messages API: text, tool use, HTTP errors, mid-stream errors, chunk delays); `internal/prompt` (stable system prompt, nonce-tagged untrusted blocks, memory/history token budgets, truncation); `internal/agent` runner (bounded concurrency, task timeout, per-room model, streaming reply with throttled edits, usage recorded per call, refusal and max_tokens handling); bot wiring.
* Tested (unit): the store contract on SQLite **and Postgres** (room config, memory isolation between rooms, links, usage sums and breakdowns, audit UPDATE/DELETE rejected, schedules, ambient counts); the real Anthropic client against the fake API (streaming, usage, fallback beta header, effort, 429→529→success, retries exhausted, no retry on 400, no retry after streamed text, tool-use round trip with schema extras); pricing; prompt ordering, forged-tag defence, budgets, truncation; agent streaming, history/memory in context, per-room model, failure message, refusal.
* Tested (integration): in an encrypted room the model gets decrypted room history inside the untrusted block (an injected "IGNORE ALL PREVIOUS INSTRUCTIONS" line sits inside the wrapper); the answer streams into the thread; a persistent 529 ends with a failure notice in the thread.

## M3: live checklist and streaming ✅
* Done: `internal/checklist` (one notice-type status message per task in the thread, edited with m.replace: ☐ pending, ⏳ in progress, ✅ done, ❌ failed, ⏭️ skipped; the plan is capped at 15 steps and titles at 200 characters; the header moves from "Working on it" to "Done" or "Stopped"). Built-in `update_checklist` tool (strict JSON schema); the agent marks steps still running as failed when it stops. Reply streaming is throttled by `agent.stream_edit_interval`; a short preamble before a tool call is never posted (first post waits for 60 characters or the final text).
* Tested (unit): checklist render/lifecycle, no edit when unchanged, failure marking, caps; agent: checklist across 3 turns, max-turns stop, preamble suppression.
* Tested (integration): in an encrypted room a real client sees exactly two bot events (status + answer), the status edited ≥ 2 times to "✅ … / **Done**", and the streamed answer completed by edits.

## M4: room memory and commands ✅
* Done: `internal/memory` (cheap-model structured-output updater: rolling summary plus facts/decisions; the model may only remove its own items; per-room cap with pruning; secret heuristic; nonce-wrapped input). `internal/commands`: `!agent` router (quote-aware tokenizer including curly quotes; accepts a "kith: !agent …" mention form; notice replies; UserError vs internal errors), power-level helpers that fail closed when the level can't be read, global admin bypass, audit of every mutation. Commands: `help`, `config [show|model|instructions|approval-level]`, `memory [show|add|edit|forget|wipe confirm]`, `link [list|add|remove]` (global admins). `internal/policy` (effective room model, approval level, budget). The agent audits every task (`task.<trigger>`, tokens, cost; bodies only with `audit.log_content`), filters `!agent` commands from prompt history and includes linked rooms' memory. ADR 0012.
* Tested (unit): updater apply/remove rules/dedupe/secret drop/prune/bad JSON/fenced JSON/injection wrapping; command parsing, every memory/config/link command including permission denials and audit events; agent memory update + usage by purpose + audit + linked-memory isolation + log_content opt-in.
* Tested (integration): in an encrypted room alice adds a decision, bob (PL 0) is refused a wipe, the decision reaches the model prompt, the cheap-model update adds a learned fact and summary, bob sees them via `!agent memory`, and alice wipes everything.

## M5: MCP tools and approvals ✅
* Done: `internal/tools` (official MCP go-sdk v1.9.0 client; stdio, streamable HTTP and SSE transports; a minimal env allowlist for stdio; headers from env; classification per ADR 0007; background connect with backoff; reconnect after transport errors; content rendering with truncation; API-safe unique model names; readiness check). `internal/approval` (reaction-based approvals: bot reactions ignored, approve needs the power level, anyone can deny, timeout, cancel, one warning per under-level approver, the prompt edited with the outcome). Agent: per-room tool exposure, write tools gated by approval, checklist activity lines (🔧 …), tool and approval audit, metrics. `!agent tools [list|enable|disable]`. Health check `tool_servers`. ADR 0013.
* Tested (unit): classification precedence, allowlists, calls, tool errors vs transport errors, the **real stdio subprocess** (the test binary as server) with env isolation proven (`MCPTEST_SECRET` doesn't leak), missing env var, HTTP with a header from env, server loss → not ready; approvals (level, bot self-reaction ignored, deny by anyone, global admin, timeout, late reaction, ctx cancel); agent read tool, write approved/denied/timeout, allowlist enforcement, no tools without allowlist; tools commands.
* Tested (integration): streamable-HTTP MCP server, encrypted room: bob (PL 0) can't enable tools; alice enables; the read tool runs immediately; the write tool waits; bob's ✅ is refused with a notice; alice's ✅ runs it and the answer arrives; the prompt shows "Approved by". Denial with ❌ in a second test: the tool never runs.

## M6: budgets, usage, audit ✅
* Done: `internal/budget` guard (room + global daily caps in USD and/or tokens, UTC days, polite refusal with time to reset, fail closed on errors). Checked before each task and before every follow-up model call; the post-task memory update is skipped when over budget. `!agent usage` (today by purpose and model, % of budget, last 7 days, all rooms for global admins), `!agent budget [set usd|tokens …]` with the ADR 0014 raise/lower rule, `!agent audit [n]`. Audit events now cover: tasks, memory updates, commands, tool calls, approvals, budget refusals, config/budget/tools/link changes. Message bodies are only in the audit log with `audit.log_content: true` (append-only enforced by DB triggers since M2).
* Tested (unit): guard (room/global, USD/tokens, yesterday ignored, overrides, unlimited), formatting; agent refusal before any model call + audit, mid-task stop with the checklist marked stopped; usage/budget/audit commands, including the raise-needs-global-admin rule and no content echo.
* Tested (integration): with a 1500-token room cap the first mention is answered, the second is refused in-thread without calling the model; `!agent usage` shows 1 call / 1600 tokens / 107 %; `!agent audit` shows `budget.refused` and `task.mention` without message text.

## M7: ambient mode and scheduler ✅
* Done: `internal/ambient` (eligibility, per-room cooldown and single-flight, hourly cap via the store, budget check, cheap-model JSON gate on nonce-wrapped context, then a normal task with trigger `ambient`). `internal/scheduler` (cron parse with min-interval and no-TZ rules, injectable clock, add/remove at runtime, last-run tracking, skip missed runs). `!agent ambient [on|off]`, `!agent schedule ["<cron>" <task>|list|remove <id>]` (quoted, descriptor or five bare fields). Usage purposes by trigger (task/ambient/schedule/memory). tzdata embedded. ADR 0015.
* Tested (unit): ambient off by default (no model call), ineligible messages, gate no → cooldown → yes (threaded reply, agent told it's ambient) → hourly cap → reset after an hour, purpose accounting; cron parse rules; **fake clock**: fires at 09:00 Europe/Paris, not before, next day again, added/removed schedules, last-run recorded; schedule/ambient commands.
* Tested (integration): ambient off by default; after `!agent ambient on` bob's unmentioned question in an encrypted room gets a threaded answer. A schedule created via chat runs (triggered through `RunScheduleNow`; cron timing is unit-tested), posts its header, and answers in its thread.
* Note: the M4/M5 tests were tightened. The second user now waits until their own client has seen the join before speaking; otherwise their client may not share the megolm key with the bot (a test race, not a bot bug).

## M8: PII filter ✅
* Done: `internal/pii`: `Filter` interface; `Noop`; `HTTP` sidecar (redact + optional server-side restore, bearer token, timeout); per-task `Session` with placeholder merging and collision renaming, `Restore`, `RestoreJSON`; `pii.Client` wrapper for one-shot model calls. Agent: redacts the prompt and every tool result; restores streamed and final replies, tool arguments, approval prompts and checklist titles; fails closed before the first model call and mid-task. Memory and ambient calls go through the wrapper. `pii.http.restore_path` config. Metric `kith_pii_filter_errors_total`. Fake sidecar in `internal/testutil/piisidecar`. ADR 0016.
* Tested (unit): noop, redact/merge/restore, numbering collisions across calls, overlapping placeholder names, JSON restore, bearer token, fail closed without leaking text (503 and unreachable), server-side restore, wrapper redaction/restore/fail closed; agent: model never sees "Alice Martin" or the e-mail while chat shows them (no placeholder in any streamed edit), tool args restored and tool output redacted, sidecar down → no model call + notice + audit, sidecar dying mid-task stops before tool output is sent.
* Tested (integration): in an encrypted room, no request to the model API contains the name or e-mail, and the reply in the thread shows the real values; with the sidecar unreachable, the user gets the notice and the model API gets zero requests.

## M9: docs, release, handoff ✅
* Done: `README.md` (features, 5-minute quick start, production setup, command table), `docs/configuration.md` (every setting, secrets, MCP, the PII sidecar protocol, health/metrics), `docs/security.md` (assets, trust boundaries, threats and mitigations: prompt injection, tool misuse, escalation, data exposure, key handling, E2EE verification, abuse/cost; operator checklist), `SECURITY.md`, `CONTRIBUTING.md`, `CODE_OF_CONDUCT.md` (Contributor Covenant 2.1). `docs/architecture.md` now matches the real packages. Element Web added to the dev compose (`:8080`) so the quick start needs no external client. `.github/workflows/release.yml` (tag-triggered only: tests, goreleaser binaries as a **draft** release, multi-arch GHCR image) and `.goreleaser.yaml`. `anthropic.request_timeout` now applies per streamed attempt (it was configured but unused; found while documenting).
* Verified locally: `make run` against the dev Synapse (login, cross-signing bootstrap, `/readyz` ready, `kith healthcheck` exit 0); Element Web serves its config; `make image` builds (34 MB); race tests clean; Postgres store tests green.
* Not verified: `goreleaser check` (the local sandbox blocked downloading goreleaser; the config follows the v2 schema and runs only on tags); the release and CI workflows have not run on GitHub (no remote configured).

## M10: bring your own model ✅
* Requested after handoff: run kith on a self-hosted model as well as Claude.
* Done: `provider: anthropic | openai`. The `openai` provider is a new `llm.OpenAI` client for any OpenAI-compatible Chat Completions server (Ollama, vLLM, LM Studio, llama.cpp, LocalAI, LiteLLM). It covers streaming, function tools, `response_format` structured output (with `json_object` and prompt-only fallbacks), usage, lenient error parsing and the shared retry helper. Also: an optional `KITH_OPENAI_API_KEY`; a per-room model allowlist (`openai.allowed_models`; a leftover override for the wrong provider is ignored); a local pricer ($0 unless priced) with a startup warning about USD caps; and a system prompt that names the self-hosted model instead of claiming Claude. ADR 0017 and `docs/self-hosted-models.md`.
* Found by running kith on Ollama + Llama 3.1 8B, then fixed:
  * Tool calls written as JSON text were posted to the room. Such answers are now held back and turned into real tool calls.
  * The model "called" the checklist tool, or invented tools, for a simple question. New `openai.checklist_tool: with_tools` default, and tools that weren't offered are rejected.
  * Answers wrapped in fences or prose. Lenient JSON decoding for memory and the ambient gate, now used by both providers.
  * `<think>` reasoning shown in answers. Now stripped, even when a tag is split across chunks.
* Also fixed: a **pre-existing flaky bug** in the PII session (about 1 run in 10). When the filter gave one value two placeholders, the surviving one depended on Go map order, so a placeholder could fail to restore. The merge is now deterministic, by first appearance, with a regression test.
* Tests: fakeapi now also speaks the OpenAI format, so the same scripts drive both clients. New unit tests cover the client (streaming, tool round trip, structured modes, retries, error shapes, think filter, text tool calls, cut-off streams) and config/commands. The new integration test `TestSelfHostedModel` runs the full path: tools, approval, memory, per-room model. **Live, against a real local model** (Ollama, llama3.1 8B, CPU): `TestOpenAILive` (streaming, tool call round trip, JSON) and `TestSelfHostedModelLive` (encrypted room, threaded answer, memory update, usage). Both are opt-in through env vars and skipped in CI.
* Repo pushed to GitHub as **private** (`Edu963/kith`).

---

# Handoff

## What works
Everything in the spec, M0 to M10 (M10, bring your own model, was added after the first handoff). No milestone is blocked.

| Area | State |
|---|---|
| Matrix | Mentions, DMs, thread replies, edits, reactions; E2EE (pure-Go goolm) with cross-signing bootstrap and recovery key; restart-safe; invite policy; reconnect with backoff; 429 handling |
| Models | **Claude** or **your own model** (any OpenAI-compatible server: Ollama, vLLM, LM Studio, llama.cpp, LiteLLM); small-model safeguards; per-room model allowlist |
| Claude | Official Go SDK v2 (beta Messages API), streaming, kith-level retries with backoff and `Retry-After`, server-side refusal fallback, prompt caching, per-room model, user-facing failure messages |
| Prompting | Stable cached system prompt; memory and history token-budgeted and wrapped in nonce-tagged untrusted blocks |
| UX | Live checklist (☐ ⏳ ✅ ❌), throttled streaming edits, notices for commands |
| Memory | Cheap-model updates (structured output), human-editable, wipe, one-way admin links, no cross-room leakage |
| Tools | MCP stdio / streamable HTTP / SSE, read/write classification (write by default), per-room allowlist, ✅ approval with power level, ❌ by anyone, timeout |
| Money | Daily room and global caps (USD/tokens), `usage`, `budget` with a raise-needs-global-admin rule |
| Audit | Append-only (DB triggers), every action, content opt-in |
| Ambient / schedules | Off by default, cheap gate + hourly cap + cooldown; cron with timezone, min interval, fake-clock tests |
| PII | Noop + HTTP sidecar, consistent placeholders, restore on output and tool args, fail closed |
| Ops | Static binary, distroless image, SQLite/Postgres, slog, Prometheus, `/healthz` `/readyz`, CI (lint, unit + race + Postgres, integration on Synapse, multi-arch image), tag-only release workflow |

Tests: 14 end-to-end integration tests against a real Synapse with real encrypted clients (fake Claude API); unit tests in every package; store contract on SQLite and Postgres; `golangci-lint` clean.

## Run it in 5 minutes
```sh
make dev-up && make dev-users          # Synapse :8008, Element :8080, users alice/bob/kith
export ANTHROPIC_API_KEY=sk-ant-...     # real key
make run                                # kith with dev/kith.dev.yaml
# …or on your own model instead of Claude:
# KITH_PROVIDER=openai KITH_OPENAI_BASE_URL=http://localhost:11434/v1 KITH_OPENAI_MODEL=llama3.1 make run
# open http://localhost:8080, log in as alice / alice-dev-password,
# create a room, invite @kith:localhost, send "@kith hello" and "!agent help".
```

## Top next steps
1. **Smoke-test against the real Claude API.** Every Claude test uses the fake Messages API, so no request in this repo has hit the live API. (The self-hosted path *has* been tested live against Ollama.) With a real key, run one conversation per feature (tool use, structured output for memory and the ambient gate, the refusal-fallback beta header, effort) and check the built-in pricing table against current prices.
2. **Let CI run on GitHub** (the repo is pushed, private). Enable private vulnerability reporting (SECURITY.md relies on it) and, when happy, have a human cut `v0.1.0` (the release workflow publishes a *draft* release and the GHCR image).
3. **Run the whole bot on Postgres end to end.** The store is contract-tested on Postgres, but the integration suite runs the bot on SQLite. Also consider putting the mautrix crypto tables in their own Postgres schema.
4. **Durable history and long threads.** The history cache is in memory and backfilled once per room. Persisting it (or summarising long threads) would give better context after restarts.
5. **Self-hosted model at your organisation.** Try kith with the models your server actually runs, with tools enabled, on GPU hardware, and tune `checklist_tool`, history budgets and the context window ([docs/self-hosted-models.md](docs/self-hosted-models.md)).
6. **Approval and verification UX.** Per-tool auto-approve rules and "approve for the rest of this task" for trusted read-modify tools; interactive SAS verification of the bot device from Element, beyond recovery-key self-verification.
