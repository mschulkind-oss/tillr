package drain

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// staleDonorFixture stages lane-1 for item-a at trunk A and returns the fixture, the loop, the
// planned decision and A. The trunk has not moved yet, so a donor taken now is built on A.
func staleDonorFixture(t *testing.T) (refusalLoopFixture, *Loop, Decision, string) {
	t.Helper()
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	if err := l.stageLanes(ctx); err != nil {
		t.Fatal(err)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	p := mustPlan(t, l)[0]
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: %v/%v", ok, err)
	}
	return f, l, pendingForTest(t, f, "item-a").Decision, base
}

// landTrunkAdvance commits an unrelated trunk advance and returns the new tip B.
func landTrunkAdvance(t *testing.T, f refusalLoopFixture) string {
	t.Helper()
	writeForkFile(t, filepath.Join(f.root, "trunk-b.txt"), "trunk B\n")
	runGit(t, f.root, "add", "trunk-b.txt")
	runGit(t, f.root, "commit", "-qm", "trunk advances to B")
	return strings.TrimSpace(runGit(t, f.root, "rev-parse", TrunkRef))
}

// e2eBlobPin points refs/tillr/items/item-a at a blob, which names no commit.
func e2eBlobPin(t *testing.T, f refusalLoopFixture) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "blob.txt")
	if err := os.WriteFile(file, []byte("not a commit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	blob := strings.TrimSpace(runGit(t, f.root, "hash-object", "-w", file))
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), blob)
	return blob
}

// D-ISD4 test group 4: a donor whose base does not resolve is a lookup error. stageDispatches
// returns it before any change, so the item pin still names its commit and the lane keeps its HEAD.
func TestStageDispatchesLookupErrorPreservesPinAndLane(t *testing.T) {
	ctx := context.Background()
	f, l, d, base := staleDonorFixture(t)
	pin := offTrunkCommit(t, f.root, base, "lookup-pin.txt", "lookup pin\n")
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), pin)
	wt := l.lanePath("lane-1")
	headBefore := runGit(t, wt, "rev-parse", "HEAD")
	bogus := "0123456789012345678901234567890123456789"
	d.RetryCandidate = &RetryCandidate{RunID: "run-x", BaseSHA: bogus, HeadSHA: bogus, Available: true, Origin: "automatic"}
	tip := landTrunkAdvance(t, f)

	if _, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{}); err == nil {
		t.Fatal("stageDispatches with an unresolvable donor base returned no error")
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")); got != pin {
		t.Fatalf("item pin moved to %s, want %s", got, pin)
	}
	if got := runGit(t, wt, "rev-parse", "HEAD"); got != headBefore {
		t.Fatalf("lane HEAD moved to %s, want %s", got, headBefore)
	}
}

// D-ISD4 test group 10-staging: an empty Origin on an available retry candidate is an error
// before any change, so the pin and the lane are untouched.
func TestStageDispatchesEmptyOriginRetryErrorsBeforeChange(t *testing.T) {
	ctx := context.Background()
	f, l, d, base := staleDonorFixture(t)
	pin := offTrunkCommit(t, f.root, base, "empty-origin-pin.txt", "pin\n")
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), pin)
	wt := l.lanePath("lane-1")
	headBefore := runGit(t, wt, "rev-parse", "HEAD")
	d.RetryCandidate = &RetryCandidate{RunID: "run-x", BaseSHA: base, HeadSHA: base, Available: true}
	tip := landTrunkAdvance(t, f)

	if _, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{}); err == nil {
		t.Fatal("empty-origin retry staged without error")
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")); got != pin {
		t.Fatalf("item pin moved to %s, want %s", got, pin)
	}
	if got := runGit(t, wt, "rev-parse", "HEAD"); got != headBefore {
		t.Fatalf("lane HEAD moved to %s, want %s", got, headBefore)
	}
}

// D-ISD4 test group 10-staging and D-JL38: an operator retry is outside the proof, so a blob
// pin it would otherwise probe is left in place and staging succeeds.
func TestStageDispatchesOperatorRetrySkipsProofAndPin(t *testing.T) {
	ctx := context.Background()
	f, l, d, base := staleDonorFixture(t)
	head := offTrunkCommit(t, f.root, base, "operator-kept.txt", "kept\n")
	d.RetryCandidate = &RetryCandidate{RunID: "run-x", BaseSHA: base, HeadSHA: head, Available: true, Origin: "operator"}
	pin := e2eBlobPin(t, f)
	landTrunkAdvance(t, f)
	tip := strings.TrimSpace(runGit(t, f.root, "rev-parse", TrunkRef))

	if _, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{}); err != nil {
		t.Fatalf("operator retry with a blob pin returned an error: %v", err)
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")); got != pin {
		t.Fatalf("operator retry moved the item pin to %s, want %s", got, pin)
	}
}

// D-ISD4 test group 11: a raised conflict's design continuation is outside the scope gate. With a
// blob pin and a stale lane, stageDispatches stages it without a staleness error or a lane reset.
func TestStageDispatchesDesignContinuationExemptWithBlobPin(t *testing.T) {
	ctx := context.Background()
	f, l, d, _ := staleDonorFixture(t)
	wt := l.lanePath("lane-1")
	headBefore := runGit(t, wt, "rev-parse", "HEAD")
	d.DesignContinuationFrom = "run-design"
	pin := e2eBlobPin(t, f)
	tip := landTrunkAdvance(t, f)

	if _, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{}); err != nil {
		t.Fatalf("design continuation with a blob pin returned an error: %v", err)
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")); got != pin {
		t.Fatalf("exempt staging moved the blob pin to %s, want %s", got, pin)
	}
	if got := runGit(t, wt, "rev-parse", "HEAD"); got != headBefore {
		t.Fatalf("exempt staging reset the lane to %s, want untouched %s", got, headBefore)
	}
}

// replanAt plans item-a again at trunk tip, the way the next pass does after a landed update,
// and returns the fresh pending decision.
func replanAt(t *testing.T, l *Loop, f refusalLoopFixture, tip string) Decision {
	t.Helper()
	p := mustPlan(t, l)[0]
	if ok, _, err := l.applyPlan(context.Background(), p, tip, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("replan applyPlan: %v/%v", ok, err)
	}
	return pendingForTest(t, f, "item-a").Decision
}

// coldLane removes lane-1's worktree directory and prunes its registration, so the lane is an
// absent non-pool lane that staging must restore from the pin or base.
func coldLane(t *testing.T, f refusalLoopFixture, l *Loop) {
	t.Helper()
	if err := os.RemoveAll(l.lanePath("lane-1")); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "worktree", "prune")
}

// mkDesignDir creates the trunk's docs/design directory for a design document commit.
func mkDesignDir(t *testing.T, f refusalLoopFixture) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(f.root, "docs", "design"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// runRefExists reports whether a run pin still resolves to a commit.
func runRefExists(t *testing.T, f refusalLoopFixture, runID string) bool {
	t.Helper()
	cmd := runGitOK(f.root, "rev-parse", "--verify", "--quiet", "refs/tillr/runs/"+runID+"^{commit}")
	return cmd
}

// runGitOK runs git and reports success, for probes whose failure is an answer.
func runGitOK(dir string, args ...string) bool {
	c := exec.Command("git", append([]string{"-C", dir}, args...)...)
	return c.Run() == nil
}

// e2eTemplate writes a minimal brief template for direct LaneStager.Stage calls.
func e2eTemplate(t *testing.T) string {
	t.Helper()
	tmpl := filepath.Join(t.TempDir(), "brief-template.md")
	writeForkFile(t, tmpl, "# {{ITEM_ID}} {{TITLE}}\n## Task\n{{TASK}}\n## Criteria\n{{CRITERION_1}}\n## Facts\n{{FACTS}}\n## Settled\n{{SETTLED}}\n")
	return tmpl
}

// landConflictAnswer records an answered trunk-mode conflict whose answer landed at trunk
// tip B, so DesignAnswerLanded proves the answer on B and the donor base A does not contain it.
func landConflictAnswer(t *testing.T, f refusalLoopFixture, l *Loop, objector, tip string) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, kind, base_sha, head_sha, trunk_before, trunk_after, event_seq) VALUES('land-ans-1', 'item-a', 'run-design', 'v1', 'landed', 'final', ?, ?, ?, ?, 1)`, tip, tip, tip, tip); err != nil {
			return err
		}
		return item.RecordConflict(tx, item.Conflict{
			ConflictID:        "conflict-item-a",
			ItemID:            "item-a",
			RunID:             "run-item-a-a1",
			Text:              "answered",
			Status:            "answered",
			WaitingOn:         "design",
			DesignRunID:       "run-design",
			AnswerHead:        tip,
			ObjectorHeadSHA:   objector,
			LastTakeInSHA:     "",
			ObjectorSessionID: "sess-objector",
		}, l.cfg.Now().UTC())
	})
}

// D-ISD4 test group 1: a trunk-mode conflict-answer landed on B invalidates the stale failed
// build donor A..H. The staged worktree is B, the item pin is dropped, and the run pin survives.
func TestStageDispatchesConflictAnswerInvalidatesStaleDonor(t *testing.T) {
	ctx := context.Background()
	f, l, d, base := staleDonorFixture(t)
	donor := offTrunkCommit(t, f.root, base, "stale-donor.txt", "stale donor\n")
	runGit(t, f.root, "update-ref", "refs/tillr/runs/run-x", donor)
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), donor)
	d.ConflictID = "conflict-item-a"
	d.RetryCandidate = &RetryCandidate{RunID: "run-x", BaseSHA: base, HeadSHA: donor, Available: true, Origin: "automatic"}
	tip := landTrunkAdvance(t, f)
	landConflictAnswer(t, f, l, donor, tip)

	if _, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{}); err != nil {
		t.Fatalf("stageDispatches after conflict-answer landed: %v", err)
	}
	if got := strings.TrimSpace(runGit(t, l.lanePath("lane-1"), "rev-parse", "HEAD")); got != tip {
		t.Fatalf("staged HEAD = %s, want trunk B %s", got, tip)
	}
	if runGitOK(f.root, "rev-parse", "--verify", "--quiet", itemPinRef("item-a")) {
		t.Fatal("stale item pin survived the conflict-answer landing")
	}
	if !runRefExists(t, f, "run-x") {
		t.Fatal("run pin refs/tillr/runs/run-x was deleted")
	}
}

// D-ISD4 test group 2: a direct trunk design_doc update onto B invalidates the stale automatic
// retry candidate and the returned worker session, so the attempt starts clean at HEAD == B.
func TestStageDispatchesTrunkDefinitionUpdateInvalidatesStaleRetry(t *testing.T) {
	ctx := context.Background()
	f, l, d, base := staleDonorFixture(t)
	head := offTrunkCommit(t, f.root, base, "stale-retry.txt", "stale retry\n")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET design_doc = 'docs/design/item-a.md' WHERE item_id = 'item-a'`)
		return err
	})
	d.RetryCandidate = &RetryCandidate{RunID: "run-x", BaseSHA: base, HeadSHA: head, Available: true, Origin: "automatic"}
	d.Returned = &ReturnedEnding{RunID: "run-x", WorkerSession: &flowgraph.WorkerSession{RunID: "run-x", BaseSHA: base, HeadSHA: head}}
	mkDesignDir(t, f)
	writeForkFile(t, filepath.Join(f.root, "docs", "design", "item-a.md"), "# item-a design\n")
	runGit(t, f.root, "add", "docs/design/item-a.md")
	runGit(t, f.root, "commit", "-qm", "docs: item-a design lands on trunk")
	tip := strings.TrimSpace(runGit(t, f.root, "rev-parse", TrunkRef))

	if _, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{}); err != nil {
		t.Fatalf("stageDispatches after trunk definition update: %v", err)
	}
	if got := strings.TrimSpace(runGit(t, l.lanePath("lane-1"), "rev-parse", "HEAD")); got != tip {
		t.Fatalf("staged HEAD = %s, want trunk B %s", got, tip)
	}
}

// D-ISD4 test group 5: a stale pin alone is dropped on a cold lane. With no carried head, the
// dropped verdict stages the lane at B and the run pin survives. The item pin is not deleted here
// because the pin ref is only probed by the proof path.
func TestLaneStagerStageDroppedPinColdLaneStagesAtTrunk(t *testing.T) {
	f, l, _, base := staleDonorFixture(t)
	pin := offTrunkCommit(t, f.root, base, "stale-pin-only.txt", "stale pin\n")
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), pin)
	runGit(t, f.root, "update-ref", "refs/tillr/runs/run-x", pin)
	coldLane(t, f, l)
	tip := landTrunkAdvance(t, f)
	s := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: e2eTemplate(t)}
	spec := StageSpec{ItemID: "item-a", LaneID: "lane-1", RunID: "run-s", Backend: "fixture", BaseSHA: tip, WorkingDir: WorktreeDir, PinVerdict: PinVerdict{Kind: PinVerdictDropped}}
	if err := s.Stage(context.Background(), spec); err != nil {
		t.Fatalf("Stage with dropped pin: %v", err)
	}
	if got := strings.TrimSpace(runGit(t, l.lanePath("lane-1"), "rev-parse", "HEAD")); got != tip {
		t.Fatalf("cold lane HEAD = %s, want trunk B %s", got, tip)
	}
	if !runRefExists(t, f, "run-x") {
		t.Fatal("run pin was deleted by a dropped item pin")
	}
}
