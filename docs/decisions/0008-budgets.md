# 0008: Budgets are daily, in USD and/or tokens, UTC days

* Status: accepted
* Date: 2026-12-02

## Context
Spend limits are about money, but operators also reason in tokens. Different models have very different prices.

## Decision
* Each model call records input, output, cache-read and cache-write tokens, and its cost in micro-USD from a built-in price table (overridable in config).
* Caps: `budget.global.daily_usd`, `budget.global.daily_tokens`, `budget.room_default.daily_usd`, `budget.room_default.daily_tokens`, and per-room overrides set with `!agent budget`. 0 means unlimited. Days are UTC.
* A cap is checked before a task starts and before every model call inside a task. A task that crosses the cap mid-way stops at the next turn boundary, and the bot tells the room why. One call can overshoot a cap by at most one call's cost.
* Token budgeting for the prompt is an estimate (about 4 characters per token, with a safety margin). A `count_tokens` call would itself cost latency and requests.
