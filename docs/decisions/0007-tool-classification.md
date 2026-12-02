# 0007: Tools are `write` unless proven `read`

* Status: accepted
* Date: 2026-12-02

## Context
Write tools need human approval. A tool marked wrongly as read would bypass approval.

## Decision
A tool's class is resolved in this order:
1. an explicit `tools.servers[].classes.<tool>: read|write` in the operator config;
2. the server-level `default_class` if the operator set one;
3. the MCP annotation `readOnlyHint: true` → `read`;
4. otherwise `write`.

Annotations come from the tool server, which is semi-trusted. Operators who don't trust a server's hints should set `default_class: write` and list its read tools explicitly.
