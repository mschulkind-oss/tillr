package drain

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/dirgc"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

type notifyDispatchStager struct {
	inner      Stager
	onDispatch func(itemID string)
}

func (s *notifyDispatchStager) Stage(ctx context.Context, spec StageSpec) error {
	if s.onDispatch != nil {
		s.onDispatch(spec.ItemID)
	}
	return s.inner.Stage(ctx, spec)
}

// TestReadyWorkDispatchesBeforeCollectionBacklogCompletes verifies that in actor
// mode, draining a completion and dispatching ready work do not block on an
// ended-item collection backlog, and that the backlog is still collected in full
// once the GC actor finishes.
func TestReadyWorkDispatchesBeforeCollectionBacklogCompletes(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	endedIDs := []string{"item-ended-1", "item-ended-2", "item-ended-3"}
	f := newRefusalLoopFixture(t, "item-ready")
	holdWALKeeper(t, f.storePath)

	var dispatchOnce sync.Once
	dispatchedCh := make(chan string, 4)
	stager := &notifyDispatchStager{
		inner: &itemContentStager{},
		onDispatch: func(itemID string) {
			if itemID == "item-ready" {
				dispatchOnce.Do(func() { dispatchedCh <- itemID })
			}
		},
	}
	l := f.loop(t, &recordingSteps{}, stager)
	l.cfg.ItemWorktrees = true
	l.cfg.Report = io.Discard
	l.cfg.StorePollInterval = time.Hour

	endedDirs := make([]string, 0, len(endedIDs))
	for i, id := range endedIDs {
		runID := "run-" + id + "-a1-n1"
		itemDir, _, _, _, _ := stageFixtureItemDir(t, f, id, runID)
		endedDirs = append(endedDirs, itemDir)
		closedAt := l.cfg.Now().Add(time.Duration(i+1) * time.Second)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := item.Close(ctx, tx, id, "done elsewhere", "owner", closedAt)
			return err
		})
	}

	// Simulate an in-progress ended-item collection backlog holding endedLaneMu.
	l.endedLaneMu.Lock()
	locked := true
	defer func() {
		if locked {
			l.endedLaneMu.Unlock()
		}
	}()

	// Startup cache seeding must not block on the ended-item collection backlog.
	seedDone := make(chan error, 1)
	go func() {
		seedDone <- l.seedActorCaches(ctx, &LoopResult{})
	}()
	select {
	case err := <-seedDone:
		if err != nil {
			t.Fatalf("seedActorCaches: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("seedActorCaches blocked on ended-item collection backlog")
	}

	l.actors.Active.Store(true)
	defer l.actors.Active.Store(false)
	stopGC := l.startGCActor(ctx, &LoopResult{})
	defer stopGC()

	// Queue a completion so drainCompletionsCount drains drained > 0 before dispatch.
	l.pushCompletion(runCompletion{
		id:     "run-prior-completed",
		itemID: "",
	})

	passDone := make(chan error, 1)
	result := &LoopResult{}
	go func() {
		_, err := l.passMode(ctx, result)
		passDone <- err
	}()

	select {
	case got := <-dispatchedCh:
		if got != "item-ready" {
			t.Fatalf("dispatched %q, want item-ready", got)
		}
	case err := <-passDone:
		t.Fatalf("passMode exited before dispatching item-ready: err=%v", err)
	case <-time.After(hangGuard):
		t.Fatal("ready work did not dispatch while collection backlog was held")
	}

	select {
	case err := <-passDone:
		if err != nil {
			t.Fatalf("passMode: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("passMode did not finish after dispatching ready work while collection backlog was held")
	}

	// Confirm the collection backlog is still pending at the moment dispatch completed.
	for _, dir := range endedDirs {
		if _, err := os.Stat(filepath.Join(dir, WorktreeDir)); err != nil {
			t.Fatalf("ended item worktree %s already gone before backlog released: %v", dir, err)
		}
	}

	// Release the backlog lock and verify the GC actor collects every ended
	// directory in full without any manual wake from the test.
	locked = false
	l.endedLaneMu.Unlock()

	deadline := time.Now().Add(hangGuard)
	for time.Now().Before(deadline) {
		remaining := 0
		for _, dir := range endedDirs {
			for _, sub := range []string{WorktreeDir, "scratch", "durable"} {
				if _, err := os.Stat(filepath.Join(dir, sub)); !os.IsNotExist(err) {
					remaining++
				}
			}
		}
		if remaining == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	for _, dir := range endedDirs {
		for _, sub := range []string{WorktreeDir, "scratch", "durable"} {
			target := filepath.Join(dir, sub)
			if _, err := os.Stat(target); !os.IsNotExist(err) {
				t.Fatalf("ended item artifact %s was not collected after backlog released (err=%v)", target, err)
			}
		}
	}
}

// TestInlinePassDispatchesReadyWorkBeforeCollectionBacklog verifies that in
// inline (non-actor) mode, passMode dispatches ready work before running
// ended-item collection or walking item directories, and still collects the
// full backlog afterward.
func TestInlinePassDispatchesReadyWorkBeforeCollectionBacklog(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	endedIDs := []string{"item-ended-a", "item-ended-b"}
	f := newRefusalLoopFixture(t, "item-ready")
	holdWALKeeper(t, f.storePath)

	var dispatchOnce sync.Once
	dispatchedCh := make(chan string, 4)
	stager := &notifyDispatchStager{
		inner: &itemContentStager{},
		onDispatch: func(itemID string) {
			if itemID == "item-ready" {
				dispatchOnce.Do(func() { dispatchedCh <- itemID })
			}
		},
	}
	l := f.loop(t, &recordingSteps{}, stager)
	l.cfg.ItemWorktrees = true
	l.cfg.Report = io.Discard

	endedDirs := make([]string, 0, len(endedIDs))
	for i, id := range endedIDs {
		runID := "run-" + id + "-a1-n1"
		itemDir, _, _, _, _ := stageFixtureItemDir(t, f, id, runID)
		endedDirs = append(endedDirs, itemDir)
		closedAt := l.cfg.Now().Add(time.Duration(i+1) * time.Second)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := item.Close(ctx, tx, id, "done elsewhere", "owner", closedAt)
			return err
		})
	}

	// Hold endedLaneMu to represent a collection backlog in flight.
	l.endedLaneMu.Lock()
	locked := true
	defer func() {
		if locked {
			l.endedLaneMu.Unlock()
		}
	}()

	l.pushCompletion(runCompletion{
		id:     "run-prior-inline",
		itemID: "",
	})

	passDone := make(chan error, 1)
	result := &LoopResult{}
	go func() {
		_, err := l.passMode(ctx, result)
		passDone <- err
	}()

	select {
	case got := <-dispatchedCh:
		if got != "item-ready" {
			t.Fatalf("dispatched %q, want item-ready", got)
		}
	case err := <-passDone:
		t.Fatalf("inline passMode exited before dispatching item-ready: err=%v", err)
	case <-time.After(hangGuard):
		t.Fatal("inline passMode did not dispatch ready work while collection backlog was held")
	}

	// Confirm ended directories were still pending when ready work dispatched.
	for _, dir := range endedDirs {
		if _, err := os.Stat(filepath.Join(dir, WorktreeDir)); err != nil {
			t.Fatalf("ended item worktree %s already gone before backlog released: %v", dir, err)
		}
	}

	// Release the backlog lock and verify the pass finishes and collects every ended directory.
	locked = false
	l.endedLaneMu.Unlock()

	select {
	case err := <-passDone:
		if err != nil {
			t.Fatalf("inline passMode: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("inline passMode did not finish collecting backlog after lock release")
	}

	for _, dir := range endedDirs {
		for _, sub := range []string{WorktreeDir, "scratch", "durable"} {
			target := filepath.Join(dir, sub)
			if _, err := os.Stat(target); !os.IsNotExist(err) {
				t.Fatalf("ended item artifact %s was not collected in inline mode (err=%v)", target, err)
			}
		}
	}
}

// TestDrainCompletionsSignalsGCAndRecordsSteps verifies that draining a
// completion with ItemWorktrees enabled signals the GC actor instead of running
// collectIdleWorktrees inline, and records meaningful completion_steps_ms keys
// on the loop pass event.
func TestDrainCompletionsSignalsGCAndRecordsSteps(t *testing.T) {
	t.Parallel()
	f, l := passFixture(t, "item-a")
	l.cfg.ItemWorktrees = true
	l.cfg.LaneRoot = t.TempDir()
	l.sessionID = "session-drain-steps"
	l.sessionInitialized = true

	var ticks atomic.Int64
	// The pass event lands in telemetry.db, whose raw samples older than the retention
	// window are pruned against the wall clock, so the injected clock starts at the wall clock.
	base := time.Now().UTC().Truncate(time.Second)
	l.cfg.Now = func() time.Time { return base.Add(time.Duration(ticks.Add(1)) * time.Second) }
	pt := newLoopPassTimer(l.cfg.Now)
	l.passTimer = pt
	defer func() { l.passTimer = nil }()

	// Drain any pre-existing GC wake.
	select {
	case <-l.actors.GCWakeChan():
	default:
	}

	// Hold endedLaneMu to prove drainCompletionsCount does not block on it.
	l.endedLaneMu.Lock()
	defer l.endedLaneMu.Unlock()

	l.pushCompletion(runCompletion{
		id:     "run-step-timing",
		itemID: "",
	})

	endPhase := l.startPassPhase("drain_completions")
	drained, stop, err := l.drainCompletionsCount(context.Background(), &LoopResult{})
	endPhase()
	if err != nil || stop != "" || drained != 1 {
		t.Fatalf("drainCompletionsCount = (%d, %q, %v), want (1, \"\", nil)", drained, stop, err)
	}

	select {
	case <-l.actors.GCWakeChan():
	default:
		t.Fatal("drainCompletionsCount did not signal GC wake after draining a completion")
	}

	l.recordLoopPass(context.Background(), pt)
	events := readLoopPassEvents(t, f.storePath)
	if len(events) != 1 {
		t.Fatalf("pass events = %d, want 1", len(events))
	}
	var fact LoopPassFact
	if err := json.Unmarshal(events[0].Payload, &fact); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"finish_run_step", "take_completion", "signal_gc_collect"} {
		if fact.CompletionStepsMS[key] <= 0 {
			t.Fatalf("completion_steps_ms[%q] = %d, want > 0 (steps=%v)", key, fact.CompletionStepsMS[key], fact.CompletionStepsMS)
		}
	}
	if _, ok := fact.CompletionStepsMS["collect_idle_worktrees"]; ok {
		t.Fatalf("collect_idle_worktrees should not run inline in drain_completions: %v", fact.CompletionStepsMS)
	}
	assertLoopPassSum(t, fact)
}

// The landing may be the last completion before idle. A GC wake from item.ended
// can arrive while the land coordinator still owns the lane.
func TestWaitForTriggerWakesGCAfterLandCompletion(t *testing.T) {
	t.Parallel()
	_, l := passFixture(t, "item-a")
	l.cfg.ItemWorktrees = true
	l.actors.Ensure()
	l.actors.Active.Store(true)
	l.pushCompletion(runCompletion{id: "run-a", itemID: "item-a", fromLandCoordinator: true})
	stop, err := l.waitForTrigger(context.Background(), nil, l.cfg.Now(), &LoopResult{})
	if err != nil || stop != "" || l.pendingCompletions() != 0 {
		t.Fatalf("waitForTrigger: stop=%q err=%v pending=%d", stop, err, l.pendingCompletions())
	}
	select {
	case <-l.actors.GCWakeChan():
	default:
		t.Fatal("waitForTrigger consumed the land completion without waking GC")
	}
}

// A completion wake can be lost while GC is still finishing its previous scan.
// The actor's own fallback (not a pass timer fan-out) must then collect the lane.
func TestGCFallbackCollectsAfterMissedLandCompletionWake(t *testing.T) {
	t.Parallel()
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.ItemWorktrees = true
	l.cfg.NoNotify = true
	l.actors.Active.Store(true)
	// Timer creation follows each scan. Pause before the actor can select a wake.
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	scanned := make(chan struct{})
	resume := make(chan struct{})
	tick := make(chan time.Time, 1)
	l.actors.GC.Timer = func(time.Duration) (<-chan time.Time, func()) {
		select {
		case scanned <- struct{}{}:
		case <-ctx.Done():
		}
		select {
		case <-resume:
		case <-ctx.Done():
		}
		return tick, func() {}
	}
	stopGC := l.startGCActor(ctx, &LoopResult{})
	defer stopGC()
	defer cancel()
	select {
	case <-scanned:
	case <-ctx.Done():
		t.Fatal("GC did not finish its startup scan")
	}

	tip := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "update-ref", GreenRef, tip)
	ended, worktree, _, _, _ := stageFixtureItemDir(t, f, "item-a", "run-a")
	_, activeTree, activeScratch, _, _ := stageFixtureItemDir(t, f, "item-b", "run-b")
	if err := os.Remove(filepath.Join(ended, FenceFile)); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id IN ('item-a', 'item-b')`, StateLanded); err != nil {
			return err
		}
		if err := recordFixtureLanding(tx, "item-a", "run-a", tip, 1); err != nil {
			return err
		}
		return recordFixtureLanding(tx, "item-b", "run-b", tip, 2)
	})
	l.mu.Lock()
	l.gateLand.Land.MarkStart("item-b", "run-b")
	l.mu.Unlock()
	l.pushCompletion(runCompletion{id: "run-a", itemID: "item-a", fromLandCoordinator: true})
	if stop, err := l.waitForTrigger(ctx, nil, l.cfg.Now(), &LoopResult{}); err != nil || stop != "" || l.pendingCompletions() != 0 {
		t.Fatalf("waitForTrigger: stop=%q err=%v pending=%d", stop, err, l.pendingCompletions())
	}
	select {
	case <-l.actors.GCWakeChan(): // Discard the completion wake before releasing GC.
	default:
		t.Fatal("missing completion wake")
	}
	if _, err := os.Stat(worktree); err != nil {
		t.Fatalf("worktree gone before fallback: %v", err)
	}
	tick <- l.cfg.Now().Add(l.cfg.StorePollInterval)
	close(resume)
	select {
	case <-scanned:
	case <-ctx.Done():
		t.Fatal("GC did not finish its fallback scan")
	}
	if _, err := os.Stat(ended); !os.IsNotExist(err) {
		t.Errorf("ended lane still present after fallback: %v", err)
	}
	for _, path := range []string{activeTree, activeScratch} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("fallback lost active lane path %s: %v", path, err)
		}
	}
}

func TestGCIdleFallbackChecksGreenRef(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.ExitWhenDrained = false
	tip := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "update-ref", "-d", GreenRef)

	head, _, states, leasedLanes, runCount, maxFinishedAt, _, _, _, _, _, err := l.readIdleStoreFingerprint(ctx, -1, nil, l.cfg.Now().UTC())
	if err != nil {
		t.Fatalf("read idle fingerprint: %v", err)
	}
	policies, _ := l.allPolicies()
	policyFingerprints, err := idlePolicyFingerprints(policies)
	if err != nil {
		t.Fatalf("fingerprint policies: %v", err)
	}
	l.setIdleState(&idlePlanState{
		eventSeq:      head,
		itemStates:    states,
		leasedLanes:   leasedLanes,
		runCount:      runCount,
		maxFinishedAt: maxFinishedAt,
		trunkSHA:      tip,
		lanes:         append([]string(nil), l.lanes()...),
		policies:      policyFingerprints,
		held:          l.heldReasonsSnapshot(),
	})
	if !l.gcIdleFallbackUnchanged(ctx) {
		t.Fatal("settled idle state did not match live refs")
	}

	// Green is an input to ended-lane collection, even though advancing it does
	// not change item or run rows. GC fallback must not skip that ref-only change.
	runGit(t, f.root, "update-ref", GreenRef, tip)
	if !l.idleFallbackUnchanged(ctx, false) {
		t.Fatal("store-only check unexpectedly observed the green ref change")
	}
	if l.gcIdleFallbackUnchanged(ctx) {
		t.Fatal("GC fallback considered a green-ref change unchanged")
	}
}

func TestRunWorktreeCollectionKeepsLandingWorktreeUntilCoordinatorFinishes(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.ItemWorktrees = true
	steps := &paritySteps{t: t, f: f, now: l.cfg.Now}
	l.cfg.Steps = steps
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	p := mustPlan(t, l)[0]
	req := p.decision.RunRequest
	if req == nil || req.LaneID != "item-a" {
		t.Fatalf("expected item lane dispatch: %+v", p.decision)
	}
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: %v / %v", ok, err)
	}
	wt := l.laneTarget(req.LaneID)
	runGit(t, f.root, "worktree", "add", "--detach", wt, base)
	seedRunRecordFiles(t, f.root, l.laneDirPath(req.LaneID), req.RunID, "", base)
	if _, _, err := steps.Run(ctx, *req); err != nil {
		t.Fatal(err)
	}
	c := Candidate{ItemID: req.ItemID, RunID: req.RunID, LaneID: req.LaneID, Worktree: wt, BaseSHA: base, HeadSHA: runGit(t, wt, "rev-parse", "HEAD")}
	if err := appendJudgment(ctx, f.storePath, candidateGatedKind, "run", req.RunID, c, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	_, sibling, _, _, _ := stageFixtureItemDir(t, f, "item-b", "run-b")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, "item-b", "done elsewhere", "owner", l.cfg.Now())
		return err
	})
	// markExamined releases the durable lease before releaseExamination probes
	// the run's children. The coordinator still owns the lane during that probe.
	landed, swept := false, false
	steps.onLanded = func(string) {
		runGit(t, f.root, "update-ref", GreenRef, "HEAD")
		landed = true
	}
	probe := liveRunWorkers
	l.cfg.LiveRunWorkers = func(path, id string, here *LoopOwner) ([]*runFaceOwner, error) {
		if path != f.storePath || id != req.RunID || !landed || swept {
			return probe(path, id, here)
		}
		if state, _ := readLaneLease(t, f, req.LaneID); state != "idle" {
			return probe(path, id, here)
		}
		l.mu.Lock()
		owned := l.gateLand.Land.Runs[id]
		l.mu.Unlock()
		if !owned {
			t.Fatal("land coordinator already finished")
		}
		swept = true
		l.runWorktreeCollection(ctx)
		if _, err := os.Stat(wt); err != nil {
			t.Errorf("worktree collection lost %s during settlement: %v", id, err)
		}
		if _, err := os.Stat(sibling); !os.IsNotExist(err) {
			t.Errorf("idle sibling worktree not collected: %v", err)
		}
		return probe(path, id, here)
	}
	var result LoopResult
	l.scanAndLand(ctx, &result)
	if stop, err := l.drainCompletions(ctx, &result); err != nil || stop != "" || result.Landed != 1 {
		t.Fatalf("land completion: stop=%q err=%v landed=%d", stop, err, result.Landed)
	}
	if !swept {
		t.Fatal("did not sweep while settling")
	}
	if _, err := os.Stat(wt); err != nil {
		t.Fatalf("worktree gone before post-settlement sweep: %v", err)
	}
	next := l.cfg.Now().Add(dirgc.DefaultPeriodicInterval)
	l.cfg.Now = func() time.Time { return next }
	l.runWorktreeCollection(ctx)
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Errorf("settled worktree not collected: %v", err)
	}
}

func TestDirGCGatedCandidateHandoff(t *testing.T) {
	for _, schedule := range []string{"manual", "periodic"} {
		t.Run(schedule, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a")
			l.cfg.ItemWorktrees = true
			steps := &paritySteps{t: t, f: f, now: l.cfg.Now}
			l.cfg.Steps = steps
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			p := mustPlan(t, l)[0]
			req := p.decision.RunRequest
			if req == nil || req.LaneID != "item-a" {
				t.Fatalf("expected item lane: %+v", p.decision)
			}
			if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
				t.Fatalf("applyPlan: %v / %v", ok, err)
			}
			wt := l.laneTarget(req.LaneID)
			branch := LaneBranch(l.cfg.LaneRoot, req.LaneID)
			runGit(t, f.root, "worktree", "add", "-b", branch, wt, base)
			seedRunRecordFiles(t, f.root, l.laneDirPath(req.LaneID), req.RunID, "", base)
			if _, _, err := steps.Run(ctx, *req); err != nil {
				t.Fatal(err)
			}
			head := runGit(t, wt, "rev-parse", "HEAD")
			// Drive settlement and the independent gate without publishing any candidate events by hand.
			l.gateLand.Gate.Active = true
			var result LoopResult
			if stop, err := l.pass(ctx, &result); stop != "" || err != nil {
				t.Fatalf("settle: %s / %v", stop, err)
			}
			drainOwned(t, l, &result)
			l.scanAndGate(ctx, &result)
			l.examinations.Wait()
			if stop, err := l.drainCompletions(ctx, &result); stop != "" || err != nil {
				t.Fatalf("gate: %s / %v", stop, err)
			}
			if n := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind = ?`, candidateGatedKind); n != 1 {
				t.Fatalf("gated=%d result=%+v pending=%+v", n, result, pendingForTest(t, f, req.ItemID))
			}
			if state, id := readLaneLease(t, f, req.LaneID); state != "idle" || id != "" {
				t.Fatalf("gate left lease %s/%s", state, id)
			}
			if status := runGit(t, wt, "status", "--porcelain"); status != "" {
				t.Fatalf("dirty: %s", status)
			}
			_, sibling, _, _, _ := stageFixtureItemDir(t, f, "item-b", "run-b")
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := item.Close(ctx, tx, "item-b", "done elsewhere", "owner", l.cfg.Now())
				return err
			})
			w := pendingForTest(t, f, req.ItemID)
			if c := w.Candidate; c == nil || c.Worktree != wt || c.HeadSHA != head || !w.Gated || w.LaneReleased || w.NeedsStage {
				t.Fatalf("expected checkout-dependent gated candidate: %+v", w)
			}
			periodicGC := func() {
				next := l.cfg.Now().Add(dirgc.DefaultPeriodicInterval)
				l.cfg.Now = func() time.Time { return next }
				l.runWorktreeCollection(ctx)
			}
			if schedule == "periodic" {
				periodicGC()
			} else {
				rep, err := dirgc.Run(ctx, PendingCheckoutLanes, dirgc.Options{
					Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Now: l.cfg.Now(),
					HasLiveProcess: l.liveChildProcessChecker(),
				})
				if err != nil || len(rep.Errors) != 0 {
					t.Fatalf("manual GC: %v report=%+v", err, rep)
				}
			}
			if _, err := os.Stat(sibling); !os.IsNotExist(err) {
				t.Fatalf("idle sibling not collected: %v", err)
			}
			if _, err := os.Stat(wt); err != nil {
				t.Fatalf("GC lost gated checkout: %v", err)
			}
			steps.onLanded = func(string) { runGit(t, f.root, "update-ref", GreenRef, "HEAD") }
			l.scanAndLand(ctx, &result)
			if stop, err := l.drainCompletions(ctx, &result); err != nil || stop != "" || result.Landed != 1 {
				t.Fatalf("land completion: stop=%q err=%v landed=%d", stop, err, result.Landed)
			}
			if n := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind = ?`, candidateGatedKind); n != 1 {
				t.Fatalf("gated %d times", n)
			}
			if n := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind = ?`, candidateStagedKind); n != 0 {
				t.Fatalf("restaged %d times", n)
			}
			periodicGC()
			if _, err := os.Stat(wt); !os.IsNotExist(err) {
				t.Fatalf("settled checkout not collected: %v", err)
			}
		})
	}
}
