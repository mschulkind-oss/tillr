package telemetrydb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/telemetry"
)

const (
	// FileName is the sibling database filename placed beside state.db.
	FileName = "telemetry.db"

	// DefaultMaxRows is the default ring-buffer row cap.
	DefaultMaxRows = 50_000

	// DefaultMaxAge is the default retention window for raw samples.
	DefaultMaxAge = 7 * 24 * time.Hour

	// DefaultBusyTimeout is the default SQLite busy_timeout for telemetry.db.
	DefaultBusyTimeout = 5 * time.Second

	// RawRetentionWindow is the Tier-2 raw sample retention contract.
	RawRetentionWindow = 24 * time.Hour

	// DefaultPruneEvery is the number of appends between automatic prune passes.
	DefaultPruneEvery = 100
)

// SiblingPath returns telemetry.db in the configured Tier-2 repository scope,
// or beside stateDBPath when Tier 2 is unset.
func SiblingPath(stateDBPath string) string {
	if stateDBPath == "" {
		return ""
	}
	stateDir := filepath.Dir(stateDBPath)
	if filepath.Base(stateDir) == ".tillr" {
		repoRoot := filepath.Dir(stateDir)
		if path, err := settings.Tier2Path(repoRoot, FileName, os.Getenv); err == nil && path != "" {
			return path
		}
	}
	return filepath.Join(stateDir, FileName)
}

// Sample is one raw high-frequency telemetry record in telemetry.db.
type Sample struct {
	Seq        int64
	TS         int64 // Unix milliseconds
	Kind       string
	ObjectType string
	ObjectID   string
	SubjectKey string
	Payload    []byte
}

type config struct {
	maxRows       int
	maxRowsSet    bool
	maxAge        time.Duration
	maxAgeSet     bool
	busyTimeout   time.Duration
	busySet       bool
	pruneEvery    int
	pruneEverySet bool
}

func resolveConfig(opts []Option) config {
	cfg := config{
		maxRows:     DefaultMaxRows,
		maxAge:      DefaultMaxAge,
		busyTimeout: DefaultBusyTimeout,
		pruneEvery:  DefaultPruneEvery,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg
}

// Option configures Open, OpenRead, or AppendSample.
type Option func(*config)

// WithMaxRows sets the ring-buffer row limit. Values <= 0 disable row-count pruning.
func WithMaxRows(n int) Option {
	return func(c *config) {
		c.maxRows = n
		c.maxRowsSet = true
	}
}

// WithMaxAge sets the maximum sample age. Values <= 0 disable age-based pruning.
func WithMaxAge(d time.Duration) Option {
	return func(c *config) {
		c.maxAge = d
		c.maxAgeSet = true
	}
}

// WithBusyTimeout sets the SQLite busy_timeout duration.
func WithBusyTimeout(d time.Duration) Option {
	return func(c *config) {
		if d < 0 {
			d = 0
		}
		c.busyTimeout = d
		c.busySet = true
	}
}

// WithPruneEvery sets how many appends run between automatic prune passes.
// Values <= 0 disable automatic pruning on Append (Prune may still be called explicitly).
func WithPruneEvery(n int) Option {
	return func(c *config) {
		c.pruneEvery = n
		c.pruneEverySet = true
	}
}

const schemaDDL = `
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS telemetry_samples (
	seq         INTEGER PRIMARY KEY AUTOINCREMENT,
	ts          INTEGER NOT NULL,
	kind        TEXT NOT NULL,
	object_type TEXT NOT NULL DEFAULT '',
	object_id   TEXT NOT NULL DEFAULT '',
	subject_key TEXT NOT NULL DEFAULT '',
	payload     TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS idx_telemetry_samples_kind_subject_ts
	ON telemetry_samples (kind, subject_key, ts);
CREATE INDEX IF NOT EXISTS idx_telemetry_samples_kind_ts
	ON telemetry_samples (kind, ts);
CREATE INDEX IF NOT EXISTS idx_telemetry_samples_ts
	ON telemetry_samples (ts);
`

func sampleValue(kind string, payload []byte) (float64, bool) {
	var fields map[string]any
	if json.Unmarshal(payload, &fields) != nil {
		return 0, false
	}
	keys := []string{"value", "cpu_percent", "max_cpu_percent", "wall_ms", "cpu_time_ms", "write_bytes", "bytes", "count"}
	switch kind {
	case "drain.read-face-timing":
		keys = []string{"wall_ms"}
	case "drain.lane-cpu":
		keys = []string{"cpu_time_ms"}
	case "drain.loop-pass":
		keys = []string{"wall_ms"}
	case "drain.process-cpu":
		keys = []string{"max_cpu_percent"}
	}
	value := float64(0)
	for _, key := range keys {
		if n, ok := fields[key].(float64); ok {
			value = n
			break
		}
	}
	failed := fields["timed_out"] == true
	if code, ok := fields["exit_code"].(float64); ok && code != 0 {
		failed = true
	}
	return value, failed
}

func sqliteDSN(path string, readOnly bool, busyTimeout time.Duration) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	u := url.URL{Scheme: "file", OmitHost: true, Path: filepath.ToSlash(path)}
	q := url.Values{}
	ms := busyTimeout.Milliseconds()
	if ms < 0 {
		ms = 0
	}
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", ms))
	if readOnly {
		q.Set("mode", "ro")
		q.Add("_pragma", "query_only(ON)")
	} else {
		q.Add("_pragma", "journal_mode(WAL)")
		q.Add("_pragma", "synchronous(NORMAL)")
		q.Add("_pragma", "wal_autocheckpoint(1000)")
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// DB is a writable handle to a Tier-2 telemetry.db ring-buffer database.
type DB struct {
	db      *sql.DB
	path    string
	cfg     config
	writeMu sync.Mutex
}

// Open opens or creates a writable telemetry.db at path in WAL mode with
// synchronous=NORMAL and busy_timeout=5000ms (overridable via options).
func Open(ctx context.Context, path string, opts ...Option) (*DB, error) {
	if path == "" {
		return nil, errors.New("telemetrydb: path is required")
	}
	cfg := resolveConfig(opts)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("telemetrydb: creating directory: %w", err)
	}
	db, err := telemetry.Open(ctx, path)
	if err != nil {
		return nil, err
	}
	if _, err := db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_telemetry_samples_legacy_seq ON telemetry_samples(seq)`); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &DB{db: db, path: path, cfg: cfg}, nil
}

// Path returns the filesystem path of the telemetry database.
func (d *DB) Path() string {
	if d == nil {
		return ""
	}
	return d.path
}

// Close closes the underlying SQLite handle.
func (d *DB) Close() error {
	if d == nil || d.db == nil {
		return nil
	}
	return d.db.Close()
}

// Append writes one telemetry sample and periodically runs ring-buffer pruning.
func (d *DB) Append(ctx context.Context, s Sample) (int64, error) {
	if d == nil || d.db == nil {
		return 0, errors.New("telemetrydb: nil DB")
	}
	if s.Kind == "" {
		return 0, errors.New("telemetrydb: sample kind is required")
	}
	ts := s.TS
	if ts == 0 {
		ts = time.Now().UTC().UnixMilli()
	}
	payload := string(s.Payload)
	if payload == "" {
		payload = "{}"
	}
	subjectKey := s.SubjectKey
	if subjectKey == "" {
		subjectKey = s.ObjectID
	}

	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	value, isError := sampleValue(s.Kind, []byte(payload))
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("telemetrydb: begin append %s: %w", s.Kind, err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO telemetry_samples (kind, subject_key, ts_ms, value, is_error, payload, ts, object_type, object_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.Kind, subjectKey, ts, value, isError, payload, ts, s.ObjectType, s.ObjectID,
	)
	if err != nil {
		return 0, fmt.Errorf("telemetrydb: appending %s: %w", s.Kind, err)
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("telemetrydb: reading seq for %s: %w", s.Kind, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE telemetry_samples SET seq=? WHERE id=?`, seq, seq); err != nil {
		return 0, fmt.Errorf("telemetrydb: assigning seq for %s: %w", s.Kind, err)
	}
	if err := telemetry.ApplyControlRoomSample(ctx, tx, s.Kind, ts, value, isError, payload); err != nil {
		return 0, fmt.Errorf("telemetrydb: projecting append %s: %w", s.Kind, err)
	}
	if _, err := tx.ExecContext(ctx, telemetry.ControlRoomWatermarkSQL, fmt.Sprint(seq)); err != nil {
		return 0, fmt.Errorf("telemetrydb: recording projection watermark: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("telemetrydb: commit append %s: %w", s.Kind, err)
	}
	return seq, nil
}

// Prune enforces the configured MaxAge and MaxRows ring-buffer bounds.
// It returns the total number of deleted rows.
func (d *DB) Prune(ctx context.Context, now time.Time) (int64, error) {
	if d == nil || d.db == nil {
		return 0, errors.New("telemetrydb: nil DB")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	retention := telemetry.RetentionWindows{Raw: RawRetentionWindow, Rollup5m: 14 * 24 * time.Hour, Rollup1h: 90 * 24 * time.Hour}
	result, err := telemetry.Compact(ctx, d.db, now, retention)
	if err != nil {
		return 0, fmt.Errorf("telemetrydb: rollup before prune: %w", err)
	}
	return result.PrunedRaw + result.Pruned5m + result.Pruned1h, nil
}

// AppendSample opens the sibling telemetry.db for stateDBPath, appends s, and
// closes the handle cleanly.
func AppendSample(ctx context.Context, stateDBPath string, s Sample, opts ...Option) (int64, error) {
	path := SiblingPath(stateDBPath)
	if path == "" {
		return 0, errors.New("telemetrydb: state store path is required")
	}
	db, err := Open(ctx, path, opts...)
	if err != nil {
		return 0, err
	}
	seq, err := db.Append(ctx, s)
	if err == nil {
		telemetry.NotifyAppend(ctx, db.db)
	}
	if closeErr := db.Close(); err == nil {
		err = closeErr
	}
	return seq, err
}

// Reader is a read-only handle (PRAGMA query_only = ON) to telemetry.db.
// When telemetry.db does not exist on disk, Reader returns empty results
// without creating any files.
type Reader struct {
	db            *sql.DB
	path          string
	mainKeys      bool
	hasSeq        bool
	hasTS         bool
	hasObjectType bool
	hasObjectID   bool
}

// OpenRead opens telemetry.db in read-only mode (PRAGMA query_only = ON).
// If path does not exist, OpenRead returns an empty Reader and nil error
// without creating any file.
func OpenRead(ctx context.Context, path string, opts ...Option) (*Reader, error) {
	if path == "" {
		return &Reader{}, nil
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &Reader{path: path}, nil
		}
		return nil, fmt.Errorf("telemetrydb: stat %s: %w", path, err)
	}
	cfg := resolveConfig(opts)
	db, err := sql.Open("sqlite", sqliteDSN(path, true, cfg.busyTimeout))
	if err != nil {
		return nil, fmt.Errorf("telemetrydb: opening read-only %s: %w", path, err)
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("telemetrydb: pinging read-only %s: %w", path, err)
	}
	var queryOnly int
	if err := db.QueryRowContext(ctx, `PRAGMA query_only`).Scan(&queryOnly); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("telemetrydb: verifying query_only for %s: %w", path, err)
	}
	if queryOnly != 1 {
		_ = db.Close()
		return nil, fmt.Errorf("telemetrydb: expected query_only=1 for %s, got %d", path, queryOnly)
	}
	columnRows, err := db.QueryContext(ctx, `SELECT name FROM pragma_table_info('telemetry_samples')`)
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("telemetrydb: inspecting telemetry_samples in %s: %w", path, err)
	}
	columns := make(map[string]bool)
	for columnRows.Next() {
		var name string
		if err := columnRows.Scan(&name); err != nil {
			_ = columnRows.Close()
			_ = db.Close()
			return nil, fmt.Errorf("telemetrydb: scanning telemetry_samples in %s: %w", path, err)
		}
		columns[name] = true
	}
	if err := columnRows.Close(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("telemetrydb: closing telemetry_samples inspection in %s: %w", path, err)
	}
	if err := columnRows.Err(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("telemetrydb: inspecting telemetry_samples in %s: %w", path, err)
	}
	return &Reader{
		db: db, path: path,
		mainKeys:      columns["id"] && columns["ts_ms"],
		hasSeq:        columns["seq"],
		hasTS:         columns["ts"],
		hasObjectType: columns["object_type"],
		hasObjectID:   columns["object_id"],
	}, nil
}

// Close closes the underlying read-only SQLite handle.
func (r *Reader) Close() error {
	if r == nil || r.db == nil {
		return nil
	}
	return r.db.Close()
}

func isMissingTableErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such table: telemetry_samples")
}

func (r *Reader) sampleColumns() (seqColumn, tsColumn, objectTypeColumn, objectIDColumn string) {
	seqColumn, tsColumn = "seq", "ts"
	if r.mainKeys {
		seqColumn, tsColumn = "id", "ts_ms"
		if r.hasSeq {
			seqColumn = "COALESCE(NULLIF(seq, 0), id)"
		}
		if r.hasTS {
			tsColumn = "COALESCE(NULLIF(ts, 0), ts_ms)"
		}
	}
	objectTypeColumn, objectIDColumn = "''", "''"
	if r.hasObjectType {
		objectTypeColumn = "object_type"
	}
	if r.hasObjectID {
		objectIDColumn = "object_id"
	}
	return seqColumn, tsColumn, objectTypeColumn, objectIDColumn
}

// ReadByKind returns all samples of kind ordered by ascending seq.
func (r *Reader) ReadByKind(ctx context.Context, kind string) ([]Sample, error) {
	if r == nil || r.db == nil {
		return nil, nil
	}
	seqColumn, tsColumn, objectTypeColumn, objectIDColumn := r.sampleColumns()
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+seqColumn+`, `+tsColumn+`, kind, `+objectTypeColumn+`, `+objectIDColumn+`, subject_key, payload FROM telemetry_samples WHERE kind = ? ORDER BY `+seqColumn+` ASC`,
		kind,
	)
	if err != nil {
		if isMissingTableErr(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("telemetrydb: querying kind %s: %w", kind, err)
	}
	defer rows.Close()
	return scanSamples(rows)
}

// ReadWindow returns samples with ts in [sinceMS, untilMS] matching kinds
// (or all kinds when kinds is empty), ordered by ascending seq.
func (r *Reader) ReadWindow(ctx context.Context, sinceMS, untilMS int64, kinds ...string) ([]Sample, error) {
	if r == nil || r.db == nil {
		return nil, nil
	}
	seqColumn, tsColumn, objectTypeColumn, objectIDColumn := r.sampleColumns()
	var (
		query string
		args  []any
	)
	if len(kinds) == 0 {
		query = `SELECT ` + seqColumn + `, ` + tsColumn + `, kind, ` + objectTypeColumn + `, ` + objectIDColumn + `, subject_key, payload FROM telemetry_samples WHERE ` + tsColumn + ` >= ? AND ` + tsColumn + ` <= ? ORDER BY ` + seqColumn + ` ASC`
		args = []any{sinceMS, untilMS}
	} else {
		query = `SELECT ` + seqColumn + `, ` + tsColumn + `, kind, ` + objectTypeColumn + `, ` + objectIDColumn + `, subject_key, payload FROM telemetry_samples WHERE ` + tsColumn + ` >= ? AND ` + tsColumn + ` <= ? AND kind IN (?` + strings.Repeat(",?", len(kinds)-1) + `) ORDER BY ` + seqColumn + ` ASC`
		args = make([]any, 0, 2+len(kinds))
		args = append(args, sinceMS, untilMS)
		for _, k := range kinds {
			args = append(args, k)
		}
	}
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		if isMissingTableErr(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("telemetrydb: querying window: %w", err)
	}
	defer rows.Close()
	return scanSamples(rows)
}

// Latest returns the newest sample of kind by seq. The bool is false when no sample of kind exists.
func (r *Reader) Latest(ctx context.Context, kind string) (Sample, bool, error) {
	if r == nil || r.db == nil {
		return Sample{}, false, nil
	}
	seqColumn, tsColumn, objectTypeColumn, objectIDColumn := r.sampleColumns()
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+seqColumn+`, `+tsColumn+`, kind, `+objectTypeColumn+`, `+objectIDColumn+`, subject_key, payload FROM telemetry_samples WHERE kind = ? ORDER BY `+seqColumn+` DESC LIMIT 1`,
		kind,
	)
	if err != nil {
		if isMissingTableErr(err) {
			return Sample{}, false, nil
		}
		return Sample{}, false, fmt.Errorf("telemetrydb: querying latest kind %s: %w", kind, err)
	}
	defer rows.Close()
	samples, err := scanSamples(rows)
	if err != nil || len(samples) == 0 {
		return Sample{}, false, err
	}
	return samples[0], true, nil
}

// Count returns the number of samples matching kind, or all samples when kind is empty.
func (r *Reader) Count(ctx context.Context, kind string) (int64, error) {
	if r == nil || r.db == nil {
		return 0, nil
	}
	var n int64
	var err error
	if kind == "" {
		err = r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM telemetry_samples`).Scan(&n)
	} else {
		err = r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM telemetry_samples WHERE kind = ?`, kind).Scan(&n)
	}
	if err != nil {
		if isMissingTableErr(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("telemetrydb: counting samples: %w", err)
	}
	return n, nil
}

func scanSamples(rows *sql.Rows) ([]Sample, error) {
	var out []Sample
	for rows.Next() {
		var (
			s       Sample
			payload string
		)
		if err := rows.Scan(&s.Seq, &s.TS, &s.Kind, &s.ObjectType, &s.ObjectID, &s.SubjectKey, &payload); err != nil {
			return nil, fmt.Errorf("telemetrydb: scanning sample: %w", err)
		}
		s.Payload = []byte(payload)
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("telemetrydb: iterating samples: %w", err)
	}
	return out, nil
}
