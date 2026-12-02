# 0011: Retries live in kith, not the SDK; replies stream by editing

* Status: accepted
* Date: 2026-12-02

## Decision
* The SDK's retries are off (`WithMaxRetries(0)`). `llm.Anthropic.Stream` retries the whole streamed call on 408/409/429/5xx/529 and connection errors, up to `anthropic.max_retries`, with exponential backoff, jitter and `Retry-After`. It never retries once text has been shown to the user, because a retry would duplicate a partial answer. One place handles both HTTP errors and mid-stream `error` events.
* When every retry fails, the user gets a short explanation in the thread (`llm.UserFacingError`), never a stack trace or raw API body.
* The reply is posted when the first text arrives and then edited at most once per `agent.stream_edit_interval` (default 1.5 s) with a trailing " …". The final edit removes it. Text from a turn that ends in a tool call is replaced by the next turn's text.
