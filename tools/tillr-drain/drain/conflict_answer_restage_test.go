package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A conflict-answer run whose candidate failed its pre-gate rebase is returned to its
// worker on the latest trunk. The lane must actually be moved onto the current trunk
// tip before the next attempt is dispatched; left on the stale base, every attempt
// repeats the same rebase conflict.
func TestConflictAnswerReturnedAfterRebaseConflictRestagesLaneOnTrunkTip(t *testing.T) {
	ctx := context.Background()
	f, l, _, c, oldBase, report := ordinaryCandidateFixture(t)

	writeForkFile(t, filepath.Join(f.root, "later.txt"), "trunk moved\n")
	runGit(t, f.root, "add", "later.txt")
	runGit(t, f.root, "commit", "-qm", "docs: trunk moves past the conflict base")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	if tip == oldBase {
		t.Fatal("trunk did not move")
	}
	if got := runGit(t, c.Worktree, "rev-parse", "HEAD"); got != c.HeadSHA {
		t.Fatalf("lane starts at %s, want candidate %s", got, c.HeadSHA)
	}

	wf := &Workflow{
		Name: "conflict-answer", Version: 1,
		Stages: []WorkflowStage{
			{ID: "answer", Kind: "agent", Seat: "design", Access: "write"},
			{ID: "check", Kind: "agent", Seat: "review", Access: "read_only"},
		},
	}
	d := Decision{
		Action:        ActionDispatch,
		ItemID:        c.ItemID,
		LaneID:        c.LaneID,
		Workflow:      wf,
		NodeIndex:     0,
		Attempt:       2,
		Reason:        ReasonConflictAnswered,
		ConflictID:    "conflict-1",
		BlockConflict: &item.Conflict{ItemID: c.ItemID, ConflictID: "conflict-1", Status: "raised", WaitingOn: "design"},
		Returned:      &ReturnedEnding{RunID: c.RunID, Cause: RefusalConflict, Detail: "docs/design/plan.md"},
		RunRequest: &run.Request{
			RunID: "run-" + c.ItemID + "-a2-n1", ItemID: c.ItemID, LaneID: c.LaneID,
			Backend: "fixture", WorkingDir: WorktreeDir, Command: []string{"true"},
		},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, pendingWork{Decision: d, BaseSHA: tip}, l.cfg.Now())
	})
	staged, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{})
	if err != nil {
		t.Fatalf("stageDispatches: %v\n%s", err, report.String())
	}
	if len(staged) != 1 {
		t.Fatalf("staged %d decisions, want 1\n%s", len(staged), report.String())
	}
	if got := runGit(t, c.Worktree, "rev-parse", "HEAD"); got != tip {
		t.Fatalf("lane HEAD = %s after staging the returned conflict-answer run, want trunk tip %s (stale base %s)\n%s", got, tip, oldBase, report.String())
	}
	if _, err := os.Stat(filepath.Join(c.Worktree, "later.txt")); err != nil {
		t.Fatalf("lane lacks the trunk's file: %v", err)
	}
}
