package drain

import (
	"context"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// A builder run's pin stays at the commit from before the loop rebased the candidate, while
// the candidate event names the rebased commit. Staging the next run over that lane copy must
// not fail on the existing pin, must keep the earlier commit reachable, and must retain the
// rebased commit.
func TestClearableLaneCopyKeepsRebasedCandidateWhenRunPinExistsAtEarlierCommit(t *testing.T) {
	ctx := context.Background()
	f, _ := passFixture(t, "item-a")
	runGit(t, f.root, "checkout", "-qb", "lane-work")
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "pre-rebase candidate")
	preRebase := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "checkout", "-q", TrunkRef)
	runGit(t, f.root, "checkout", "-qb", "lane-rebased")
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "rebased candidate")
	rebased := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "checkout", "-q", TrunkRef)
	runGit(t, f.root, "update-ref", "refs/tillr/runs/run-item-a-3", preRebase)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, candidateReadyKind, "run-item-a-3", Candidate{
			ItemID: "item-a", LaneID: "lane-1", RunID: "run-item-a-3", HeadSHA: rebased,
		}, time.Now().UTC())
	})

	stager := &LaneStager{Root: f.root, Store: f.storePath}
	clearable, err := stager.clearableLaneCopy(ctx, "lane-1", "item-a", rebased, "")
	if err != nil {
		t.Fatalf("clearableLaneCopy: %v", err)
	}
	if !clearable {
		t.Fatal("rebased candidate was not cleared")
	}
	if got := runGit(t, f.root, "rev-parse", "refs/tillr/runs/run-item-a-3"); got != preRebase {
		t.Fatalf("existing pin moved to %s, want %s", got, preRebase)
	}
	for _, sha := range []string{preRebase, rebased} {
		if refs := runGit(t, f.root, "for-each-ref", "--contains", sha, "--format=%(refname)", "refs/tillr/runs/", "refs/tillr/runs-long/"); refs == "" {
			t.Fatalf("%s is not reachable from a run pin", sha)
		}
	}
}
