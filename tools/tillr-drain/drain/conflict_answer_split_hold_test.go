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

// A conflict-answer design run can split a filed request without a doc commit: split
// statements own the request shape and need no plan commit to become valid.
func TestConflictAnswerNoCommitAmendmentWithNextActorIsPreserved(t *testing.T) {
	ctx := context.Background()
	f, l, _ := workflowLoopFixture(t, "")
	l.cfg.Policy.Seats["design"] = "fixture"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed'`)
		return err
	})
	id := fileFixtureRequestWith(t, f, "Implement the filed request.\n", "build", item.SingleWorkerWorkflow, requestFence, false)
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	workerReq := run.Request{ItemID: id, RunID: "run-" + id + "-a1", LaneID: "lane-1", Backend: "fixture"}
	workerDec := Decision{ItemID: id, LaneID: "lane-1", Seat: "build", RunRequest: &workerReq, NodeBaseSHA: base}
	if err := l.reportedBlock(ctx, workerDec, "OBSTACLE: definition\nCRITERIA: c5\nEVIDENCE: request wording is contradictory\nRESULT: blocked\n"); err != nil {
		t.Fatalf("reportedBlock: %v", err)
	}

	conflict, ok := conflictOf(t, f, id)
	if !ok {
		t.Fatal("missing conflict")
	}
	conflict.TriageVersion = ""
	conflict.BodyRef = ""
	designRunID := "run-" + id + "-a2"
	designReq := run.Request{ItemID: id, RunID: designRunID, LaneID: "lane-1", Backend: "designer"}
	d := Decision{
		ItemID: id, LaneID: "lane-1", Seat: "design", BlockConflict: &conflict, RunRequest: &designReq, NodeBaseSHA: base,
		Workflow: &Workflow{Name: "conflict-answer", Version: 1, Stages: []WorkflowStage{{ID: "answer", Kind: "agent", Seat: "design", Access: "write"}}},
	}
	if !settlesFiledRequestConflictNoCommit(d) {
		t.Fatal("NEXT-ACTOR must not prevent no-commit statement settlement")
	}
	durableDir := run.DurableDir(l.laneDirPath(d.LaneID), designRunID)
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	statement := []byte(`{"reasons":[{"flaw":"F2","evidence":"request wording is contradictory"}],"scope":["Implement the consistent filed request."]}`)
	if err := os.WriteFile(filepath.Join(durableDir, amendmentStatementFile), statement, 0o644); err != nil {
		t.Fatal(err)
	}
	out, handled := l.settleFiledRequestConflictNoCommit(ctx, d, designReq, "lane-1", base, base, "NEXT-ACTOR: build\nRESULT: done\n", l.cfg.Now().UTC())
	if !handled || out.err != nil {
		t.Fatalf("settleFiledRequestConflictNoCommit = (%+v, handled=%v), want handled", out, handled)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		amendments, err := item.Amendments(r, id)
		if err != nil || len(amendments) != 1 || amendments[0].DesignRunID != d.RunRequest.RunID {
			conflicts, _ := item.ReadConflicts(r)
			t.Fatalf("amendments = %+v err=%v conflict=%+v", amendments, err, conflicts[id])
		}
		conflict, ok := conflictOf(t, f, id)
		if !ok || conflict.Status != "answered" || conflict.WaitingOn != "build" {
			t.Fatalf("conflict = %+v ok=%v, want answered/build", conflict, ok)
		}
		return nil
	})
}

func TestConflictAnswerNoCommitSplitIsPreserved(t *testing.T) {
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
	out, handled := l.settleFiledRequestConflictNoCommit(ctx, designDec, designReq, "lane-1", base, base, "NEXT-ACTOR: build\nRESULT: done\n", l.cfg.Now().UTC())
	if !handled || out.err != nil {
		t.Fatalf("settleFiledRequestConflictNoCommit = (%+v, handled=%v), want handled and no err", out, handled)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		var splits int
		if err := r.QueryRow(`SELECT COUNT(*) FROM item_splits WHERE parent_id = ?`, id).Scan(&splits); err != nil {
			return err
		}
		if splits != 1 {
			t.Fatalf("item_splits count = %d, want 1", splits)
		}
		var children int
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE state = 'in-queue' AND item_id != ?`, id).Scan(&children); err != nil {
			return err
		}
		if children != 2 {
			t.Fatalf("child items count = %d, want 2", children)
		}
		got, ok := conflictOf(t, f, id)
		if !ok || got.Status != "closed" {
			t.Fatalf("conflict = %+v (ok=%v), want closed by valid split", got, ok)
		}
		return nil
	})
}
