package drain

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestWhyNamesItemsHoldingReservedCapacity pins the operator view: when a lane is
// reserved by unfinished work with no lease, why names that item in the summary and
// in the human summary line, so the reservation is traceable without why --json.
func TestWhyNamesItemsHoldingReservedCapacity(t *testing.T) {
	f, l := passFixture(t, "holder")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		d := Decision{ItemID: "holder", LaneID: "holder", Action: ActionDispatch, Reason: ReasonReady, Attempt: 1, From: "queued", To: "running", RunRequest: &run.Request{}}
		d.RunRequest.ItemID, d.RunRequest.RunID, d.RunRequest.LaneID = "holder", "holder-run", "holder"
		identifyDecision(&d)
		raw, err := json.Marshal(pendingWork{Decision: d})
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES (0,?,'run','holder-run',?)`, dispatchStartedKind, string(raw))
		return err
	})
	s := openFixture(t, f.storePath)
	defer s.Close()
	snap := &worktreebudget.Snapshot{Items: map[string]worktreebudget.ItemUsage{"holder": {LaneID: "holder", HasWorktree: true}}}
	var summary WhySummary
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		answer, err := Why(r, Pass{ItemWorktrees: true, WorktreeSnapshot: snap}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		summary = answer.Summary
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if summary.LanesReserved != 1 {
		t.Fatalf("LanesReserved = %d, want 1", summary.LanesReserved)
	}
	if got := strings.Join(summary.ReservedHolders, ","); got != "holder" {
		t.Fatalf("ReservedHolders = %q, want holder", got)
	}
	if line := summary.String(); !strings.Contains(line, "reserved 1 (held by holder)") {
		t.Fatalf("summary line %q does not name the reservation holder", line)
	}
}
