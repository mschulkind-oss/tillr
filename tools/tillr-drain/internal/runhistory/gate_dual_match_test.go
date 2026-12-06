package runhistory

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/store"
)

func TestHeadJudgedAndRunGateResultDualMatchLegacyAndDrainKinds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := gatheredStore(t)

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		rows := []struct {
			kind    string
			objID   string
			payload string
		}{
			// Direct tree_sha match on verdict payload.
			{storelog.GateVerdictKind, "run-tree-legacy", `{"item_id":"item-1","tree_sha":"tree-legacy","result":"fail"}`},
			{storelog.LegacyGateVerdictKind, "run-tree-drain", `{"item_id":"item-1","tree_sha":"tree-drain","result":"pass"}`},
			// Join match via drain.candidate-ready.
			{CandidateReadyKind, "run-join-legacy", `{"item_id":"item-2","head_sha":"head-legacy"}`},
			{storelog.GateVerdictKind, "run-join-legacy", `{"result":"fail"}`},
			{CandidateReadyKind, "run-join-drain", `{"item_id":"item-2","head_sha":"head-drain"}`},
			{storelog.LegacyGateVerdictKind, "run-join-drain", `{"result":"inherited-pass"}`},
		}
		for i, r := range rows {
			if _, err := tx.Exec(
				`INSERT INTO events(kind, object_type, object_id, payload, ts) VALUES (?, 'run', ?, ?, ?)`,
				r.kind, r.objID, r.payload, 1000+i,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("WriteTx: %v", err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		for _, tc := range []struct {
			name    string
			itemID  string
			headSHA string
			treeSHA string
			want    bool
		}{
			{"tree-legacy", "item-1", "head-x", "tree-legacy", true},
			{"tree-drain", "item-1", "head-x", "tree-drain", true},
			{"join-legacy", "item-2", "head-legacy", "", true},
			{"join-drain", "item-2", "head-drain", "", true},
			{"unjudged", "item-2", "head-none", "tree-none", false},
		} {
			got, err := HeadJudged(r, tc.itemID, tc.headSHA, tc.treeSHA)
			if err != nil {
				t.Fatalf("HeadJudged(%s): %v", tc.name, err)
			}
			if got != tc.want {
				t.Errorf("HeadJudged(%s) = %v, want %v", tc.name, got, tc.want)
			}
		}

		for _, tc := range []struct {
			runID      string
			wantJudged bool
			wantResult string
		}{
			{"run-tree-legacy", true, "fail"},
			{"run-tree-drain", true, "pass"},
			{"run-join-drain", true, "inherited-pass"},
			{"run-missing", false, ""},
		} {
			judged, result, err := RunGateResult(r, tc.runID)
			if err != nil {
				t.Fatalf("RunGateResult(%s): %v", tc.runID, err)
			}
			if judged != tc.wantJudged || result != tc.wantResult {
				t.Errorf("RunGateResult(%s) = (%v, %q), want (%v, %q)", tc.runID, judged, result, tc.wantJudged, tc.wantResult)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("ReadTx: %v", err)
	}
}
