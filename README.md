# kith

[![CI](https://github.com/Edu963/kith/actions/workflows/ci.yml/badge.svg)](https://github.com/Edu963/kith/actions/workflows/ci.yml)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)
[![Go](https://img.shields.io/github/go-mod/go-version/Edu963/kith)](go.mod)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/Edu963/kith/badge)](https://scorecard.dev/viewer/?uri=github.com/Edu963/kith)

**A self-hosted AI teammate for Matrix and Element.**

kith joins your rooms as one shared teammate. @-mention it (or DM it) and it answers in a thread, showing a live checklist while it works. It remembers each room's context, uses your MCP tools (asking a person to approve anything that changes something) and stays within the spend limits you set. Encrypted rooms work, with cross-signing.

kith is an independent open-source project. It is not affiliated with Anthropic or Element, and it is licensed under Apache-2.0.

```
alice:  @kith what did we decide about the Friday deploy freeze? and file an issue to document it
kith:   Working on it
        ✅ Look up the decision in memory
        ✅ 🔧 github/search_issues
        ⏳ 🔧 github/create_issue — waiting for approval
kith:   🔐 Approval needed: github/create_issue … React ✅ to approve (power level ≥ 50) or ❌ to deny.
bob:    ✅
kith:   We decided on 14 Nov: no production deploys after 14:00 UTC on Fridays. I filed #231 "Document the Friday deploy freeze".
```

## Features

* **Mentions and DMs, threaded replies.** One identity per room. Replies stream in by editing a single message, never a burst of fragments.
* **Live checklist.** Multi-step tasks show a status message that updates in place: ☐ → ⏳ → ✅ / ❌.
* **Room memory.** Facts, decisions and a rolling summary, updated after each task by a cheap model call. Anyone can view it with `!agent memory`; members can edit it; room admins can wipe it. Nothing crosses rooms unless a global admin links them.
* **MCP tools.** stdio, streamable HTTP and SSE servers, enabled per room. Each tool is classed as read or write, and **write tools need a ✅ reaction** from someone with enough power level, within a time limit, or the call is cancelled.
* **Budgets.** Daily caps per room and globally, in USD and/or tokens, with a polite refusal when a cap is reached. `!agent usage` shows the spend.
* **Audit log.** Append-only (enforced by the database). Records who, what, when, room, tokens and cost. Message bodies are stored only if you opt in.
* **Ambient mode** (off by default). kith speaks up unprompted only when a cheap "would this help?" check says yes, at most N times per hour.
* **Scheduled tasks.** `!agent schedule "0 9 * * 1" summarise last week's decisions`.
* **PII filter hook.** Redact before the model and restore after, through an HTTP sidecar such as Ocultar. It **fails closed**: if the filter is unreachable, nothing is sent.
* **Prompt-injection hygiene.** Room content is wrapped as untrusted data, in tags with a random per-request suffix that content can't forge. See [docs/security.md](docs/security.md).
* **Bring your own model.** Run on Claude, or on a model you host yourself (Ollama, vLLM, LM Studio, llama.cpp, LiteLLM, … anything OpenAI-compatible), so chat content never leaves your network. See [docs/self-hosted-models.md](docs/self-hosted-models.md).
* **Operations.** A single static binary or a ~35 MB distroless image, SQLite or Postgres, `slog` logs, Prometheus metrics, health endpoints, retries with backoff on Matrix and API rate limits.

## Quick start (local, about 5 minutes)

You need Docker (with Compose), Go 1.26+ and an [Anthropic API key](https://console.anthropic.com/), or your own model server (see below).

```sh
git clone https://github.com/Edu963/kith && cd kith

make dev-up       # throwaway Synapse on :8008 and Element Web on :8080
make dev-users    # creates @alice (admin), @bob and the bot account @kith on "localhost"

export ANTHROPIC_API_KEY=sk-ant-...   # your key; never put it in a file in the repo
make run          # builds and starts kith with dev/kith.dev.yaml
```

Then:

1. Open **http://localhost:8080** and sign in as `alice` / `alice-dev-password`.
2. Create a room (encrypted is fine) and invite `@kith:localhost`. kith joins right away.
3. Send `@kith what can you do?`. The answer arrives in a thread.
4. Try `!agent help`, `!agent memory`, `!agent usage`.

**No Claude key, or your own AI?** Point kith at any OpenAI-compatible server instead:

```sh
KITH_PROVIDER=openai KITH_OPENAI_BASE_URL=http://localhost:11434/v1 KITH_OPENAI_MODEL=llama3.1 make run
```

On first start kith creates cross-signing keys and writes its **recovery key** to `data/recovery-key.txt`. In production, move it to your secret store and pass it as `KITH_RECOVERY_KEY`.

Stop kith with `Ctrl+C`, then:

* `make dev-stop` stops the chat server and Element but **keeps** the users, rooms and kith's memory. `make dev-up` and `make run` bring it all back.
* `make dev-reset` **deletes** all of it (the chat server's data and kith's `data/` folder) for a clean start. Run `make dev-up && make dev-users` again afterwards.

To run kith in a container too: `ANTHROPIC_API_KEY=... docker compose -f dev/docker-compose.yml --profile bot up -d --build`.

## Production setup

1. Create a Matrix account for the bot on your homeserver.
2. Write a config file starting from [`examples/kith.yaml`](examples/kith.yaml). At least set `matrix.homeserver`, `matrix.user_id` and `admins`.
3. Provide the secrets as environment variables, or as files via `NAME_FILE`:

   | Variable | Purpose |
   |---|---|
   | `KITH_MATRIX_PASSWORD` or `KITH_MATRIX_ACCESS_TOKEN` | bot login (a password is needed once to bootstrap cross-signing) |
   | `KITH_PICKLE_KEY` | encrypts the bot's E2EE keys at rest; a long random string, keep it stable |
   | `KITH_RECOVERY_KEY` | after the first start, the recovery key from `recovery-key.txt` |
   | `ANTHROPIC_API_KEY` | Claude API key (default provider) |
   | `KITH_OPENAI_API_KEY` | optional key for your own model server (`provider: openai`) |
   | `KITH_POSTGRES_DSN` | when `storage.driver: postgres` |
   | `KITH_PII_TOKEN` | optional bearer token for the PII sidecar |

4. Run it with one of the hardened examples, pinned to a release version:

   * **Docker Compose:** [`deploy/compose`](deploy/compose/README.md)
   * **Kubernetes:** [`deploy/kubernetes`](deploy/kubernetes/README.md)

   Images are published to `ghcr.io/edu963/kith` for each release, with binaries for Linux and macOS on the releases page.
   `kith config check` validates a config without starting.

5. Follow the first-start steps in the [operations guide](docs/operations.md): save the recovery key, verify the bot's device.
6. Invite the bot to a room. Room admins enable tools with `!agent tools enable <server>`.

Run **one** kith instance per bot account. The [operations guide](docs/operations.md) covers backups, upgrades, monitoring and troubleshooting.

The secrets are never read from the config file (a secret placed there is a validation error) and never logged. Every config key can also be set as `KITH_<PATH>`; `kith config env` lists them. See [docs/configuration.md](docs/configuration.md).

## Chat commands

| Command | Who | What |
|---|---|---|
| `!agent help` | anyone | list commands |
| `!agent config [model … \| instructions … \| approval-level N]` | view: anyone · change: room admin | room settings |
| `!agent memory [add \| edit \| forget \| wipe]` | memory level (default everyone) · wipe: room admin | view and edit room memory |
| `!agent tools [enable \| disable] <server[/tool]>` | view: anyone · change: room admin | which MCP tools the room can use |
| `!agent usage` | anyone | today's and this week's tokens and cost |
| `!agent budget [set usd\|tokens <v>]` | room admin (raising above the default: global admin) | daily budget |
| `!agent audit [n]` | room admin | recent audit events (never message content) |
| `!agent ambient on\|off` | room admin | unprompted replies |
| `!agent schedule "<cron>" <task>` / `list` / `remove <id>` | room admin | scheduled tasks |
| `!agent link add\|remove <!room:server>` | global admin | let this room read another room's memory |

"Room admin" means power level ≥ `permissions.admin_power_level` (default 50) or listed in `admins`.

## Documentation

* [Architecture](docs/architecture.md): components, request lifecycle, data model.
* [Configuration](docs/configuration.md): every setting, the PII sidecar protocol and MCP setup.
* [Bring your own model](docs/self-hosted-models.md): Ollama, vLLM, LM Studio, llama.cpp and gateways.
* [Operations](docs/operations.md): deploying, backups, upgrades, monitoring, troubleshooting.
* [Security](docs/security.md): threat model (prompt injection, tool misuse, keys, E2EE verification).
* [Decision records](docs/decisions/): why things are the way they are.
* [Versioning](docs/versioning.md) and the [changelog](CHANGELOG.md).
* [Contributing](CONTRIBUTING.md) · [Security policy](SECURITY.md) · [Code of conduct](CODE_OF_CONDUCT.md).

## Development

```sh
make lint test          # golangci-lint + unit tests (Postgres store tests run when KITH_TEST_POSTGRES_DSN is set)
make integration        # end-to-end against the dockerised Synapse: real E2EE clients, fake Claude API
```

The integration suite talks to a real homeserver with real encrypted clients. A local fake of the Messages API (`internal/llm/fakeapi`) stands in for the model, so no API key is needed.

## License

Apache License 2.0. See [LICENSE](LICENSE).
