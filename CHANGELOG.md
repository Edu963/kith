# Changelog

All notable changes to kith are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and kith uses
[Semantic Versioning](https://semver.org/) as described in
[docs/versioning.md](docs/versioning.md).

## [Unreleased]

### Fixed

* A clean shutdown no longer logs a spurious `Request canceled` warning from
  the Matrix library when the open `/sync` request is aborted. The same
  message is still a warning while kith is running. (#4)

## [0.1.0] - 2026-12-25

The first public release.

### Added

* **Matrix teammate.** Answers @-mentions and DMs in threads, streaming the
  reply by editing one message; one shared identity per room.
* **End-to-end encryption** with the pure-Go goolm implementation,
  cross-signing bootstrap and a recovery key; configurable key-sharing trust.
* **Live checklist** for multi-step tasks, updated in place.
* **Room memory**: facts, decisions and a rolling summary, updated after each
  task; `!agent memory` to view and edit; explicit links between rooms.
* **MCP tools** over stdio, streamable HTTP and SSE, enabled per room; write
  tools need a ✅ reaction from someone with enough power level.
* **Budgets** per room and globally (USD and/or tokens) with polite refusals;
  `!agent usage`; append-only audit log.
* **Ambient mode** (opt-in unprompted replies, rate-limited) and **scheduled
  tasks** (cron).
* **PII filter**: optional HTTP sidecar that redacts text before it reaches
  the model and restores it in replies; fails closed.
* **Bring your own model**: any OpenAI-compatible server (Ollama, vLLM,
  LM Studio, llama.cpp, gateways) besides Claude.
* **Operations**: single static binary or distroless image, SQLite or
  Postgres, JSON logs, Prometheus metrics, `/healthz` and `/readyz`.
* **Production deployment examples**: hardened Docker Compose and Kubernetes
  (kustomize) setups, Prometheus alert rules, and an
  [operations guide](docs/operations.md) covering backups, upgrades,
  monitoring and troubleshooting.
* **Verifiable releases**: cosign keyless signatures, SBOMs and SLSA build
  provenance for binaries and images.

### Security

* Hardening from a pre-production review: fixed two crash races (PII token
  map, MCP session reset), room settings now fail closed when they can't be
  loaded, graceful shutdown waits for in-flight work before closing the
  databases, handler panics are contained, and retries cover more transient
  failures.
* `golang.org/x/net` v0.64.0 (GO-2026-7051).
* CI runs govulncheck, CodeQL and OpenSSF Scorecard; actions are pinned by
  commit SHA; Dependabot keeps dependencies current.

[Unreleased]: https://github.com/Edu963/kith/compare/v0.1.0...HEAD
[0.1.0]: https://github.com/Edu963/kith/releases/tag/v0.1.0
