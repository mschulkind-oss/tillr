package run_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
	_ "modernc.org/sqlite"
)

func TestStatusRecordWithLivenessRejectsRecycledPIDAndPreservesStoreBytes(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "store.db")
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().UnixMilli()
	selfPID := os.Getpid()
	selfStart, err := run.ProcessStart(selfPID)
	if err != nil || selfStart == "" {
		t.Fatalf("ProcessStart(%d) = %q, %v", selfPID, selfStart, err)
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(
			`INSERT INTO runs (run_id, lane_id, backend, state, started_at, finished_at, artifact_refs, event_seq, runner_pid, runner_start)
			 VALUES (?, ?, ?, ?, ?, 0, '[]', 0, ?, ?)`,
			"run-live-runner", "lane-1", "command", run.StateRunning, now, selfPID, selfStart,
		); err != nil {
			return err
		}
		// Same live PID with a mismatched start time simulates a recycled PID.
		_, err := tx.Exec(
			`INSERT INTO runs (run_id, lane_id, backend, state, started_at, finished_at, artifact_refs, event_seq, runner_pid, runner_start)
			 VALUES (?, ?, ?, ?, ?, 0, '[]', 0, ?, ?)`,
			"run-recycled-pid", "lane-2", "command", run.StateRunning, now, selfPID, "999999999",
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	before, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}

	rs, err := store.OpenRead(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()

	var liveRec, deadRec run.Record
	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		env, found, err := run.StatusRecordWithLiveness(r, dbPath, "run-live-runner")
		if err != nil || !found {
			t.Fatalf("live StatusRecordWithLiveness: found=%v err=%v", found, err)
		}
		var payload struct {
			Run run.Record `json:"run"`
		}
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			return err
		}
		liveRec = payload.Run

		env, found, err = run.StatusRecordWithLiveness(r, dbPath, "run-recycled-pid")
		if err != nil || !found {
			t.Fatalf("recycled StatusRecordWithLiveness: found=%v err=%v", found, err)
		}
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			return err
		}
		deadRec = payload.Run
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if liveRec.State != run.StateRunning {
		t.Errorf("live runner state = %q, want %q", liveRec.State, run.StateRunning)
	}
	if deadRec.State != run.StateInterrupted || deadRec.EndCause != run.EndInterrupted {
		t.Errorf("recycled PID = (state=%q, end_cause=%q), want (%q, %q)",
			deadRec.State, deadRec.EndCause, run.StateInterrupted, run.EndInterrupted)
	}

	after, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("StatusRecordWithLiveness modified SQLite bytes")
	}
}

func TestStatusRecordWithLivenessUnmigratedRunsTable(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	// Recreate runs without runner_pid / runner_start to simulate an unmigrated store.
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`DROP TABLE runs`,
		`CREATE TABLE runs (
			run_id TEXT PRIMARY KEY,
			item_id TEXT,
			lane_id TEXT NOT NULL,
			backend TEXT NOT NULL,
			route TEXT,
			state TEXT NOT NULL,
			exit_code INTEGER,
			started_at INTEGER NOT NULL,
			finished_at INTEGER NOT NULL,
			artifact_refs TEXT NOT NULL DEFAULT '[]',
			event_seq INTEGER NOT NULL DEFAULT 0,
			usage_tokens INTEGER,
			usage_cost_usd REAL
		)`,
		`INSERT INTO runs (run_id, lane_id, backend, state, started_at, finished_at, artifact_refs, event_seq)
		 VALUES ('run-legacy-running', 'lane-1', 'command', 'running', 1000, 0, '[]', 0)`,
	} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	raw.Close()

	rs, err := store.OpenRead(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()

	if err := rs.ReadTx(ctx, func(r *store.Reader) error {
		env, found, err := run.StatusRecordWithLiveness(r, dbPath, "run-legacy-running")
		if err != nil || !found {
			t.Fatalf("StatusRecordWithLiveness on unmigrated store: found=%v err=%v", found, err)
		}
		var payload struct {
			Run run.Record `json:"run"`
		}
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			return err
		}
		if payload.Run.State != run.StateInterrupted || payload.Run.EndCause != run.EndInterrupted {
			t.Fatalf("unmigrated running row = (state=%q, end_cause=%q), want (%q, %q)",
				payload.Run.State, payload.Run.EndCause, run.StateInterrupted, run.EndInterrupted)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
