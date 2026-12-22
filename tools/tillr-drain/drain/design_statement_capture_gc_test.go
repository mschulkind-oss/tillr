package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestDesignStatementsSurviveLRUGCBetweenN1AndN2 reproduces TILLR-452 end to end: the
// conflict-answer (n1) design run's split statement is captured to nodeOutputsDir during n1
// settlement, lru-bound disk-budget GC then runs before the check (n2) is staged and lands, and
// with n1's scratch copy gone the n2 staging and landing still read the durable statement and
// execute it: child part items are filed and the conflict is closed.
func TestDesignStatementsSurviveLRUGCBetweenN1AndN2(t *testing.T) {
	ctx := context.Background()
	const n1 = "run-cn-gc-n1"
	const n2 = "run-cn-gc-n2"
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	l.cfg.WorktreeDiskBudgetOverride = 1
	itemID := fileFixtureRequestWith(t, f, "Split feature X and feature Y.\n", "build", item.SingleWorkerWorkflow, requestFence, false)

	_, _, scN1, _, head := stageFixtureItemDir(t, f, itemID, n1)
	split := []byte(`{"parts":[{"label":"a","title":"A","share":"Implement A.","required":true,"criteria":["A works"]},` +
		`{"label":"b","title":"B","share":"Implement B.","required":true,"criteria":["B works"]}],"coverage":{}}` + "\n")
	n1Durable := run.DurableDir(filepath.Join(l.cfg.LaneRoot, itemID), n1)
	writeCollectFile(t, filepath.Join(n1Durable, rewriteSplitFile), string(split))

	conflict := item.Conflict{
		ConflictID: "conflict-" + itemID, ItemID: itemID, RunID: "run-" + itemID + "-a1",
		Text: "Split the filed request.", WaitingOn: "design", Status: "awaiting",
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='not-started' WHERE item_id=?`, itemID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE runs SET finished_at=? WHERE run_id=?`, time.Now().UnixMilli()-30000, n1); err != nil {
			return err
		}
		if err := item.RecordConflict(tx, conflict, time.Now().UTC()); err != nil {
			return err
		}
		d := Decision{ItemID: itemID, LaneID: itemID, Attempt: 2, NodeIndex: 1, AnswerRunID: n1,
			RunRequest: &run.Request{ItemID: itemID, LaneID: itemID, RunID: n2}}
		return appendEffect(tx, nodeAdvancedKind, n2, pendingWork{Decision: d, ParentRunID: n1, Ready: true}, time.Now().UTC())
	})

	// n1 settlement captures the statement into the run's durable nodeOutputsDir.
	if err := l.captureDesignStatements(itemID, n1); err != nil {
		t.Fatalf("captureDesignStatements: %v", err)
	}

	// lru-bound GC runs between n1 settlement and n2 dispatch; n1's scratch is protected.
	if _, err := l.collectIdleWorktrees(ctx); err != nil {
		t.Fatalf("collectIdleWorktrees: %v", err)
	}
	if _, err := os.Stat(scN1); err != nil {
		t.Fatalf("n1 scratch collected under lru-bound: %v", err)
	}

	// The scratch copy is gone before n2 stages and lands.
	if err := os.RemoveAll(scN1); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(n1Durable); err != nil {
		t.Fatal(err)
	}

	// n2 staging reads the statement from the durable artifact.
	s := &LaneStager{Root: l.cfg.Root, LaneRoot: l.cfg.LaneRoot}
	inputs, err := s.conflictCheckInputs(ctx, StageSpec{ItemID: itemID, LaneID: itemID, AnswerRunID: n1, BlockConflict: &conflict}, stagedItem{}, nil)
	if err != nil {
		t.Fatalf("conflictCheckInputs: %v", err)
	}
	staged := false
	for _, in := range inputs {
		if in[0] == rewriteSplitFile && in[1] == string(split) {
			staged = true
		}
	}
	if !staged {
		t.Fatalf("n2 staged inputs %v lack the durable split statement", inputs)
	}

	// n2 landing executes the split from the durable artifact and closes the conflict.
	c := conflict
	c.ObjectorHeadSHA = head
	cand := Candidate{ItemID: itemID, LaneID: itemID, RunID: n2, AnswerRunID: n1, BaseSHA: head, HeadSHA: head, BlockConflict: &c, ConflictAnswerOnTrunk: true}
	if err := l.recordBlockAnswer(ctx, cand); err != nil {
		t.Fatalf("recordBlockAnswer: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var splits int
		if err := r.QueryRow(`SELECT COUNT(*) FROM item_splits WHERE parent_id = ?`, itemID).Scan(&splits); err != nil {
			return err
		}
		if splits != 1 {
			t.Fatalf("item_splits count = %d, want 1", splits)
		}
		var children int
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE state = 'in-queue' AND item_id != ?`, itemID).Scan(&children); err != nil {
			return err
		}
		if children != 2 {
			t.Fatalf("child items count = %d, want 2", children)
		}
		return nil
	})
	got, ok := conflictOf(t, f, itemID)
	if !ok || got.Status != "closed" || got.DesignRunID != n1 {
		t.Fatalf("conflict = %+v (ok=%v), want closed by the n1 split", got, ok)
	}
}
