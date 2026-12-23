package drain

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/judgesettle"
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
	l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: e2eTemplate(t), Now: l.cfg.Now}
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
	wt := l.laneTarget("lane-1")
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
	wt := l.laneTarget("lane-1")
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
	d.DesignContinuationFrom = "run-design"
	pin := e2eBlobPin(t, f)
	coldLane(t, f, l)
	tip := landTrunkAdvance(t, f)

	if _, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{}); err != nil {
		t.Fatalf("design continuation with a blob pin returned an error: %v", err)
	}
	if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")); got != pin {
		t.Fatalf("exempt staging moved the blob pin to %s, want %s", got, pin)
	}
	if got := headOf(t, l.lanePath("lane-1")); got != tip {
		t.Fatalf("exempt cold staging HEAD = %s, want trunk B %s", got, tip)
	}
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

// e2ePlanRef is the companion plan that declares item-a as a body source on trunk.
const e2ePlanRef = "docs/design/item-a-plan.md"

// commitTrunkFile commits content at rel on trunk and returns the new tip.
func commitTrunkFile(t *testing.T, f refusalLoopFixture, rel, content, msg string) string {
	t.Helper()
	full := filepath.Join(f.root, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, full, content)
	runGit(t, f.root, "add", rel)
	runGit(t, f.root, "commit", "-qm", msg)
	return strings.TrimSpace(runGit(t, f.root, "rev-parse", TrunkRef))
}

// e2ePlan declares item-a in its own indented bullet, and a sibling item-b in another bullet
// with body itemBBody. An empty itemBBody retires the sibling bullet.
func e2ePlan(itemBBody string) string {
	plan := "# Plan\n\n- **Title of item-a**\n  <!-- tillr: item id=\"item-a\" paths=\"tools/\" -->\n  item a body\n"
	if itemBBody != "" {
		plan += "\n- **Title of item-b**\n  <!-- tillr: item id=\"item-b\" paths=\"tools/\" -->\n  " + itemBBody + "\n"
	}
	return plan
}

// landBodySource lands item-a's body source on trunk as a file new on trunk and points
// item-a's body_ref at it, the definition update the retry must not survive.
func landBodySource(t *testing.T, f refusalLoopFixture) string {
	t.Helper()
	tip := commitTrunkFile(t, f, e2ePlanRef, e2ePlan("item b body"), "docs: item-a body source lands on trunk")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref = ? WHERE item_id = 'item-a'`, e2ePlanRef)
		return err
	})
	return tip
}

// landDesignDocUpdate lands item-a's design document on trunk and points item-a's design_doc at it.
func landDesignDocUpdate(t *testing.T, f refusalLoopFixture) string {
	t.Helper()
	tip := commitTrunkFile(t, f, "docs/design/item-a.md", "# item-a design\n", "docs: item-a design lands on trunk")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET design_doc = 'docs/design/item-a.md' WHERE item_id = 'item-a'`)
		return err
	})
	return tip
}

// stageRetryOnItemA stages one decision through Loop.stageDispatches at trunk tip and fails on error.
func stageRetryOnItemA(t *testing.T, l *Loop, d Decision, tip string) {
	t.Helper()
	if _, err := l.stageDispatches(context.Background(), []Decision{d}, tip, &LoopResult{}); err != nil {
		t.Fatalf("stageDispatches: %v", err)
	}
}

// headOf returns the HEAD of the worktree at dir.
func headOf(t *testing.T, dir string) string {
	t.Helper()
	return strings.TrimSpace(runGit(t, dir, "rev-parse", "HEAD"))
}

// D-ISD4 test group 10-staging: after a body_ref source lands on trunk B, an automatic retry
// candidate on A is dropped (HEAD == B, its files absent), while an operator retry (D-JL38) on
// the same stale head restores the kept work and leaves the item pin and the run pin alone.
func TestStageDispatchesRetryOriginAfterBodySourceLands(t *testing.T) {
	for _, origin := range []string{"automatic", "operator"} {
		t.Run(origin, func(t *testing.T) {
			f, l, d, base := staleDonorFixture(t)
			head := offTrunkCommit(t, f.root, base, "stale-retry.txt", "stale retry\n")
			pin := offTrunkCommit(t, f.root, base, "item-pin.txt", "pin\n")
			runGit(t, f.root, "update-ref", itemPinRef("item-a"), pin)
			runGit(t, f.root, "update-ref", "refs/tillr/runs/run-x", head)
			d.RetryCandidate = &RetryCandidate{RunID: "run-x", BaseSHA: base, HeadSHA: head, Available: true, Origin: origin, WorkerSession: retrySession(d, base, head)}
			if origin == "operator" {
				d.Action, d.Reason = ActionRetry, ReasonRetry
			}
			tip := landBodySource(t, f)

			stageRetryOnItemA(t, l, d, tip)
			wt := l.laneTarget("lane-1")
			if origin == "automatic" {
				if got := headOf(t, wt); got != tip {
					t.Fatalf("automatic staged HEAD = %s, want trunk B %s", got, tip)
				}
				if _, err := os.Stat(filepath.Join(wt, "stale-retry.txt")); !os.IsNotExist(err) {
					t.Fatalf("automatic retry kept the stale file (stat err %v)", err)
				}
			} else {
				if got := headOf(t, wt); got == tip {
					t.Fatalf("operator retry was invalidated to trunk B %s", tip)
				}
				if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")); got != pin {
					t.Fatalf("operator retry moved the item pin to %s, want %s", got, pin)
				}
			}
			if !runRefExists(t, f, "run-x") {
				t.Fatal("run pin refs/tillr/runs/run-x was deleted")
			}
		})
	}
}

// retrySession is the worker session an available retry candidate names for the planned item.
func retrySession(d Decision, base, head string) *WorkerSession {
	return &WorkerSession{RunID: "run-x", LaneID: d.LaneID, BaseSHA: base, HeadSHA: head, NodeBaseSHA: head}
}

// D-ISD4 test group 11, objector-head branch: a raised conflict whose objector head is stale and
// whose item pin is a blob stages without a staleness error, leaves the lane unreset, and keeps the pin.
func TestStageDispatchesBlockConflictObjectorHeadExemptWithBlobPin(t *testing.T) {
	f, l, d, base := staleDonorFixture(t)
	head := offTrunkCommit(t, f.root, base, "objector.txt", "objector\n")
	d.BlockConflict = &item.Conflict{ConflictID: "conflict-item-a", ItemID: "item-a", RunID: "run-x", Status: "open", ObjectorHeadSHA: head, LastTakeInSHA: base}
	pin := e2eBlobPin(t, f)
	coldLane(t, f, l)
	tip := landBodySource(t, f)

	stageRetryOnItemA(t, l, d, tip)
	if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")); got != pin {
		t.Fatalf("exempt staging moved the blob pin to %s, want %s", got, pin)
	}
	if got := headOf(t, l.lanePath("lane-1")); got != tip {
		t.Fatalf("exempt objector-head cold staging HEAD = %s, want trunk B %s", got, tip)
	}
}

// D-ISD4 test group 11, conflict-answer workflow branch: a conflict-answer node whose node base is
// its stale objector head stages without a staleness error and keeps the blob pin.
func TestStageDispatchesConflictAnswerWorkflowExemptWithBlobPin(t *testing.T) {
	f, l, d, base := staleDonorFixture(t)
	head := offTrunkCommit(t, f.root, base, "answer-objector.txt", "objector\n")
	d.Workflow = &Workflow{Name: "conflict-answer", Version: 1, Stages: []WorkflowStage{
		{ID: "answer", Kind: "agent", Seat: "design", Access: "write"},
		{ID: "check", Kind: "agent", Seat: "review", Access: "read_only"},
	}}
	d.NodeBaseSHA = head
	d.BlockConflict = &item.Conflict{ConflictID: "conflict-item-a", ItemID: "item-a", RunID: "run-x", Status: "open", TriageVersion: "v1", ObjectorHeadSHA: head, LastTakeInSHA: base}
	pin := e2eBlobPin(t, f)
	coldLane(t, f, l)
	tip := landBodySource(t, f)

	stageRetryOnItemA(t, l, d, tip)
	if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")); got != pin {
		t.Fatalf("conflict-answer staging moved the blob pin to %s, want %s", got, pin)
	}
}

// D-ISD4 test group 11, left_undone: a left_undone dispatch and its candidate stage without a
// staleness error on a stale lane with a blob pin. The pin is kept, and the lane is not reset to B.
func TestStageDispatchesLeftUndoneExemptWithBlobPin(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []string{"entries", "candidate"} {
		t.Run(tc, func(t *testing.T) {
			f, l, d, base := staleDonorFixture(t)
			head := offTrunkCommit(t, f.root, base, "undone.txt", "undone\n")
			d.LeftUndone = []item.LeftUndoneEntry{{EntryID: "lu-1", ItemID: "item-a", RunID: "run-x", HeadSHA: head, Reason: "left"}}
			if tc == "candidate" {
				d.LeftUndoneCandidate = &judgesettle.Candidate{BaseSHA: base, HeadSHA: head}
			}
			pin := e2eBlobPin(t, f)
			coldLane(t, f, l)
			tip := landBodySource(t, f)

			if _, err := l.stageDispatches(ctx, []Decision{d}, tip, &LoopResult{}); err != nil {
				t.Fatalf("left_undone %s staging: %v", tc, err)
			}
			if got := runGit(t, f.root, "rev-parse", "--verify", itemPinRef("item-a")); got != pin {
				t.Fatalf("left_undone %s moved the blob pin to %s, want %s", tc, got, pin)
			}
			want := tip
			if tc == "candidate" {
				want = head
			}
			if got := headOf(t, l.lanePath("lane-1")); got != want {
				t.Fatalf("left_undone %s cold staging HEAD = %s, want %s", tc, got, want)
			}
		})
	}
}

// proofOf runs the stale-donor proof for d against tip and fails on a lookup error.
func proofOf(t *testing.T, l *Loop, d Decision, tip string) carriedProof {
	t.Helper()
	p, err := l.proveCarriedHeads(context.Background(), d, tip)
	if err != nil {
		t.Fatalf("proveCarriedHeads: %v", err)
	}
	return p
}

// D-ISD4 test group 12(a): an unrelated trunk commit does not mark an automatic retry candidate
// stale, so the carried head survives the proof and stays on the decision.
func TestStageDispatchesUnrelatedTrunkCommitKeepsRetry(t *testing.T) {
	f, l, d, base := staleDonorFixture(t)
	head := offTrunkCommit(t, f.root, base, "kept-unrelated.txt", "kept\n")
	d.RetryCandidate = &RetryCandidate{RunID: "run-x", BaseSHA: base, HeadSHA: head, Available: true, Origin: "automatic", WorkerSession: retrySession(d, base, head)}
	tip := landTrunkAdvance(t, f)

	if p := proofOf(t, l, d, tip); p.isStale(head) {
		t.Fatalf("unrelated trunk commit marked retry head %s stale", head)
	}
}

// D-ISD4 test group 12(b): a sibling item's block edit or retirement in the same *-plan.md file
// does not mark an automatic retry candidate for item-a stale, since its block is isolated.
func TestStageDispatchesSiblingPlanBlockChangeKeepsRetry(t *testing.T) {
	for _, tc := range []struct{ name, sibling string }{{"edit", "item b body edited"}, {"retire", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, d, base := staleDonorFixture(t)
			base = commitTrunkFile(t, f, e2ePlanRef, e2ePlan("item b body"), "docs: plan with item-a and sibling item-b")
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET body_ref = ? WHERE item_id = 'item-a'`, e2ePlanRef)
				return err
			})
			head := offTrunkCommit(t, f.root, base, "kept-sibling.txt", "kept\n")
			d.RetryCandidate = &RetryCandidate{RunID: "run-x", BaseSHA: base, HeadSHA: head, Available: true, Origin: "automatic", WorkerSession: retrySession(d, base, head)}
			tip := commitTrunkFile(t, f, e2ePlanRef, e2ePlan(tc.sibling), "docs: sibling item-b block "+tc.name)

			if p := proofOf(t, l, d, tip); p.isStale(head) {
				t.Fatalf("sibling block %s marked retry head %s stale", tc.name, head)
			}
		})
	}
}

// D-ISD4 test group 12(c) and D-JL38: an operator retry after a landed design-doc update is
// exempt from the proof, so its candidate head is never marked stale and the run pin stays.
func TestStageDispatchesOperatorRetryAfterDesignDocLandsRestoresKeptWork(t *testing.T) {
	f, l, d, base := staleDonorFixture(t)
	head := offTrunkCommit(t, f.root, base, "operator-kept.txt", "kept\n")
	d.RetryCandidate = &RetryCandidate{RunID: "run-x", BaseSHA: base, HeadSHA: head, Available: true, Origin: "operator", WorkerSession: retrySession(d, base, head)}
	d.Action, d.Reason = ActionRetry, ReasonRetry
	runGit(t, f.root, "update-ref", "refs/tillr/runs/run-x", head)
	tip := landDesignDocUpdate(t, f)

	if p := proofOf(t, l, d, tip); p.isStale(head) {
		t.Fatalf("operator retry head %s was marked stale after a design-doc landing", head)
	}
	if !runRefExists(t, f, "run-x") {
		t.Fatal("run pin refs/tillr/runs/run-x was deleted")
	}
}
