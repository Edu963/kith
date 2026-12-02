# 0002: Go 1.26 minimum (brief said 1.23+)

* Status: accepted
* Date: 2026-12-02

## Context
The brief asks for Go 1.23+. The current releases of mautrix-go (v0.33), modernc.org/sqlite, go.mau.fi/util, prometheus/client_golang and golang.org/x/* all declare `go 1.26.0`.

## Decision
`go.mod` declares `go 1.26.0`. CI builds with the latest stable Go (1.26.x and newer). This meets "1.23+".

## Consequences
Contributors on Go 1.23–1.25 get an automatic toolchain download (GOTOOLCHAIN=auto) or must upgrade.
