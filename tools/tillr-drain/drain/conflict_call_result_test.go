package drain

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A squash conflict on a candidate that parked its session on a landing call is the call's
// result: the worker keeps its own branch at the candidate commit, the conflict is recorded
// as the call's answer, and the run's base advances to the trunk the conflict was read on.
func TestConflictAnswersTheParkedCallOnTheWorkersBranch(t *testing.T) {
	l, c, _, stager := conflictBaseFixture(t, true)
	tip := runGit(t, l.cfg.Root, "rev-parse", TrunkRef)
	session, err := ReadSessionID(l.laneDirPath(c.LaneID))
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, refusalLoopFixture{storePath: l.cfg.Store}, func(tx *store.Tx) error {
		return appendLandingCallEvent(tx, callOffered, "call-1", landingCall{
			landingOffer: landingOffer{CallID: "call-1", Commit: c.HeadSHA, Base: c.BaseSHA},
			ItemID:       c.ItemID, RunID: c.RunID, SessionID: session, Worktree: c.Worktree,
			Capability: run.EndingCallSuspends, Tool: "land",
		}, l.cfg.Now())
	})
	spec := conflictFixStaged(t, l, c, stager)
	if spec.BaseSHA != tip || !spec.Continue || spec.SessionID != session {
		t.Fatalf("staged base=%s continue=%v session=%q, want the session continued with base %s", spec.BaseSHA, spec.Continue, spec.SessionID, tip)
	}
	if head := runGit(t, c.Worktree, "rev-parse", "HEAD"); head != c.HeadSHA {
		t.Fatalf("worktree is at %s, want the worker's candidate %s", head, c.HeadSHA)
	}
	dir := run.DurableDir(l.laneDirPath(c.LaneID), spec.RunID)
	raw, err := os.ReadFile(filepath.Join(dir, landingAnswerFile))
	if err != nil {
		t.Fatalf("no staged landing answer: %v", err)
	}
	var answer landingAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Kind != "conflict" || answer.CallID != "call-1" || answer.TrunkBefore != tip || len(answer.ConflictPaths) != 1 ||
		!strings.HasPrefix(answer.Text, "ANSWER: conflict\n") || !strings.Contains(answer.Text, tip) {
		t.Fatalf("answer: %+v", answer)
	}
}

// Without a parked call there is no result to carry the conflict, so the lane is restaged
// on the trunk with the conflict brief, as before.
func TestConflictWithoutAParkedCallStillRestagesOnTheTrunk(t *testing.T) {
	l, c, _, stager := conflictBaseFixture(t, true)
	tip := runGit(t, l.cfg.Root, "rev-parse", TrunkRef)
	spec := conflictFixStaged(t, l, c, stager)
	if spec.Continue || runGit(t, c.Worktree, "rev-parse", "HEAD") != tip {
		t.Fatalf("continue=%v: the lane should be on the trunk tip", spec.Continue)
	}
}
