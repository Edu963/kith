# 0017: Bring your own model (OpenAI-compatible servers)

* Status: accepted
* Date: 2026-12-03

## Context
Many organisations can't send chat content to an external model provider and run models themselves: Ollama, vLLM, LM Studio, llama.cpp, LocalAI, or an internal gateway (often LiteLLM). Nearly all of them speak the OpenAI Chat Completions API. kith should work with them without forking the agent.

## Decision
* **One switch:** `provider: anthropic | openai`. The `openai` provider is any server that speaks `POST {base_url}/chat/completions` with streaming. The agent, memory, ambient gate, approvals, budgets, PII filter and audit are unchanged: they already used the neutral `llm.Client` interface.
* **Plain `net/http`, no SDK.** The protocol subset kith needs (SSE streaming, function tools, `response_format`, usage) is small and stable. Self-hosted servers differ in the details, so owning the code lets kith be lenient where they disagree: `{"error": "…"}` bodies as bare strings, `finish_reason: "stop"` alongside tool calls, missing usage, tool arguments that aren't valid JSON (handed back to the model as a tool error instead of failing the task).
* **Same retry rules as the Claude client**, through a shared helper: back off on 408/409/429/5xx and connection errors, honour `Retry-After`, never retry once text has been shown.
* **Structured output** (memory updates, the ambient gate): `response_format` with a JSON Schema by default, `json_object` or `prompt` for servers that don't support schemas. The schema is always repeated in the system prompt as well. Answers are parsed leniently (code fences and surrounding prose are tolerated) for both providers.
* **Small-model fixes, found by running kith on Llama 3.1 8B:**
  * Some models write a tool call as JSON *text*. While tools are offered, answers that start like JSON are held back and turned into real tool calls when the whole text is a call to an offered tool. Otherwise the text is shown unchanged at the end of the stream. Raw tool-call JSON is never posted to a room.
  * Small models call any tool they're given, even for a simple question. `openai.checklist_tool` (default `with_tools`) offers the live-checklist tool only in rooms with MCP tools enabled. The system prompt only describes the tools that are offered, and a call to a tool that wasn't offered is rejected.
  * `<think>…</think>` reasoning that some models write inline is removed from the stream, including tags split across chunks (`strip_thinking`, default on).
* **The system prompt is honest about the model.** With Claude it says so. With a self-hosted model it names the model as one the organisation hosts.
* **Model choice per room is an allowlist.** With Anthropic, any `claude-*` ID is accepted. With a self-hosted server, room admins may only pick `model`, `cheap_model` or `openai.allowed_models`, because the operator decides what is served. A room override that doesn't fit the active provider (left over after switching) is ignored.
* **Cost:** self-hosted models cost $0 unless `openai.pricing` says otherwise, so USD budgets don't limit them. kith warns at startup and the docs recommend `daily_tokens` budgets.
* The API key (`KITH_OPENAI_API_KEY`) is optional and follows the usual secret rules.

## Consequences
Model quality and speed are the operator's responsibility. kith's safety controls (approvals, allowlists, budgets, untrusted-content wrapping, PII fail-closed) don't depend on the model, so they hold. A weaker model is more easily steered by prompt injection, which makes reading approval prompts carefully even more important. Anthropic-only features (prompt caching, effort, refusal fallback) don't apply on this provider.
