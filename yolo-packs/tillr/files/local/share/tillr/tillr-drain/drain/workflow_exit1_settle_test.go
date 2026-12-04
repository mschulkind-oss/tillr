package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A workflow stage that exits 1 at startup with no report (for instance a resume target the
// harness cannot find) is restarted once. When the restart ends the same way the item is held,
// and the node must settle to a terminal outcome: a node left 'running' on a held item is read
// back as a blocked-with-running-attempt.
func TestStartupFailureExitOneSettlesNodeRunsTerminally(t *testing.T) {
	f, l, _ := workflowLoopFixture(t, "")
	ctx := context.Background()
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	p := mustPlan(t, l)[0]
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	d := p.decision
	runGit(t, l.laneTarget(d.LaneID), "reset", "--hard", base)
	const words = `{"errors":["No conversation found with session ID: x"],"startup_failure_reason":"resume_target_not_found"}`
	exited := func(id string) run.Record {
		rec := run.Record{RunID: id, ItemID: d.ItemID, LaneID: d.LaneID, Backend: "fixture", State: run.StateExited, EndCause: run.EndNormalExit, ExitCode: code(1),
			StartedAt: "2026-12-04T08:22:00Z", FinishedAt: "2026-12-04T08:22:05Z"}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		return rec
	}
	nodeOutcome := func() string {
		var outcome string
		fixtureRead(t, f, func(r *store.Reader) error {
			return r.QueryRow(`SELECT outcome FROM node_runs WHERE item_id=? AND attempt=?`, d.ItemID, d.Attempt).Scan(&outcome)
		})
		return outcome
	}
	first := exited(d.RunRequest.RunID)
	if handled, err := l.settleNode(ctx, d, first, words, base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("first settle = (%v, %v)", handled, err)
	}
	restarted := pendingForTest(t, f, d.ItemID).Decision
	if !restarted.WorkflowRestart {
		t.Fatalf("first exit 1 was not restarted: %+v", restarted)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return startNode(tx, restarted) })
	second := exited(restarted.RunRequest.RunID)
	if handled, err := l.settleNode(ctx, restarted, second, words, base, &LoopResult{}, false); err != nil || !handled {
		t.Fatalf("second settle = (%v, %v)", handled, err)
	}
	if got := nodeOutcome(); got == "running" || got == "" {
		t.Fatalf("node_runs outcome = %q after a repeated exit-1 startup failure, want a terminal outcome", got)
	}
}
