package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestStageFailedUnlaunchedClaimDoesNotStarveQueuedWork reproduces a stage-failed fault that
// keeps the lane worktree while its unlaunched claim is still leased (a claim recorded before
// the hold retracted it). The ordinary pool has one slot. The planner must not count the
// faulted claim against that slot, so queued work for another item dispatches rather than
// holding with agent-limit.
func TestStageFailedUnlaunchedClaimDoesNotStarveQueuedWork(t *testing.T) {
	const faulted = "item-comments-example-1"
	const queued = "item-b"
	const lane = "desk-example"
	const runID = "run-item-comments-kept"
	f := newRefusalLoopFixtureWithLanes(t, 1, faulted, queued)
	l := f.loop(t, &recordingSteps{}, stubStager{})
	l.cfg.Report = &strings.Builder{}
	l.cfg.Lanes = []string{"lane-1"}
	ensureLaneDir(t, f, lane)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := run.LeaseLane(tx, lane, runID, nil, time.Now().UTC())
		return err
	})
	d := Decision{ItemID: faulted, LaneID: lane, Action: ActionDispatch, Attempt: 1,
		DeskDocument: "docs/design/example.md", DesignerSessionID: "c7fc65d5-0ebc-4a35-8581-641cf9747625", DesignerReason: "resumed-compacted",
		RunRequest: &run.Request{ItemID: faulted, LaneID: lane, RunID: runID, Backend: "fixture", WorkingDir: WorktreeDir}}
	if err := appendJudgment(context.Background(), f.storePath, dispatchStartedKind, "run", runID, pendingWork{Decision: d}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	// The fault is recorded without retracting the claim (a claim staged before the fix).
	if err := l.holdItemFault(context.Background(), Candidate{ItemID: faulted, RunID: runID, LaneID: lane}, ReasonStageFailed, "compaction fault"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs/design/queued.md"), "# Queued\n")
	if err := os.MkdirAll(filepath.Join(f.root, "config/tillr/workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/single-worker@v1.json"), `{"name":"single-worker","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write"}],"edges":[]}`+"\n")
	// The queued item is not a comment-design item: only the faulted claim is in the way.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET design_doc='docs/design/queued.md' WHERE item_id=?`, queued)
		return err
	})
	var dispatched bool
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID != queued {
			continue
		}
		if p.decision.Reason == "agent-limit" {
			t.Fatalf("queued %s held with agent-limit behind a stage-failed claim", queued)
		}
		dispatched = p.decision.Action == ActionDispatch
	}
	if !dispatched {
		t.Fatalf("queued %s did not dispatch behind a stage-failed claim", queued)
	}
}
