# Configuration

kith reads one YAML file (`-config`, else `$KITH_CONFIG`, else `./kith.yaml`), then applies environment overrides, then loads secrets from the environment. [`examples/kith.yaml`](../examples/kith.yaml) is a complete annotated example. Every key not set keeps its default.

```sh
kith config check -config kith.yaml   # validate (also checks that required secrets are present)
kith config env                       # list every environment variable kith understands
```

## Precedence and environment overrides

1. Built-in defaults.
2. The YAML file. Unknown keys are an error, which catches typos and misplaced secrets.
3. `KITH_<YAML_PATH>` environment variables, e.g. `KITH_MATRIX_HOMESERVER`, `KITH_BUDGET_ROOM_DEFAULT_DAILY_USD=2.5`, `KITH_ADMINS=@a:x,@b:x` (lists are comma-separated, durations use Go syntax like `90s` or `10m`).

## Secrets

Secrets are **only** read from the environment, or from a file named by `NAME_FILE` (Docker/Kubernetes secrets). Setting both `NAME` and `NAME_FILE` is an error. A secret written into the YAML file is rejected. Secret values print as `[redacted]` in logs, JSON and `fmt` output.

| Variable | Required | Purpose |
|---|---|---|
| `KITH_MATRIX_PASSWORD` | one of the two | Bot password. Needed on first start to bootstrap cross-signing (user-interactive auth). |
| `KITH_MATRIX_ACCESS_TOKEN` | one of the two | Alternative login; cross-signing bootstrap then needs an existing recovery key. |
| `KITH_PICKLE_KEY` | with E2EE | Encrypts the bot's Olm/Megolm keys at rest. Changing it makes the stored keys unreadable. |
| `KITH_RECOVERY_KEY` | recommended | Recovery key printed into `recovery-key.txt` on first start; lets a new deployment verify itself. |
| `ANTHROPIC_API_KEY` | with `provider: anthropic` | Claude API key. |
| `KITH_OPENAI_API_KEY` | no | Key for your own model server (`provider: openai`), sent as a bearer token. |
| `KITH_POSTGRES_DSN` | with Postgres | e.g. `postgres://kith:…@db:5432/kith?sslmode=require` |
| `KITH_PII_TOKEN` | no | Bearer token sent to the PII sidecar. |

## Settings

### `log`, `data_dir`, `admins`, `http`

| Key | Default | Notes |
|---|---|---|
| `log.level` | `info` | `debug`, `info`, `warn`, `error` |
| `log.format` | `json` | `json` or `text` |
| `data_dir` | `./data` | SQLite databases and the generated recovery key |
| `admins` | `[]` | Global admins (full Matrix IDs): every room permission, linking rooms, raising budgets |
| `http.listen` | `:9090` | `/healthz` (liveness), `/readyz` (database, Matrix sync, tool servers), `/metrics` (Prometheus) |

### `matrix`

| Key | Default | Notes |
|---|---|---|
| `homeserver` | — | Client-server API base URL |
| `user_id` | — | e.g. `@kith:example.org` |
| `device_name`, `display_name` | `kith` | `display_name` is also matched as a legacy mention |
| `invite_policy` | `same_server` | Whose invites kith accepts: `same_server`, `any` or `list` (with `allowed_inviters`) |
| `command_prefix` | `!agent` | Must start with `!` |
| `e2ee.enabled` | `true` | Pure-Go Olm/Megolm (goolm) |
| `e2ee.bootstrap_cross_signing` | `true` | Create cross-signing keys and secret storage on first start |
| `e2ee.recovery_key_file` | `<data_dir>/recovery-key.txt` | Written once, mode 0600 |
| `e2ee.share_keys_min_trust` | `unverified` | Which **user devices** receive the bot's room keys: `unverified`, `cross_signed_tofu`, `cross_signed_verified`. Stricter settings mean users with unverified devices can't read the bot's replies. |

### `storage`

`driver: sqlite` (default; `sqlite_path` defaults to `<data_dir>/kith.db`) or `postgres` (DSN from `KITH_POSTGRES_DSN`). The E2EE key store lives in a separate database (`<data_dir>/matrix.db`, or a separate schema in Postgres) and is never mixed with kith's own data.

### `provider`

`anthropic` (default) uses Claude through the Anthropic API. `openai` uses your own model server: anything that speaks the OpenAI-compatible Chat Completions API. See below and [self-hosted-models.md](self-hosted-models.md).

### `anthropic`

| Key | Default | Notes |
|---|---|---|
| `model` | `claude-sonnet-5-5` | Per-room override: `!agent config model <id>` |
| `cheap_model` | `claude-haiku-5-5` | Memory updates and the ambient gate |
| `effort`, `cheap_effort` | `medium`, `low` | `low` … `max` |
| `max_tokens` | `16000` | Output limit per model turn |
| `max_retries` | `3` | Retries 408/409/429/5xx/529 and connection errors with exponential backoff and `Retry-After`; never after text was already shown |
| `request_timeout` | `5m` | Per streamed attempt |
| `refusal_fallback` | `true` | Server-side fallback when the main model declines (beta) |
| `base_url` | API default | For gateways/proxies |
| `pricing` | built-in table | USD per million tokens (`input_per_mtok`, `output_per_mtok`, `cache_read_per_mtok`, `cache_write_per_mtok`). Unknown models are costed at the most expensive known rate, so budgets err on the safe side. |

<a id="provider-and-openai-bring-your-own-model"></a>
### `openai`: bring your own model

Used when `provider: openai`. Works with Ollama, vLLM, LM Studio, llama.cpp, LocalAI and gateways such as LiteLLM. Server-specific notes and model advice are in [self-hosted-models.md](self-hosted-models.md).

| Key | Default | Notes |
|---|---|---|
| `base_url` | — | Including the version prefix, e.g. `http://localhost:11434/v1` |
| `model` | — | Default model for tasks |
| `cheap_model` | `model` | Memory updates and the ambient gate |
| `allowed_models` | `[]` | Extra models room admins may pick. `model` and `cheap_model` are always allowed; nothing else is. |
| `max_tokens` | `4096` | Output limit per model turn |
| `max_retries` | `2` | Same retry rules as the Claude client |
| `request_timeout` | `10m` | Per streamed attempt |
| `structured_output` | `json_schema` | How JSON answers are requested: `json_schema` (response_format with a schema), `json_object`, or `prompt` (schema in the instructions only) |
| `strip_thinking` | `true` | Remove `<think>…</think>` reasoning from answers |
| `checklist_tool` | `with_tools` | Offer the live-checklist tool `always`, only in rooms `with_tools`, or `never` |
| `pricing` | `{}` | USD per million tokens. Unpriced models cost $0, so use `daily_tokens` budgets. |

### `agent`

`name`, `system_prompt_file` (extra operator instructions), `max_turns` (12), `history_token_budget` (12000), `history_max_messages` (60), `memory_token_budget` (3000), `stream_edit_interval` (1.5s), `task_timeout` (20m), `max_concurrent_tasks` (8), `memory_update_enabled` (true), `memory_max_items` (100 model-written items per room).

### `permissions`

| Key | Default | Gates |
|---|---|---|
| `admin_power_level` | 50 | Room settings, tools, budget, ambient, schedules, memory wipe, audit |
| `memory_power_level` | 0 | Viewing and editing memory items |
| `approval_power_level` | 50 | Approving write-tool calls (room override: `!agent config approval-level N`) |

Global `admins` pass every power-level check. Raising a room budget above `budget.room_default` and linking rooms require a global admin.

### `tools` (MCP)

```yaml
tools:
  approval_timeout: 10m     # unapproved write calls are cancelled after this
  call_timeout: 60s
  max_result_chars: 20000   # tool output is truncated before it reaches the model
  servers:
    - name: github
      transport: stdio                       # stdio | http | sse
      command: ["github-mcp-server", "stdio"]
      env: ["GITHUB_PERSONAL_ACCESS_TOKEN"]  # NAMES of variables passed through
      default_class: write
      classes: {search_issues: read, get_issue: read}
    - name: docs
      transport: http                        # streamable HTTP
      url: https://mcp.example.org/mcp
      headers_from_env: {Authorization: DOCS_MCP_AUTH}   # header → env var NAME
```

* **stdio servers** get a minimal environment (`PATH`, `HOME`, locale, `TZ`, `TMPDIR`, CA paths) plus only the variables listed in `env`. kith's own secrets are never inherited. A listed variable that isn't set is an error.
* **Classification** (ADR 0007): an explicit `classes` entry, then `default_class`, then the server's `readOnlyHint` annotation, else **write**. If you don't fully trust a server's annotations, set `default_class: write` and list its read tools explicitly.
* Rooms see **no tools** until a room admin runs `!agent tools enable <server>` or `<server>/<tool>`.

### `budget`

`global` and `room_default`, each `{daily_usd, daily_tokens}`. 0 means unlimited; days are UTC. Checked before every task and every model call.

### `audit`

`log_content: false`. Set it to true to also store request text, answers, tool arguments and results in the audit log. The log is append-only either way (UPDATE/DELETE/TRUNCATE are rejected by database triggers).

### `ambient`

`max_per_hour` (3), `min_message_chars` (20), `context_messages` (15). Off in every room until a room admin runs `!agent ambient on`.

### `scheduler`

`enabled` (true), `max_per_room` (10), `timezone` (`UTC`, IANA names). Schedules must be at least 10 minutes apart. Runs missed while kith was down are skipped.

<a id="pii"></a>
### `pii`: privacy filter sidecar

```yaml
pii:
  provider: http             # none | http
  http:
    url: http://ocultar:8080
    redact_path: /redact
    restore_path: ""         # set only if the filter keeps the token map server-side
    timeout: 5s
```

Protocol: JSON over `POST`, with `Authorization: Bearer $KITH_PII_TOKEN` when set.

```
POST {url}{redact_path}    {"text": "Ping Alice Martin"}
→ 200                      {"text": "Ping [PERSON_1]", "tokens": {"[PERSON_1]": "Alice Martin"}}

POST {url}{restore_path}   {"text": "Hello [PERSON_1]"}        (optional)
→ 200                      {"text": "Hello Alice Martin"}
```

* `tokens` is optional. When it's missing and `restore_path` is set, kith asks the sidecar to restore output.
* Placeholders can be any distinctive strings. kith keeps them consistent within a task and renames clashes.
* **Fail closed.** Any redaction error (unreachable, non-2xx, invalid or empty response) means no model call, and the room is told why.
* If your filter speaks a different API, put a small adapter in front of it.

## Health and metrics

* `GET /healthz`: the process is up.
* `GET /readyz`: database reachable, Matrix synced within the last 3 minutes, all MCP servers connected. Returns 503 with failure details otherwise.
* `GET /metrics`: `kith_events_received_total`, `kith_tasks_total{trigger,outcome}`, `kith_task_duration_seconds`, `kith_model_calls_total`, `kith_model_tokens_total{model,kind}`, `kith_model_cost_microusd_total`, `kith_tool_calls_total`, `kith_approvals_total`, `kith_budget_refusals_total`, `kith_ambient_decisions_total`, `kith_scheduled_runs_total`, `kith_pii_filter_errors_total`, `kith_sync_failures_total`, `kith_decrypt_failures_total`, `kith_active_tasks`.
* `kith healthcheck` is a built-in probe for distroless images.
