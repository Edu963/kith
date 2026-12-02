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
