# 0009: Permissions model

* Status: accepted
* Date: 2026-12-02

## Decision
* **Global admins** (`admins:` list of MXIDs in the config) can do anything in any room the bot is in, including `!agent link`.
* **Room admins** are members whose power level is at least `permissions.admin_power_level` (default 50). They can change room config, tools, budgets, ambient mode and schedules.
* **Members** can talk to the bot, view memory and usage, and add, edit or forget memory items if their power level is at least `permissions.memory_power_level` (default 0). Wiping all memory requires room admin.
* **Approvers** for write tools need a power level of at least the room's `approval_power_level` (default 50). The bot's own reactions never count.
* **Room links** (memory sharing across rooms) can only be created by global admins. A link is one-way (`A reads B`) and is listed by `!agent link list`.
* **Invites**: `matrix.invite_policy` is `same_server` (default), `any`, or `list` (with `matrix.allowed_inviters`).
