package drain

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/joinmerge"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

const takeInBlock = "# Work\n\n<!-- tillr: item id=\"item-a\" paths=\"candidate.txt\" -->\n\n- **c1:** Work lands.\n\n## Next\n\nKeep this.\n"

// takeInFixture stages item-a on a trunk commit whose docs/work.md is baseDoc (absent when
// empty), commits the worker's change there, and then lands tipDoc on the trunk.
func takeInFixture(t *testing.T, baseDoc, tipDoc string) (refusalLoopFixture, *Loop, Candidate, string) {
	t.Helper()
	f, l := passFixture(t, "item-a")
	doc := filepath.Join(f.root, "docs", "work.md")
	if err := os.MkdirAll(filepath.Dir(doc), 0o755); err != nil {
		t.Fatal(err)
	}
	land := func(text, message string) {
		writeForkFile(t, doc, text)
		runGit(t, f.root, "add", "docs/work.md")
		runGit(t, f.root, "commit", "-qm", message)
	}
	if baseDoc != "" {
		land(baseDoc, "docs: base document")
		runGit(t, l.lanePath("lane-1"), "reset", "-q", "--hard", runGit(t, f.root, "rev-parse", TrunkRef))
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref = 'docs/work.md#item-a' WHERE item_id = 'item-a'`)
		return err
	})
	d := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
	target := l.laneTarget(d.LaneID)
	c := Candidate{
		ItemID: "item-a", RunID: d.RunRequest.RunID, LaneID: d.LaneID, Worktree: target,
		BaseSHA: l.laneBase(d.LaneID), HeadSHA: runGit(t, target, "rev-parse", "HEAD"), Request: d.RunRequest,
	}
	if tipDoc != "" {
		land(tipDoc, "docs: land the item's document")
	}
	return f, l, c, runGit(t, f.root, "rev-parse", TrunkRef)
}

func raisedConflict(t *testing.T, f refusalLoopFixture) (item.Conflict, bool) {
	t.Helper()
	var conflicts map[string]item.Conflict
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		conflicts, err = item.ReadConflicts(r)
		return err
	})
	c, ok := conflicts["item-a"]
	return c, ok
}

func assertTookInAndRetired(t *testing.T, f refusalLoopFixture, l *Loop, before, got Candidate, tip string) {
	t.Helper()
	if c, raised := raisedConflict(t, f); raised {
		t.Fatalf("a stale base raised a design conflict: %+v", c)
	}
	if reason, detail, held := readGuardItemFaultReason(t, f, "item-a"); held {
		t.Fatalf("a stale base held the item: %s: %s", reason, detail)
	}
	merge := got.WorkerHeadSHA
	if parents := runGit(t, got.Worktree, "show", "-s", "--format=%P", merge); parents != before.HeadSHA+" "+tip {
		t.Fatalf("take-in parents = %q, want worker head %s and tip %s", parents, before.HeadSHA, tip)
	}
	if got.BaseSHA != tip || got.RebasedFromHead != before.HeadSHA {
		t.Fatalf("base = %s, rebased from = %s; want %s, %s", got.BaseSHA, got.RebasedFromHead, tip, before.HeadSHA)
	}
	if base := l.laneBase(before.LaneID); base != tip {
		t.Fatalf("lane base file = %s, want %s", base, tip)
	}
	if parent := runGit(t, got.Worktree, "rev-parse", got.HeadSHA+"^"); parent != merge {
		t.Fatalf("retirement parent = %s, want the take-in %s", parent, merge)
	}
	doc := runGit(t, got.Worktree, "show", got.HeadSHA+":docs/work.md")
	if strings.Contains(doc, "tillr: item") || !strings.Contains(doc, "Keep this.") {
		t.Fatalf("retired document: %s", doc)
	}
	args := landArgs(got)
	if i := slices.Index(args, "--message-from"); i < 0 || args[i+1] != before.HeadSHA {
		t.Fatalf("land args %q, want --message-from %s", args, before.HeadSHA)
	}
	if ok, err := joinmerge.RebasePreservesTree(context.Background(), f.root, before.BaseSHA, before.HeadSHA, got.BaseSHA, merge); err != nil || !ok {
		t.Fatalf("saved judgment does not carry across the take-in: %v / %v", ok, err)
	}
}

// A block that landed on the trunk after the candidate's base is not the design seat's
// problem: the trunk is taken in by merge and the block retired there (TILLR-313).
func TestRetirementTakesInTrunkWhenBlockLandedAfterBase(t *testing.T) {
	for name, baseDoc := range map[string]string{
		"document absent at base":                "",
		"document present without block at base": "# Work\n\n## Next\n\nKeep this.\n",
	} {
		t.Run(name, func(t *testing.T) {
			f, l, c, tip := takeInFixture(t, baseDoc, takeInBlock)
			got, err := l.prepareCandidate(context.Background(), c, true)
			if err != nil {
				t.Fatal(err)
			}
			assertTookInAndRetired(t, f, l, c, got, tip)
		})
	}
}

// A worker that deleted its own block did not have a stale base: the hold stands.
func TestRetirementStillHoldsWorkerDeletedBlock(t *testing.T) {
	f, l, c, _ := takeInFixture(t, takeInBlock, takeInBlock+"\nTrunk moved.\n")
	runGit(t, c.Worktree, "rm", "-q", "docs/work.md")
	runGit(t, c.Worktree, "commit", "-qm", "drop the document")
	c.HeadSHA = runGit(t, c.Worktree, "rev-parse", "HEAD")
	if _, err := l.prepareCandidate(context.Background(), c, true); !errors.Is(err, errItemFaultHeld) {
		t.Fatalf("prepareCandidate = %v, want errItemFaultHeld", err)
	}
	if conflict, raised := raisedConflict(t, f); !raised || conflict.WaitingOn != "design" {
		t.Fatalf("conflict = %+v (raised %v), want waiting on design", conflict, raised)
	}
	if reason, _, held := readGuardItemFaultReason(t, f, "item-a"); !held || reason != ReasonSettleFailed {
		t.Fatalf("fault = %q (held %v), want %s", reason, held, ReasonSettleFailed)
	}
	if head := runGit(t, c.Worktree, "rev-parse", "HEAD"); head != c.HeadSHA {
		t.Fatalf("lane moved to %s", head)
	}
}

// A loop that stops around the take-in merge resumes from the recorded intent: before the
// merge it merges again, after it the merge commit is adopted, and any other head is refused.
func TestTakeInRecoversFromRecordedIntent(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		merge bool
	}{{"stopped before the merge", false}, {"stopped after the merge", true}} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, c, tip := takeInFixture(t, "", takeInBlock)
			intent := c
			intent.TakeInHeadSHA, intent.TakeInTipSHA = c.HeadSHA, tip
			if tc.merge {
				runGit(t, c.Worktree, "merge", "-q", "--no-edit", tip)
			}
			resumed, err := l.recoverRetirement(ctx, intent)
			if err != nil {
				t.Fatal(err)
			}
			if tc.merge {
				if resumed.BaseSHA != tip || resumed.RebasedFromHead != c.HeadSHA {
					t.Fatalf("resumed = %+v, want the take-in on %s", resumed, tip)
				}
				if err := l.recordMirrorRebasedCandidate(ctx, resumed); err != nil {
					t.Fatal(err)
				}
			} else if resumed.PendingTakeIn() || resumed.HeadSHA != c.HeadSHA || resumed.BaseSHA != c.BaseSHA {
				t.Fatalf("resumed = %+v, want the untouched worker candidate", resumed)
			}
			got, err := l.prepareCandidate(ctx, resumed, true)
			if err != nil {
				t.Fatal(err)
			}
			assertTookInAndRetired(t, f, l, c, got, tip)
		})
	}
	t.Run("another head is refused", func(t *testing.T) {
		_, l, c, tip := takeInFixture(t, "", takeInBlock)
		c.TakeInHeadSHA, c.TakeInTipSHA = c.HeadSHA, tip
		runGit(t, c.Worktree, "commit", "-q", "--allow-empty", "-m", "stray")
		if _, err := l.recoverRetirement(ctx, c); err == nil {
			t.Fatal("a commit that is not the recorded take-in was accepted")
		}
	})
}

// A take-in that conflicts restores the worker head and is reported for conflict repair,
// never as a design conflict.
func TestConflictedTakeInGoesToRepair(t *testing.T) {
	f, l, c, _ := takeInFixture(t, "", takeInBlock)
	writeForkFile(t, filepath.Join(f.root, "candidate.txt"), "trunk\n")
	runGit(t, f.root, "add", "candidate.txt")
	runGit(t, f.root, "commit", "-qm", "trunk writes the same file")
	got, err := l.prepareCandidate(context.Background(), c, true)
	var conflict *takeInConflict
	if !errors.As(err, &conflict) || !slices.Equal(conflictPaths(conflict.Reports), []string{"candidate.txt"}) {
		t.Fatalf("prepareCandidate = %v, want a take-in conflict in candidate.txt", err)
	}
	if head := runGit(t, c.Worktree, "rev-parse", "HEAD"); head != c.HeadSHA || got.HeadSHA != c.HeadSHA || got.TakeInHeadSHA != "" {
		t.Fatalf("lane head %s, candidate %+v; want the worker head %s", head, got, c.HeadSHA)
	}
	if raised, ok := raisedConflict(t, f); ok {
		t.Fatalf("design conflict raised: %+v", raised)
	}
}

// Rebasing a taken-in candidate rewrites the worker's commits, so the landed message must
// come from the new head and not from the take-in's worker head.
func TestRebaseDropsTakeIn(t *testing.T) {
	f, l, c, _ := takeInFixture(t, "", takeInBlock)
	ctx := context.Background()
	got, err := l.prepareCandidate(ctx, c, true)
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "commit", "-q", "--allow-empty", "-m", "trunk moves")
	rebased, err := l.rebaseCandidateOntoTip(ctx, got, runGit(t, f.root, "rev-parse", TrunkRef))
	if err != nil {
		t.Fatal(err)
	}
	if args := landArgs(rebased); slices.Contains(args, "--message-from") {
		t.Fatalf("land args after rebase = %q", args)
	}
	if subject := runGit(t, c.Worktree, "log", "--format=%s", rebased.BaseSHA+"..HEAD"); subject != "candidate item-a" {
		t.Fatalf("rebased commits = %q, want only the worker's", subject)
	}
}

// landingSteps records the candidate the loop hands to the lander.
type landingSteps struct {
	recordingSteps
	landed []Candidate
}

func (s *landingSteps) Land(_ context.Context, c Candidate) (LandOutcome, error) {
	s.landed = append(s.landed, c)
	return LandOutcome{Result: LandLanded}, nil
}

// The whole verify step reaches the lander with the block retired, whether the candidate is
// fresh or the loop stopped between the take-in merge and its record.
func TestVerifyLandsTakenInCandidate(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		t.Run(map[bool]string{false: "fresh", true: "interrupted after the merge"}[interrupted], func(t *testing.T) {
			f, l, c, tip := takeInFixture(t, "", takeInBlock)
			steps := &landingSteps{}
			l.cfg.Steps = steps
			work := c
			if interrupted {
				work.TakeInHeadSHA, work.TakeInTipSHA = c.HeadSHA, tip
				runGit(t, c.Worktree, "merge", "-q", "--no-edit", tip)
			}
			if _, _, err := l.verify(context.Background(), &work, &LoopResult{}, nil); err != nil && len(steps.landed) == 0 {
				t.Fatal(err)
			}
			if len(steps.landed) != 1 {
				t.Fatalf("landed %d candidates, want 1", len(steps.landed))
			}
			assertTookInAndRetired(t, f, l, c, steps.landed[0], tip)
		})
	}
}
