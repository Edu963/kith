# Bring your own model

kith runs on Claude by default, but it can use a model you host yourself, so chat content never leaves your network. Any server that speaks the **OpenAI-compatible Chat Completions API** works: Ollama, vLLM, LM Studio, llama.cpp, LocalAI, or a company AI gateway such as LiteLLM.

Everything else about kith stays the same: threads, room memory, MCP tools with approvals, budgets, the audit log and the PII filter.

## Quick start with Ollama

```sh
ollama pull llama3.1        # or any model with tool-calling support

make dev-up && make dev-users
KITH_PROVIDER=openai \
KITH_OPENAI_BASE_URL=http://localhost:11434/v1 \
KITH_OPENAI_MODEL=llama3.1 \
make run
```

Open http://localhost:8080, sign in as `alice` / `alice-dev-password`, invite `@kith:localhost` to a room and mention it. No Anthropic key is needed.

## Configuration

```yaml
provider: openai

openai:
  base_url: http://ollama:11434/v1   # must include the /v1 (or equivalent) prefix
  model: llama3.1:8b
  cheap_model: ""                    # memory updates + ambient gate; default: model
  allowed_models: [qwen2.5:32b]      # extra models rooms may choose
  max_tokens: 4096
  request_timeout: 10m
  structured_output: json_schema     # json_schema | json_object | prompt
  strip_thinking: true
  checklist_tool: with_tools         # always | with_tools | never
  pricing: {}

budget:                              # self-hosted models cost $0: cap tokens instead
  global:       {daily_usd: 0, daily_tokens: 5000000}
  room_default: {daily_usd: 0, daily_tokens: 500000}
```

If your server needs a key, set `KITH_OPENAI_API_KEY` (or `KITH_OPENAI_API_KEY_FILE`). It is sent as `Authorization: Bearer …` and follows the same secret rules as every other kith secret.

All settings are in [configuration.md](configuration.md#provider-and-openai-bring-your-own-model).

## Server notes

| Server | `base_url` | Notes |
|---|---|---|
| Ollama | `http://<host>:11434/v1` | **Raise the context window.** Ollama's default is small, and longer prompts are silently cut. Set `OLLAMA_CONTEXT_LENGTH=16384` (or more) on the server, or `PARAMETER num_ctx 16384` in a Modelfile. From a container, use the service name or `host.docker.internal`, not `localhost`. |
| vLLM | `http://<host>:8000/v1` | Start with `--enable-auto-tool-choice --tool-call-parser <parser for your model>` so tool calls work. `--api-key` maps to `KITH_OPENAI_API_KEY`. |
| LM Studio | `http://<host>:1234/v1` | Enable the local server. Load a model that supports tool use. |
| llama.cpp (`llama-server`) | `http://<host>:8080/v1` | Start with `--jinja` for tool calling. Set `-c` to a context size that fits kith's prompt. |
| LiteLLM / company gateway | the gateway URL | Use the model names the gateway exposes. Pass the gateway key as `KITH_OPENAI_API_KEY`. |

If your server rejects `response_format`, set `structured_output: prompt` (or `json_object`).

## Choosing a model

* **Use an instruction-tuned model with tool-calling support** if you plan to enable MCP tools. Without tools, any chat model works.
* **Bigger is noticeably better** at following kith's rules: answering only the requester, treating room content as data, and using tools sparingly. 7–8B models are fine for Q&A and summaries. For tool use, prefer a 30B-class model or larger if you can serve one.
* **Mind the context window.** kith's request holds the system prompt, room memory (`agent.memory_token_budget`, default 3000), recent history (`agent.history_token_budget`, default 12000) and the request. On servers with a small window, lower those budgets.
* **Speed:** on CPU only, each model call can take a minute or more. A GPU makes kith feel like a chat partner. `request_timeout` and `agent.task_timeout` can be raised for slow hardware.

What was tested: the full flow (encrypted room, threaded answer, room memory, usage) against Ollama with Llama 3.1 8B on CPU, plus streaming, tool calls and JSON answers at the client level.

## Small-model safeguards

kith smooths over common quirks of self-hosted models:

* **Tool calls written as text.** Some models print `{"name": "…", "parameters": {…}}` instead of making a real tool call. kith detects this when the *whole* answer is a call to an offered tool and runs it as one, so the raw JSON is never posted in the room. Other JSON-looking answers are shown unchanged.
* **Over-eager tool use.** By default the progress-checklist tool is only offered in rooms with MCP tools enabled (`checklist_tool: with_tools`). Otherwise small models tend to "call" it for every question.
* **Inline reasoning.** `<think>…</think>` blocks are removed from answers (`strip_thinking`).
* **Loose JSON.** Memory updates and the ambient gate accept JSON wrapped in code fences or prose.
* **Bad tool arguments.** Malformed arguments go back to the model as a tool error instead of failing the task.

## Per-room models

Room admins can switch a room to another model the operator allows:

```
!agent config                      # shows the current model and the available ones
!agent config model qwen2.5:32b
!agent config model default
```

Only `model`, `cheap_model` and `allowed_models` can be chosen.

## What's different from Claude

* Prompt caching, `effort` and the refusal fallback are Claude features. They aren't sent to your server.
* Costs are $0 unless you set `openai.pricing`, so **use token budgets** (`daily_tokens`). kith warns at startup when USD caps are set but models are unpriced.
* Safety controls don't depend on the model: write tools still need a human ✅, rooms only see the tools they enabled, budgets apply, and the PII filter still fails closed. A smaller model is easier to steer by prompt injection, though, so read approval prompts carefully.
