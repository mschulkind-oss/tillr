package lanepool

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// TestDonorBranchModeAnswerSkipsTrunkLookup is the D-ISD4 test group 4 branch-mode case.
// A live branch-mode answer (DesignBranchHeadSHA == AnswerHead) whose landing and answer
// head are both absent from trunk makes DesignAnswerLanded alone report ReasonStaleBase,
// yet DonorPredatesTrunkUpdate must skip that trunk-only lookup: the matching branch donor
// is the D-EL1 carve-out, and any other donor with no definition change is not stale.
func TestDonorBranchModeAnswerSkipsTrunkLookup(t *testing.T) {
	t.Parallel()
	root := donorFixtureRepo(t)
	const bulletText = "- Donor item\n  <!-- tillr: item id=\"item-donor-a\" paths=\"tools/\" -->\n  Donor v1.\n"
	base := donorCommit(t, root, "plan.md", bulletText, "base carries the donor definition")
	runGitTest(t, root, "checkout", "-q", "-b", "answer", base)
	answerHead := donorCommit(t, root, "answer.md", "answer\n", "branch-mode answer head")
	runGitTest(t, root, "checkout", "-q", "-b", "other", base)
	landed := donorCommit(t, root, "other.md", "landed\n", "landed answer commit off trunk")
	runGitTest(t, root, "checkout", "-q", "main")
	trunk := donorCommit(t, root, "trunk.md", "trunk\n", "trunk moves without the answer")

	conflict, err := json.Marshal(item.Conflict{
		ConflictID:          "conflict-donor-a",
		ItemID:              donorItemID,
		RunID:               "run-donor",
		Status:              "answered",
		DesignRunID:         "run-design",
		AnswerHead:          answerHead,
		DesignBranchHeadSHA: answerHead,
	})
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "store.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,body_ref) VALUES(?,'Donor','in-queue',1,'plan.md')`, donorItemID); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(1,?,'item',?,?)`, item.ConflictKind, donorItemID, string(conflict)); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO landings (landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq) VALUES ('land-branch', ?, 'run-design', 'v-branch', 'landed', ?, ?, ?, ?, 1)`, donorItemID, base, answerHead, base, landed)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		_, err := DesignAnswerLanded(ctx, r, root, trunk, donorItemID)
		var hold *PreserveHoldError
		if !errors.As(err, &hold) || hold.Reason != drainmodel.ReasonStaleBase {
			t.Errorf("DesignAnswerLanded alone: got %v, want PreserveHoldError with ReasonStaleBase", err)
		}
		if ok, err := DonorPredatesTrunkUpdate(ctx, r, root, base, answerHead, trunk, donorItemID); err != nil || ok {
			t.Errorf("matching branch donor: got (%v, %v), want (false, nil)", ok, err)
		}
		if ok, err := DonorPredatesTrunkUpdate(ctx, r, root, base, base, trunk, donorItemID); err != nil || ok {
			t.Errorf("different donor head, no definition change: got (%v, %v), want (false, nil)", ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
