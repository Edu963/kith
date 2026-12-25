# Plan

Milestones are built in order. Each one ends with `make lint test` green and,
where it applies, `make integration` green against the dockerised Synapse. Then
a commit.

| # | Milestone | Done when |
|---|---|---|
| M0 | Scaffold: go module, config loading (YAML + env + secret files), Makefile, golangci-lint config, CI workflow, Dockerfile (distroless), `dev/docker-compose.yml` with Synapse | `kith config check` validates the example config; lint and unit tests pass; Synapse comes up healthy |
| M1 | Matrix: password or token login, auto-join on invite (with an inviter policy), E2EE via goolm, cross-signing bootstrap plus recovery key, sync with reconnect backoff, mention and DM detection, echo in thread | Integration test: alice invites the bot to a plaintext room and an encrypted room, mentions it, and gets the echo in the thread |
| M2 | Anthropic: `llm.Client`, real SDK implementation (streaming, retries, refusal fallback), prompt builder with untrusted wrapping and token budget, history cache and backfill | Unit tests for prompt assembly, plus a real-client test against the fake Messages API (429 then success, 500 exhausted); integration test asserts a model reply served by the fake API |
| M3 | Live checklist and streaming replies: status message with m.replace edits, built-in `update_checklist` tool, throttled streaming edits of the reply | Unit tests for checklist rendering and edit throttling; integration test sees the edits |
| M4 | Room memory: store, summarisation updater, `!agent memory` commands, room links | Unit tests for memory update parsing and commands; integration test for `!agent memory` |
| M5 | MCP: manager (stdio, HTTP, SSE), read/write classification, per-room allowlist, approval by reaction | Unit tests with an in-memory MCP server, approval timeout/deny/approve and power-level checks; integration test approves a write tool with ✅ |
| M6 | Budgets, usage and audit: pricing table, caps, `!agent usage`, `!agent budget`, append-only audit log | Unit tests for caps (room, global, mid-task), audit immutability on SQLite and Postgres |
| M7 | Ambient mode and scheduler: rate limiter, gate, `!agent ambient`, `!agent schedule` | Unit tests for rate limit, gate parsing and cron scheduling (fake clock) |
| M8 | PII filter: interface, no-op, HTTP sidecar, fail closed, restore on the way back | Unit tests with an httptest sidecar: round trip, unreachable sidecar means no model call |
| M9 | Docs polish, example configs, release workflow (multi-arch GHCR image, goreleaser), handoff | README quick start verified from a clean checkout |

## Testing strategy

* **Unit tests** use fakes: `llm/fake` (scripted turns), an in-memory chat fake in `agent` tests, in-memory MCP servers from the go-sdk, and SQLite `:memory:` stores. Store tests also run against Postgres when `KITH_TEST_POSTGRES_DSN` is set (CI sets it).
* **Real Anthropic client path** is tested against `llm/fakeapi`, an `httptest` server that speaks the Messages API, including SSE streaming and error codes. No API key is needed or used.
* **Integration tests** (`-tags integration`) run against Synapse from `dev/docker-compose.yml`. They register users through the shared-secret admin API, start kith in-process pointed at `llm/fakeapi`, and drive it with a mautrix test client, encrypted rooms included.
