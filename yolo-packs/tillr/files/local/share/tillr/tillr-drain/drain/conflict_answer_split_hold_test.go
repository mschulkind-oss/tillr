package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A conflict-answer design run that ends without a commit and files a split statement
// must not file split children into the store: the plan commit has not landed on trunk.
func TestConflictAnswerNoCommitSplitFilesNoChildren(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	l.cfg.Policy.Seats["design"] = "fixture"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	id := fileFixtureRequestWith(t, f, "Implement feature X and feature Y.\n", "build", item.SingleWorkerWorkflow, requestFence, false)
	base := runGit(t, f.root, "rev-parse", TrunkRef)

	workerReq := run.Request{ItemID: id, RunID: "run-" + id + "-a1", LaneID: "lane-1", Backend: "fixture"}
	workerDec := Decision{ItemID: id, LaneID: "lane-1", Seat: "build", RunRequest: &workerReq, NodeBaseSHA: base}
	if err := l.reportedBlock(ctx, workerDec, "OBSTACLE: seat\nTRIED: combined build\nMISSING: independent verification for X and Y\nRESULT: blocked\n"); err != nil {
		t.Fatalf("reportedBlock: %v", err)
	}
	c, ok := conflictOf(t, f, id)
	if !ok {
		t.Fatal("missing conflict")
	}

	designRunID := "run-" + id + "-a2"
	designReq := run.Request{ItemID: id, RunID: designRunID, LaneID: "lane-1", Backend: "designer"}
	designDec := Decision{
		ItemID: id, LaneID: "lane-1", Seat: "design", BlockConflict: &c, RunRequest: &designReq, NodeBaseSHA: base,
		Workflow: &Workflow{Name: "conflict-answer", Version: 1, Stages: []WorkflowStage{{ID: "answer", Kind: "agent", Seat: "design", Access: "write"}}},
	}
	durableDir := run.DurableDir(l.laneDirPath("lane-1"), designRunID)
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	reqTrue := true
	splitStmt := item.SplitStatement{
		Parts: []item.SplitPart{
			{Label: "a", Title: "Implement feature X", Share: "Implement feature X.", Required: &reqTrue, Criteria: []string{"Feature X works"}},
			{Label: "b", Title: "Implement feature Y", Share: "Implement feature Y.", Required: &reqTrue, Criteria: []string{"Feature Y works"}},
		},
		Coverage: map[string][]item.SplitCoverage{},
	}
	raw, _ := json.Marshal(splitStmt)
	if err := os.WriteFile(filepath.Join(durableDir, rewriteSplitFile), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	out, handled := l.settleFiledRequestConflictNoCommit(ctx, designDec, designReq, "lane-1", base, base, "RESULT: done\n", l.cfg.Now().UTC())
	if handled || out.err != nil {
		t.Fatalf("settleFiledRequestConflictNoCommit = (%+v, handled=%v), want not handled and no err", out, handled)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		var splits int
		if err := r.QueryRow(`SELECT COUNT(*) FROM item_splits WHERE parent_id = ?`, id).Scan(&splits); err != nil {
			return err
		}
		if splits != 0 {
			t.Fatalf("item_splits count = %d, want 0 before the plan commit lands", splits)
		}
		var children int
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE state = 'in-queue' AND item_id != ?`, id).Scan(&children); err != nil {
			return err
		}
		if children != 0 {
			t.Fatalf("child items count = %d, want 0", children)
		}
		got, ok := conflictOf(t, f, id)
		if !ok || got.Status == "closed" {
			t.Fatalf("conflict = %+v (ok=%v), want not closed by an unlanded split", got, ok)
		}
		return nil
	})
}
