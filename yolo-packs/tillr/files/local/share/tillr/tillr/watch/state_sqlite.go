package watch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// SQLiteStateSchemaVersion is the schema version a standalone --state file
// records in watch_meta. A file recording another version is refused with
// both versions named rather than read or migrated.
const SQLiteStateSchemaVersion = 1

const sqliteStateVersionKey = "schema_version"

// sqliteStateBusyTimeout bounds how long a state command waits on another
// process's write transaction before SQLite answers busy.
const sqliteStateBusyTimeout = 5 * time.Second

// sqliteStateTables is every table a standalone --state file holds, in the
// order the schema creates them.
var sqliteStateTables = []string{
	"watch_meta",
	"source_cursors",
	"alert_episodes",
	"watch_events",
	"delivery_cursors",
	"watch_rule_baselines",
	"watch_rule_overrides",
	"watch_silences",
	"alert_item_links",
	"agent_watches",
	"alert_escalations",
	"watch_consumers",
}

const sqliteStateMetaDDL = `
CREATE TABLE IF NOT EXISTS watch_meta (
 key TEXT PRIMARY KEY,
 value TEXT NOT NULL
);
`

// sourceCursorsDDL holds one cursor per observation source, the fields of
// SourceCursor.
const sourceCursorsDDL = `
CREATE TABLE IF NOT EXISTS source_cursors (
 source_id TEXT PRIMARY KEY,
 epoch INTEGER NOT NULL DEFAULT 0,
 seq INTEGER NOT NULL DEFAULT 0,
 byte_offset INTEGER NOT NULL DEFAULT 0,
 dev INTEGER NOT NULL DEFAULT 0,
 ino INTEGER NOT NULL DEFAULT 0,
 updated_at INTEGER NOT NULL
);
`

// watchEventsDDL is the notice log: the columns a query reads from the tillr
// store's events table, so one query reads either backend.
const watchEventsDDL = `
CREATE TABLE IF NOT EXISTS watch_events (
 seq INTEGER PRIMARY KEY AUTOINCREMENT,
 ts INTEGER NOT NULL,
 kind TEXT NOT NULL,
 object_type TEXT,
 object_id TEXT,
 revision INTEGER,
 payload TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS watch_events_kind_seq ON watch_events(kind, seq);
CREATE INDEX IF NOT EXISTS watch_events_object ON watch_events(object_id, seq);
`

// deliveryCursorsDDL holds one (shown_seq, seen_seq) cursor per owner handle,
// with the columns of the tillr store's foreground_delivery table.
const deliveryCursorsDDL = `
CREATE TABLE IF NOT EXISTS delivery_cursors (
 owner_handle TEXT PRIMARY KEY,
 seen_seq INTEGER NOT NULL DEFAULT 0,
 shown_seq INTEGER NOT NULL DEFAULT 0,
 waiting_since INTEGER,
 last_wait_at INTEGER,
 last_reminder_batch_at INTEGER
);
`

const sqliteStateSchema = sqliteStateMetaDDL + sourceCursorsDDL + alertEpisodesDDL + alertEpisodesUnsettledIndexDDL + watchEventsDDL +
	deliveryCursorsDDL + ruleBaselinesDDL + ruleOverridesDDL + watchSilencesDDL + alertItemLinksDDL + agentWatchesDDL + alertEscalationsDDL + watchConsumersDDL

// watchConsumersDDL holds one last_seq cursor per named subscribe consumer.
const watchConsumersDDL = `
CREATE TABLE IF NOT EXISTS watch_consumers (
 consumer_id TEXT PRIMARY KEY,
 last_seq INTEGER NOT NULL DEFAULT 0,
 updated_at INTEGER NOT NULL
);
`

// SQLiteState is the standalone watch state: one self-initializing SQLite WAL
// file named by --state. Reads run on a deferred snapshot connection and writes
// on one IMMEDIATE connection, so a reader never takes the write lock.
type SQLiteState struct {
	path     string
	read     *sql.DB
	write    *sql.DB // nil when opened read-only
	readOnly bool
	sidecar  bool
	tempDir  string
}

var _ WatchState = (*SQLiteState)(nil)

// OpenSQLiteState opens the state file at path for reading and writing,
// creating and initializing it (and its directory) when missing. A file whose
// watch_meta records another schema version is refused, naming both versions.
func OpenSQLiteState(ctx context.Context, path string) (*SQLiteState, error) {
	if path == "" {
		return nil, errors.New("watch: --state needs a path")
	}
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("watch: creating the directory for state %s: %w", path, err)
		}
	}
	write, err := sql.Open("sqlite", sqliteStateDSN(path, "&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_txlock=immediate"))
	if err != nil {
		return nil, fmt.Errorf("watch: opening state %s: %w", path, err)
	}
	write.SetMaxOpenConns(1)
	st := &SQLiteState{path: path, write: write}
	if err := st.initialize(ctx); err != nil {
		write.Close()
		return nil, err
	}
	read, err := sql.Open("sqlite", sqliteStateDSN(path, "&_pragma=foreign_keys(1)"))
	if err != nil {
		write.Close()
		return nil, fmt.Errorf("watch: opening state %s: %w", path, err)
	}
	st.read = read
	return st, nil
}

// OpenSQLiteStateReadOnly opens the state file at path without ever writing
// it. A missing path creates nothing and answers an empty state; so does an
// existing file no watcher has initialized yet. A file whose watch_meta records
// another schema version is refused, naming both versions.
//
// An existing file leaves its directory exactly as found. A live writer always
// holds a <path>-wal file, so when none exists the database is quiescent and is
// opened immutable, which reads the main file without creating WAL index
// files. When a <path>-wal exists a writer may be active, so the file is opened
// mode=ro and reads through the existing WAL, which cannot tear a page.
func OpenSQLiteStateReadOnly(ctx context.Context, path string) (*SQLiteState, error) {
	if path == "" {
		return nil, errors.New("watch: --state needs a path")
	}
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return openEmptySQLiteState(ctx, path)
	}
	if err != nil {
		return nil, fmt.Errorf("watch: reading state %s: %w", path, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("watch: state %s is a directory, not a state file", path)
	}
	if info.Size() == 0 {
		return openEmptySQLiteState(ctx, path)
	}
	openPath := path
	var tempDir string
	if _, walErr := os.Stat(path + "-wal"); walErr == nil {
		if _, shmErr := os.Stat(path + "-shm"); errors.Is(shmErr, os.ErrNotExist) {
			td, mkErr := os.MkdirTemp("", "watch-ro-*")
			if mkErr != nil {
				return nil, fmt.Errorf("watch: creating temp dir for state %s: %w", path, mkErr)
			}
			cp := filepath.Join(td, filepath.Base(path))
			b, rErr := os.ReadFile(path)
			if rErr != nil {
				_ = os.RemoveAll(td)
				return nil, fmt.Errorf("watch: reading state %s: %w", path, rErr)
			}
			if wErr := os.WriteFile(cp, b, 0o600); wErr != nil {
				_ = os.RemoveAll(td)
				return nil, fmt.Errorf("watch: copying state %s: %w", path, wErr)
			}
			wb, wErr := os.ReadFile(path + "-wal")
			if wErr != nil && !errors.Is(wErr, os.ErrNotExist) {
				_ = os.RemoveAll(td)
				return nil, fmt.Errorf("watch: reading WAL for state %s: %w", path, wErr)
			}
			if wErr == nil {
				if err := os.WriteFile(cp+"-wal", wb, 0o600); err != nil {
					_ = os.RemoveAll(td)
					return nil, fmt.Errorf("watch: copying WAL for state %s: %w", path, err)
				}
			}
			openPath = cp
			tempDir = td
		}
	}
	mode := readOnlyStateMode(openPath)
	if tempDir != "" {
		mode = ""
	}
	read, err := sql.Open("sqlite", sqliteStateDSN(openPath, mode))
	if err != nil {
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
		return nil, fmt.Errorf("watch: opening state %s read-only: %w", path, err)
	}
	version, found, tables, err := readSQLiteStateVersion(ctx, read)
	if err != nil {
		read.Close()
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
		return nil, fmt.Errorf("watch: reading state %s: %w", path, err)
	}
	if !found {
		read.Close()
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
		if tables > 0 {
			return nil, fmt.Errorf("watch: %s is a SQLite database without watch_meta, not a watch state file", path)
		}
		return openEmptySQLiteState(ctx, path)
	}
	if err := checkSQLiteStateVersion(path, version); err != nil {
		read.Close()
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
		return nil, err
	}
	return &SQLiteState{path: path, read: read, readOnly: true, tempDir: tempDir}, nil
}

// openEmptySQLiteState answers an empty, read-only state held in memory, for a
// read-only open of a state file that does not exist yet.
func openEmptySQLiteState(ctx context.Context, path string) (*SQLiteState, error) {
	db, err := sql.Open("sqlite", "file::memory:?_pragma=foreign_keys(1)")
	if err != nil {
		return nil, fmt.Errorf("watch: opening an empty state for %s: %w", path, err)
	}
	// One connection that never closes: each in-memory connection is its own
	// database.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	db.SetConnMaxIdleTime(0)
	if _, err := db.ExecContext(ctx, sqliteStateSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("watch: initializing an empty state for %s: %w", path, err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO watch_meta(key, value) VALUES (?, ?)`,
		sqliteStateVersionKey, strconv.Itoa(SQLiteStateSchemaVersion)); err != nil {
		db.Close()
		return nil, fmt.Errorf("watch: initializing an empty state for %s: %w", path, err)
	}
	return &SQLiteState{path: path, read: db, readOnly: true}, nil
}

// readOnlyStateMode picks the read-only DSN options for an existing state file.
func readOnlyStateMode(path string) string {
	if _, err := os.Stat(path + "-wal"); errors.Is(err, os.ErrNotExist) {
		return "&immutable=1"
	}
	return "&mode=ro"
}

func sqliteStateDSN(path, extra string) string {
	return "file:" + path + "?_pragma=busy_timeout(" + strconv.FormatInt(sqliteStateBusyTimeout.Milliseconds(), 10) + ")" + extra
}

// initialize switches the file to WAL and, in one write transaction, creates
// the schema when the file has none or checks the recorded version when it
// does.
func (s *SQLiteState) initialize(ctx context.Context) error {
	var mode string
	if err := s.write.QueryRowContext(ctx, `PRAGMA journal_mode=WAL`).Scan(&mode); err != nil {
		return fmt.Errorf("watch: setting WAL mode on state %s: %w", s.path, err)
	}
	if !strings.EqualFold(mode, "wal") {
		return fmt.Errorf("watch: state %s answered journal mode %q, not wal", s.path, mode)
	}
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("watch: beginning the initialization of state %s: %w", s.path, err)
	}
	defer tx.Rollback()
	version, found, tables, err := readSQLiteStateVersion(ctx, tx)
	if err != nil {
		return fmt.Errorf("watch: reading state %s: %w", s.path, err)
	}
	if found {
		if err := checkSQLiteStateVersion(s.path, version); err != nil {
			return err
		}
		// A file made before ad-hoc watches gains their table in place.
		if _, err := tx.ExecContext(ctx, agentWatchesDDL); err != nil {
			return fmt.Errorf("watch: adding agent_watches to state %s: %w", s.path, err)
		}
		if _, err := tx.ExecContext(ctx, alertEscalationsDDL); err != nil {
			return fmt.Errorf("watch: adding alert_escalations to state %s: %w", s.path, err)
		}
		if _, err := tx.ExecContext(ctx, watchConsumersDDL); err != nil {
			return fmt.Errorf("watch: adding watch_consumers to state %s: %w", s.path, err)
		}
		var hasOcc int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('alert_episodes') WHERE name='occurrence_count'`).Scan(&hasOcc); err != nil {
			return fmt.Errorf("watch: checking occurrence_count on state %s: %w", s.path, err)
		}
		if hasOcc == 0 {
			if _, err := tx.ExecContext(ctx, `ALTER TABLE alert_episodes ADD COLUMN occurrence_count INTEGER NOT NULL DEFAULT 1`); err != nil {
				return fmt.Errorf("watch: adding occurrence_count to state %s: %w", s.path, err)
			}
		}
		var hasBatchCol int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('delivery_cursors') WHERE name='last_reminder_batch_at'`).Scan(&hasBatchCol); err != nil {
			return fmt.Errorf("watch: checking last_reminder_batch_at on state %s: %w", s.path, err)
		}
		if hasBatchCol == 0 {
			if _, err := tx.ExecContext(ctx, `ALTER TABLE delivery_cursors ADD COLUMN last_reminder_batch_at INTEGER`); err != nil {
				return fmt.Errorf("watch: adding last_reminder_batch_at to state %s: %w", s.path, err)
			}
		}
		for _, col := range []struct{ name, decl string }{
			{"quiet_wake_cause", "TEXT"},
			{"escalation_rung", "INTEGER NOT NULL DEFAULT 0"},
			{"escalation_reason", "TEXT"},
		} {
			var hasCol int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('alert_episodes') WHERE name=?`, col.name).Scan(&hasCol); err != nil {
				return fmt.Errorf("watch: checking %s on state %s: %w", col.name, s.path, err)
			}
			if hasCol == 0 {
				if _, err := tx.ExecContext(ctx, `ALTER TABLE alert_episodes ADD COLUMN `+col.name+` `+col.decl); err != nil {
					return fmt.Errorf("watch: adding %s to state %s: %w", col.name, s.path, err)
				}
			}
		}
		return tx.Commit()
	}
	if tables > 0 {
		return fmt.Errorf("watch: %s is a SQLite database without watch_meta, not a watch state file", s.path)
	}
	if _, err := tx.ExecContext(ctx, sqliteStateSchema); err != nil {
		return fmt.Errorf("watch: creating the schema of state %s: %w", s.path, err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO watch_meta(key, value) VALUES (?, ?)`,
		sqliteStateVersionKey, strconv.Itoa(SQLiteStateSchemaVersion)); err != nil {
		return fmt.Errorf("watch: recording the schema version of state %s: %w", s.path, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("watch: committing the initialization of state %s: %w", s.path, err)
	}
	return nil
}

type sqliteQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// readSQLiteStateVersion answers the recorded schema version, whether
// watch_meta records one, and how many tables the database holds.
func readSQLiteStateVersion(ctx context.Context, q sqliteQueryer) (version string, found bool, tables int, err error) {
	if err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`).Scan(&tables); err != nil {
		return "", false, 0, err
	}
	var hasMeta int
	if err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'watch_meta'`).Scan(&hasMeta); err != nil {
		return "", false, tables, err
	}
	if hasMeta == 0 {
		return "", false, tables, nil
	}
	err = q.QueryRowContext(ctx, `SELECT value FROM watch_meta WHERE key = ?`, sqliteStateVersionKey).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, tables, fmt.Errorf("watch_meta records no %s", sqliteStateVersionKey)
	}
	if err != nil {
		return "", false, tables, err
	}
	return version, true, tables, nil
}

func checkSQLiteStateVersion(path, version string) error {
	if version != strconv.Itoa(SQLiteStateSchemaVersion) {
		return fmt.Errorf("watch: state %s has schema version %s; this watcher reads schema version %d",
			path, version, SQLiteStateSchemaVersion)
	}
	return nil
}

// Path is the state file this handle reads.
func (s *SQLiteState) Path() string { return s.path }

// ReadOnly reports whether this handle refuses writes.
func (s *SQLiteState) ReadOnly() bool { return s.readOnly }

// Tables names the notice log and delivery cursor tables of a state file.
func (s *SQLiteState) Tables() StateTables {
	return StateTables{Events: "watch_events", Delivery: "delivery_cursors"}
}

// ItemRefsMustExist is false: a state file has no items table, so an --item
// reference is any non-empty external reference.
func (s *SQLiteState) ItemRefsMustExist() bool { return false }

// ReadState runs fn on one read snapshot.
func (s *SQLiteState) ReadState(ctx context.Context, fn func(StateReader) error) error {
	tx, err := s.read.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("watch: beginning a read of state %s: %w", s.path, err)
	}
	defer tx.Rollback()
	return fn(&sqliteStateTx{ctx: ctx, tx: tx, sidecar: s.sidecar})
}

// WriteState runs fn in one IMMEDIATE write transaction and commits it; an
// error from fn rolls back every row and notice it wrote.
func (s *SQLiteState) WriteState(ctx context.Context, fn func(StateWriter) error) error {
	if s.readOnly {
		return fmt.Errorf("watch: state %s is open read-only", s.path)
	}
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("watch: beginning a write of state %s: %w", s.path, err)
	}
	defer tx.Rollback()
	if err := fn(&sqliteStateTx{ctx: ctx, tx: tx, sidecar: s.sidecar}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("watch: committing a write of state %s: %w", s.path, err)
	}
	return nil
}

// Close closes both handles.
func (s *SQLiteState) Close() error {
	var errs []error
	if s.read != nil {
		errs = append(errs, s.read.Close())
	}
	if s.write != nil {
		errs = append(errs, s.write.Close())
	}
	if s.tempDir != "" {
		errs = append(errs, os.RemoveAll(s.tempDir))
	}
	return errors.Join(errs...)
}

type sqliteStateTx struct {
	ctx     context.Context
	tx      *sql.Tx
	sidecar bool
}

func (t *sqliteStateTx) isSidecar() bool { return t.sidecar }

func (t *sqliteStateTx) stateTables() StateTables {
	return StateTables{Events: "watch_events", Delivery: "delivery_cursors"}
}

func (t *sqliteStateTx) Query(query string, args ...any) (*sql.Rows, error) {
	return t.tx.QueryContext(t.ctx, query, args...)
}

func (t *sqliteStateTx) QueryRow(query string, args ...any) *sql.Row {
	return t.tx.QueryRowContext(t.ctx, query, args...)
}

func (t *sqliteStateTx) Exec(query string, args ...any) (sql.Result, error) {
	return t.tx.ExecContext(t.ctx, query, args...)
}

func (t *sqliteStateTx) NoticesSince(since int64, kinds ...string) ([]StateEvent, error) {
	query := `SELECT seq, ts, kind, COALESCE(object_type, ''), COALESCE(object_id, ''), payload FROM watch_events WHERE seq > ?`
	args := []any{since}
	if len(kinds) > 0 {
		query += ` AND kind IN (?` + strings.Repeat(`,?`, len(kinds)-1) + `)`
		for _, k := range kinds {
			args = append(args, k)
		}
	}
	rows, err := t.tx.QueryContext(t.ctx, query+` ORDER BY seq`, args...)
	if err != nil {
		return nil, fmt.Errorf("watch: reading notices since %d: %w", since, err)
	}
	defer rows.Close()
	var out []StateEvent
	for rows.Next() {
		var e StateEvent
		var ts int64
		var payload string
		if err := rows.Scan(&e.Seq, &ts, &e.Kind, &e.ObjectType, &e.ObjectID, &payload); err != nil {
			return nil, err
		}
		e.At = time.UnixMilli(ts)
		e.Payload = json.RawMessage(payload)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (t *sqliteStateTx) AppendNotice(e StateEvent) (int64, error) {
	if e.Kind == "" {
		return 0, errors.New("watch: a notice event needs a kind")
	}
	payload := "{}"
	if e.Payload != nil {
		encoded, err := json.Marshal(e.Payload)
		if err != nil {
			return 0, fmt.Errorf("watch: encoding the payload of %q: %w", e.Kind, err)
		}
		payload = string(encoded)
	}
	at := e.At
	if at.IsZero() {
		at = time.Now()
	}
	res, err := t.tx.ExecContext(t.ctx,
		`INSERT INTO watch_events (ts, kind, object_type, object_id, payload) VALUES (?, ?, ?, ?, ?)`,
		at.UnixMilli(), e.Kind, nullIfEmpty(e.ObjectType), nullIfEmpty(e.ObjectID), payload)
	if err != nil {
		return 0, fmt.Errorf("watch: appending %q: %w", e.Kind, err)
	}
	return res.LastInsertId()
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
