package selfheal

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestMarshalItemFaultPayloadStampsBuildHash(t *testing.T) {
	t.Parallel()
	raw, err := MarshalItemFaultPayload(runhistory.ItemFault{
		ItemID: "item-1",
		Reason: runhistory.ReasonSettleFailed,
		Detail: "boom",
	}, "abc123456789")
	if err != nil {
		t.Fatalf("MarshalItemFaultPayload: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got[drainBuildHashField] != "abc123456789" {
		t.Fatalf("%s = %v, want abc123456789", drainBuildHashField, got[drainBuildHashField])
	}
}

func TestMarshalItemFaultPayloadSkipsNonSettleFault(t *testing.T) {
	t.Parallel()
	raw, err := MarshalItemFaultPayload(runhistory.ItemFault{
		ItemID: "item-1",
		Reason: "other-reason",
	}, "abc123456789")
	if err != nil {
		t.Fatalf("MarshalItemFaultPayload: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := got[drainBuildHashField]; ok {
		t.Fatalf("unexpected %s on non-settle fault", drainBuildHashField)
	}
}

func TestReapDeadOrphanedRunsTxReleasesReadOnlyGroupLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "board.sqlite3")
	db, err := store.InitFixture(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Now().UTC()
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS read_only_runs (run_id TEXT PRIMARY KEY, group_id TEXT, item_id TEXT, lane_id TEXT, settled INTEGER NOT NULL DEFAULT 0)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO items (item_id, kind, title, body_ref, state, updated_at) VALUES (?, 'idea', 'Closed idea', 'items/closed.md', 'in-queue', ?)`,
			"item-closed-sh", now.UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = 'item-closed-sh'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at, artifact_refs, event_seq, runner_pid, runner_start) VALUES (?, ?, ?, ?, ?, ?, 0, '[]', 1, ?, ?)`,
			"run-sh-ro-1", "item-closed-sh", "lane-1", "pi", run.StateRunning, now.UnixMilli(), 99999999, "100"); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE runs SET machine_state = ? WHERE run_id = 'run-sh-ro-1'`, run.RunMachineInterrupted); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO read_only_runs (run_id, group_id, item_id, lane_id, settled) VALUES (?, ?, ?, ?, 0)`,
			"run-sh-ro-1", "group-sh-1", "item-closed-sh", "lane-1"); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes (lane_id, state, retention_state, lease_epoch, run_id, leased_until) VALUES (?, ?, 'leased', 1, ?, NULL)`,
			"lane-1", run.LaneStateLeased, "group-sh-1"); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var reaped int
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		var rErr error
		reaped, rErr = ReapDeadOrphanedRunsTx(ctx, tx, now, []DeadOrphanedRun{{
			RunID:     "run-sh-ro-1",
			ItemID:    "item-closed-sh",
			LaneID:    "lane-1",
			Backend:   "pi",
			RunnerPID: 99999999,
			Evidence:  "dead worker pid",
		}}, nil)
		return rErr
	}); err != nil {
		t.Fatalf("ReapDeadOrphanedRunsTx error = %v", err)
	}
	if reaped != 1 {
		t.Fatalf("reaped = %d, want 1", reaped)
	}

	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		var laneState string
		var runID sql.NullString
		if err := r.QueryRow(`SELECT state, run_id FROM lanes WHERE lane_id = 'lane-1'`).Scan(&laneState, &runID); err != nil {
			return err
		}
		if laneState != run.LaneStateIdle || runID.Valid {
			t.Fatalf("lane-1 = (%q, %v), want idle with NULL run_id", laneState, runID)
		}
		var unsettled int
		if err := r.QueryRow(`SELECT COUNT(*) FROM read_only_runs WHERE group_id = 'group-sh-1' AND settled = 0`).Scan(&unsettled); err != nil {
			return err
		}
		if unsettled != 0 {
			t.Fatalf("unsettled read_only_runs = %d, want 0", unsettled)
		}
		var releasedEv int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = 'group-sh-1'`, procguard.LaneReleasedKind).Scan(&releasedEv); err != nil {
			return err
		}
		if releasedEv == 0 {
			t.Fatalf("expected %s event for group-sh-1", procguard.LaneReleasedKind)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A settle-failed hold that the item store refused as close-has-open-dependents is an
// infrastructure settlement error, so the build-hash self-heal clears it automatically.
func TestIsInfraSettleFaultClearsCloseHasOpenDependents(t *testing.T) {
	t.Parallel()
	detail := `item "item-per-check-targeted-green-tg1" cannot be closed while open dependents still depend on it (item-per-check-targeted-green-tg2); confront them immediately: close them, remove the dependency, or reparent them`
	if !isInfraSettleFault(runhistory.ItemFault{
		ItemID: "item-per-check-targeted-green-tg1",
		Reason: runhistory.ReasonSettleFailed,
		Detail: detail,
	}) {
		t.Fatalf("close-has-open-dependents settle-failed hold is not eligible for automatic clearing")
	}
	if isInfraSettleFault(runhistory.ItemFault{
		ItemID: "item-1",
		Reason: runhistory.ReasonSettleFailed,
		Detail: "violated its read_only worktree boundary twice",
	}) {
		t.Fatalf("read-only boundary violation must not be automatically cleared")
	}
}
