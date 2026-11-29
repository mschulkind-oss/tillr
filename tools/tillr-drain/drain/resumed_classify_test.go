package drain

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A worker resumed after a gate refusal in a graph that gained its classify node after the
// returned attempt ran must not be followed by classify: staging a first node resets the
// lane to the base and drops the commit the resumed worker made.
//
// Recorded 2026-11-29: two resumed workers' corrected commits were reset away this way, and
// the next examination refused the attempt as a no-op.
func TestResumedWorkerAfterGateRefusalIsNotFollowedByClassify(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l, _ := newWorktreeCollectTestLoop(t, f)
	const itemID, attempt = "item-resumed-classify", 2
	w := &Workflow{Name: "single-worker", Version: 1,
		Stages: []WorkflowStage{
			{ID: "classify", Kind: "agent", Seat: "classify", Access: "read_only"},
			{ID: "work", Kind: "agent", Seat: "build", Access: "write"},
		},
		Edges: []WorkflowEdge{{From: "classify", To: "work"}},
	}
	workRun := "run-" + itemID + "-a2-n2"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		// Attempt 1 ran the work node alone: its graph had no classify node.
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,1,'work',?,'passed')`, itemID, "run-"+itemID+"-a1"); err != nil {
			return err
		}
		d := Decision{
			ItemID: itemID, Attempt: attempt, NodeIndex: 1, Workflow: w,
			RunRequest:          &run.Request{RunID: workRun, SessionTurn: true},
			WorkerSessionReason: "resumed-worker",
			Returned: &ReturnedEnding{Cause: RefusalGate, WorkerSession: &WorkerSession{
				RunID: "run-" + itemID + "-a1", NodeIndex: 0, Attempt: 1, Workflow: w,
			}},
		}
		if err := carryReturnedNodeInputs(tx, d); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,?,'work',?,'passed')`, itemID, attempt, workRun)
		return err
	})
	next, err := l.nextWorkflowNode(ctx, Decision{ItemID: itemID, Attempt: attempt, Workflow: w, NodeIndex: 1})
	if err != nil {
		t.Fatal(err)
	}
	if next >= 0 {
		t.Fatalf("a node was dispatched after the resumed worker: %s", w.Stages[next].ID)
	}
}

// A lane tip that no recorded candidate contains is kept under refs/tillr/preserved before
// staging clears it.
func TestClearingUnrecordedLaneTipPreservesIt(t *testing.T) {
	ctx := context.Background()
	f, _ := passFixture(t, "item-a")
	runGit(t, f.root, "checkout", "-qb", "lane-work")
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "worker fix")
	sha := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "checkout", "-q", TrunkRef)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, nodeAdvancedKind, "run-item-a-a1-n2", pendingWork{
			Decision:    Decision{ItemID: "item-a", LaneID: "lane-1", NodeBaseSHA: sha, RunRequest: &run.Request{RunID: "run-item-a-a1-n2", ItemID: "item-a", LaneID: "lane-1"}},
			ParentRunID: "run-item-a-a1-n2", Done: true,
		}, time.Now().UTC())
	})
	stager := &LaneStager{Root: f.root, Store: f.storePath}
	if _, err := stager.clearableLaneCopy(ctx, "lane-1", "item-a", sha, ""); err != nil {
		t.Fatal(err)
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", preservedPrefix+"lane-tip-"+sha+"^{commit}"); got != sha {
		t.Fatalf("preserved %s, want %s", got, sha)
	}
}

// Staging that clears a lane tip no recorded candidate contains keeps it under
// refs/tillr/preserved and names that ref in the lane-copy record.
func TestStagingClearingUnrecordedTipNamesItsPreservedRef(t *testing.T) {
	ctx := context.Background()
	f, _ := passFixture(t, "item-a")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "checkout", "-qb", "lane-copy")
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "resumed worker fix")
	sha := runGit(t, f.root, "rev-parse", "HEAD")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, nodeAdvancedKind, "run-item-a-a1-n2", pendingWork{
			Decision:    Decision{ItemID: "item-a", LaneID: "lane-1", NodeBaseSHA: sha, RunRequest: &run.Request{RunID: "run-item-a-a1-n2", ItemID: "item-a", LaneID: "lane-1"}},
			ParentRunID: "run-item-a-a1-n2", Done: true,
		}, time.Now().UTC())
	})
	stager := &LaneStager{Root: f.root, Store: f.storePath}
	if err := stager.refuseUnlandedCommit(ctx, StageSpec{LaneID: "lane-1", ItemID: "item-a", BaseSHA: base}, f.root); err != nil {
		t.Fatal(err)
	}
	ref := preservedPrefix + "lane-tip-" + sha
	if got := runGit(t, f.root, "rev-parse", "--verify", ref+"^{commit}"); got != sha {
		t.Fatalf("preserved %s, want %s", got, sha)
	}
	got := laneCopyEvents(t, f)
	if len(got) != 1 || !strings.Contains(got[0], `"preserved_ref":"`+ref+`"`) {
		t.Fatalf("the reset does not name the preserved ref: %v", got)
	}
}
