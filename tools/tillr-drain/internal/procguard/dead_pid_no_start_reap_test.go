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

// deadPIDNoStart is a PID no process can hold: far above the kernel's pid_max, so its
// /proc entry is absent.
const deadPIDNoStart = 2147483646

// TestReapDeadLoopRunsClosesDeadPIDWithoutStartMarker pins that a running row whose
// recorded PID no longer exists is closed even though its start marker is missing, and
// that the same row is kept when a live process still carries its run id.
func TestReapDeadLoopRunsClosesDeadPIDWithoutStartMarker(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "board.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Now().UTC()
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		for _, id := range []string{"run-deadpid-a7-n1", "run-deadpid-live-a7-n1"} {
			if _, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at, machine_state, runner_pid, runner_start) VALUES (?, ?, ?, 'agy-build', ?, ?, 0, 'running', ?, NULL)`,
				id, "item-"+id, "lane-"+id, run.StateRunning, now.UnixMilli(), deadPIDNoStart); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	ev := ReapEvidence[int]{
		Live:      map[string]bool{"run-deadpid-live-a7-n1": true},
		Faces:     map[string]bool{},
		Reclaimed: &[]string{},
		DeadPIDRuns: []DeadPIDRun{
			{RunID: "run-deadpid-a7-n1", ItemID: "item-run-deadpid-a7-n1", LaneID: "lane-run-deadpid-a7-n1", RunnerPID: deadPIDNoStart},
			{RunID: "run-deadpid-live-a7-n1", ItemID: "item-run-deadpid-live-a7-n1", LaneID: "lane-run-deadpid-live-a7-n1", RunnerPID: deadPIDNoStart},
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

	var deadState, liveState string
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT state FROM runs WHERE run_id = 'run-deadpid-a7-n1'`).Scan(&deadState); err != nil {
			return err
		}
		return r.QueryRow(`SELECT state FROM runs WHERE run_id = 'run-deadpid-live-a7-n1'`).Scan(&liveState)
	}); err != nil {
		t.Fatal(err)
	}
	if deadState == run.StateRunning {
		t.Fatalf("dead-PID row without start marker run-deadpid-a7-n1 was not closed")
	}
	if liveState != run.StateRunning {
		t.Fatalf("row whose run id a live process carries was closed: state=%s", liveState)
	}
}

// TestGatherReapEvidenceFindsDeadPIDWithoutStartMarker pins that reconciliation discovers a
// running row with a dead recorded PID and no start marker through GatherReapEvidence, and
// that a row whose recorded PID still exists is not discovered.
func TestGatherReapEvidenceFindsDeadPIDWithoutStartMarker(t *testing.T) {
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
		for _, row := range []struct {
			id  string
			pid int
		}{{"run-deadpid-a7-n1", deadPIDNoStart}, {"run-alivepid-a7-n1", os.Getpid()}} {
			if _, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at, machine_state, runner_pid, runner_start) VALUES (?, ?, ?, 'agy-build', ?, ?, 0, 'running', ?, NULL)`,
				row.id, "item-"+row.id, "lane-"+row.id, run.StateRunning, now.UnixMilli(), row.pid); err != nil {
				return err
			}
		}
		return nil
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
	if !discovered["run-deadpid-a7-n1"] {
		t.Fatalf("GatherReapEvidence did not discover dead-PID row without start marker: %+v", ev.DeadPIDRuns)
	}
	if discovered["run-alivepid-a7-n1"] {
		t.Fatalf("GatherReapEvidence treated run-alivepid-a7-n1 (this test process still exists, no start marker) as dead")
	}
}
