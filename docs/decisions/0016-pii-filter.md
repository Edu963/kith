# 0016: PII filter protocol and fail-closed placement

* Status: accepted
* Date: 2026-12-02

## Context
Some teams must not send personal data to a model provider. A sidecar such as Ocultar can redact text, but kith has to call it at every point where text leaves for the model, and stop when it can't.

## Decision
* **Protocol.** A small HTTP/JSON contract that any sidecar can implement: `POST {url}{redact_path}` with `{"text"}` returns `{"text", "tokens"?: {placeholder: original}}`. An optional `POST {url}{restore_path}` with `{"text"}` returns `{"text"}` for filters that keep the mapping server-side. The bearer token comes from `KITH_PII_TOKEN`. kith didn't adopt a vendor-specific API; an adapter can translate if a filter's API differs.
* **What's redacted:** the first user message of each task (history, memory, request), every tool result before it goes back to the model, and every one-shot call (memory updates, the ambient gate) through `pii.Client`. The system prompt is operator text and isn't sent.
* **What's restored:** streamed and final replies (no placeholder is ever shown in chat), tool arguments before a tool runs (values inside JSON strings, so the JSON stays valid), checklist titles, and memory written by the model.
* **Consistency.** A per-task `Session` merges token maps. When a placeholder clashes with a different original from an earlier call, it is renamed (`[PERSON_1]#2`) and the same original reuses its placeholder. Replacement goes longest-first through unique markers so overlapping names can't clobber each other.
* **Fail closed.** With `pii.provider: http`, any redaction error (unreachable, non-2xx, bad JSON, empty result) means no model call. Before the first call, the task ends with a notice and a `pii.unavailable` audit event. Mid-task, it stops before sending tool output. Errors never include the text. A failed *restore* is not a leak, so it shows the placeholders instead of failing.
* The no-op filter adds no overhead.

## Consequences
Redaction adds a sidecar round trip to each model turn that carries new text. The model works with placeholders, so answers can be a little less fluent about people's names.
