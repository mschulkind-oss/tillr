//go:build unix

package main

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func rusageCPUTime(ru syscall.Rusage) time.Duration {
	return time.Duration(ru.Utime.Nano()+ru.Stime.Nano()) * time.Nanosecond
}

func processCPUTime(t *testing.T) time.Duration {
	t.Helper()
	var self, children syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &self); err != nil {
		t.Fatalf("getrusage self: %v", err)
	}
	if err := syscall.Getrusage(syscall.RUSAGE_CHILDREN, &children); err != nil {
		t.Fatalf("getrusage children: %v", err)
	}
	return rusageCPUTime(self) + rusageCPUTime(children)
}

func TestStatuslineCPUBudget(t *testing.T) {
	ctx := context.Background()
	h := newServeHarness(t)
	storePath := h.store
	loopDir := h.loopDir
	laneRoot := h.laneRoot

	now := time.Now().UTC()
	nowMS := now.UnixMilli()
	oldMS := now.Add(-48 * time.Hour).UnixMilli()

	db, err := sql.Open("sqlite", "file:"+storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`DELETE FROM landing_attempts`,
		`DELETE FROM candidates`,
		`DELETE FROM runs`,
		`DELETE FROM lanes`,
		`DROP TRIGGER IF EXISTS items_sm_delete`,
		`DELETE FROM items`,
		`DELETE FROM drain_sessions`,
		`DELETE FROM events`,
	} {
		_, _ = tx.Exec(stmt)
	}
	if _, err := tx.Exec(
		`INSERT INTO drain_sessions (session_id, started_at, refreshed_at, next_pass_at, lanes) VALUES (?, ?, ?, ?, ?)`,
		"sess-cpu-budget", nowMS-60_000, nowMS-1_000, nowMS+5_000,
		`["lane-01","lane-02","lane-03","lane-04","lane-05","lane-06"]`,
	); err != nil {
		t.Fatal(err)
	}

	evStmt, err := tx.Prepare(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatal(err)
	}
	const histEvents = 5_000
	for i := 0; i < histEvents; i++ {
		if _, err := evStmt.Exec(oldMS+int64(i), "run.finish", "run", fmt.Sprintf("hist-%d", i), `{"run_id":"hist"}`); err != nil {
			t.Fatal(err)
		}
	}
	if err := evStmt.Close(); err != nil {
		t.Fatal(err)
	}

	itemStmt, err := tx.Prepare(`INSERT INTO items (item_id, title, body_ref, state, rank, updated_at) VALUES (?, ?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		if _, err := itemStmt.Exec(fmt.Sprintf("item-%03d", i), fmt.Sprintf("Item %d", i), "docs/plan.md", "in-queue", fmt.Sprintf("r%03d", i), nowMS); err != nil {
			t.Fatal(err)
		}
	}
	if err := itemStmt.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`UPDATE items SET state = 'blocked' WHERE item_id >= 'item-050'`); err != nil {
		t.Fatal(err)
	}

	for i := 1; i <= 6; i++ {
		laneID := fmt.Sprintf("lane-%02d", i)
		itemID := fmt.Sprintf("item-%03d", i-1)
		runID := fmt.Sprintf("run-%02d", i)
		logPath := filepath.Join(laneRoot, laneID+".log")
		if err := os.WriteFile(logPath, []byte(`{"type":"tool_use","name":"read_file","input":{"path":"statusline.go"}}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(
			`INSERT INTO lanes (lane_id, state, run_id, leased_until) VALUES (?, 'leased', ?, ?)`,
			laneID, runID, nowMS+600_000,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(
			`INSERT INTO runs (run_id, item_id, lane_id, backend, seat, state, started_at, finished_at, event_seq) VALUES (?, ?, ?, 'agy', 'build', 'running', ?, 0, ?)`,
			runID, itemID, laneID, nowMS-30_000, i,
		); err != nil {
			t.Fatal(err)
		}
	}

	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Warm up both the live query path and the statusline.json cache.
	payload, err := readStatusline(ctx, storePath, loopDir, laneRoot, "", now, defaultStatuslineMaxLanes)
	if err != nil {
		t.Fatalf("warm-up readStatusline: %v", err)
	}
	writeCachedStatusline(storePath, time.Now().UTC(), defaultStatuslineMaxLanes, payload)

	t.Run("live_readStatusline", func(t *testing.T) {
		const calls = 10
		const budgetPerCall = 50 * time.Millisecond

		startCPU := processCPUTime(t)
		for i := 0; i < calls; i++ {
			if _, err := readStatusline(ctx, storePath, loopDir, laneRoot, "", now, defaultStatuslineMaxLanes); err != nil {
				t.Fatalf("readStatusline call %d: %v", i, err)
			}
		}
		cpuElapsed := processCPUTime(t) - startCPU
		perCall := cpuElapsed / calls
		t.Logf("live readStatusline: %v CPU/call (total %v over %d calls)", perCall, cpuElapsed, calls)
		if perCall > budgetPerCall {
			t.Fatalf("live readStatusline exceeded CPU budget: %v/call > %v/call", perCall, budgetPerCall)
		}
	})

	t.Run("cached_statuslineFace", func(t *testing.T) {
		const calls = 50
		const budgetPerCall = 5 * time.Millisecond

		var out bytes.Buffer
		startCPU := processCPUTime(t)
		for i := 0; i < calls; i++ {
			out.Reset()
			if code := statuslineFace([]string{"--store", storePath, "--json"}, &out); code != 0 {
				t.Fatalf("statuslineFace call %d exited %d", i, code)
			}
		}
		cpuElapsed := processCPUTime(t) - startCPU
		perCall := cpuElapsed / calls
		t.Logf("cached statuslineFace: %v CPU/call (total %v over %d calls)", perCall, cpuElapsed, calls)
		if perCall > budgetPerCall {
			t.Fatalf("cached statuslineFace exceeded CPU budget: %v/call > %v/call", perCall, budgetPerCall)
		}
	})
}
