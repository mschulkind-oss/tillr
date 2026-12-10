package selfheal

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func readPipelineLines(t *testing.T, root, runID string) []storelog.PipelineObservation {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(drainmodel.RunDir(root, runID), "pipeline.jsonl"))
	if err != nil {
		t.Fatalf("read pipeline.jsonl for %s: %v", runID, err)
	}
	var out []storelog.PipelineObservation
	for _, line := range bytes.Split(raw, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var obs storelog.PipelineObservation
		if err := json.Unmarshal(line, &obs); err != nil {
			t.Fatalf("unmarshal pipeline line %q: %v", string(line), err)
		}
		out = append(out, obs)
	}
	return out
}

func TestGatherAndReapWedgedStageRunPastTimeoutAndLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	storePath := filepath.Join(root, "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer s.Close()

	now := time.Now().UTC()
	const (
		runWedgedTimeout = "run-wedged-timeout"
		runWedgedLease   = "run-wedged-lease"
		runActiveFresh   = "run-active-fresh"
		runFinishedStage = "run-finished-stage"
	)

	// Seed leased lanes and dispatches for all four runs.
	// runWedgedTimeout has leased_until = NULL (unbounded lease, the TILLR-133 case).
	// runWedgedLease has an expired leased_until even before stageTimeout elapses.
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, tc := range []struct {
			lane        string
			runID       string
			itemID      string
			leasedUntil any
		}{
			{"lane-1", runWedgedTimeout, "item-1", nil},
			{"lane-2", runWedgedLease, "item-2", now.Add(-10 * time.Second).UnixMilli()},
			{"lane-3", runActiveFresh, "item-3", now.Add(10 * time.Minute).UnixMilli()},
			{"lane-4", runFinishedStage, "item-4", nil},
		} {
			if _, err := tx.Exec(
				`INSERT INTO lanes (lane_id, state, retention_state, run_id, leased_until) VALUES (?, ?, ?, ?, ?)`,
				tc.lane, run.LaneStateLeased, run.LaneRetentionLeased, tc.runID, tc.leasedUntil,
			); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`INSERT INTO dispatches (decision_id, item_id, lane_id, run_id, action, reason, dispatched_at) VALUES (?, ?, ?, ?, 'dispatch', 'test', ?)`,
				"dec-"+tc.runID, tc.itemID, tc.lane, tc.runID, now.UnixMilli(),
			); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed store: %v", err)
	}

	// Write pipeline.jsonl for each run.
	writeStageObs := func(runID string, obs storelog.PipelineObservation) {
		t.Helper()
		if err := drainmodel.AppendRunLine(root, runID, "pipeline.jsonl", obs); err != nil {
			t.Fatalf("append pipeline line for %s: %v", runID, err)
		}
	}
	writeStageObs(runWedgedTimeout, storelog.PipelineObservation{
		Step:        "stage",
		StartedAtMS: now.Add(-6 * time.Minute).UnixMilli(),
	})
	writeStageObs(runWedgedLease, storelog.PipelineObservation{
		Step:        "stage",
		StartedAtMS: now.Add(-30 * time.Second).UnixMilli(),
	})
	writeStageObs(runActiveFresh, storelog.PipelineObservation{
		Step:        "stage",
		StartedAtMS: now.Add(-30 * time.Second).UnixMilli(),
	})
	finished := now.Add(-5 * time.Minute).UnixMilli()
	writeStageObs(runFinishedStage, storelog.PipelineObservation{
		Step:         "stage",
		StartedAtMS:  now.Add(-6 * time.Minute).UnixMilli(),
		FinishedAtMS: &finished,
	})

	views := []procguard.PendingWorkView[string]{
		{RunID: runWedgedTimeout, ItemID: "item-1", LaneID: "lane-1", Raw: runWedgedTimeout},
		{RunID: runWedgedLease, ItemID: "item-2", LaneID: "lane-2", Raw: runWedgedLease},
		{RunID: runActiveFresh, ItemID: "item-3", LaneID: "lane-3", Raw: runActiveFresh},
		{RunID: runFinishedStage, ItemID: "item-4", LaneID: "lane-4", Raw: runFinishedStage},
	}

	ev := procguard.ReapEvidence[string]{
		Live:  map[string]bool{},
		Faces: map[string]bool{},
	}
	cands, err := GatherWedgedStageRuns(ctx, s, now, ev, StageReapHost[string]{
		Root:         root,
		StorePath:    storePath,
		StageTimeout: 5 * time.Minute,
		ReadPendingViews: func(*store.Reader) ([]procguard.PendingWorkView[string], error) {
			return views, nil
		},
	})
	if err != nil {
		t.Fatalf("GatherWedgedStageRuns: %v", err)
	}
	if len(cands) != 2 {
		t.Fatalf("GatherWedgedStageRuns returned %d candidates (%+v), want 2", len(cands), cands)
	}

	gotIDs := map[string]bool{}
	for _, c := range cands {
		gotIDs[c.RunID] = true
	}
	if !gotIDs[runWedgedTimeout] || !gotIDs[runWedgedLease] {
		t.Fatalf("unexpected candidates: %+v", cands)
	}

	retracted := map[string]bool{}
	var reaped []WedgedStageRun[string]
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var rErr error
		reaped, rErr = ReapWedgedStageRunsTx(ctx, tx, now, cands, func(tx *store.Tx, raw string, at time.Time) error {
			retracted[raw] = true
			if _, err := tx.Exec(`DELETE FROM dispatches WHERE run_id = ?`, raw); err != nil {
				return err
			}
			return nil
		}, nil)
		return rErr
	})
	if err != nil {
		t.Fatalf("ReapWedgedStageRunsTx: %v", err)
	}
	if len(reaped) != 2 {
		t.Fatalf("ReapWedgedStageRunsTx reaped %d runs, want 2", len(reaped))
	}
	if !retracted[runWedgedTimeout] || !retracted[runWedgedLease] {
		t.Fatalf("retract not called for both wedged runs: %+v", retracted)
	}

	if err := CloseReapedStagePipelines(root, reaped); err != nil {
		t.Fatalf("CloseReapedStagePipelines: %v", err)
	}

	// Verify lanes lane-1 and lane-2 were released while lane-3 and lane-4 stayed leased.
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		for _, tc := range []struct {
			lane      string
			wantState string
		}{
			{"lane-1", run.LaneStateIdle},
			{"lane-2", run.LaneStateIdle},
			{"lane-3", run.LaneStateLeased},
			{"lane-4", run.LaneStateLeased},
		} {
			var state string
			if err := r.QueryRow(`SELECT state FROM lanes WHERE lane_id = ?`, tc.lane).Scan(&state); err != nil {
				return err
			}
			if state != tc.wantState {
				t.Errorf("lane %s state = %q, want %q", tc.lane, state, tc.wantState)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("verify lanes: %v", err)
	}

	// Verify pipeline.jsonl was closed with finished_at_ms, outcome="timed_out", and error.
	for _, runID := range []string{runWedgedTimeout, runWedgedLease} {
		lines := readPipelineLines(t, root, runID)
		if len(lines) != 2 {
			t.Fatalf("pipeline.jsonl for %s has %d lines, want 2", runID, len(lines))
		}
		last := lines[1]
		if last.Step != "stage" || last.FinishedAtMS == nil || last.Outcome != "timed_out" || !strings.Contains(last.Error, "wedged in step=stage") {
			t.Fatalf("pipeline.jsonl finish for %s = %+v, want finished timed_out with wedged error", runID, last)
		}
	}
}
