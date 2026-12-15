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
	if _, err := db.ExecContext(ctx, SchemaDDL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("telemetry: migrate %s: %w", path, err)
	}
	return db, nil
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
