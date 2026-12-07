package run_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

func openRunTestStore(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "tillr.db"), true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestRunMachineAndLaneMachineValidate(t *testing.T) {
	for _, decl := range []statemachine.Declaration{run.DeclaredLaneMachine(), run.DeclaredRunMachine()} {
		if err := decl.Validate(); err != nil {
			t.Fatalf("%s Validate: %v", decl.Table, err)
		}
		if _, err := statemachine.Compile(decl); err != nil {
			t.Fatalf("%s Compile: %v", decl.Table, err)
		}
	}
}

func TestLeaseEpochIncrementsOnClaimAndChecksOnRetentionAndRelease(t *testing.T) {
	ctx := context.Background()
	s := openRunTestStore(t)
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

	var epoch, runGen int64
	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		epoch, runGen, err = run.StageRunAndLease(ctx, tx, run.Request{
			RunID: "run-1", ItemID: "item-1", Backend: "pi-build", TimeoutMS: 60_000,
		}, "lane-1", now)
		return err
	})
	if err != nil {
		t.Fatalf("StageRunAndLease: %v", err)
	}
	if epoch != 1 || runGen != 1 {
		t.Fatalf("got epoch=%d runGen=%d, want 1, 1", epoch, runGen)
	}

	// Retention moves: leased -> retaining-candidate -> examining -> preserved -> free
	runID := "run-1"
	for _, step := range []struct {
		from, to string
		want     int64
	}{
		{run.LaneRetentionLeased, run.LaneRetentionRetainingCandidate, 2},
		{run.LaneRetentionRetainingCandidate, run.LaneRetentionExamining, 3},
		{run.LaneRetentionExamining, run.LaneRetentionPreserved, 4},
		{run.LaneRetentionPreserved, run.LaneRetentionFree, 5},
	} {
		var next int64
		next, err = run.TransitionLaneChecked(ctx, s, "lane-1", step.from, step.to, epoch, &runID, nil, now.Add(time.Minute))
		if err != nil {
			t.Fatalf("%s -> %s: %v", step.from, step.to, err)
		}
		if next != step.want {
			t.Fatalf("%s -> %s: got epoch %d, want %d", step.from, step.to, next, step.want)
		}
		epoch = next
	}

	// Next free -> leased increments lease_epoch monotonically.
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		epoch, _, err = run.StageRunAndLease(ctx, tx, run.Request{
			RunID: "run-2", ItemID: "item-1", Backend: "pi-build", TimeoutMS: 60_000,
		}, "lane-1", now.Add(2*time.Minute))
		return err
	})
	if err != nil {
		t.Fatalf("second StageRunAndLease: %v", err)
	}
	if epoch != 6 {
		t.Fatalf("got second epoch=%d, want 6", epoch)
	}
}

func TestLateWorkerExitWithStaleLeaseEpochRefusedWithoutClobberingNewerLease(t *testing.T) {
	ctx := context.Background()
	s := openRunTestStore(t)
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

	var epoch1, gen1 int64
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		epoch1, gen1, err = run.StageRunAndLease(ctx, tx, run.Request{
			RunID: "run-1", ItemID: "item-1", Backend: "pi-build", TimeoutMS: 60_000,
		}, "lane-1", now)
		return err
	}); err != nil {
		t.Fatalf("StageRunAndLease run-1: %v", err)
	}

	// Reap run-1 so lane-1 is freed (epoch becomes 2, run-1 becomes interrupted at gen 2).
	if _, err := run.SettleRunAndLaneTx(ctx, s, run.SettleRequest{
		RunID:              "run-1",
		FromRunState:       run.RunMachineRunning,
		ToRunState:         run.RunMachineInterrupted,
		ExpectedRunGen:     gen1,
		EndCause:           run.EndLeaseReclaimed,
		LaneID:             "lane-1",
		FromLaneState:      run.LaneRetentionLeased,
		ToLaneState:        run.LaneRetentionFree,
		ExpectedLeaseEpoch: epoch1,
		At:                 now.Add(time.Minute),
	}); err != nil {
		t.Fatalf("SettleRunAndLaneTx reap run-1: %v", err)
	}

	// Run-2 claims lane-1 (epoch becomes 3).
	var epoch2 int64
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		epoch2, _, err = run.StageRunAndLease(ctx, tx, run.Request{
			RunID: "run-2", ItemID: "item-1", Backend: "pi-build", TimeoutMS: 60_000,
		}, "lane-1", now.Add(2*time.Minute))
		return err
	}); err != nil {
		t.Fatalf("StageRunAndLease run-2: %v", err)
	}

	// Late worker exit for run-1 carrying stale epoch1 tries to settle run-1 and free lane-1.
	code := 0
	_, err := run.SettleRunAndLaneTx(ctx, s, run.SettleRequest{
		RunID:              "run-1",
		FromRunState:       run.RunMachineRunning,
		ToRunState:         run.RunMachineSucceeded,
		ExpectedRunGen:     gen1,
		ExitCode:           &code,
		LaneID:             "lane-1",
		FromLaneState:      run.LaneRetentionLeased,
		ToLaneState:        run.LaneRetentionFree,
		ExpectedLeaseEpoch: epoch1,
		At:                 now.Add(3 * time.Minute),
	})
	var refusal *statemachine.RefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("expected *statemachine.RefusalError, got %v", err)
	}

	// Verify run-2's lease was not clobbered.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		retState, curEpoch, curRunID, _, found, err := run.ReadLaneEpoch(r, "lane-1")
		if err != nil || !found {
			t.Fatalf("ReadLaneEpoch: found=%v err=%v", found, err)
		}
		if retState != run.LaneRetentionLeased || curEpoch != epoch2 || curRunID == nil || *curRunID != "run-2" {
			t.Fatalf("lane clobbered: state=%q epoch=%d runID=%v, want leased/%d/run-2", retState, curEpoch, curRunID, epoch2)
		}

		// Verify statemachine.transition.refused was recorded.
		events, err := r.EventsOfKind(0, statemachine.RefusedKind)
		if err != nil {
			t.Fatalf("EventsOfKind: %v", err)
		}
		if len(events) == 0 {
			t.Fatalf("expected %s event on stale refusal", statemachine.RefusedKind)
		}
		return nil
	}); err != nil {
		t.Fatalf("ReadTx: %v", err)
	}
}

func TestOrphanReaperWithStaleLeaseEpochRefusedWithoutClobberingNewerLease(t *testing.T) {
	ctx := context.Background()
	s := openRunTestStore(t)
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

	var epoch1 int64
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		epoch1, _, err = run.StageRunAndLease(ctx, tx, run.Request{
			RunID: "run-1", ItemID: "item-1", Backend: "pi-build", TimeoutMS: 60_000,
		}, "lane-1", now)
		return err
	}); err != nil {
		t.Fatalf("StageRunAndLease run-1: %v", err)
	}

	if _, err := run.TransitionLaneChecked(ctx, s, "lane-1", run.LaneRetentionLeased, run.LaneRetentionFree, epoch1, nil, nil, now.Add(time.Minute)); err != nil {
		t.Fatalf("release run-1: %v", err)
	}

	var epoch2 int64
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		epoch2, _, err = run.StageRunAndLease(ctx, tx, run.Request{
			RunID: "run-2", ItemID: "item-1", Backend: "pi-build", TimeoutMS: 60_000,
		}, "lane-1", now.Add(2*time.Minute))
		return err
	}); err != nil {
		t.Fatalf("StageRunAndLease run-2: %v", err)
	}

	// Stale orphan reaper carrying epoch1 tries to free lane-1.
	_, err := run.TransitionLaneChecked(ctx, s, "lane-1", run.LaneRetentionLeased, run.LaneRetentionFree, epoch1, nil, nil, now.Add(3*time.Minute))
	var refusal *statemachine.RefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("expected *statemachine.RefusalError, got %v", err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		retState, curEpoch, curRunID, _, found, err := run.ReadLaneEpoch(r, "lane-1")
		if err != nil || !found {
			t.Fatalf("ReadLaneEpoch: found=%v err=%v", found, err)
		}
		if retState != run.LaneRetentionLeased || curEpoch != epoch2 || curRunID == nil || *curRunID != "run-2" {
			t.Fatalf("lane clobbered: state=%q epoch=%d runID=%v", retState, curEpoch, curRunID)
		}
		return nil
	}); err != nil {
		t.Fatalf("ReadTx: %v", err)
	}
}

func TestInterruptedLaunchAndReapSettleRunAndLaneAtomically(t *testing.T) {
	ctx := context.Background()
	s := openRunTestStore(t)
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

	var epoch, gen int64
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		epoch, gen, err = run.StageRunAndLease(ctx, tx, run.Request{
			RunID: "run-1", ItemID: "item-1", Backend: "pi-build", TimeoutMS: 60_000,
		}, "lane-1", now)
		return err
	}); err != nil {
		t.Fatalf("StageRunAndLease: %v", err)
	}

	// If lane epoch mismatches, Run transition must roll back too.
	_, err := run.SettleRunAndLaneTx(ctx, s, run.SettleRequest{
		RunID:              "run-1",
		FromRunState:       run.RunMachineRunning,
		ToRunState:         run.RunMachineInterrupted,
		ExpectedRunGen:     gen,
		LaneID:             "lane-1",
		FromLaneState:      run.LaneRetentionLeased,
		ToLaneState:        run.LaneRetentionFree,
		ExpectedLeaseEpoch: epoch + 99,
		At:                 now.Add(time.Minute),
	})
	var refusal *statemachine.RefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("expected *statemachine.RefusalError, got %v", err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var mState string
		var mGen int64
		if err := r.QueryRow(`SELECT machine_state, generation FROM runs WHERE run_id = 'run-1'`).Scan(&mState, &mGen); err != nil {
			t.Fatalf("query runs: %v", err)
		}
		if mState != run.RunMachineRunning || mGen != gen {
			t.Fatalf("run was not rolled back atomically: state=%q gen=%d", mState, mGen)
		}
		return nil
	}); err != nil {
		t.Fatalf("ReadTx: %v", err)
	}

	// With matching epoch, both Run and Lane settle atomically in one transaction.
	nextEpoch, err := run.SettleRunAndLaneTx(ctx, s, run.SettleRequest{
		RunID:              "run-1",
		FromRunState:       run.RunMachineRunning,
		ToRunState:         run.RunMachineInterrupted,
		ExpectedRunGen:     gen,
		EndCause:           run.EndLeaseReclaimed,
		LaneID:             "lane-1",
		FromLaneState:      run.LaneRetentionLeased,
		ToLaneState:        run.LaneRetentionFree,
		ExpectedLeaseEpoch: epoch,
		At:                 now.Add(2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("SettleRunAndLaneTx: %v", err)
	}
	if nextEpoch != epoch+1 {
		t.Fatalf("got nextEpoch=%d, want %d", nextEpoch, epoch+1)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var mState string
		var mGen int64
		if err := r.QueryRow(`SELECT machine_state, generation FROM runs WHERE run_id = 'run-1'`).Scan(&mState, &mGen); err != nil {
			t.Fatalf("query runs: %v", err)
		}
		if mState != run.RunMachineInterrupted || mGen != gen+1 {
			t.Fatalf("run not settled: state=%q gen=%d", mState, mGen)
		}
		retState, curEpoch, _, _, found, err := run.ReadLaneEpoch(r, "lane-1")
		if err != nil || !found || retState != run.LaneRetentionFree || curEpoch != nextEpoch {
			t.Fatalf("lane not settled: found=%v state=%q epoch=%d err=%v", found, retState, curEpoch, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("ReadTx: %v", err)
	}

	// ReclaimIdleLane transitions free -> reclaiming -> free before DELETE.
	var reclaimed bool
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		reclaimed, err = run.ReclaimIdleLane(tx, "lane-1", now.Add(3*time.Minute))
		return err
	}); err != nil {
		t.Fatalf("ReclaimIdleLane: %v", err)
	}
	if !reclaimed {
		t.Fatalf("expected ReclaimIdleLane to delete idle lane")
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		_, _, _, _, found, err := run.ReadLaneEpoch(r, "lane-1")
		if err != nil || found {
			t.Fatalf("expected lane-1 deleted, found=%v err=%v", found, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("ReadTx: %v", err)
	}
}

func TestLaneAndRunStoreSQLiteDDLParityAndTriggers(t *testing.T) {
	for _, tc := range []struct {
		sqlFile string
		decl    statemachine.Declaration
	}{
		{"lane-store.sql", run.DeclaredLaneMachine()},
		{"run-store.sql", run.DeclaredRunMachine()},
	} {
		ddl, err := statemachine.CompileSQLiteDDL(tc.decl)
		if err != nil {
			t.Fatalf("%s CompileSQLiteDDL: %v", tc.sqlFile, err)
		}
		sqlBytes, err := os.ReadFile(tc.sqlFile)
		if err != nil {
			t.Fatalf("reading %s: %v", tc.sqlFile, err)
		}
		sqlText := string(sqlBytes)
		if !strings.Contains(sqlText, ddl.StateColumn) {
			t.Errorf("%s missing state column %q", tc.sqlFile, ddl.StateColumn)
		}
		for _, trig := range ddl.Triggers {
			if !strings.Contains(sqlText, trig) {
				t.Errorf("%s missing trigger:\n%s", tc.sqlFile, trig)
			}
		}
	}

	ctx := context.Background()
	s := openRunTestStore(t)
	exec := func(q string, args ...any) error {
		return s.WriteTx(ctx, func(tx *store.Tx) error { _, err := tx.Exec(q, args...); return err })
	}
	// Undeclared lane insert state aborts.
	if err := exec(`INSERT INTO lanes (lane_id, state, retention_state, lease_epoch) VALUES ('l-bad', 'idle', 'examining', 0)`); err == nil {
		t.Fatal("expected BEFORE INSERT trigger to reject non-initial lane retention_state")
	}
	// Undeclared run edge succeeded -> running aborts.
	if err := exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at, machine_state, generation) VALUES ('r-ok', 'i1', 'l1', 'b', 'exited', 1, 2, 'running', 1)`); err != nil {
		t.Fatalf("run insert failed: %v", err)
	}
	if err := exec(`UPDATE runs SET machine_state = 'succeeded' WHERE run_id = 'r-ok'`); err != nil {
		t.Fatalf("running -> succeeded failed: %v", err)
	}
	if err := exec(`UPDATE runs SET machine_state = 'running' WHERE run_id = 'r-ok'`); err == nil {
		t.Fatal("expected BEFORE UPDATE trigger to reject succeeded -> running")
	}
}
