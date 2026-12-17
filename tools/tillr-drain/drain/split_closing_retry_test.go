package drain

import (
	"context"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/splitclosing"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestAuthorizeRetryOfHeldSplitClosingCheckKeepsSplitWait drives AuthorizeRetry on a split
// parent held on its closing check: the retry supersedes the held run, the hold releases,
// and the parent stays blocked on waiting_on.source="split" rather than returning to the queue.
func TestAuthorizeRetryOfHeldSplitClosingCheckKeepsSplitWait(t *testing.T) {
	f, l, _, parent, _ := splitClosingFixture(t)
	ctx := context.Background()
	stmtHash := splitClosingStmtHash(t, ctx, l, parent)
	runID := "closing-" + parent + "-1"
	at := l.cfg.Now()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		stamp := at.Add(-time.Hour).Format(time.RFC3339)
		if err := applyTerminal(tx, run.Record{RunID: runID, ItemID: parent, LaneID: "lane_" + runID, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: stamp, FinishedAt: stamp, ArtifactRefs: []run.ArtifactRef{}, EndCause: run.EndNormalExit}); err != nil {
			return err
		}
		if err := appendEffectOn(tx, splitClosingStartedKind, "item", parent, splitclosing.StartedPayload{
			ItemID: parent, RunID: runID, Kind: splitclosing.RunKindCheck, StatementHash: stmtHash, Seat: "review",
			Workflow: item.SplitClosingWorkflow, NodeID: item.SplitClosingNode,
		}, at.Add(-time.Hour)); err != nil {
			return err
		}
		return appendEffectOn(tx, splitClosingHeldKind, "item", parent, splitclosing.HeldPayload{
			ItemID: parent, RunID: runID, StatementHash: stmtHash, Reason: "closing check blocked: c1: waiting", Mover: "operator",
		}, at.Add(-30*time.Minute))
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(ctx, tx, RetryRequest{ItemID: parent, RunID: runID, By: "operator", Why: "retry closing check", At: at.Add(time.Second)})
		return err
	})
	s := openFixture(t, f.storePath)
	defer s.Close()
	var state, source string
	var held *splitclosing.HeldPayload
	var retries int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT state, json_extract(waiting_on, '$.source') FROM items WHERE item_id=?`, parent).Scan(&state, &source); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM retries WHERE item_id=? AND supersedes_run_id=?`, parent, runID).Scan(&retries); err != nil {
			return err
		}
		st, err := splitclosing.ReadState(r, parent)
		held = st.Held
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if retries != 1 {
		t.Fatalf("retries superseding %s = %d, want 1", runID, retries)
	}
	if held != nil {
		t.Fatalf("hold %+v still active after the retry superseded its run", held)
	}
	if state != StateBlocked || source != item.SplitWaitSource {
		t.Fatalf("parent = %s waiting on %q, want blocked on split", state, source)
	}
}
