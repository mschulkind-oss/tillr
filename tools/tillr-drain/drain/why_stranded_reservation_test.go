package drain

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestWhyDoesNotCountZeroLeaseReservationWithoutWorktree pins the stranded-reservation
// case: a kept item whose lane has no live lease and whose worktree is gone must not
// occupy dispatch capacity, while the same reservation with its worktree on disk must.
func TestWhyDoesNotCountZeroLeaseReservationWithoutWorktree(t *testing.T) {
	f, l := passFixture(t, "stranded")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		d := Decision{ItemID: "stranded", LaneID: "stranded", Action: ActionDispatch, Reason: ReasonReady, Attempt: 1, From: "queued", To: "running", RunRequest: &run.Request{}}
		d.RunRequest.ItemID, d.RunRequest.RunID, d.RunRequest.LaneID = "stranded", "stranded-run", "stranded"
		identifyDecision(&d)
		raw, err := json.Marshal(pendingWork{Decision: d})
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES (0,?,'run','stranded-run',?)`, dispatchStartedKind, string(raw))
		return err
	})
	s := openFixture(t, f.storePath)
	defer s.Close()
	busyWith := func(onDisk bool) int {
		t.Helper()
		snap := &worktreebudget.Snapshot{Items: map[string]worktreebudget.ItemUsage{}}
		if onDisk {
			snap.Items["stranded"] = worktreebudget.ItemUsage{LaneID: "stranded", HasWorktree: true}
		}
		var busy int
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			answer, err := Why(r, Pass{ItemWorktrees: true, WorktreeSnapshot: snap}, l.cfg.Policy, nil)
			if err != nil {
				return err
			}
			busy = answer.Summary.LanesBusy
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return busy
	}
	if got := busyWith(false); got != 0 {
		t.Fatalf("LanesBusy without worktree on disk = %d, want 0", got)
	}
	if got := busyWith(true); got != 1 {
		t.Fatalf("LanesBusy with worktree on disk = %d, want 1", got)
	}
}
