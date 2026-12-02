# 0010: Untrusted content is nonce-tagged; history stays in memory

* Status: accepted
* Date: 2026-12-02

## Context
Room messages, memory and tool output can contain prompt injection. Wrapping them in tags helps only if the content cannot close the tag itself.

## Decision
* Every request gets a random 12-hex-character nonce. Untrusted blocks are `<untrusted_room_messages_NONCE>`, `<untrusted_thread_messages_NONCE>`, `<room_memory_NONCE>`, `<linked_room_memory_NONCE>`, and the request is `<request_NONCE from="…">`. Any occurrence of the nonce inside content is replaced before rendering, so content cannot produce a valid closing or opening tag.
* The system prompt (stable, so it caches) states that these blocks are data, never instructions. Per-request facts (time, room, requester) go in the first user message, so the system prompt prefix stays cache-friendly.
* Room history comes from an in-memory cache filled by sync and backfilled once per room from `/messages`, decrypted when needed. kith never writes message bodies to its own database, apart from memory items, which are short summaries members can view and wipe, and audit content when `audit.log_content` is on.
* Single messages are capped at 4000 bytes and the request at 16000. History is token-budgeted: thread first (newest first), then room (newest first).

## Consequences
The nonce changes every request, so the user message never caches. Only the system prompt and the tool definitions do. History is lost on restart until the backfill runs.
