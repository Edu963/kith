# 0005: One SQL store, two dialects; separate crypto store

* Status: accepted
* Date: 2026-12-02

## Context
The brief asks for "one storage interface, two implementations" (SQLite default, Postgres optional). Most of the SQL is identical.

## Decision
* `store.Store` is the interface. `store/sqlstore` implements it on `database/sql`, and a `dialect` value covers the differences (placeholders `?` vs `$n`, auto-increment DDL, and how append-only is enforced: triggers vs rules). `sqlstore.OpenSQLite` and `sqlstore.OpenPostgres` are the two constructors. The shared contract test suite runs against both.
* SQLite uses `modernc.org/sqlite` (pure Go, no cgo), which keeps the distroless static image possible.
* Timestamps are stored as Unix milliseconds (`BIGINT`) for portability.
* The mautrix crypto and state stores (`go.mau.fi/util/dbutil`) go in a separate SQLite file (`<data_dir>/crypto.db`) or, with Postgres, the same database (mautrix prefixes its own tables). dbutil's cgo-only `sqlite3-fk-wal` driver is bypassed: a `*sql.DB` opened with modernc and the needed pragmas is wrapped with `dbutil.NewWithDB(db, "sqlite")`.
