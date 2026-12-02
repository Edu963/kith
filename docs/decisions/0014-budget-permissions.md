# 0014: Who can change budgets

* Status: accepted
* Date: 2026-12-02

## Context
Room admins are people in a chat room, but the money belongs to whoever runs the deployment. If any room admin could raise their own room's cap, `budget.room_default` would only be a suggestion.

## Decision
* `!agent budget set usd|tokens <value>` needs room admin. A room admin can **lower** a cap or reset it to the default. **Raising** it above `budget.room_default` (including `unlimited`) needs a global admin from `admins:`.
* The global cap is set only in config.
* A budget that can't be checked (e.g. database errors) refuses the task: fail closed.
* `!agent usage` shows the room's numbers to anyone in the room. Global admins also see all rooms' total for today.
* `!agent audit [n]` (room admins) lists audit events. Message content is never echoed into the chat, even when `audit.log_content` stored it.
