package drain

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func historyCandidate(t *testing.T, f refusalLoopFixture, l *Loop, base string) Candidate {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='in-queue',allowed_paths='["candidate.txt"]' WHERE item_id='item-a'`)
		return err
	})
	plan := mustPlan(t, l)[0]
	ok, _, err := l.applyPlan(context.Background(), plan, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("dispatch: %v / %v", ok, err)
	}
	lane := l.lanePath("lane-1")
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), FenceFile), "candidate.txt\n")
	seedRunRecordFiles(t, f.root, l.laneDirPath("lane-1"), plan.decision.RunRequest.RunID, "", base)
	writeForkFile(t, filepath.Join(lane, "candidate.txt"), "candidate\n")
	runGit(t, lane, "add", "candidate.txt")
	runGit(t, lane, "commit", "-qm", "candidate")
	c := Candidate{ItemID: "item-a", RunID: plan.decision.RunRequest.RunID, LaneID: "lane-1", Worktree: lane, BaseSHA: base, HeadSHA: runGit(t, lane, "rev-parse", "HEAD"), Request: plan.decision.RunRequest}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{RunID: c.RunID, ItemID: c.ItemID, LaneID: c.LaneID, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), FinishedAt: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), ArtifactRefs: []run.ArtifactRef{}})
	})
	if err := appendJudgment(context.Background(), f.storePath, candidateReadyKind, "run", c.RunID, c, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	return c
}

func historyPass(t *testing.T, l *Loop, result *LoopResult) {
	t.Helper()
	if stop, err := l.pass(context.Background(), result); err != nil || (stop != "" && stop != StopQueueDrained) {
		t.Fatalf("pass: %s / %v", stop, err)
	}
	drainOwned(t, l, result)
}

func TestObservedRewriteSurvivesReplacementWithoutWaitingCandidate(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	steps := &dirtyPathSteps{t: t, root: f.root, store: f.storePath}
	l.cfg.Steps = steps
	fixtureWrite(t, f, func(tx *store.Tx) error { _, err := tx.Exec(`UPDATE items SET state='blocked'`); return err })
	base := runGit(t, f.root, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(f.root, "owner.txt"), "owner\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "owner")
	lost := runGit(t, f.root, "rev-parse", "HEAD")
	var result LoopResult
	historyPass(t, l, &result)
	runGit(t, f.root, "reset", "--hard", base)
	historyPass(t, l, &result) // no candidate exists when the rewrite is seen
	// SQLite identifiers alone do not keep commits alive. The durable history
	// must still be usable after normal Git retention has been removed.
	runGit(t, f.root, "reflog", "expire", "--expire=now", "--all")
	runGit(t, f.root, "gc", "--prune=now")
	replacement := f.loop(t, steps, &itemContentStager{})
	replacement.cfg.Lanes = l.cfg.Lanes
	candidate := historyCandidate(t, f, replacement, base)
	// The next loop is offered a verdict already bound to this candidate, not
	// another request to gate it. This is also the crash-after-gate recovery path.
	if _, err := steps.Gate(context.Background(), candidate); err != nil {
		t.Fatal(err)
	}
	if err := appendJudgment(context.Background(), f.storePath, candidateGatedKind, "run", candidate.RunID, candidate, replacement.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	historyPass(t, replacement, &result)
	if steps.lands != 0 || steps.gates != 1 || result.Rejected != 0 {
		t.Fatalf("rewrite landed or convicted: %+v / %+v", steps, result)
	}
	d := mustPlan(t, replacement)[0].decision
	if d.Action != ActionHold || !strings.HasPrefix(d.Reason, "trunk-rewritten: "+lost+" -> "+base) || !strings.Contains(d.Reason, "no match on the trunk for "+lost) {
		t.Fatalf("lost rewrite: %+v", d)
	}
	runGit(t, f.root, "reset", "--hard", lost)
	historyPass(t, replacement, &result)
	if steps.lands != 1 || steps.gates != 1 || result.Landed != 1 {
		t.Fatalf("restoration did not land without gate: %+v / %+v", steps, result)
	}
}

type pullingSteps struct {
	dirtyPathSteps
	remote string
}

func (s *pullingSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	out, err := s.dirtyPathSteps.Gate(ctx, c)
	runGit(s.t, s.root, "pull", "--ff-only", s.remote, "main")
	return out, err
}
func TestTwoCommitsPulledAfterGateLandWithoutSecondGate(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	base := runGit(t, f.root, "rev-parse", "HEAD")
	remote := filepath.Join(filepath.Dir(f.root), "history-remote")
	runGit(t, f.root, "clone", f.root, remote)
	for _, name := range []string{"one.txt", "two.txt"} {
		writeForkFile(t, filepath.Join(remote, name), name)
		runGit(t, remote, "add", ".")
		runGit(t, remote, "commit", "-qm", name)
	}
	steps := &pullingSteps{dirtyPathSteps: dirtyPathSteps{t: t, root: f.root, store: f.storePath}, remote: remote}
	l.cfg.Steps = steps
	historyCandidate(t, f, l, base)
	var result LoopResult
	historyPass(t, l, &result)
	if result.Landed != 1 || steps.gates != 1 || steps.lands != 1 {
		t.Fatalf("pull prevented landing: %+v / %+v", result, steps)
	}
	for _, name := range []string{"one.txt", "two.txt", "candidate.txt"} {
		if !strings.Contains(runGit(t, f.root, "ls-tree", "--name-only", "HEAD"), name) {
			t.Fatalf("landing lost %s", name)
		}
	}
}

type rewrittenLandSteps struct {
	dirtyPathSteps
	refuseRewritten bool
}

func (s *rewrittenLandSteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	if s.refuseRewritten {
		s.lands++
		return LandOutcome{Result: LandRefused, Reason: ReasonTrunkRewritten}, nil
	}
	return s.dirtyPathSteps.Land(ctx, c)
}

func TestTrunkRewrittenRefusalStopsRetryingStepLandAndReleasesLaneLock(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	base := runGit(t, f.root, "rev-parse", "HEAD")
	steps := &rewrittenLandSteps{
		dirtyPathSteps:  dirtyPathSteps{t: t, root: f.root, store: f.storePath},
		refuseRewritten: true,
	}
	l.cfg.Steps = steps
	candidate := historyCandidate(t, f, l, base)
	if _, err := steps.Gate(context.Background(), candidate); err != nil {
		t.Fatal(err)
	}
	if err := appendJudgment(context.Background(), f.storePath, candidateGatedKind, "run", candidate.RunID, candidate, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}

	var result LoopResult
	historyPass(t, l, &result)
	if steps.lands != 1 {
		t.Fatalf("first pass lands = %d, want 1", steps.lands)
	}

	// Lane lock (lease) must be released while waiting to be resolved.
	if state, runID, _ := laneRow(t, f, candidate.LaneID); state != run.LaneStateIdle || runID != "" {
		t.Fatalf("lane after ReasonTrunkRewritten = (%q, %q), want (%q, \"\")", state, runID, run.LaneStateIdle)
	}

	// An item fault must be recorded so neither pass nor land coordinator retries step land.
	var faultSeq int64
	r := openFixture(t, f.storePath)
	defer r.Close()
	if err := r.ReadTx(context.Background(), func(tx *store.Reader) error {
		faults, err := ReadItemFaults(tx)
		if err != nil {
			return err
		}
		fault, ok := faults[candidate.ItemID]
		if !ok || fault.Reason != ReasonTrunkRewritten {
			t.Fatalf("item fault = %+v (ok=%v), want ReasonTrunkRewritten", fault, ok)
		}
		faultSeq = fault.Seq
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Subsequent passes and land coordinator scans must not retry step land or hold the lane lock.
	for i := 0; i < 3; i++ {
		historyPass(t, l, &result)
		l.scanAndLand(context.Background(), &result)
		drainOwned(t, l, &result)
	}
	if steps.lands != 1 {
		t.Fatalf("retried step land while unresolved: lands = %d, want 1", steps.lands)
	}
	if state, runID, _ := laneRow(t, f, candidate.LaneID); state != run.LaneStateIdle || runID != "" {
		t.Fatalf("lane after repeated passes = (%q, %q), want (%q, \"\")", state, runID, run.LaneStateIdle)
	}
	d := mustPlan(t, l)[0].decision
	if d.Action != ActionHold {
		t.Fatalf("planned decision = %+v, want ActionHold", d)
	}

	// Once resolved, the retained candidate lands without re-gating.
	steps.refuseRewritten = false
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return ClearItemFault(tx, candidate.ItemID, faultSeq, l.cfg.Now().UTC())
	})
	historyPass(t, l, &result)
	if steps.lands != 2 || steps.gates != 1 || result.Landed != 1 {
		t.Fatalf("after resolution: lands=%d gates=%d landed=%d, want 2/1/1", steps.lands, steps.gates, result.Landed)
	}
}

func TestTrunkRewrittenLostTipHoldStopsLandCoordinatorAndReleasesLaneLock(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	steps := &dirtyPathSteps{t: t, root: f.root, store: f.storePath}
	l.cfg.Steps = steps
	base := runGit(t, f.root, "rev-parse", "HEAD")
	ownerCommit(t, f.root, "one.txt")
	lost := ownerCommit(t, f.root, "two.txt")
	candidate := historyCandidate(t, f, l, lost)
	if _, err := steps.Gate(context.Background(), candidate); err != nil {
		t.Fatal(err)
	}
	if err := appendJudgment(context.Background(), f.storePath, candidateGatedKind, "run", candidate.RunID, candidate, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := l.observeTrunk(context.Background(), ""); err != nil {
		t.Fatal(err)
	}

	// Rewrite trunk after candidate is gated; observeTrunk sees h.Lost == lost.
	runGit(t, f.root, "reset", "-q", "--hard", base)
	var result LoopResult
	historyPass(t, l, &result)
	if steps.lands != 0 {
		t.Fatalf("landed over lost tip: lands=%d", steps.lands)
	}
	if state, runID, _ := laneRow(t, f, candidate.LaneID); state != run.LaneStateIdle || runID != "" {
		t.Fatalf("lane while trunk-rewritten held = (%q, %q), want (%q, \"\")", state, runID, run.LaneStateIdle)
	}

	// Land coordinator must not claim the lane or call step land while h.Lost != "".
	for i := 0; i < 3; i++ {
		l.scanAndLand(context.Background(), &result)
		if stop, err := l.drainCompletions(context.Background(), &result); stop != "" || err != nil {
			t.Fatalf("drainCompletions: %s / %v", stop, err)
		}
	}
	if steps.lands != 0 {
		t.Fatalf("land coordinator retried step land while h.Lost != \"\": lands=%d", steps.lands)
	}
	if state, runID, _ := laneRow(t, f, candidate.LaneID); state != run.LaneStateIdle || runID != "" {
		t.Fatalf("lane after scanAndLand = (%q, %q), want (%q, \"\")", state, runID, run.LaneStateIdle)
	}

	// Restore trunk and observe it; scanAndLand now lands the retained candidate.
	runGit(t, f.root, "reset", "-q", "--hard", lost)
	if _, err := l.observeTrunk(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	l.scanAndLand(context.Background(), &result)
	if stop, err := l.drainCompletions(context.Background(), &result); stop != "" || err != nil {
		t.Fatalf("drainCompletions: %s / %v", stop, err)
	}
	if steps.lands != 1 || steps.gates != 1 || result.Landed != 1 {
		t.Fatalf("after trunk restored: lands=%d gates=%d landed=%d, want 1/1/1", steps.lands, steps.gates, result.Landed)
	}
}

func TestForkDeliveryTrunkRewrittenHoldsFaultWithoutObservingMainTrunkHistory(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	mainBase := runGit(t, f.root, "rev-parse", "HEAD")
	patchTip := runGit(t, f.root, "commit-tree", mainBase+"^{tree}", "-p", mainBase, "-m", "patch tip")
	runGit(t, f.root, "update-ref", "refs/heads/patch/pi", patchTip)

	steps := &rewrittenLandSteps{
		dirtyPathSteps:  dirtyPathSteps{t: t, root: f.root, store: f.storePath},
		refuseRewritten: true,
	}
	l.cfg.Steps = steps
	candidate := historyCandidate(t, f, l, mainBase)
	candidate.BaseRef = "refs/heads/patch/pi"
	if _, err := steps.Gate(context.Background(), candidate); err != nil {
		t.Fatal(err)
	}
	if err := appendJudgment(context.Background(), f.storePath, candidateGatedKind, "run", candidate.RunID, candidate, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}

	var result LoopResult
	historyPass(t, l, &result)
	if steps.lands != 1 {
		t.Fatalf("first pass lands = %d, want 1", steps.lands)
	}
	if state, runID, _ := laneRow(t, f, candidate.LaneID); state != run.LaneStateIdle || runID != "" {
		t.Fatalf("lane after ReasonTrunkRewritten = (%q, %q), want (%q, \"\")", state, runID, run.LaneStateIdle)
	}

	r := openFixture(t, f.storePath)
	defer r.Close()
	if err := r.ReadTx(context.Background(), func(tx *store.Reader) error {
		faults, err := ReadItemFaults(tx)
		if err != nil {
			return err
		}
		fault, ok := faults[candidate.ItemID]
		if !ok || fault.Reason != ReasonTrunkRewritten {
			t.Fatalf("item fault = %+v (ok=%v), want ReasonTrunkRewritten", fault, ok)
		}
		h, err := readTrunkHistory(tx)
		if err != nil {
			return err
		}
		if h.Observed != mainBase || h.Lost != "" {
			t.Fatalf("main trunk_history = %+v, want Observed=%s Lost=\"\"", h, mainBase)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := exec.Command("git", "-C", f.root, "show-ref", "--verify", "--quiet", lostTrunkRef).Run(); err == nil {
		t.Fatalf("%s was pinned for fork-delivery ReasonTrunkRewritten", lostTrunkRef)
	}
}

func TestObservedTipAutoReanchorsOnCISkipDivergence(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='blocked'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", "HEAD")

	// Land a candidate and then add a CI [skip ci] commit on top.
	landed := ownerCommit(t, f.root, "landed.txt")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return recordFixtureLanding(tx, "item-landed", "run-landed", landed, 1)
	})
	writeForkFile(t, filepath.Join(f.root, "ci-meta.txt"), "ci run 1\n")
	runGit(t, f.root, "add", "ci-meta.txt")
	runGit(t, f.root, "commit", "-qm", "chore: update metadata [skip ci]")
	if _, err := l.observeTrunk(context.Background(), ""); err != nil {
		t.Fatal(err)
	}

	// Main diverges cleanly: upstream commit + landed commit rebased, while the
	// non-landed [skip ci] commit is replaced/dropped.
	runGit(t, f.root, "reset", "-q", "--hard", base)
	ownerCommit(t, f.root, "upstream.txt")
	runGit(t, f.root, "cherry-pick", landed)
	newTip := runGit(t, f.root, "rev-parse", "HEAD")

	h, err := l.observeTrunk(context.Background(), "")
	if err != nil {
		t.Fatalf("observeTrunk after CI [skip ci] divergence: %v", err)
	}
	if h.Lost != "" || h.Observed != newTip {
		t.Fatalf("trunk_history = %+v, want Observed=%s Lost=\"\"", h, newTip)
	}
}

type countingStageWrapper struct {
	inner Stager
	calls int
}

func (c *countingStageWrapper) Stage(ctx context.Context, spec StageSpec) error {
	c.calls++
	return c.inner.Stage(ctx, spec)
}

func TestTrunkRewrittenPreStageHoldPreventsStagingAndDeduplicatesEvents(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	stager := &countingStageWrapper{inner: &itemContentStager{}}
	l.cfg.Stage = stager
	l.cfg.ExitWhenDrained = false
	l.cfg.StorePollInterval = time.Millisecond

	base := runGit(t, f.root, "rev-parse", "HEAD")
	lost := ownerCommit(t, f.root, "owner.txt")
	if _, err := l.observeTrunk(context.Background(), ""); err != nil {
		t.Fatal(err)
	}

	// Genuine rewind: drop lost commit while item-a is in-queue (not yet staged).
	runGit(t, f.root, "reset", "-q", "--hard", base)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='in-queue',allowed_paths='["candidate.txt"]' WHERE item_id='item-a'`)
		return err
	})

	// A document refresh between the rewrite hold and idle capture needs one
	// more plan, not another staging attempt or duplicate hold.
	var planCalls atomic.Int64
	planDefinitionCalls.Store(&planCalls)
	t.Cleanup(func() { planDefinitionCalls.Store(nil) })
	l.cfg.Report = &changeOnIdleReport{done: make(chan struct{}), change: func() {
		l.actors.DocsGen.Add(1)
		l.signalPassWake()
	}}
	var result LoopResult
	// The first pass records the hold, then detects the document refresh that
	// happened between planning and idle capture and replans once. The second
	// pass reaches stable idle and therefore waits for a trigger; cancel that
	// wait after verifying its idle snapshot instead of calling pass a third time.
	if stop, err := l.pass(context.Background(), &result); err != nil || stop != "" {
		t.Fatalf("pass 1: stop=%q err=%v", stop, err)
	}
	if got := planCalls.Load(); got != 1 {
		t.Fatalf("pass 1: cumulative planner calls = %d, want 1", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	passDone := make(chan struct {
		stop string
		err  error
	}, 1)
	go func() {
		stop, err := l.pass(ctx, &result)
		passDone <- struct {
			stop string
			err  error
		}{stop: stop, err: err}
	}()
	deadline := time.NewTimer(hangGuard)
	defer deadline.Stop()
	for !l.idleWait.active.Load() {
		select {
		case outcome := <-passDone:
			cancel()
			t.Fatalf("pass 2 returned before entering idle: stop=%q err=%v", outcome.stop, outcome.err)
		case <-deadline.C:
			cancel()
			t.Fatal("pass 2 did not enter stable idle")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if got := planCalls.Load(); got != 2 {
		cancel()
		t.Fatalf("pass 2: cumulative planner calls = %d, want 2", got)
	}
	cancel()
	select {
	case outcome := <-passDone:
		if outcome.err != nil && outcome.err != context.Canceled {
			t.Fatalf("pass 2 cancellation: stop=%q err=%v", outcome.stop, outcome.err)
		}
	case <-deadline.C:
		t.Fatal("pass 2 did not stop after cancellation")
	}
	// Pre-stage check: zero worktrees staged and zero workers dispatched.
	if stager.calls != 0 || result.Dispatched != 0 {
		t.Fatalf("pre-stage trunk-rewritten did not prevent staging: stageCalls=%d dispatched=%d", stager.calls, result.Dispatched)
	}

	// Anti-spin: loop entered idleState so subsequent passes do not spin.
	if l.idleState == nil {
		t.Fatal("loop did not enter idleState while held on trunk-rewritten")
	}

	// Deduplication: exactly 1 hold row in dispatches and 1 dispatch event in events.
	r := openFixture(t, f.storePath)
	defer r.Close()
	if err := r.ReadTx(context.Background(), func(tx *store.Reader) error {
		var dispatchCount int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM dispatches WHERE item_id='item-a' AND action=?`, ActionHold).Scan(&dispatchCount); err != nil {
			return err
		}
		if dispatchCount != 1 {
			t.Fatalf("dispatches hold rows = %d, want 1", dispatchCount)
		}
		var reason string
		if err := tx.QueryRow(`SELECT reason FROM dispatches WHERE item_id='item-a' ORDER BY dispatched_at DESC LIMIT 1`).Scan(&reason); err != nil {
			return err
		}
		if !strings.HasPrefix(reason, ReasonTrunkRewritten+": "+lost+" -> "+base) {
			t.Fatalf("hold reason = %q, want prefix %q", reason, ReasonTrunkRewritten+": "+lost+" -> "+base)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Restoring trunk wakes idleState and allows staging/dispatch.
	runGit(t, f.root, "reset", "-q", "--hard", lost)
	if l.idleUnchanged(context.Background(), l.cfg.Now().UTC()) {
		t.Fatal("idleUnchanged stayed true after trunk was restored")
	}
	if stop, err := l.pass(context.Background(), &result); err != nil || stop != "" {
		t.Fatalf("pass after restore: stop=%q err=%v", stop, err)
	}
	drainOwned(t, l, &result)
	if stager.calls != 1 || result.Dispatched != 1 {
		t.Fatalf("after trunk restore: stageCalls=%d dispatched=%d, want 1/1", stager.calls, result.Dispatched)
	}
}
