package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

// Idle-worktree collection can remove a lane's checkout while its item waits on a
// conflict answer. Restaging on the landed answer must still replay the retained build
// commits, exactly as it does when the checkout survived.
func TestAnsweredConflictRestageKeepsBuildWork(t *testing.T) {
	for _, tc := range []struct {
		name    string
		missing bool
	}{
		{"worktree present", false},
		{"worktree missing", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f, l, _, c, itemBase, report := ordinaryCandidateFixture(t)
			writeForkFile(t, filepath.Join(f.root, "answer.txt"), "landed answer\n")
			runGit(t, f.root, "add", "answer.txt")
			runGit(t, f.root, "commit", "-qm", "docs: land the conflict answer")
			answer := runGit(t, f.root, "rev-parse", TrunkRef)
			runGit(t, f.root, "update-ref", itemPinRef(c.ItemID), c.HeadSHA)
			if tc.missing {
				if err := os.RemoveAll(c.Worktree); err != nil {
					t.Fatal(err)
				}
			}
			d := Decision{
				Action: ActionDispatch, ItemID: c.ItemID, LaneID: c.LaneID, Reason: ReasonConflictAnswered,
				NodeBaseSHA: c.HeadSHA, NodeStartRunID: c.RunID,
				BlockConflict: &item.Conflict{
					ConflictID: "conflict-1", ItemID: c.ItemID, RunID: c.RunID, Status: "answered", WaitingOn: "build",
					ObjectorHeadSHA: c.HeadSHA, LastTakeInSHA: itemBase, AnswerHead: answer,
				},
			}
			spec := StageSpec{
				ItemID: c.ItemID, LaneID: c.LaneID,
				BaseSHA: c.HeadSHA, ItemBaseSHA: itemBase, KeptHeadSHA: c.HeadSHA, KeptItemBaseSHA: itemBase,
			}
			handled, err := l.restageAnsweredConflict(ctx, &d, &spec, answer, &LoopResult{})
			if err != nil || handled {
				t.Fatalf("restageAnsweredConflict = (%v, %v), want (false, nil)\n%s", handled, err, report.String())
			}
			if spec.KeptHeadSHA == "" || spec.KeptHeadSHA == answer {
				t.Fatalf("kept head = %q, want the build replayed onto answer %s\n%s", spec.KeptHeadSHA, answer, report.String())
			}
			if spec.BaseSHA != spec.KeptHeadSHA || d.NodeBaseSHA != spec.KeptHeadSHA {
				t.Fatalf("stage base %s and node base %s, want replayed head %s", spec.BaseSHA, d.NodeBaseSHA, spec.KeptHeadSHA)
			}
			if spec.ItemBaseSHA != answer || spec.KeptItemBaseSHA != answer || spec.Continue {
				t.Fatalf("spec = %+v, want item base %s staged afresh", spec, answer)
			}
			if got := runGit(t, f.root, "rev-parse", spec.KeptHeadSHA+"^"); got != answer {
				t.Fatalf("replayed head's parent = %s, want answer %s", got, answer)
			}
			if got := runGit(t, f.root, "show", spec.KeptHeadSHA+":feature.txt"); got == "" {
				t.Fatal("replayed head lost the build's feature.txt")
			}
		})
	}
}
