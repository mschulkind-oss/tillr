package telemetrydb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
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

	// DefaultPruneEvery is the number of appends between automatic prune passes.
	DefaultPruneEvery = 100
)

// SiblingPath returns the telemetry.db path sibling to stateDBPath, or "" when
// stateDBPath is empty.
func SiblingPath(stateDBPath string) string {
	if stateDBPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(stateDBPath), FileName)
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
	db, err := sql.Open("sqlite", sqliteDSN(path, false, cfg.busyTimeout))
	if err != nil {
		return nil, fmt.Errorf("telemetrydb: opening %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("telemetrydb: pinging %s: %w", path, err)
	}
	var mode string
	if err := db.QueryRowContext(ctx, `PRAGMA journal_mode = WAL`).Scan(&mode); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("telemetrydb: selecting WAL for %s: %w", path, err)
	}
	if !strings.EqualFold(mode, "wal") {
		_ = db.Close()
		return nil, fmt.Errorf("telemetrydb: selecting WAL for %s: got %q", path, mode)
	}
	if _, err := db.ExecContext(ctx, `PRAGMA synchronous = NORMAL`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("telemetrydb: setting synchronous=NORMAL for %s: %w", path, err)
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf(`PRAGMA busy_timeout = %d`, cfg.busyTimeout.Milliseconds())); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("telemetrydb: setting busy_timeout for %s: %w", path, err)
	}
	if _, err := db.ExecContext(ctx, schemaDDL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("telemetrydb: migrating %s: %w", path, err)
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
	res, err := d.db.ExecContext(ctx,
		`INSERT INTO telemetry_samples (ts, kind, object_type, object_id, subject_key, payload) VALUES (?, ?, ?, ?, ?, ?)`,
		ts, s.Kind, s.ObjectType, s.ObjectID, subjectKey, payload,
	)
	d.writeMu.Unlock()
	if err != nil {
		return 0, fmt.Errorf("telemetrydb: appending %s: %w", s.Kind, err)
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("telemetrydb: reading seq for %s: %w", s.Kind, err)
	}

	if d.cfg.pruneEvery > 0 && seq%int64(d.cfg.pruneEvery) == 0 {
		_, _ = d.Prune(ctx, time.UnixMilli(ts).UTC())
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

	var deleted int64
	if d.cfg.maxAge > 0 {
		cutoffMS := now.Add(-d.cfg.maxAge).UnixMilli()
		res, err := d.db.ExecContext(ctx, `DELETE FROM telemetry_samples WHERE ts < ?`, cutoffMS)
		if err != nil {
			return deleted, fmt.Errorf("telemetrydb: pruning by age: %w", err)
		}
		if n, err := res.RowsAffected(); err == nil {
			deleted += n
		}
	}
	if d.cfg.maxRows > 0 {
		offset := d.cfg.maxRows - 1
		res, err := d.db.ExecContext(ctx,
			`DELETE FROM telemetry_samples WHERE seq < COALESCE((SELECT seq FROM telemetry_samples ORDER BY seq DESC LIMIT 1 OFFSET ?), 0)`,
			offset,
		)
		if err != nil {
			return deleted, fmt.Errorf("telemetrydb: pruning by row cap: %w", err)
		}
		if n, err := res.RowsAffected(); err == nil {
			deleted += n
		}
	}
	return deleted, nil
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
	if closeErr := db.Close(); err == nil {
		err = closeErr
	}
	return seq, err
}

// Reader is a read-only handle (PRAGMA query_only = ON) to telemetry.db.
// When telemetry.db does not exist on disk, Reader returns empty results
// without creating any files.
type Reader struct {
	db   *sql.DB
	path string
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
	return &Reader{db: db, path: path}, nil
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

// ReadByKind returns all samples of kind ordered by ascending seq.
func (r *Reader) ReadByKind(ctx context.Context, kind string) ([]Sample, error) {
	if r == nil || r.db == nil {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT seq, ts, kind, object_type, object_id, subject_key, payload FROM telemetry_samples WHERE kind = ? ORDER BY seq ASC`,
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
	var (
		query string
		args  []any
	)
	if len(kinds) == 0 {
		query = `SELECT seq, ts, kind, object_type, object_id, subject_key, payload FROM telemetry_samples WHERE ts >= ? AND ts <= ? ORDER BY seq ASC`
		args = []any{sinceMS, untilMS}
	} else {
		query = `SELECT seq, ts, kind, object_type, object_id, subject_key, payload FROM telemetry_samples WHERE ts >= ? AND ts <= ? AND kind IN (?` + strings.Repeat(",?", len(kinds)-1) + `) ORDER BY seq ASC`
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
