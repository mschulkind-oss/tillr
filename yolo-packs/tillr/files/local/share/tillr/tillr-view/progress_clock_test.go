package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/forwardprogress"
)

func TestProgressProjectionIgnoresHeartbeatAge(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "run.log")
	if err := os.WriteFile(logPath, []byte("{\"type\":\"request_start\",\"timestamp\":1000}\n{\"type\":\"heartbeat\",\"timestamp\":61000}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	projection, cell := projectProgressClock(logPath, time.UnixMilli(64_000))
	if projection == nil {
		t.Fatal("native request evidence was not projected")
	}
	if cell != "1m03s waiting  " {
		t.Fatalf("heartbeat changed compact progress cell: %q", cell)
	}
	if projection.LastProgressAt == nil || *projection.LastProgressAt != "1970-01-01T00:00:01Z" {
		t.Fatalf("last_progress_at = %v", projection.LastProgressAt)
	}
}

func TestLaneRowCarriesProgressClockAndCompactCell(t *testing.T) {
	laneRoot := t.TempDir()
	laneDir := filepath.Join(laneRoot, "lane-1")
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(laneDir, "run-1.log")
	at := "2026-12-24T12:00:03Z"
	if err := forwardprogress.WriteSidecar(logPath, forwardprogress.Snapshot{LastProgressAt: &at, Phase: "streaming"}); err != nil {
		t.Fatal(err)
	}
	rows := []laneRow{{LaneID: "lane-1", RunID: "run-1", State: "running"}}
	applyLaneRowFiles(rows, t.TempDir(), laneRoot, time.Date(2026, 12, 24, 12, 0, 6, 0, time.UTC), nil)
	if rows[0].ProgressClock == nil || rows[0].ProgressClock.LastProgressAt == nil || rows[0].ProgressClock.Phase != "streaming" {
		t.Fatalf("lane projection = %+v", rows[0].ProgressClock)
	}
	if rows[0].ProgressCell != "   3s streaming" {
		t.Fatalf("lane cell = %q", rows[0].ProgressCell)
	}
}

func TestProgressProjectionOmitsMissingEvidence(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "run.log")
	if err := os.WriteFile(logPath, []byte("heartbeat\n{\"type\":\"status_poll\",\"timestamp\":99}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	projection, cell := projectProgressClock(logPath, time.Now())
	if projection != nil || cell != "" {
		t.Fatalf("missing evidence = %+v, %q", projection, cell)
	}
}

func TestProgressProjectionUsesFourBoundedFields(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "run.log")
	at := "2026-12-24T12:00:03Z"
	if err := forwardprogress.WriteSidecar(logPath, forwardprogress.Snapshot{LastRequestAt: &at, LastProgressAt: &at, Phase: "tool"}); err != nil {
		t.Fatal(err)
	}
	projection, cell := projectProgressClock(logPath, time.Date(2026, 12, 24, 12, 0, 6, 0, time.UTC))
	if projection == nil || projection.CurrentRequestAt != nil || projection.LastRequestAt == nil || projection.LastProgressAt == nil || projection.Phase != "tool" {
		t.Fatalf("projection = %+v", projection)
	}
	if cell != "   3s tool     " {
		t.Fatalf("cell = %q", cell)
	}
}
