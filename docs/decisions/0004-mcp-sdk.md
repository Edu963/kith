# 0004: Official MCP go-sdk

* Status: accepted
* Date: 2026-12-02

## Context
The brief prefers `modelcontextprotocol/go-sdk` "if it's mature enough". At v1.9.0 it is stable (v1 API guarantee), supports stdio command, streamable HTTP and SSE client transports, and has in-memory transports, which make tests easy.

## Decision
Use `github.com/modelcontextprotocol/go-sdk` v1.x. mark3labs/mcp-go is not used.
