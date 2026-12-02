package candland

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

func TestEvaluateCandidateMissingVerifyKeepsLaneRetainingCandidate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.sqlite3"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Unix(1700000300, 0).UTC()
	runID := "run-final-1"
	until := now.Add(5 * time.Minute).UnixMilli()

	// Seed a leased lane for the worker run.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(
			`INSERT INTO lanes (lane_id, state, retention_state, lease_epoch, run_id, leased_until) VALUES ('lane-1', 'idle', 'free', 0, NULL, NULL)`,
		); err != nil {
			return err
		}
		_, err := run.TransitionLane(tx, "lane-1", run.LaneRetentionFree, run.LaneRetentionLeased, 0, &runID, &until, now)
		return err
	}); err != nil {
		t.Fatalf("seeding lane: %v", err)
	}

	// Capture a final candidate with gate verdict but NO verify verdict.
	cand, err := EvaluateCandidateAndRetainLane(ctx, s, "lane-1", land.CandidateRecord{
		ItemID:        "item-1",
		RunID:         runID,
		BaseSHA:       "base-1",
		HeadSHA:       "head-1",
		TreeSHA:       "tree-1",
		Kind:          land.KindFinal,
		GateVerdictID: "gv-1",
	}, now.Add(time.Second))
	var refusal *statemachine.RefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("EvaluateCandidateAndRetainLane err = %v, want *statemachine.RefusalError", err)
	}
	if cand.State != land.CandidateStateAwaitingEvidence {
		t.Fatalf("candidate state = %q, want awaiting-evidence", cand.State)
	}

	// Verify Lane is in retaining-candidate.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		state, _, _, _, found, err := run.ReadLaneEpoch(r, "lane-1")
		if err != nil || !found {
			t.Fatalf("ReadLaneEpoch: found=%v err=%v", found, err)
		}
		if state != run.LaneRetentionRetainingCandidate {
			t.Fatalf("lane retention_state = %q, want retaining-candidate", state)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
