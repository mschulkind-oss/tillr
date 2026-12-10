package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

const (
	// defaultWALTruncateThresholdBytes is the WAL size threshold (32 MiB) at or
	// above which periodic WAL maintenance escalates from PASSIVE to TRUNCATE so
	// state.db-wal cannot grow unboundedly under continuous drain load.
	defaultWALTruncateThresholdBytes int64 = 32 << 20
	// defaultWALCheckpointInterval is the default cadence for periodic WAL
	// checkpointing.
	defaultWALCheckpointInterval = 5 * time.Minute
	// defaultWALCheckpointBusyTimeout bounds how long a maintenance checkpoint
	// waits for SQLite locks so live drain writers are not stalled.
	defaultWALCheckpointBusyTimeout = 5 * time.Second
)

// walCheckpointOptions configures one passive/truncate WAL checkpoint check.
type walCheckpointOptions struct {
	StorePath              string
	TruncateThresholdBytes int64
	ForceTruncate          bool
	DryRun                 bool
	BusyTimeout            time.Duration
	Now                    time.Time
}

// walCheckpointResult summarizes the outcome of one WAL checkpoint pass.
type walCheckpointResult struct {
	Mode               string    `json:"mode"`
	ThresholdBytes     int64     `json:"threshold_bytes"`
	BeforeWALBytes     int64     `json:"before_wal_bytes"`
	AfterWALBytes      int64     `json:"after_wal_bytes"`
	Busy               bool      `json:"busy"`
	LogFrames          int       `json:"log_frames"`
	CheckpointedFrames int       `json:"checkpointed_frames"`
	Truncated          bool      `json:"truncated"`
	RanAt              time.Time `json:"ran_at"`
}

// periodicWALCheckpointer rate-limits passive/truncate WAL checkpoint passes
// over a store's lifetime so a continuous drain loop periodically bounds WAL
// size without checkpointing on every tick.
type periodicWALCheckpointer struct {
	interval       time.Duration
	thresholdBytes int64
	busyTimeout    time.Duration
	lastRun        time.Time
	now            func() time.Time
}

func newPeriodicWALCheckpointer(interval time.Duration, thresholdBytes int64, now func() time.Time) *periodicWALCheckpointer {
	if interval <= 0 {
		interval = defaultWALCheckpointInterval
	}
	if thresholdBytes <= 0 {
		thresholdBytes = defaultWALTruncateThresholdBytes
	}
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &periodicWALCheckpointer{
		interval:       interval,
		thresholdBytes: thresholdBytes,
		busyTimeout:    defaultWALCheckpointBusyTimeout,
		now:            now,
	}
}

// MaybeRun executes one WAL checkpoint pass when the configured interval has
// elapsed since the last run (or on the first call). The boolean return reports
// whether a pass was executed.
func (p *periodicWALCheckpointer) MaybeRun(ctx context.Context, storePath string) (walCheckpointResult, bool, error) {
	at := p.now().UTC()
	if !p.lastRun.IsZero() && at.Sub(p.lastRun) < p.interval {
		return walCheckpointResult{
			Mode:           "skipped",
			ThresholdBytes: p.thresholdBytes,
			RanAt:          at,
		}, false, nil
	}
	res, err := checkpointWAL(ctx, walCheckpointOptions{
		StorePath:              storePath,
		TruncateThresholdBytes: p.thresholdBytes,
		BusyTimeout:            p.busyTimeout,
		Now:                    at,
	})
	if err != nil {
		return res, true, err
	}
	p.lastRun = at
	return res, true, nil
}

// checkpointWAL runs a PASSIVE checkpoint when the WAL is below
// TruncateThresholdBytes (default 32 MiB), or escalates to a PASSIVE pre-copy
// followed by PRAGMA wal_checkpoint(TRUNCATE) when the WAL meets or exceeds the
// threshold (or ForceTruncate is set).
func checkpointWAL(ctx context.Context, opt walCheckpointOptions) (walCheckpointResult, error) {
	if strings.TrimSpace(opt.StorePath) == "" {
		return walCheckpointResult{}, errors.New("wal_checkpoint: store path is required")
	}
	threshold := opt.TruncateThresholdBytes
	if threshold <= 0 {
		threshold = defaultWALTruncateThresholdBytes
	}
	busyTimeout := opt.BusyTimeout
	if busyTimeout <= 0 {
		busyTimeout = defaultWALCheckpointBusyTimeout
	}
	now := opt.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	_, beforeWAL := storeFileSizes(opt.StorePath)
	res := walCheckpointResult{
		Mode:           "skipped",
		ThresholdBytes: threshold,
		BeforeWALBytes: beforeWAL,
		AfterWALBytes:  beforeWAL,
		RanAt:          now,
	}
	if beforeWAL == 0 && !opt.ForceTruncate {
		return res, nil
	}

	if opt.ForceTruncate || beforeWAL >= threshold {
		res.Mode = "truncate"
	} else {
		res.Mode = "passive"
	}
	if opt.DryRun {
		return res, nil
	}

	db, err := openWALCheckpointDB(opt.StorePath, busyTimeout)
	if err != nil {
		return res, err
	}
	defer db.Close()

	var busy, logFrames, checkpointed int
	if res.Mode == "truncate" {
		// Copy frames passively first so the bulk I/O runs without holding the
		// writer lock, then issue TRUNCATE to reset and shrink the WAL file.
		if _, _, _, err := runWALCheckpointPragma(ctx, db, "PASSIVE"); err != nil {
			return res, err
		}
		busy, logFrames, checkpointed, err = runWALCheckpointPragma(ctx, db, "TRUNCATE")
		if err != nil {
			return res, err
		}
	} else {
		busy, logFrames, checkpointed, err = runWALCheckpointPragma(ctx, db, "PASSIVE")
		if err != nil {
			return res, err
		}
	}

	_, afterWAL := storeFileSizes(opt.StorePath)
	res.Busy = busy != 0
	res.LogFrames = logFrames
	res.CheckpointedFrames = checkpointed
	res.AfterWALBytes = afterWAL
	res.Truncated = res.Mode == "truncate" && !res.Busy && (afterWAL == 0 || afterWAL < beforeWAL)

	if err := db.Close(); err != nil {
		return res, fmt.Errorf("wal_checkpoint: closing store: %w", err)
	}
	return res, nil
}

func openWALCheckpointDB(path string, busyTimeout time.Duration) (*sql.DB, error) {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	timeoutMS := busyTimeout.Milliseconds()
	if timeoutMS < 1 {
		timeoutMS = 1
	}
	uri := url.URL{Scheme: "file", OmitHost: true, Path: filepath.ToSlash(path)}
	uri.RawQuery = fmt.Sprintf(
		"_pragma=busy_timeout(%d)&_pragma=wal_autocheckpoint(0)&_pragma=temp_store(MEMORY)",
		timeoutMS,
	)
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return nil, fmt.Errorf("wal_checkpoint: opening %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("wal_checkpoint: pinging %s: %w", path, err)
	}
	return db, nil
}

func runWALCheckpointPragma(ctx context.Context, db *sql.DB, mode string) (busy, logFrames, checkpointed int, err error) {
	query := fmt.Sprintf("PRAGMA wal_checkpoint(%s)", mode)
	if err := db.QueryRowContext(ctx, query).Scan(&busy, &logFrames, &checkpointed); err != nil {
		return 0, 0, 0, fmt.Errorf("wal_checkpoint: running %s: %w", query, err)
	}
	return busy, logFrames, checkpointed, nil
}
