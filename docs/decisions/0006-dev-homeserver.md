# 0006: Synapse as the development and CI homeserver

* Status: accepted
* Date: 2026-12-02

## Context
The brief allows Synapse or conduwuit. conduwuit has been archived, and its forks are still settling.

## Decision
Use `matrixdotorg/synapse` with SQLite, `registration_shared_secret` (so tests can create users through the admin API) and relaxed rate limits. The config is committed in `dev/synapse/`. It is for development only and never for production.
