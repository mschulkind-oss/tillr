package upkeep

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/telemetry"
)

const (
	RawRetention    = 24 * time.Hour
	MaxRawRows      = 50_000
	SafetyCheck     = 15 * time.Minute
	CheckpointEvery = time.Minute
)

// Telemetry keeps telemetry.db checkpointed independently from state.db and runs
// rollups when raw data exceeds its retention age or row-count limit.
type Telemetry struct {
	path           string
	owner          *store.CheckpointOwner
	now            func() time.Time
	reportf        func(string, ...any)
	mu             sync.Mutex
	checksSince    int
	lastCheck      time.Time
	lastCompact    time.Time
	lastCheckpoint time.Time
}

// OpenTelemetry creates telemetry.db and takes its independent checkpoint ownership.
func OpenTelemetry(ctx context.Context, statePath string, reportf func(string, ...any)) (*Telemetry, error) {
	if statePath == "" {
		return nil, fmt.Errorf("upkeep: state database path is required")
	}
	path := TelemetryPath(statePath)
	db, err := telemetry.Open(ctx, path)
	if err != nil {
		return nil, err
	}
	if err := db.Close(); err != nil {
		return nil, err
	}
	owner, err := store.CreateAndOwnCheckpoints(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("upkeep: own telemetry checkpoints: %w", err)
	}
	manager := &Telemetry{path: path, owner: owner, now: time.Now, reportf: reportf}
	telemetry.SetAfterAppendHook(func(ctx context.Context, db *sql.DB) {
		_ = manager.CheckDB(ctx, db)
	})
	return manager, nil
}

// Close releases the independent telemetry checkpoint owner.
func (t *Telemetry) Close() error {
	if t == nil || t.owner == nil {
		return nil
	}
	telemetry.SetAfterAppendHook(nil)
	_, err := t.owner.Close(context.Background())
	return err
}

// CheckpointIfDue restarts telemetry.db's WAL on the loop heartbeat cadence. It
// is independent of state.db checkpoint ownership and must be called outside a
// state.db transaction.
func (t *Telemetry) CheckpointIfDue(ctx context.Context, now time.Time) error {
	if t == nil || t.owner == nil {
		return nil
	}
	t.mu.Lock()
	if !t.lastCheckpoint.IsZero() && now.Sub(t.lastCheckpoint) < CheckpointEvery {
		t.mu.Unlock()
		return nil
	}
	t.lastCheckpoint = now.UTC()
	t.mu.Unlock()
	_, err := t.owner.Checkpoint(ctx)
	return err
}

// Check opens telemetry.db for an upkeep check. Write paths use CheckDB so their
// committed sample transaction can be followed by the threshold decision.
func (t *Telemetry) Check(ctx context.Context) error {
	if t == nil {
		return nil
	}
	db, err := telemetry.Open(ctx, t.path)
	if err != nil {
		return t.drop(err)
	}
	defer db.Close()
	return t.CheckDB(ctx, db)
}

// CheckDB applies row-count, age, and safety triggers using an existing telemetry handle.
func (t *Telemetry) CheckDB(ctx context.Context, db *sql.DB) error {
	if t == nil || db == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now().UTC()
	t.checksSince++
	if !t.lastCheck.IsZero() && now.Sub(t.lastCheck) < SafetyCheck && t.checksSince < 100 {
		return nil
	}
	t.checksSince = 0
	t.lastCheck = now
	var count int64
	var oldest sql.NullInt64
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*), MIN(ts_ms) FROM telemetry_samples`).Scan(&count, &oldest); err != nil {
		return t.drop(err)
	}
	ageDue := oldest.Valid && now.Sub(time.UnixMilli(oldest.Int64)) > RawRetention
	triggered := count > MaxRawRows || ageDue
	if !triggered && !t.lastCompact.IsZero() && now.Sub(t.lastCompact) < SafetyCheck {
		return nil
	}
	retention := telemetry.RetentionWindows{Raw: RawRetention, Rollup5m: 14 * 24 * time.Hour, Rollup1h: 90 * 24 * time.Hour}
	if _, err := telemetry.Compact(ctx, db, now, retention); err != nil {
		return t.drop(err)
	}
	t.lastCompact = now
	return nil
}

func (t *Telemetry) drop(err error) error {
	if t.reportf != nil {
		t.reportf("drain: telemetry rollup upkeep failed; sample retained: %v\n", err)
	}
	return nil
}

// TelemetryPath returns telemetry.db adjacent to state.db.
func TelemetryPath(statePath string) string {
	if statePath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(statePath), "telemetry.db")
}

// Exists reports whether telemetry.db is present without opening or creating it.
func Exists(statePath string) bool {
	_, err := os.Stat(TelemetryPath(statePath))
	return err == nil
}
