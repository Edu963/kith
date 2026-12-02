# Progress

Status of each milestone. "Tested" lists what is covered by automated tests.

## M0: scaffold ✅
* Done: Go module, `internal/config` (YAML + `KITH_*` env overrides + secrets from env or `*_FILE`, self-redacting `Secret`), `cmd/kith` (run / config check / config env / healthcheck / version), observability (slog, Prometheus registry, `/healthz` `/readyz` `/metrics`), Makefile, golangci-lint v2 config, distroless Dockerfile (11.7 MB, static, nonroot, built-in healthcheck), `dev/docker-compose.yml` (Synapse + optional Postgres + optional containerised bot), CI workflow (lint, unit + race, integration against Synapse, multi-arch image build).
* Tested: config defaults, env overrides, bad env values, secret files, rejection of both-set secrets and of inline secrets, redaction through fmt/json/slog, validation errors, example configs load; health and readiness endpoints; CLI exit codes.
* Notes: the Fedora-packaged golangci-lint was built with a Go RC and can't read the local stdlib export data. The Makefile prefers `$(go env GOPATH)/bin/golangci-lint` (install with `go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest`).
