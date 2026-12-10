package main

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openWALTestDB(t *testing.T, dbPath string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=wal_autocheckpoint(0)&_pragma=busy_timeout(5000)", filepath.ToSlash(dbPath)))
	if err != nil {
		t.Fatalf("open sqlite %s: %v", dbPath, err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS notes (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT NOT NULL)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	return db
}

func growWAL(t *testing.T, db *sql.DB, rows int, payloadBytes int) {
	t.Helper()
	payload := strings.Repeat("a", payloadBytes)
	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	stmt, err := tx.Prepare(`INSERT INTO notes (body) VALUES (?)`)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("prepare: %v", err)
	}
	for i := 0; i < rows; i++ {
		if _, err := stmt.Exec(payload); err != nil {
			stmt.Close()
			_ = tx.Rollback()
			t.Fatalf("insert %d: %v", i, err)
		}
	}
	stmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

func TestCheckpointWALSkipsWhenNoWALPresent(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	db := openWALTestDB(t, dbPath)
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	// After closing the only connection, SQLite removes the WAL file.
	res, err := checkpointWAL(ctx, walCheckpointOptions{StorePath: dbPath})
	if err != nil {
		t.Fatalf("checkpointWAL: %v", err)
	}
	if res.Mode != "skipped" {
		t.Fatalf("mode = %q, want skipped", res.Mode)
	}
	if res.ThresholdBytes != defaultWALTruncateThresholdBytes {
		t.Fatalf("threshold = %d, want %d", res.ThresholdBytes, defaultWALTruncateThresholdBytes)
	}
}

func TestCheckpointWALPassiveBelowThresholdAndTruncateAboveThreshold(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	// Keep writer handle open throughout so SQLite does not auto-delete WAL on
	// checkpointer close (simulating continuous drain load).
	writer := openWALTestDB(t, dbPath)

	growWAL(t, writer, 20, 4096)
	_, beforeWAL := storeFileSizes(dbPath)
	if beforeWAL <= 0 {
		t.Fatalf("expected non-zero WAL after writes, got %d", beforeWAL)
	}

	// Below threshold -> PASSIVE checkpoint (copies frames, does not truncate).
	passiveThreshold := beforeWAL * 4
	passiveRes, err := checkpointWAL(ctx, walCheckpointOptions{
		StorePath:              dbPath,
		TruncateThresholdBytes: passiveThreshold,
	})
	if err != nil {
		t.Fatalf("passive checkpointWAL: %v", err)
	}
	if passiveRes.Mode != "passive" {
		t.Fatalf("mode = %q, want passive", passiveRes.Mode)
	}
	if passiveRes.Busy {
		t.Fatalf("expected passive checkpoint not busy")
	}
	if passiveRes.CheckpointedFrames <= 0 {
		t.Fatalf("expected passive checkpoint to copy frames, got %+v", passiveRes)
	}
	if passiveRes.Truncated {
		t.Fatalf("passive checkpoint should not report Truncated=true")
	}
	if passiveRes.AfterWALBytes == 0 {
		t.Fatalf("passive checkpoint with open writer should not truncate WAL file")
	}

	// Write more rows and set threshold below current WAL size -> TRUNCATE.
	growWAL(t, writer, 30, 4096)
	_, largeWAL := storeFileSizes(dbPath)
	if largeWAL <= 0 {
		t.Fatalf("expected non-zero WAL before truncate, got %d", largeWAL)
	}

	// Dry-run should predict truncate without changing WAL size.
	dryRes, err := checkpointWAL(ctx, walCheckpointOptions{
		StorePath:              dbPath,
		TruncateThresholdBytes: largeWAL / 2,
		DryRun:                 true,
	})
	if err != nil {
		t.Fatalf("dry-run checkpointWAL: %v", err)
	}
	if dryRes.Mode != "truncate" {
		t.Fatalf("dry-run mode = %q, want truncate", dryRes.Mode)
	}
	if _, afterDryWAL := storeFileSizes(dbPath); afterDryWAL != largeWAL {
		t.Fatalf("dry-run mutated WAL from %d to %d", largeWAL, afterDryWAL)
	}

	// Real TRUNCATE checkpoint should shrink WAL to 0 bytes.
	truncRes, err := checkpointWAL(ctx, walCheckpointOptions{
		StorePath:              dbPath,
		TruncateThresholdBytes: largeWAL / 2,
	})
	if err != nil {
		t.Fatalf("truncate checkpointWAL: %v", err)
	}
	if truncRes.Mode != "truncate" {
		t.Fatalf("mode = %q, want truncate", truncRes.Mode)
	}
	if truncRes.Busy {
		t.Fatalf("expected truncate checkpoint not busy: %+v", truncRes)
	}
	if !truncRes.Truncated || truncRes.AfterWALBytes != 0 {
		t.Fatalf("expected WAL truncated to 0 bytes, got %+v", truncRes)
	}

	// Verify all 50 rows remain intact after truncation.
	var count int
	if err := writer.QueryRow(`SELECT COUNT(*) FROM notes`).Scan(&count); err != nil {
		t.Fatalf("counting rows after truncate: %v", err)
	}
	if count != 50 {
		t.Fatalf("row count = %d, want 50", count)
	}
}

func TestCheckpointWALHandlesBusyReaderGracefullyThenTruncates(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	writer := openWALTestDB(t, dbPath)
	growWAL(t, writer, 15, 4096)

	// Open a reader connection holding an active read transaction so SQLite
	// cannot truncate the WAL past the reader's mark.
	reader, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(1000)", filepath.ToSlash(dbPath)))
	if err != nil {
		t.Fatalf("open reader: %v", err)
	}
	defer reader.Close()
	rtx, err := reader.Begin()
	if err != nil {
		t.Fatalf("reader begin: %v", err)
	}
	var initialCount int
	if err := rtx.QueryRow(`SELECT COUNT(*) FROM notes`).Scan(&initialCount); err != nil {
		_ = rtx.Rollback()
		t.Fatalf("reader query: %v", err)
	}

	// Add more WAL frames after the reader started its snapshot.
	growWAL(t, writer, 15, 4096)
	_, walSize := storeFileSizes(dbPath)

	busyRes, err := checkpointWAL(ctx, walCheckpointOptions{
		StorePath:              dbPath,
		TruncateThresholdBytes: walSize / 2,
		BusyTimeout:            50 * time.Millisecond,
	})
	if err != nil {
		_ = rtx.Rollback()
		t.Fatalf("busy checkpointWAL should not fail: %v", err)
	}
	if !busyRes.Busy || busyRes.Truncated {
		_ = rtx.Rollback()
		t.Fatalf("expected busy=true, truncated=false while reader holds snapshot; got %+v", busyRes)
	}

	// Release the reader snapshot; next TRUNCATE should succeed and shrink WAL.
	if err := rtx.Commit(); err != nil {
		t.Fatalf("reader commit: %v", err)
	}
	res, err := checkpointWAL(ctx, walCheckpointOptions{
		StorePath:              dbPath,
		TruncateThresholdBytes: walSize / 2,
	})
	if err != nil {
		t.Fatalf("post-reader checkpointWAL: %v", err)
	}
	if res.Busy || !res.Truncated || res.AfterWALBytes != 0 {
		t.Fatalf("expected clean truncate after reader release, got %+v", res)
	}
}

func TestPeriodicWALCheckpointerRespectsIntervalAndTruncatesOverThreshold(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	writer := openWALTestDB(t, dbPath)

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	growWAL(t, writer, 10, 4096)
	_, initialWAL := storeFileSizes(dbPath)
	// Set threshold between initialWAL and the size after more writes.
	threshold := initialWAL * 2

	cp := newPeriodicWALCheckpointer(5*time.Minute, threshold, clock)

	// 1. First call runs immediately (PASSIVE because below threshold).
	res1, ran1, err := cp.MaybeRun(ctx, dbPath)
	if err != nil {
		t.Fatalf("first MaybeRun: %v", err)
	}
	if !ran1 || res1.Mode != "passive" {
		t.Fatalf("first MaybeRun = (ran=%v, mode=%q), want (true, passive)", ran1, res1.Mode)
	}

	// 2. Call within interval is skipped.
	now = now.Add(2 * time.Minute)
	res2, ran2, err := cp.MaybeRun(ctx, dbPath)
	if err != nil {
		t.Fatalf("second MaybeRun: %v", err)
	}
	if ran2 || res2.Mode != "skipped" {
		t.Fatalf("second MaybeRun = (ran=%v, mode=%q), want (false, skipped)", ran2, res2.Mode)
	}

	// 3. Grow WAL above threshold and advance past interval -> runs TRUNCATE.
	growWAL(t, writer, 40, 4096)
	now = now.Add(4 * time.Minute)
	res3, ran3, err := cp.MaybeRun(ctx, dbPath)
	if err != nil {
		t.Fatalf("third MaybeRun: %v", err)
	}
	if !ran3 || res3.Mode != "truncate" || !res3.Truncated || res3.AfterWALBytes != 0 {
		t.Fatalf("third MaybeRun = (ran=%v, res=%+v), want truncated WAL to 0", ran3, res3)
	}
}
