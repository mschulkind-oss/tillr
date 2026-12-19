package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// TestLatestPreservedDonorForRetrySelectsNewestEligible checks D-ORPD1: the newest
// eligible donor for the item wins, and a read-only run never donates.
func TestLatestPreservedDonorForRetrySelectsNewestEligible(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixtureWithLanes(t, 2, "item-a")
	l := f.loop(t, &recordingSteps{}, &LaneStager{
		Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
	})
	if err := l.stageLanes(ctx); err != nil {
		t.Fatal(err)
	}
	lane1 := l.laneTarget("lane-1")
	path := "tools/item-a/donor.txt"
	if err := os.MkdirAll(filepath.Join(f.root, "tools", "item-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, path), "base\n")
	runGit(t, f.root, "add", path)
	runGit(t, f.root, "commit", "-qm", "base")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, lane1, "reset", "--hard", base)

	for attempt, run := range []string{"run-old", "run-new"} {
		writeForkFile(t, filepath.Join(lane1, path), run+" content\n")
		if err := os.MkdirAll(RunDir(f.root, run), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(RunDir(f.root, run), ItemBaseSHAFile), base+"\n")
		writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), FenceFile), "")
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO dispatches(decision_id, item_id, lane_id, run_id, action, reason, dispatched_at) VALUES(?, 'item-a', 'lane-1', ?, 'dispatch', 'ready', 1)`, "dec-"+run, run); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome) VALUES('item-a', ?, 'build', ?, 'completed')`, attempt+1, run)
			return err
		})
		if err := l.preserveWork(ctx, "lane-1", run, "session ended for looping"); err != nil {
			t.Fatal(err)
		}
		runGit(t, lane1, "checkout", "--", path)
	}

	d := Decision{ItemID: "item-a", LaneID: "lane-1", Action: ActionRetry, Reason: ReasonRetry}
	got, err := l.latestPreservedDonorForRetry(ctx, d, l.lanePinRepository("lane-1"))
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.RunID != "run-new" {
		t.Fatalf("donor = %+v, want run-new", got)
	}
}
