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

// Without a parked call, a footer session still resets cleanly onto the trunk tip
// while continuing its warm session with conflict evidence.
func TestConflictWithoutAParkedCallStillRestagesOnTheTrunk(t *testing.T) {
	l, c, _, stager := conflictBaseFixture(t, true)
	tip := runGit(t, l.cfg.Root, "rev-parse", TrunkRef)
	session, err := ReadSessionID(l.laneDirPath(c.LaneID))
	if err != nil {
		t.Fatal(err)
	}
	spec := conflictFixStaged(t, l, c, stager)
	if !spec.Continue || spec.SessionID != session || spec.BaseSHA != tip || runGit(t, c.Worktree, "rev-parse", "HEAD") != tip {
		t.Fatalf("continue=%v session=%q base=%s head=%s: want warm session continued on trunk tip %s",
			spec.Continue, spec.SessionID, spec.BaseSHA, runGit(t, c.Worktree, "rev-parse", "HEAD"), tip)
	}
	if got, err := ReadSessionID(l.laneDirPath(c.LaneID)); err != nil || got != session {
		t.Fatalf("lane session = %q (%v), want preserved %q", got, err, session)
	}
	if spec.Conflict == nil || !spec.Conflict.ResetToTrunk || strings.TrimSpace(spec.Conflict.CandidateDiff) == "" || strings.TrimSpace(spec.Conflict.Markers) == "" {
		t.Fatalf("expected conflict evidence with ResetToTrunk, CandidateDiff, and Markers, got %+v", spec.Conflict)
	}
	// Verify staging writes candidate.diff and conflict-markers.txt while keeping SessionIDFile.
	realStager := &LaneStager{Root: l.cfg.Root, LaneRoot: l.cfg.LaneRoot, Store: l.cfg.Store, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: l.cfg.Now}
	if err := realStager.Stage(t.Context(), spec); err != nil {
		t.Fatalf("Stage: %v", err)
	}
	durableDir := run.DurableDir(l.laneDirPath(c.LaneID), spec.RunID)
	for _, name := range []string{"candidate.diff", "conflict-markers.txt"} {
		raw, err := os.ReadFile(filepath.Join(durableDir, name))
		if err != nil || strings.TrimSpace(string(raw)) == "" {
			t.Fatalf("durable %s missing or empty (%v): %q", name, err, raw)
		}
	}
}

func TestWarmFooterConflictFixFallsBackToFreshSession(t *testing.T) {
	t.Run("no-worker-session", func(t *testing.T) {
		l, c, _, stager := conflictBaseFixture(t, true)
		c.WorkerSession.SessionID = ""
		tip := runGit(t, l.cfg.Root, "rev-parse", TrunkRef)
		spec := conflictFixStaged(t, l, c, stager)
		if spec.Continue || spec.BaseSHA != tip || runGit(t, c.Worktree, "rev-parse", "HEAD") != tip {
			t.Fatalf("expected fresh session on %s, got continue=%v base=%s", tip, spec.Continue, spec.BaseSHA)
		}
		if spec.Conflict == nil || strings.TrimSpace(spec.Conflict.CandidateDiff) == "" || strings.TrimSpace(spec.Conflict.Markers) == "" {
			t.Fatalf("expected candidate.diff and markers on fresh fallback, got %+v", spec.Conflict)
		}
	})

	t.Run("lane-unavailable", func(t *testing.T) {
		l, c, _, stager := conflictBaseFixture(t, true)
		c.WorkerSession.LaneID = "other-lane"
		tip := runGit(t, l.cfg.Root, "rev-parse", TrunkRef)
		spec := conflictFixStaged(t, l, c, stager)
		if spec.Continue || spec.BaseSHA != tip {
			t.Fatalf("expected fresh session on %s for wrong lane, got continue=%v base=%s", tip, spec.Continue, spec.BaseSHA)
		}
	})

	t.Run("cannot-resume", func(t *testing.T) {
		l, c, _, stager := conflictBaseFixture(t, true)
		if err := os.Remove(filepath.Join(filepath.Dir(c.Request.Command[0]), "pause-kind")); err != nil {
			t.Fatal(err)
		}
		tip := runGit(t, l.cfg.Root, "rev-parse", TrunkRef)
		spec := conflictFixStaged(t, l, c, stager)
		if spec.Continue || spec.BaseSHA != tip {
			t.Fatalf("expected fresh session on %s for cannot-resume, got continue=%v base=%s", tip, spec.Continue, spec.BaseSHA)
		}
	})

	t.Run("warm-cfix-failed-to-resolve", func(t *testing.T) {
		l, c, _, stager := conflictBaseFixture(t, true)
		c.RunID = c.RunID + ConflictFixSuffix
		c.Request.RunID = c.RunID
		c.Request.SessionTurn = true
		fixtureWrite(t, refusalLoopFixture{storePath: l.cfg.Store}, func(tx *store.Tx) error {
			return appendEffect(tx, dispatchStartedKind, c.RunID, pendingWork{
				Decision: Decision{
					ItemID:              c.ItemID,
					LaneID:              c.LaneID,
					Reason:              ReasonConflictFix,
					WorkerSessionReason: "resumed-worker",
					RunRequest:          c.Request,
				},
			}, l.cfg.Now())
		})
		tip := runGit(t, l.cfg.Root, "rev-parse", TrunkRef)
		spec := conflictFixStaged(t, l, c, stager)
		if spec.Continue || spec.BaseSHA != tip {
			t.Fatalf("expected fresh session fallback after warm -cfix failed, got continue=%v base=%s", spec.Continue, spec.BaseSHA)
		}
	})
}
