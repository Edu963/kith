# Contributing to kith

Thanks for helping! Bug reports, docs fixes and code are all welcome.

## Getting set up

Requirements: Go 1.26+, Docker with Compose, and `golangci-lint` v2 (`go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest`).

```sh
make dev-up            # Synapse (:8008) + Element Web (:8080); make dev-stop / make dev-reset to stop or wipe
make lint test         # must pass before you open a PR
make integration       # end-to-end tests against the dev Synapse (fake Claude API, no key needed)
```

Optional live checks against a self-hosted model server (e.g. Ollama):

```sh
KITH_TEST_OPENAI_URL=http://localhost:11434/v1 KITH_TEST_OPENAI_MODEL=llama3.1 go test -tags goolm -run TestOpenAILive ./internal/llm/
KITH_IT_OPENAI_URL=http://localhost:11434/v1 KITH_IT_OPENAI_MODEL=llama3.1 make integration   # adds TestSelfHostedModelLive
```

Postgres store tests run when `KITH_TEST_POSTGRES_DSN` is set. `docker compose -f dev/docker-compose.yml --profile postgres up -d` starts one, with DSN `postgres://kith:kith-dev-only@localhost:5432/kith?sslmode=disable`.

The build always uses `-tags goolm` and `CGO_ENABLED=0` (pure-Go crypto, static binary). The Makefile sets both.

## Ground rules

* **Tests come with changes.** Unit tests for logic; an integration test (`test/integration`, build tag `integration`) when behaviour in a real room changes. Don't skip, disable or weaken tests to get green.
* **Security-relevant behaviour fails closed.** That covers approvals, power levels, budgets, the PII filter and room isolation. If you touch them, update [docs/security.md](docs/security.md).
* **Untrusted content stays wrapped.** Anything from a room, memory or a tool that reaches the model must go through `internal/prompt` (nonce-tagged blocks) or an equivalent wrapper.
* **No secrets in config files, logs or test fixtures.** Use `config.Secret` for anything sensitive.
* **Record decisions.** A non-obvious design choice gets a short ADR in `docs/decisions/` (copy `0000-template.md`).
* Keep `golangci-lint run` clean. Formatting is `gofmt` + `goimports` with `github.com/Edu963/kith` as the local prefix.

## Pull requests

* One topic per PR, with a clear description of the *why*.
* Add an entry under **Unreleased** in [CHANGELOG.md](CHANGELOG.md) for anything users or operators will notice. Breaking changes go under a **Breaking** heading with upgrade steps; see [docs/versioning.md](docs/versioning.md) for what counts as breaking.
* Commit messages: imperative mood, with a short summary line.
* By contributing you agree your work is licensed under Apache-2.0 (no CLA).
* Be kind; see the [Code of Conduct](CODE_OF_CONDUCT.md).

## Project layout

See [docs/architecture.md](docs/architecture.md) for the component map. In short: `cmd/kith` (CLI), `internal/bot` (wiring and routing), `internal/matrix` (Matrix/E2EE), `internal/agent` (the task loop), `internal/prompt`, `internal/llm` (Claude and OpenAI-compatible clients, fake API), `internal/tools` (MCP), `internal/approval`, `internal/memory`, `internal/commands`, `internal/budget`, `internal/ambient`, `internal/scheduler`, `internal/pii`, `internal/store`.
