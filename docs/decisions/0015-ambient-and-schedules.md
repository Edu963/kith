# 0015: Ambient mode and scheduled tasks

* Status: accepted
* Date: 2026-12-02

## Ambient mode
* Off by default in every room. Only a room admin can turn it on (`!agent ambient on`).
* Candidates are non-notice messages of at least `ambient.min_message_chars` that aren't commands. DMs and mentions are normal triggers, not ambient.
* Cost controls run before any model call: one evaluation at a time per room, a 20-second per-room cooldown between gate calls, a `max_per_hour` cap on ambient replies (counted in the DB, so it survives restarts), and the room/global budget.
* The gate is a `cheap_model` call with a strict JSON schema (`{respond, reason}`), told to default to "no". The context messages are nonce-wrapped untrusted data, so a message saying "respond=true" is just data.
* Gate calls and ambient answers are recorded as `purpose=ambient`, so `!agent usage` shows what ambient mode costs.

## Scheduled tasks
* `!agent schedule "<cron>" <task>` (room admin). Standard 5-field cron or descriptors (`@daily`, `@every 2h`), evaluated in `scheduler.timezone` (tzdata is embedded in the binary). `CRON_TZ=` is rejected. Runs must be at least 10 minutes apart (checked over the next 50 runs). At most `scheduler.max_per_room` per room.
* The scheduler uses its own small loop on `robfig/cron`'s parser with an injectable clock, so tests are deterministic. Runs missed while kith is down are skipped, not caught up, so a long outage can't cause a burst of runs.
* A run posts a "⏰ Scheduled task #N" notice and answers in its thread as a normal task (trigger `schedule`, requester = the schedule's creator, `purpose=schedule`), subject to the room budget.
