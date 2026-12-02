# 0003: anthropic-sdk-go v2, beta Messages endpoint, own tool loop

* Status: accepted
* Date: 2026-12-02

## Context
* The official Go SDK's current major is `github.com/anthropics/anthropic-sdk-go/v2`. The brief names the module without `/v2`; v1 is superseded.
* kith needs per-turn control: live checklist updates, approval gates for write tools, budget checks between turns, PII redaction of tool results. Anthropic's hosted Managed Agents would run the loop server-side. The brief asks for a self-hosted bot that calls tools through operator-run MCP servers.
* The default model is `claude-sonnet-5-5`, as the brief specifies. On this model `thinking: disabled` returns a 400 and forced `tool_choice` returns a 400. The API can retry a refused request on another model ("server-side fallback").

## Decision
* Use `anthropic-sdk-go/v2` through the **beta** Messages endpoint (`client.Beta.Messages.NewStreaming`), so that `fallbacks: "default"` (beta `server-side-fallback-2026-07-01`) can be enabled. It is on by default (`anthropic.refusal_fallback: true`) and can be turned off in config for platforms or models that reject it.
* kith runs its own tool loop on the Messages API rather than Managed Agents or the SDK tool runner. Approvals, checklist edits and mid-task budget checks happen between turns.
* Thinking stays at the model default (adaptive). `anthropic.effort` defaults to `medium` for the main model and `low` for the cheap model. `tool_choice` is always `auto`.
* Every call streams. `max_tokens` defaults to 16000 per turn (configurable).
* The cheap model (memory summaries, the ambient gate) defaults to `claude-haiku-5-5`.

## Consequences
The beta namespace may change shape between SDK releases. All SDK use is confined to `internal/llm/anthropic.go` behind the `llm.Client` interface.
