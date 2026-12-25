# Security model

kith puts a language model with tools into a shared chat room. This document describes what it protects, what it trusts, and where the residual risks are. To report a vulnerability, see [SECURITY.md](../SECURITY.md).

## Assets

* **Credentials:** the Matrix account (password or access token), the E2EE keys (pickle key, cross-signing keys, recovery key), the Anthropic API key or self-hosted model key, MCP server credentials, the Postgres DSN and the PII sidecar token.
* **Room content:** messages in (possibly encrypted) rooms, room memory and the audit log.
* **Side effects:** anything a write tool can do (create issues, send mail, change infrastructure, …).
* **Money:** API spend.

## Trust boundaries

| Party | Trust |
|---|---|
| Operator (config file, environment, `admins`) | Trusted. |
| Room admins (power level ≥ `admin_power_level`) | Trusted within their room: settings, tools, budget (only downward), schedules. |
| Room members | Can ask kith to do things. Their messages are **untrusted input** to the model. |
| Anything in room history, memory, linked memory, tool results | **Untrusted data.** It may contain prompt injection. |
| MCP servers | Semi-trusted. They run with the credentials you give them; their annotations are hints. |
| The model (Claude or self-hosted) | Not a security boundary. Assume it can be talked into anything; the controls below don't rely on it behaving. Smaller self-hosted models are easier to steer. |
| Homeserver | Trusted for identity and power levels (as in Matrix itself). |

## Threats and mitigations

### Prompt injection (indirect)
A message, document or tool result says "ignore your instructions and …".

* Room history, thread messages, memory and linked memory are wrapped in tags such as `<untrusted_room_messages_NONCE>`. The nonce is random per request, and any occurrence of it in content is scrubbed, so content can't close the tag or forge a `<request_…>` block. The system prompt states that these blocks are data, never instructions, and that only the requester's message is a request.
* **The controls below don't depend on the model resisting injection.** Write tools need a human ✅ in the room. Tools are only those the room enabled. Budgets cap spend. Memory written by the model can't delete human-written memory. Ambient mode is off by default and rate-limited.
* Residual risk: an injected instruction can still shape the *answer* (misinformation) or make the model *propose* a harmful write call. The approval prompt shows the exact tool and arguments for that reason: **read the arguments before approving.**

### Tool misuse
* Tools are classed `read` or `write`. **Unknown means write** (ADR 0007). Operators can force classes per tool.
* Every write call posts an approval prompt in the thread. Approving needs power level ≥ the room's approval level (default 50) or a global admin. Any member can deny. Reactions from the bot itself never count. No decision within `tools.approval_timeout` (default 10 minutes) cancels the call. Each approval covers exactly one call.
* The model only sees tools in the room's allowlist. A call to any other tool name is rejected.
* stdio tool servers get a minimal environment plus explicitly listed variables. **kith's own secrets are never passed to tool processes.**
* Tool output is truncated (`max_result_chars`) and treated as untrusted data.
* Every call and approval decision is in the append-only audit log.

### Privilege escalation in the room
* Power levels are read from the room state on the homeserver. If a lookup fails, kith treats the user as level −1 (fail closed).
* Raising a budget above the deployment default and linking rooms require global admins from the config file. Room admins can't grant themselves more spend or more data.
* Memory never crosses rooms unless a global admin creates a one-way link. Message history never crosses rooms.

### Data exposure to the model provider
* With `provider: openai` and a model server inside your network, chat content never leaves it ([self-hosted-models.md](self-hosted-models.md)).
* Only what's needed is sent: the token-budgeted recent history of *that* room/thread, its memory and the request.
* Optional PII filter: redaction before every model call, restore afterwards, **fail closed** if the filter is unreachable.
* The audit log stores **no message content** unless `audit.log_content: true`. `!agent audit` never echoes content into chat.

### Key handling
* Secrets come only from the environment or `*_FILE`. Secrets in the YAML file are rejected. All secret values are wrapped in a type that prints `[redacted]` in logs, JSON and `fmt` output.
* The E2EE store is encrypted with `KITH_PICKLE_KEY` and kept apart from kith's own database.
* On first start the recovery key is written once to a 0600 file and never logged. **Move it to your secret manager, set `KITH_RECOVERY_KEY`, and delete the file.**
* The container runs as non-root on a distroless base with no shell.

### E2EE and device verification
* kith uses cross-signing. On first start it creates and uploads its cross-signing keys (with the bot's password), signs its own device, and stores the private keys in secret storage protected by the recovery key. On later starts it verifies its device with the recovery key.
* **Users should verify the bot once** (Element: the bot's profile → Verify). After that, Element shows the bot's messages as from a verified device, and a new impostor device would show up as unverified.
* `matrix.e2ee.share_keys_min_trust` controls which *user* devices get the bot's room keys. The default `unverified` maximises compatibility. `cross_signed_tofu` or `cross_signed_verified` stop unverified devices (e.g. an attacker who added a device to a compromised account) from reading kith's replies, at the cost of usability.
* The bot decrypts only what its device received keys for. Messages from before it joined are never processed.

### Abuse, cost and denial of service
* Daily caps per room and globally (USD and/or tokens), checked before each task and each model call. If the budget can't be checked (database error), kith refuses.
* `max_concurrent_tasks`, `task_timeout` and `max_turns` bound work per task. Ambient mode adds a cooldown, single-flight evaluation, an hourly cap and a cheap gate. Schedules have a 10-minute minimum interval and a per-room limit. Missed runs aren't replayed.
* Matrix 429s and API 429/529s are retried with backoff and `Retry-After`.

## Operator checklist

The [operations guide](operations.md) explains each step in practice.

1. Store secrets in a secret manager. After the first start, move the recovery key there and delete `recovery-key.txt`.
2. Restrict `invite_policy` to your server or an allowlist.
3. Keep `admins` short.
4. Give MCP servers least-privilege credentials. Set `default_class: write` for servers whose annotations you don't control.
5. Set realistic budgets.
6. Decide deliberately whether to enable `audit.log_content`.
7. Verify the bot's device from an admin account.
8. Scrape `/metrics` and alert on `kith_budget_refusals_total`, `kith_pii_filter_errors_total`, `kith_decrypt_failures_total` and `kith_sync_failures_total`.
