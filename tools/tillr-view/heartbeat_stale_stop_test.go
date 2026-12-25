package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/presence"
)

// A live loop PID whose heartbeat has stalled must not show the hours-old fault stop
// record as the loop's state. The session it owns is newer than that record, so the
// line names the stalled session instead of "loop: fault (at ...)".
func TestStalledLiveOwnerDoesNotFallBackToStaleStopRecord(t *testing.T) {
	h := newServeHarness(t)
	writeLoopResult(t, h.loopDir, "20261113T065219Z", "fault", nil)
	here, err := presence.CurrentOwner()
	if err != nil {
		t.Fatalf("CurrentOwner: %v", err)
	}
	rawOwner, err := json.Marshal(here)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	h.setNow(at)
	now := at.UnixMilli()
	h.exec(`CREATE TABLE IF NOT EXISTS drain_sessions(
		session_id TEXT PRIMARY KEY,
		started_at INTEGER NOT NULL,
		refreshed_at INTEGER NOT NULL,
		next_pass_at INTEGER NOT NULL,
		loop_owner TEXT,
		ended_at INTEGER
	)`)
	// The heartbeat is past LiveOwnerGraceMS while the owner PID is still alive: the
	// session is genuinely stalled, but the stop record is not the reason.
	stalled := now - LiveOwnerGraceMS - 5000
	h.exec(`INSERT INTO drain_sessions(session_id, started_at, refreshed_at, next_pass_at, loop_owner) VALUES('sess-stalled', ?, ?, ?, ?)`,
		stalled-60000, stalled, stalled, string(rawOwner))

	running, err := readRunning(context.Background(), h.store, h.loopDir, h.laneRoot, at)
	if err != nil {
		t.Fatalf("readRunning: %v", err)
	}
	if running.Loop.Active {
		t.Fatalf("stalled heartbeat past LiveOwnerGraceMS reported active: %+v", running.Loop)
	}
	if running.Loop.StopReason != "" || running.Loop.RecordedAt != nil {
		t.Fatalf("live session fell back to the stale fault stop record: %+v", running.Loop)
	}
	line := loopLine(running)
	if strings.Contains(line, "fault (at") || !strings.Contains(line, "heartbeat stalled") {
		t.Fatalf("loop line = %q; want the stalled live session, not the stale stop record", line)
	}
}
