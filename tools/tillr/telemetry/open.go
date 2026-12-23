package telemetry

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// BusyTimeout is the busy_timeout applied to every telemetry.db handle.
const BusyTimeout = 5 * time.Second

// Open creates or opens path as a WAL database, applies the telemetry schema, and
// returns a handle whose writes are isolated from state.db.
func Open(ctx context.Context, path string) (*sql.DB, error) {
	if path == "" {
		return nil, fmt.Errorf("telemetry: database path must not be empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("telemetry: create directory for %s: %w", path, err)
	}
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?_pragma=busy_timeout(%d)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=wal_autocheckpoint(0)&_txlock=immediate", path, BusyTimeout.Milliseconds()))
	if err != nil {
		return nil, fmt.Errorf("telemetry: open %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	if err := migrateLegacySamples(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("telemetry: migrate %s: %w", path, err)
	}
	if _, err := db.ExecContext(ctx, SchemaDDL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("telemetry: migrate %s: %w", path, err)
	}
	for _, column := range []struct{ name, ddl string }{
		{"seq", `ALTER TABLE telemetry_samples ADD COLUMN seq INTEGER NOT NULL DEFAULT 0`},
		{"ts", `ALTER TABLE telemetry_samples ADD COLUMN ts INTEGER NOT NULL DEFAULT 0`},
		{"object_type", `ALTER TABLE telemetry_samples ADD COLUMN object_type TEXT NOT NULL DEFAULT ''`},
		{"object_id", `ALTER TABLE telemetry_samples ADD COLUMN object_id TEXT NOT NULL DEFAULT ''`},
	} {
		if err := ensureCompatColumn(ctx, db, column.name, column.ddl); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("telemetry: migrate compatibility column %s for %s: %w", column.name, path, err)
		}
	}
	if err := migrateControlRoomRollups(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("telemetry: migrate control-room rollups for %s: %w", path, err)
	}
	return db, nil
}

func ensureCompatColumn(ctx context.Context, db *sql.DB, name, ddl string) error {
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(telemetry_samples)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, primaryKey int
		var column, columnType string
		var defaultValue any
		if err := rows.Scan(&cid, &column, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			return err
		}
		if column == name {
			return rows.Err()
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, ddl)
	return err
}

func migrateLegacySamples(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(telemetry_samples)`)
	if err != nil {
		return err
	}
	columns := map[string]bool{}
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			_ = rows.Close()
			return err
		}
		columns[name] = true
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(columns) == 0 || columns["id"] || columns["ts_ms"] {
		return nil
	}
	for _, legacy := range []string{"seq", "ts", "kind", "object_type", "object_id", "subject_key", "payload"} {
		if !columns[legacy] {
			return nil
		}
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `CREATE TABLE telemetry_samples_migrated (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  kind TEXT NOT NULL,
  subject_key TEXT NOT NULL DEFAULT '',
  ts_ms INTEGER NOT NULL,
  value REAL NOT NULL,
  is_error INTEGER NOT NULL DEFAULT 0,
  payload TEXT NOT NULL DEFAULT '{}',
  seq INTEGER NOT NULL DEFAULT 0,
  ts INTEGER NOT NULL DEFAULT 0,
  object_type TEXT NOT NULL DEFAULT '',
  object_id TEXT NOT NULL DEFAULT ''
)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO telemetry_samples_migrated
  (id, kind, subject_key, ts_ms, value, is_error, payload, seq, ts, object_type, object_id)
  SELECT seq, kind, subject_key, ts, 0, 0, payload, seq, ts, object_type, object_id
  FROM telemetry_samples`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DROP TABLE telemetry_samples`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE telemetry_samples_migrated RENAME TO telemetry_samples`); err != nil {
		return err
	}
	return tx.Commit()
}

// OpenReadOnly opens an existing telemetry.db read-only. It reports ok == false
// without creating any file when path does not exist.
func OpenReadOnly(ctx context.Context, path string) (db *sql.DB, ok bool, err error) {
	if path == "" {
		return nil, false, fmt.Errorf("telemetry: database path must not be empty")
	}
	if _, statErr := os.Stat(path); os.IsNotExist(statErr) {
		return nil, false, nil
	} else if statErr != nil {
		return nil, false, fmt.Errorf("telemetry: stat %s: %w", path, statErr)
	}
	db, err = sql.Open("sqlite", fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(%d)&_pragma=query_only(1)", path, BusyTimeout.Milliseconds()))
	if err != nil {
		return nil, false, fmt.Errorf("telemetry: open read-only %s: %w", path, err)
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, false, fmt.Errorf("telemetry: read-only ping %s: %w", path, err)
	}
	return db, true, nil
}
