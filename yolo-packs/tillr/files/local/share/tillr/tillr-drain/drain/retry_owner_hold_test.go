package drain

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// A run held on obstacle-owner leaves its item blocked on the owner. When a verify-triage
// fault also names that run, tillr-drain retry must supersede the run and return the item
// to in-queue, so the loop dispatches it without a separate tillr-item state call.
func TestRetryClearsObstacleOwnerHoldAndReturnsItemToQueue(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	d := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
	base := l.laneBase(d.LaneID)
	if err := os.MkdirAll(RunDir(f.root, d.RunRequest.RunID), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(RunDir(f.root, d.RunRequest.RunID), ItemBaseSHAFile), base+"\n")
	obs := parseObstacle("RESULT: blocked\nOBSTACLE: owner\nQUESTION: Which regression evidence should I provide?\n")
	if err := l.recordObstacleHold(ctx, d, obs); err != nil {
		t.Fatal(err)
	}
	c := Candidate{ItemID: d.ItemID, RunID: d.RunRequest.RunID, LaneID: d.LaneID}
	if err := l.holdItemFault(ctx, c, reasonVerifyTriage, "repeated verifier finding"); err != nil {
		t.Fatal(err)
	}
	if err := l.markExamined(ctx, d); err != nil {
		t.Fatal(err)
	}
	// The owner hold is in place before the retry: state=blocked, waiting on the owner.
	fixtureRead(t, f, func(r *store.Reader) error {
		var state, waiter, reason sql.NullString
		if err := r.QueryRow(`SELECT state, json_extract(waiting_on,'$.waiter'), json_extract(waiting_on,'$.reason') FROM items WHERE item_id=?`, d.ItemID).Scan(&state, &waiter, &reason); err != nil {
			return err
		}
		if state.String != "blocked" || waiter.String != "owner" || reason.String == "" {
			t.Fatalf("before retry: state=%q waiter=%q reason=%q, want blocked on owner with a question", state.String, waiter.String, reason.String)
		}
		return nil
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(ctx, tx, RetryRequest{ItemID: d.ItemID, RunID: d.RunRequest.RunID, By: "owner", Why: "Use the targeted test evidence", At: l.cfg.Now()})
		return err
	})
	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		var waiting sql.NullString
		if err := r.QueryRow(`SELECT state, waiting_on FROM items WHERE item_id=?`, d.ItemID).Scan(&state, &waiting); err != nil {
			return err
		}
		if state != "in-queue" {
			t.Fatalf("after retry: state=%q waiting_on=%q, want in-queue", state, waiting.String)
		}
		return nil
	})
	// The item is dispatchable: the planner now chooses a retry for it.
	if got := planFor(t, l, d.ItemID).Action; got != ActionRetry {
		t.Fatalf("after retry: planner action=%v, want ActionRetry", got)
	}
}
