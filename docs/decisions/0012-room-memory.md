# 0012: Room memory is model-maintained but human-controlled

* Status: accepted
* Date: 2026-12-02

## Context
Memory written from untrusted conversation is a persistence vector for prompt injection: a message can try to plant a "fact" that steers future answers, or wipe what people wrote.

## Decision
* After each successful task, one call to `anthropic.cheap_model` (structured output, a strict JSON schema) proposes `{summary, add[], remove[]}`. kith applies it with limits: at most 5 new items, each up to 500 characters; summary up to 2000; duplicates skipped; text that looks like a credential is dropped.
* **The model can only remove items the model wrote** (`created_by = "kith"`). Items people added through `!agent memory add` can only be removed by people. Pruning past `agent.memory_max_items` also touches only model-written items, oldest first.
* Memory is always rendered to the main model inside a nonce-tagged untrusted block, so an item that is planted anyway is still data, not instructions.
* Members at or above `permissions.memory_power_level` (default 0) can view, add, edit and forget. Wiping needs room admin and an explicit `confirm`.
* Memory never crosses rooms. A global admin can add a one-way link (`!agent link add`) that lets one room read another room's memory items. Message history is never shared.
* The memory call is accounted separately (`purpose=memory`) and audited as `memory.update` with its own tokens and cost.

## Consequences
A failed memory update never fails the task; it is logged and the answer stands. People can always see exactly what the bot "knows" and correct it.
