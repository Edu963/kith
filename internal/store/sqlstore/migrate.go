package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// migration is one schema step. ddl is run for both dialects after
// substitution of {{AUTOID}}; extra holds dialect-specific statements.
type migration struct {
	ddl      string
	sqlite   string
	postgres string
}

var migrations = []migration{
	{
		ddl: `
CREATE TABLE IF NOT EXISTS kith_room_config (
	room_id    TEXT PRIMARY KEY,
	model      TEXT NOT NULL DEFAULT '',
	ambient    INTEGER NOT NULL DEFAULT 0,
	extra      TEXT NOT NULL DEFAULT '{}',
	updated_at BIGINT NOT NULL,
	updated_by TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS kith_memory (
	id         {{AUTOID}},
	room_id    TEXT NOT NULL,
	kind       TEXT NOT NULL,
	content    TEXT NOT NULL,
	created_by TEXT NOT NULL,
	created_at BIGINT NOT NULL,
	updated_at BIGINT NOT NULL
);
CREATE INDEX IF NOT EXISTS kith_memory_room ON kith_memory (room_id, id);
CREATE TABLE IF NOT EXISTS kith_room_links (
	from_room  TEXT NOT NULL,
	to_room    TEXT NOT NULL,
	created_by TEXT NOT NULL,
	created_at BIGINT NOT NULL,
	PRIMARY KEY (from_room, to_room)
);
CREATE TABLE IF NOT EXISTS kith_usage (
	id            {{AUTOID}},
	room_id       TEXT NOT NULL,
	task_id       TEXT NOT NULL,
	model         TEXT NOT NULL,
	purpose       TEXT NOT NULL,
	input_tokens  BIGINT NOT NULL,
	output_tokens BIGINT NOT NULL,
	cache_read    BIGINT NOT NULL,
	cache_write   BIGINT NOT NULL,
	cost_micros   BIGINT NOT NULL,
	at            BIGINT NOT NULL,
	day           TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS kith_usage_at ON kith_usage (at);
CREATE INDEX IF NOT EXISTS kith_usage_room_at ON kith_usage (room_id, at);
CREATE TABLE IF NOT EXISTS kith_audit_log (
	id          {{AUTOID}},
	at          BIGINT NOT NULL,
	room_id     TEXT NOT NULL,
	actor       TEXT NOT NULL,
	action      TEXT NOT NULL,
	target      TEXT NOT NULL,
	details     TEXT NOT NULL,
	tokens      BIGINT NOT NULL,
	cost_micros BIGINT NOT NULL
);
CREATE INDEX IF NOT EXISTS kith_audit_room ON kith_audit_log (room_id, id);
CREATE TABLE IF NOT EXISTS kith_schedules (
	id          {{AUTOID}},
	room_id     TEXT NOT NULL,
	cron        TEXT NOT NULL,
	task        TEXT NOT NULL,
	created_by  TEXT NOT NULL,
	created_at  BIGINT NOT NULL,
	last_run_at BIGINT NOT NULL
);
CREATE TABLE IF NOT EXISTS kith_ambient_events (
	room_id TEXT NOT NULL,
	at      BIGINT NOT NULL
);
CREATE INDEX IF NOT EXISTS kith_ambient_room_at ON kith_ambient_events (room_id, at);
`,
		// The audit log is append-only at the database level.
		sqlite: `
CREATE TRIGGER IF NOT EXISTS kith_audit_no_update BEFORE UPDATE ON kith_audit_log
BEGIN SELECT RAISE(ABORT, 'kith_audit_log is append-only'); END;
CREATE TRIGGER IF NOT EXISTS kith_audit_no_delete BEFORE DELETE ON kith_audit_log
BEGIN SELECT RAISE(ABORT, 'kith_audit_log is append-only'); END;
`,
		postgres: `
CREATE OR REPLACE FUNCTION kith_audit_immutable() RETURNS trigger AS $$
BEGIN RAISE EXCEPTION 'kith_audit_log is append-only'; END;
$$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS kith_audit_no_change ON kith_audit_log;
CREATE TRIGGER kith_audit_no_change BEFORE UPDATE OR DELETE ON kith_audit_log
FOR EACH ROW EXECUTE FUNCTION kith_audit_immutable();
DROP TRIGGER IF EXISTS kith_audit_no_truncate ON kith_audit_log;
CREATE TRIGGER kith_audit_no_truncate BEFORE TRUNCATE ON kith_audit_log
FOR EACH STATEMENT EXECUTE FUNCTION kith_audit_immutable();
`,
	},
}

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS kith_schema_version (version INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("create version table: %w", err)
	}
	var current int
	err := s.db.QueryRowContext(ctx, `SELECT version FROM kith_schema_version`).Scan(&current)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if _, err := s.db.ExecContext(ctx, `INSERT INTO kith_schema_version (version) VALUES (0)`); err != nil {
			return err
		}
	case err != nil:
		return fmt.Errorf("read schema version: %w", err)
	}
	if current > len(migrations) {
		return fmt.Errorf("database schema version %d is newer than this kith (%d); refusing to run", current, len(migrations))
	}
	for v := current; v < len(migrations); v++ {
		if err := s.applyMigration(ctx, v+1, migrations[v]); err != nil {
			return fmt.Errorf("migration %d: %w", v+1, err)
		}
	}
	return nil
}

func (s *Store) applyMigration(ctx context.Context, version int, m migration) error {
	autoID := "INTEGER PRIMARY KEY AUTOINCREMENT"
	extra := m.sqlite
	if s.dialect == postgres {
		autoID = "BIGSERIAL PRIMARY KEY"
		extra = m.postgres
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	ddl := strings.ReplaceAll(m.ddl, "{{AUTOID}}", autoID)
	for _, stmt := range splitStatements(ddl) {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("%w\n%s", err, stmt)
		}
	}
	if strings.TrimSpace(extra) != "" {
		// Trigger bodies contain ';', so dialect extras run as one batch
		// (both drivers accept multi-statement Exec).
		if _, err := tx.ExecContext(ctx, extra); err != nil {
			return fmt.Errorf("%w\n%s", err, extra)
		}
	}
	if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE kith_schema_version SET version = ?`), version); err != nil {
		return err
	}
	return tx.Commit()
}

func splitStatements(ddl string) []string {
	var out []string
	for _, stmt := range strings.Split(ddl, ";") {
		if strings.TrimSpace(stmt) != "" {
			out = append(out, stmt)
		}
	}
	return out
}
