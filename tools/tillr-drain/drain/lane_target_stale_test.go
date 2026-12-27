package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A lane is reused across items, and a fork-series item leaves `target` and `patch_ref`
// in the lane directory. Recorded 2026-11-17: lane-9 ran a pi fork item, was restaged
// for item-ig-view-nodes (fence tools/tillr-view/, docs/ ...), and kept the fork's
// target. The node write-scope check then diffed the trunk range 0d9eb9ce..caf4f9c3
// inside .forks/lanes/lane-9/pi, git refused the range, and the loop exited on every
// restart. Staging an ordinary item must clear what the fork item left behind.
func TestStagingAnOrdinaryItemClearsAForkTargetLeftInTheLane(t *testing.T) {
	t.Parallel()
	f := newStagingFixture(t, "candidate.txt")
	laneDir := filepath.Join(f.laneRoot, "lane-1")
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fork := filepath.Join(f.root, ".forks", "lanes", "lane-1", "pi")
	writeForkFile(t, filepath.Join(laneDir, TargetFile), fork+"\n")
	writeForkFile(t, filepath.Join(laneDir, PatchRefFile), "refs/heads/patch/pi\n")

	if err := f.stager().Stage(context.Background(), f.spec("run-item_041-1")); err != nil {
		t.Fatalf("staging the ordinary item failed: %v", err)
	}
	for _, name := range []string{TargetFile, PatchRefFile} {
		if _, err := os.Stat(filepath.Join(laneDir, name)); !os.IsNotExist(err) {
			t.Fatalf("staging an ordinary item left the earlier fork item's %s in the lane (stat error %v)", name, err)
		}
	}
	loop := &Loop{cfg: LoopConfig{Root: f.root, LaneRoot: f.laneRoot}}
	if got, want := loop.laneTarget("lane-1"), loop.lanePath("lane-1"); got != want {
		t.Fatalf("the lane's target is %q, want its own worktree %q", got, want)
	}
}

// A lane staged before that fix still carries the stale pair, and the loop must not
// crash on it after a restart: a target is the lane's only when the lane's own fence
// names a path inside it, which staging guarantees for every fork-series item.
func TestALaneTargetTheFenceDoesNotNameIsNotTheLanesTarget(t *testing.T) {
	t.Parallel()
	root := scratchUnderDurable(t)
	laneRoot := filepath.Join(root, ".tillr", "lanes")
	laneDir := filepath.Join(laneRoot, "lane-9")
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fork := filepath.Join(root, ".forks", "lanes", "lane-9", "pi")
	writeForkFile(t, filepath.Join(laneDir, TargetFile), fork+"\n")
	writeForkFile(t, filepath.Join(laneDir, PatchRefFile), "refs/heads/patch/pi\n")
	writeForkFile(t, filepath.Join(laneDir, FenceFile), "tools/tillr-view/\ndocs/\n")
	writeForkFile(t, filepath.Join(laneDir, ItemFenceFile), "tools/tillr-view/\ndocs/\n")
	loop := &Loop{cfg: LoopConfig{Root: root, LaneRoot: laneRoot}}

	if got, want := loop.laneTarget("lane-9"), loop.lanePath("lane-9"); got != want {
		t.Fatalf("a target the fence does not name was read as the lane's: got %q, want %q", got, want)
	}
	if ref := loop.lanePatchRef("lane-9"); ref != "" {
		t.Fatalf("an ordinary item's lane answered patch ref %q; its landing would move a fork branch", ref)
	}

	// The control: the same files with a fence inside the checkout are a fork lane.
	for _, fence := range []string{".forks/lanes/lane-9/pi/\n", ".forks/lanes/lane-9/pi/src/\n", ".forks/lanes/lane-9/pi\n"} {
		writeForkFile(t, filepath.Join(laneDir, FenceFile), fence)
		writeForkFile(t, filepath.Join(laneDir, ItemFenceFile), fence)
		if got := loop.laneTarget("lane-9"); got != fork {
			t.Fatalf("fence %q: the fork lane's target is %q, want %q", fence, got, fork)
		}
		if ref := loop.lanePatchRef("lane-9"); ref != "refs/heads/patch/pi" {
			t.Fatalf("fence %q: the fork lane's patch ref is %q", fence, ref)
		}
	}
	// The whole-item fence wins over a node's narrower one, as it does for the fence check.
	writeForkFile(t, filepath.Join(laneDir, FenceFile), "docs/\n")
	writeForkFile(t, filepath.Join(laneDir, ItemFenceFile), ".forks/lanes/lane-9/pi/\n")
	if got := loop.laneTarget("lane-9"); got != fork {
		t.Fatalf("the item fence names the checkout, but the target read was %q", got)
	}
}

// The candidate a loop records survives a restart, so the fix above cannot reach one
// recorded while the lane still read the stale target: on 2026-11-17 the 919bb62ae loop
// recorded run-item-ig-view-nodes-a3 with worktree .forks/lanes/lane-9/pi, a trunk base
// and the fork's HEAD, and every later loop died on the fence diff of that range. A
// recorded candidate outside its lane's target is a mismatched candidate: it is held
// as a fault for inspection, and the loop goes on.
func TestARecordedCandidateOutsideItsLaneTargetIsHeldNotFatal(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	steps := &dirtyPathSteps{t: t, root: f.root, store: f.storePath}
	l.cfg.Steps = steps
	base := runGit(t, f.root, "rev-parse", "HEAD")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='in-queue',allowed_paths='["candidate.txt"]' WHERE item_id='item-a'`)
		return err
	})
	plan := mustPlan(t, l)[0]
	if ok, _, err := l.applyPlan(context.Background(), plan, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("dispatch: %v / %v", ok, err)
	}
	lane := l.lanePath("lane-1")
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), FenceFile), "candidate.txt\n")
	writeForkFile(t, filepath.Join(lane, "candidate.txt"), "candidate\n")
	runGit(t, lane, "add", "candidate.txt")
	runGit(t, lane, "commit", "-qm", "candidate")

	// A separate repository, as a fork checkout is: the trunk base is not an object in it.
	fork := filepath.Join(scratchUnderDurable(t), "fork")
	if err := os.MkdirAll(fork, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, fork, "init", "-q", "-b", "main")
	runGit(t, fork, "-c", "user.email=f@example.invalid", "-c", "user.name=f", "commit", "--allow-empty", "-qm", "fork")
	stale := Candidate{ItemID: "item-a", RunID: plan.decision.RunRequest.RunID, LaneID: "lane-1", Worktree: fork,
		BaseRef: "refs/heads/patch/pi", BaseSHA: base, HeadSHA: runGit(t, fork, "rev-parse", "HEAD"), Request: plan.decision.RunRequest}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		at := l.cfg.Now().Format("2006-01-02T15:04:05Z07:00")
		return applyTerminal(tx, run.Record{RunID: stale.RunID, ItemID: stale.ItemID, LaneID: stale.LaneID, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: at, FinishedAt: at, ArtifactRefs: []run.ArtifactRef{}})
	})
	if err := appendJudgment(context.Background(), f.storePath, candidateReadyKind, "run", stale.RunID, stale, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	var result LoopResult
	historyPass(t, l, &result)
	if steps.lands != 0 || steps.gates != 0 {
		t.Fatalf("a candidate outside its lane's target was judged: %+v", steps)
	}
	if d := planEntryFor(t, l, "item-a").decision; d.Reason != ReasonCandidateMismatch {
		t.Fatalf("the misplaced candidate was not held as a mismatch: %+v", d)
	}
}

// landExternalSteps is a lander that cannot deliver, as tillr-land cannot when a fork
// cache holds commits the patch branch does not (.forks/pi, 2026-11-17).
type landExternalSteps struct{ dirtyPathSteps }

func (s *landExternalSteps) Land(context.Context, Candidate) (LandOutcome, error) {
	s.lands++
	return LandOutcome{}, Externalf("the land program answered exit 4 for item-a: fork cache has unlanded or divergent commits")
}

// A land step that cannot deliver one candidate is that item's fault, as a gate that
// cannot judge one is: recorded 2026-11-17, item-pi-fork-stop-at-gap's land exited 4 on
// every restart and took the whole loop, and its nine other lanes, down with it.
func TestALandHarnessErrorHoldsTheItemNotTheLoop(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	steps := &landExternalSteps{dirtyPathSteps{t: t, root: f.root, store: f.storePath}}
	l.cfg.Steps = steps
	historyCandidate(t, f, l, runGit(t, f.root, "rev-parse", "HEAD"))
	var result LoopResult
	historyPass(t, l, &result)
	if steps.lands != 1 {
		t.Fatalf("the land ran %d times, want once", steps.lands)
	}
	if d := planEntryFor(t, l, "item-a").decision; d.Reason != ReasonLandHarnessError {
		t.Fatalf("the undeliverable candidate was not held as a land fault: %+v", d)
	}
}
