package procguard

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestReapDeadLoopRunsClosesWorkerlessRunningRow pins that a running row with no recorded
// worker process is closed by the reap pass when no live process carries its run id, and
// that a row whose PID is recorded with unknown liveness (this test process, alive with no
// start marker) is never closed as if dead.
func TestReapDeadLoopRunsClosesWorkerlessRunningRow(t *testing.T) {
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
		for _, id := range []string{"run-ghost-a6-n1", "run-partial-a6-n1"} {
			if _, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at, machine_state, runner_pid, runner_start) VALUES (?, ?, ?, 'agy-build', ?, ?, 0, 'running', NULL, NULL)`,
				id, "item-"+id, "lane-"+id, run.StateRunning, now.UnixMilli()); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`UPDATE runs SET runner_pid = ? WHERE run_id = 'run-partial-a6-n1'`, os.Getpid())
		return err
	}); err != nil {
		t.Fatal(err)
	}

	ev := ReapEvidence[int]{
		Live:      map[string]bool{},
		Faces:     map[string]bool{},
		Reclaimed: &[]string{},
		DeadPIDRuns: []DeadPIDRun{
			{RunID: "run-ghost-a6-n1", ItemID: "item-run-ghost-a6-n1", LaneID: "lane-run-ghost-a6-n1"},
			{RunID: "run-partial-a6-n1", ItemID: "item-run-partial-a6-n1", LaneID: "lane-run-partial-a6-n1"},
		},
	}
	host := ReapTxHost[int]{
		ReadPending:  func(*store.Reader) ([]PendingWorkView[int], error) { return nil, nil },
		AppendEffect: func(*store.Tx, string, string, any, time.Time) error { return nil },
		ReapParallel: func(context.Context, *store.Tx, int, ReapEvidence[int]) (bool, error) { return false, nil },
		CloneRaw:     func(v int) int { return v },
	}
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		return ReapDeadLoopRuns(ctx, tx, now, ev, host)
	}); err != nil {
		t.Fatal(err)
	}

	var ghostState string
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM runs WHERE run_id = 'run-ghost-a6-n1'`).Scan(&ghostState)
	}); err != nil {
		t.Fatal(err)
	}
	if ghostState == run.StateRunning {
		t.Fatalf("workerless running row run-ghost-a6-n1 was not closed")
	}
	var partialState string
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM runs WHERE run_id = 'run-partial-a6-n1'`).Scan(&partialState)
	}); err != nil {
		t.Fatal(err)
	}
	if partialState != run.StateRunning {
		t.Fatalf("row with a recorded PID of unknown liveness was closed as dead: state=%s", partialState)
	}
}

// TestGatherReapEvidenceFindsWorkerlessRunningRowsForReap pins that reconciliation discovers
// a running row with no recorded worker process through GatherReapEvidence itself, and that
// the reap pass closes it. A row with a recorded PID of unknown liveness is not discovered.
func TestGatherReapEvidenceFindsWorkerlessRunningRowsForReap(t *testing.T) {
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
		for _, id := range []string{"run-ghost-a6-n1", "run-partial-a6-n1"} {
			if _, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at, machine_state, runner_pid, runner_start) VALUES (?, ?, ?, 'agy-build', ?, ?, 0, 'running', NULL, NULL)`,
				id, "item-"+id, "lane-"+id, run.StateRunning, now.UnixMilli()); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`UPDATE runs SET runner_pid = ? WHERE run_id = 'run-partial-a6-n1'`, os.Getpid())
		return err
	}); err != nil {
		t.Fatal(err)
	}

	host := GatherHost[int]{
		StorePath:        dbPath,
		CurrentSessionID: func() string { return "session-test" },
		IsActive:         func(string) bool { return false },
		IsRotatedLane:    func(string) bool { return false },
		IsDocumentDesk:   func(string) bool { return false },
		ReadPending:      func(*store.Reader) ([]PendingWorkView[int], error) { return nil, nil },
		TerminalRecord:   func(*store.Reader, string) (*run.Record, error) { return nil, nil },
		HasDetachedGate:  func(int) bool { return false },
		FailedSessionConfirmation: func(context.Context, int) (string, error) {
			return "", nil
		},
	}
	ev, err := GatherReapEvidence(ctx, db, host)
	if err != nil {
		t.Fatal(err)
	}
	discovered := map[string]bool{}
	for _, cand := range ev.DeadPIDRuns {
		discovered[cand.RunID] = true
	}
	if !discovered["run-ghost-a6-n1"] {
		t.Fatalf("GatherReapEvidence did not discover workerless running row run-ghost-a6-n1: %+v", ev.DeadPIDRuns)
	}
	if discovered["run-partial-a6-n1"] {
		t.Fatalf("GatherReapEvidence treated run-partial-a6-n1 (recorded PID, unknown liveness) as dead")
	}

	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		return ReapDeadLoopRuns(ctx, tx, now, ev, ReapTxHost[int]{
			ReadPending:  func(*store.Reader) ([]PendingWorkView[int], error) { return nil, nil },
			AppendEffect: func(*store.Tx, string, string, any, time.Time) error { return nil },
			ReapParallel: func(context.Context, *store.Tx, int, ReapEvidence[int]) (bool, error) { return false, nil },
			CloneRaw:     func(v int) int { return v },
		})
	}); err != nil {
		t.Fatal(err)
	}
	var ghostState, partialState string
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT state FROM runs WHERE run_id = 'run-ghost-a6-n1'`).Scan(&ghostState); err != nil {
			return err
		}
		return r.QueryRow(`SELECT state FROM runs WHERE run_id = 'run-partial-a6-n1'`).Scan(&partialState)
	}); err != nil {
		t.Fatal(err)
	}
	if ghostState == run.StateRunning {
		t.Fatalf("discovered workerless row run-ghost-a6-n1 was not closed")
	}
	if partialState != run.StateRunning {
		t.Fatalf("row with a recorded PID of unknown liveness was closed: state=%s", partialState)
	}
}
