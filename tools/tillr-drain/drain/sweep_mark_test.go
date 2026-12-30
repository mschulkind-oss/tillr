package drain

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/dirgc"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// Unchanged fallback ticks must poll timer-sensitive work without reopening
// broad history and fault scans, while store or ref changes must resweep at once.
func TestTrunkProofStepSkipsUnchangedTicksAndRunsOnChange(t *testing.T) {
	f, l := passFixture(t, "sweep-a")
	ctx := context.Background()
	now := l.cfg.Now().UTC()
	l.cfg.Now = func() time.Time { return now }
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, true); err != nil {
		t.Fatal(err)
	}

	acquittalScans, staleBaseScans, splitScans := 0, 0, 0
	releaseTrunkHydratedRows = func(int) { acquittalScans++ }
	restageHeldStaleBasesScan = func() { staleBaseScans++ }
	releaseSplitStatementSettleFaultsScan = func() { splitScans++ }
	defer func() {
		releaseTrunkHydratedRows = nil
		restageHeldStaleBasesScan = nil
		releaseSplitStatementSettleFaultsScan = nil
	}()

	assertNoBroadReads := func(t *testing.T, pressure store.QueryPressureSnapshot) {
		t.Helper()
		for _, stmt := range pressure.Statements {
			sql := strings.ToLower(stmt.SQL)
			if strings.Contains(sql, "from item_faults") ||
				strings.Contains(sql, "select item_id, state from items where state") ||
				strings.Contains(sql, "select payload from events where kind = ? order by seq") {
				t.Fatalf("unchanged fallback tick reopened broad history/fault read: %s", stmt.SQL)
			}
		}
	}
	assertBroadReads := func(t *testing.T, beforeAcquittals, beforeStale, beforeSplit int) {
		t.Helper()
		if acquittalScans <= beforeAcquittals || staleBaseScans <= beforeStale || splitScans <= beforeSplit {
			t.Fatalf("changed trunk tick did not rerun broad scans: acquittals=%d stale=%d split=%d (before %d/%d/%d)",
				acquittalScans, staleBaseScans, splitScans, beforeAcquittals, beforeStale, beforeSplit)
		}
	}

	for i := 0; i < 3; i++ {
		now = now.Add(DefaultFallbackPollInterval + time.Second)
		capture := store.StartQueryPressureCapture()
		if err := l.runTrunkProofStep(ctx, &LoopResult{}, false); err != nil {
			t.Fatal(err)
		}
		pressure := capture.Stop()
		assertNoBroadReads(t, pressure)
		if acquittalScans != 0 || staleBaseScans != 0 || splitScans != 0 {
			t.Fatalf("unchanged tick ran broad scans: acquittals=%d stale=%d split=%d", acquittalScans, staleBaseScans, splitScans)
		}
	}

	beforeAcquittals, beforeStale, beforeSplit := acquittalScans, staleBaseScans, splitScans
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(99999, 'fixture.changed', 'item', 'sweep-a', '{}')`)
		return err
	})
	capture := store.StartQueryPressureCapture()
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, false); err != nil {
		t.Fatal(err)
	}
	capture.Stop()
	assertBroadReads(t, beforeAcquittals, beforeStale, beforeSplit)

	beforeAcquittals, beforeStale, beforeSplit = acquittalScans, staleBaseScans, splitScans
	now = now.Add(2 * DefaultFallbackPollInterval)
	capture = store.StartQueryPressureCapture()
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, false); err != nil {
		t.Fatal(err)
	}
	assertNoBroadReads(t, capture.Stop())
	if acquittalScans != beforeAcquittals || staleBaseScans != beforeStale || splitScans != beforeSplit {
		t.Fatal("unchanged post-event tick ran another broad scan")
	}

	beforeAcquittals, beforeStale, beforeSplit = acquittalScans, staleBaseScans, splitScans
	heavyCommit(t, f.root, "sweep-ref-change")
	capture = store.StartQueryPressureCapture()
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, false); err != nil {
		t.Fatal(err)
	}
	capture.Stop()
	assertBroadReads(t, beforeAcquittals, beforeStale, beforeSplit)
}

func TestSweepMarkDoesNotAdvanceOnFailedSweepRead(t *testing.T) {
	f, l := passFixture(t, "sweep-read-failed")
	ctx := context.Background()
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, true); err != nil {
		t.Fatal(err)
	}
	before := l.actors.TrunkSweep
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(99999, 'fixture.changed', 'item', 'sweep-read-failed', '{}')`)
		return err
	})

	root := l.cfg.Root
	l.cfg.Root = t.TempDir()
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, false); err == nil {
		t.Fatal("runTrunkProofStep unexpectedly succeeded with unreadable git refs")
	}
	l.cfg.Root = root
	if got := l.actors.TrunkSweep; got != before {
		t.Fatalf("failed sweep advanced mark: got %+v want %+v", got, before)
	}
}

func TestSplitStatementSettleFaultsSkipsPendingHistoryWithoutMatchingFaults(t *testing.T) {
	_, l := passFixture(t, "split-sweep-a")
	capture := store.StartQueryPressureCapture()
	if err := l.releaseSplitStatementSettleFaults(context.Background()); err != nil {
		t.Fatal(err)
	}
	pressure := capture.Stop()
	for _, stmt := range pressure.Statements {
		if strings.HasPrefix(strings.ToLower(stmt.SQL), "select payload from events where kind = ? order by seq") {
			t.Fatalf("split settle check loaded pending history with no matching faults: %s", stmt.SQL)
		}
	}
}

func TestGCStepModeSkipsUnchangedStoreAndRunsOnSeqOrFallback(t *testing.T) {
	f, l := passFixture(t, "gc-sweep-a")
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	l.cfg.Now = func() time.Time { return now }
	if err := l.runGCStepMode(ctx, &LoopResult{}, nil, true); err != nil {
		t.Fatal(err)
	}

	capture := store.StartQueryPressureCapture()
	if err := l.runGCStepMode(ctx, &LoopResult{}, nil, true); err != nil {
		t.Fatal(err)
	}
	unchanged := capture.Stop()
	if unchanged.Queries > 3 {
		t.Fatalf("unchanged GC tick issued %d queries, want at most 3", unchanged.Queries)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(99999, 'fixture.changed', 'item', 'gc-sweep-a', '{}')`)
		return err
	})
	capture = store.StartQueryPressureCapture()
	if err := l.runGCStepMode(ctx, &LoopResult{}, nil, true); err != nil {
		t.Fatal(err)
	}
	advanced := capture.Stop()
	if advanced.Queries <= unchanged.Queries*4 {
		t.Fatalf("advanced store GC tick issued %d queries, want a full sweep above unchanged %d", advanced.Queries, unchanged.Queries)
	}

	now = now.Add(gcSweepFallbackInterval - time.Second)
	capture = store.StartQueryPressureCapture()
	if err := l.runGCStepMode(ctx, &LoopResult{}, nil, true); err != nil {
		t.Fatal(err)
	}
	beforeFallback := capture.Stop()
	if beforeFallback.Queries > 3 {
		t.Fatalf("GC tick issued %d queries before the 120s fallback, want the unchanged-store skip", beforeFallback.Queries)
	}

	now = now.Add(time.Second)
	capture = store.StartQueryPressureCapture()
	if err := l.runGCStepMode(ctx, &LoopResult{}, nil, true); err != nil {
		t.Fatal(err)
	}
	fallback := capture.Stop()
	if fallback.Queries <= unchanged.Queries*4 {
		t.Fatalf("120s fallback GC tick issued %d queries, want a full sweep above unchanged %d", fallback.Queries, unchanged.Queries)
	}
}

func TestReconcileLandingCallsSkipsUnchangedAndReactsToInputs(t *testing.T) {
	f, l := passFixture(t, "landing-reconcile-sweep")
	ctx := context.Background()
	if err := l.reconcileLandingCallsForced(ctx); err != nil {
		t.Fatal(err)
	}

	capture := store.StartQueryPressureCapture()
	if err := l.reconcileLandingCalls(ctx); err != nil {
		t.Fatal(err)
	}
	unchanged := capture.Stop()

	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendLandingCallEvent(tx, callOffered, "landing-reconcile-sweep-call", landingCall{landingOffer: landingOffer{CallID: "landing-reconcile-sweep-call", Tool: "land"}, ItemID: "landing-reconcile-sweep", RunID: "landing-reconcile-run"}, l.cfg.Now().UTC())
	})
	capture = store.StartQueryPressureCapture()
	if err := l.reconcileLandingCalls(ctx); err != nil {
		t.Fatal(err)
	}
	decision := capture.Stop()
	if decision.Queries <= unchanged.Queries {
		t.Fatalf("landing decision issued %d queries, want above unchanged %d", decision.Queries, unchanged.Queries)
	}

	capture = store.StartQueryPressureCapture()
	if err := l.reconcileLandingCalls(ctx); err != nil {
		t.Fatal(err)
	}
	afterDecision := capture.Stop()
	if afterDecision.Queries > 8 {
		t.Fatalf("unchanged reconcile after decision issued %d queries, want marked short-circuit", afterDecision.Queries)
	}

	heavyCommit(t, f.root, "trunk-advance")
	capture = store.StartQueryPressureCapture()
	if err := l.reconcileLandingCalls(ctx); err != nil {
		t.Fatal(err)
	}
	trunkAdvance := capture.Stop()
	if trunkAdvance.Queries <= afterDecision.Queries {
		t.Fatalf("trunk advance issued %d queries, want above unchanged %d", trunkAdvance.Queries, afterDecision.Queries)
	}

	capture = store.StartQueryPressureCapture()
	if err := l.reconcileLandingCallsForced(ctx); err != nil {
		t.Fatal(err)
	}
	restart := capture.Stop()
	if restart.Queries <= afterDecision.Queries {
		t.Fatalf("fresh restart reconcile issued %d queries, want full reconcile above unchanged %d", restart.Queries, afterDecision.Queries)
	}
}

func TestReconcileLandingCallsIgnoresHeavyProgressButReactToCompletion(t *testing.T) {
	f, l := passFixture(t, "landing-heavy-progress")
	ctx := context.Background()
	if err := l.reconcileLandingCallsForced(ctx); err != nil {
		t.Fatal(err)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(99999, 'drain.heavy-progress', 'trunk', 'tip1', '{"phase":"progress","outcome":"running"}')`)
		return err
	})
	capture := store.StartQueryPressureCapture()
	if err := l.reconcileLandingCalls(ctx); err != nil {
		t.Fatal(err)
	}
	progress := capture.Stop()
	if progress.Queries > 8 {
		t.Fatalf("heavy progress issued %d queries, want landing reconcile short-circuit", progress.Queries)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(100000, 'drain.heavy-progress', 'trunk', 'tip1', '{"phase":"ended","outcome":"green"}')`)
		return err
	})
	capture = store.StartQueryPressureCapture()
	if err := l.reconcileLandingCalls(ctx); err != nil {
		t.Fatal(err)
	}
	completion := capture.Stop()
	if completion.Queries <= progress.Queries {
		t.Fatalf("heavy completion issued %d queries, want above progress %d", completion.Queries, progress.Queries)
	}
}

func TestSweepMarksIgnoreActorNoiseButKeepPlannerQuotaWake(t *testing.T) {
	f, l := passFixture(t, "sweep-actor-noise")
	ctx := context.Background()
	l.cfg.ExitWhenDrained = false
	now := l.cfg.Now().UTC()
	l.setIdleState(l.captureIdleState(ctx, []Decision{{Action: ActionHold, Reason: ReasonBlocked}}, now))
	if l.idleState == nil {
		t.Fatal("could not capture idle state")
	}
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, true); err != nil {
		t.Fatal(err)
	}
	if err := l.runGCStepMode(ctx, &LoopResult{}, nil, true); err != nil {
		t.Fatal(err)
	}
	trunkMark := l.actors.TrunkSweep
	gcMark := l.actors.GCSweep

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO backend_windows(backend,kind,fraction,status,reset_at,run_id,closure_state) VALUES('fixture','weekly',1,'rejected',?,'refused-window','closed')`, now.Add(time.Hour).UnixMilli()); err != nil {
			return err
		}
		for _, ev := range []struct{ kind, objectType string }{
			{quotaUpdatedKind, "backend"},
			{"whale.duty.decided", "whale-duty"},
			{CheckpointNotRestartedKind, "session"},
		} {
			if _, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(99999, ?, ?, 'actor-noise', '{}')`, ev.kind, ev.objectType); err != nil {
				return err
			}
		}
		return nil
	})

	appendIdleActorNoise(t, f)

	if isIdleTelemetryEvent(quotaUpdatedKind, "backend") {
		t.Fatal("quota updates became global idle telemetry; planner/admission would miss quota changes")
	}
	if l.idleUnchanged(ctx, now) {
		t.Fatal("planner idle predicate ignored effective drain.quota-updated event")
	}
	if l.trunkProofShouldScan(ctx) {
		t.Fatal("trunk-proof shouldScan accepted actor noise")
	}
	if !l.gcIdleFallbackUnchanged(ctx) {
		t.Fatal("GC shouldScan accepted actor noise")
	}
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, false); err != nil {
		t.Fatal(err)
	}
	if err := l.runGCStepMode(ctx, &LoopResult{}, nil, true); err != nil {
		t.Fatal(err)
	}
	if got := l.actors.TrunkSweep; got != trunkMark {
		t.Fatalf("trunk sweep mark advanced across actor noise: got %+v want %+v", got, trunkMark)
	}
	if got := l.actors.GCSweep; got != gcMark {
		t.Fatalf("GC sweep mark advanced across actor noise: got %+v want %+v", got, gcMark)
	}
}

func TestSweepMarksAdvanceForTrunkLandingLaneAndRunInputs(t *testing.T) {
	f, l := passFixture(t, "sweep-real-input")
	ctx := context.Background()
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, true); err != nil {
		t.Fatal(err)
	}
	if err := l.runGCStepMode(ctx, &LoopResult{}, nil, true); err != nil {
		t.Fatal(err)
	}

	heavyCommit(t, f.root, "sweep-real-trunk")
	if !l.trunkProofShouldScan(ctx) {
		t.Fatal("trunk-proof shouldScan ignored a real trunk move")
	}
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, false); err != nil {
		t.Fatal(err)
	}
	if l.actors.TrunkSweep.Trunk == "" {
		t.Fatal("trunk sweep did not record the moved trunk")
	}

	beforeCall := l.actors.LandingCallSweep.ActionSeq
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendLandingCallEvent(tx, callOffered, "sweep-real-call", landingCall{landingOffer: landingOffer{CallID: "sweep-real-call", Tool: "land"}, ItemID: "sweep-real-input", RunID: "sweep-real-run"}, l.cfg.Now().UTC())
	})
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, false); err != nil {
		t.Fatal(err)
	}
	if l.actors.LandingCallSweep.ActionSeq <= beforeCall {
		t.Fatal("landing-call reconciliation did not advance for a real call event")
	}

	beforeGC := l.actors.GCSweep.Seq
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(99999, 'run.allocate', 'lane', 'sweep-real-lane', '{}')`)
		return err
	})
	if l.gcIdleFallbackUnchanged(ctx) {
		t.Fatal("GC shouldScan ignored a real lane/run event")
	}
	if err := l.runGCStepMode(ctx, &LoopResult{}, nil, true); err != nil {
		t.Fatal(err)
	}
	if l.actors.GCSweep.Seq <= beforeGC {
		t.Fatal("GC sweep did not advance for a real lane/run input")
	}
}

func TestTrunkProofStepSkipsUnchangedAndReusesConflictCache(t *testing.T) {
	f, l := passFixture(t, "conflict-cache-trunk")
	ctx := context.Background()
	at := l.cfg.Now().UTC()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for i := range 40 {
			c := item.Conflict{
				ConflictID: fmt.Sprintf("conflict-%02d", i), ItemID: "conflict-cache-trunk",
				RunID: "run-conflict-cache", Text: "fixture", WaitingOn: "design", Status: "raised",
			}
			if err := item.RecordConflict(tx, c, at.Add(time.Duration(i)*time.Second)); err != nil {
				return err
			}
		}
		return nil
	})
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, true); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(99999, 'fixture.changed', 'item', 'conflict-cache-trunk', '{}')`)
		return err
	})

	capture := store.StartQueryPressureCapture()
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, false); err != nil {
		t.Fatal(err)
	}
	pressure := capture.Stop()
	for _, stmt := range pressure.Statements {
		if strings.HasPrefix(stmt.SQL, "select payload from events where kind = ? order by seq") {
			t.Fatalf("trunk housekeeping reran a full conflict fold: executions=%d rows=%d", stmt.Executions, stmt.Rows)
		}
	}
}

func TestGCActorReapsExaminationLeaseAfterOwnerDies(t *testing.T) {
	ctx := t.Context()
	f, l, work := obstacleFixture(t, &obstacleSteps{}, "item-a")
	d := work.Decision
	runID := d.RunRequest.RunID
	base := l.cfg.Now()
	var elapsed atomic.Int64
	l.cfg.Now = func() time.Time { return base.Add(time.Duration(elapsed.Load())) }

	cmd := exec.CommandContext(ctx, "sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	owner, err := currentLoopOwner()
	if err != nil {
		t.Fatal(err)
	}
	owner.PID = cmd.Process.Pid
	owner.Start, err = run.ProcessStart(owner.PID)
	if err != nil || owner.Start == "" {
		t.Fatalf("read examiner process start: %q, %v", owner.Start, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		stamp := base.Format(time.RFC3339)
		if err := applyTerminal(tx, run.Record{RunID: runID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: stamp, FinishedAt: stamp, EndCause: run.EndNormalExit, ArtifactRefs: []run.ArtifactRef{}}); err != nil {
			return err
		}
		if err := appendEffect(tx, examinationClaimedKind, runID, owner, base); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE lanes SET state=?, retention_state=?, run_id=?, leased_until=NULL WHERE lane_id=?`, run.LaneStateLeased, run.LaneRetentionLeased, runID, d.LaneID)
		return err
	})

	tick := make(chan time.Time)
	armed := make(chan struct{}, 1)
	l.actors.GC.Timer = func(time.Duration) (<-chan time.Time, func()) {
		select {
		case armed <- struct{}{}:
		default:
		}
		return tick, func() {}
	}
	awaitTimer := func() {
		t.Helper()
		select {
		case <-armed:
		case <-time.After(5 * time.Second):
			t.Fatal("GC actor did not arm its timer")
		}
	}
	stop := l.startGCActor(ctx, &LoopResult{})
	defer stop()
	awaitTimer()
	if holder := laneHolder(t, f, d.LaneID); holder != runID {
		t.Fatalf("startup sweep did not preserve live examiner's lease: %q", holder)
	}

	// The examiner dies after startup and writes no store event. Only the
	// steady-state fallback may discover the death and release its lease.
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	elapsed.Store(int64(gcSweepFallbackInterval))
	select {
	case tick <- l.cfg.Now():
	case <-time.After(5 * time.Second):
		t.Fatal("GC actor did not take its fallback tick")
	}
	awaitTimer()
	fixtureRead(t, f, func(r *store.Reader) error {
		works, err := readPending(r)
		if err != nil {
			return err
		}
		w := works[d.ItemID]
		if w == nil || w.Examining || w.Examiner != nil || w.Done {
			t.Fatal("GC did not release the dead examination claim for settlement")
		}
		return nil
	})
	// Until settlement preserves the terminal result, the run keeps its lane.
	// The scheduling pass must offer settlement on that lane, not hold on no-lane.
	if holder := laneHolder(t, f, d.LaneID); holder != runID {
		t.Fatalf("GC released lane before preserving the run: holder = %q", holder)
	}
	l.actors.Active.Store(true)
	if got := planFor(t, l, d.ItemID); got.Action != ActionSettle || got.LaneID != d.LaneID || got.RunRequest == nil || got.RunRequest.RunID != runID {
		t.Fatalf("plan action=%q reason=%q lane=%q, want settlement of %s on %s", got.Action, got.Reason, got.LaneID, runID, d.LaneID)
	}
}

func TestGCActorSkipsWorktreeCollectionAcrossIdleFallbackAndQuotaUpdates(t *testing.T) {
	f, l := passFixture(t, "gc-idle")
	ctx := t.Context()
	l.cfg.ItemWorktrees = true
	base := l.cfg.Now()
	var elapsed atomic.Int64
	l.cfg.Now = func() time.Time { return base.Add(time.Duration(elapsed.Load())) }

	retained := filepath.Join(drainmodel.LoopDir(f.root), "run-aging-into-retention")
	if err := os.MkdirAll(retained, 0o755); err != nil {
		t.Fatal(err)
	}
	mtime := base.Add(-dirgc.DefaultRetainAge + dirgc.DefaultPeriodicInterval/2)
	if err := os.Chtimes(retained, mtime, mtime); err != nil {
		t.Fatal(err)
	}

	var scans atomic.Int64
	hook := func() { scans.Add(1) }
	collectIdleWorktreesScanHook.Store(&hook)
	defer collectIdleWorktreesScanHook.Store(nil)

	tick := make(chan time.Time)
	armed := make(chan struct{}, 1)
	l.actors.GC.Timer = func(time.Duration) (<-chan time.Time, func()) {
		armed <- struct{}{}
		return tick, func() {}
	}
	awaitTimer := func() {
		t.Helper()
		select {
		case <-armed:
		case <-time.After(5 * time.Second):
			t.Fatal("GC actor did not arm its timer")
		}
	}
	stop := l.startGCActor(ctx, &LoopResult{})
	defer stop()
	awaitTimer()
	if scans.Load() == 0 {
		t.Fatal("startup did not collect worktrees")
	}
	advance := func(d time.Duration) {
		t.Helper()
		elapsed.Add(int64(d))
		select {
		case tick <- l.cfg.Now():
		case <-time.After(5 * time.Second):
			t.Fatal("GC actor did not take its tick")
		}
		awaitTimer()
	}
	// Allow any startup events to settle before checking the steady state.
	advance(time.Second)
	steady := scans.Load()
	appendEvent := func(kind, objectType, id string) {
		t.Helper()
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: kind, ObjectType: objectType, ObjectID: &id, At: l.cfg.Now(), Payload: []byte(`{}`)})
			return err
		})
	}
	appendEvent(quotaUpdatedKind, "backend", "fixture")
	advance(time.Second)
	if got := scans.Load(); got != steady {
		t.Errorf("quota-only tick ran %d extra collections", got-steady)
	}
	advance(5*time.Minute + 5*time.Second)
	if got := scans.Load(); got != steady {
		t.Errorf("unchanged idle fallback ran %d extra collections", got-steady)
	}
	if _, err := os.Stat(retained); err != nil {
		t.Fatalf("unexpired run directory was not retained: %v", err)
	}
	advance(dirgc.DefaultPeriodicInterval)
	if _, err := os.Stat(retained); !os.IsNotExist(err) {
		t.Errorf("expired run directory survived hourly retention: %v", err)
	}
	if got := scans.Load(); got != steady {
		t.Errorf("hourly directory retention ran %d extra item-worktree collections", got-steady)
	}
	before := scans.Load()
	appendEvent("item.update", "item", "gc-idle")
	advance(time.Second)
	if got := scans.Load(); got <= before {
		t.Error("item update did not trigger worktree collection")
	}
	before = scans.Load()
	l.noteLaneWrite("gc-idle")
	advance(time.Second)
	if got := scans.Load(); got <= before {
		t.Error("local lane write did not trigger worktree collection")
	}
}

func appendIdleActorNoise(t *testing.T, f refusalLoopFixture) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, ev := range []struct{ kind, objectType string }{
			{LoopPassKind, "session"}, {quotaUpdatedKind, "backend"},
			{"watch.alert.opened", "alert"}, {"perf.pressure.breach", "session"},
		} {
			if _, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(99999,?,?,'idle-noise','{}')`, ev.kind, ev.objectType); err != nil {
				return err
			}
		}
		return nil
	})
}

func TestRecheckLaneChildrenIgnoresIdleActorNoise(t *testing.T) {
	f, l := passFixture(t, "idle-children")
	now := l.cfg.Now()
	l.cfg.Now = func() time.Time { return now }
	if err := l.recheckLaneChildren(t.Context()); err != nil {
		t.Fatal(err)
	}
	before := l.actors.LaneChildren.CheckedAt
	if before.IsZero() {
		t.Fatal("initial idle child scan did not record its mark")
	}
	appendIdleActorNoise(t, f)
	now = now.Add(time.Minute)
	if err := l.recheckLaneChildren(t.Context()); err != nil {
		t.Fatal(err)
	}
	if l.actors.LaneChildren.CheckedAt != before {
		t.Fatal("idle advisories reopened the lane-child scan")
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(99999,'run.allocate','lane','slot-1','{}')`)
		return err
	})
	if err := l.recheckLaneChildren(t.Context()); err != nil {
		t.Fatal(err)
	}
	if l.actors.LaneChildren.CheckedAt != now.UTC() {
		t.Fatal("lane event did not wake the lane-child scan")
	}
}

func TestPeriodicDirGCIgnoresIdleActorNoise(t *testing.T) {
	f, l := passFixture(t, "idle-dirgc")
	now := l.cfg.Now()
	l.cfg.Now = func() time.Time { return now }
	l.runPeriodicDirGC(t.Context())
	before := l.actors.DirGC.LastSweep
	appendIdleActorNoise(t, f)
	now = now.Add(time.Minute)
	l.runPeriodicDirGC(t.Context())
	if l.actors.DirGC.LastSweep != before {
		t.Fatal("idle advisories reopened directory retention")
	}
}

func TestGCStepModeSkipsRefPruneAcrossIdleFallback(t *testing.T) {
	f, l := passFixture(t, "idle-ref-prune")
	now := l.cfg.Now()
	l.cfg.Now = func() time.Time { return now }
	if err := l.runGCStep(t.Context(), &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	appendIdleActorNoise(t, f)
	now = now.Add(gcSweepFallbackInterval)
	reads := 0
	readPreserved := ReadPreservedWork
	ReadPreservedWork = func(r *store.Reader) ([]PreservedWork, error) {
		reads++
		return readPreserved(r)
	}
	t.Cleanup(func() { ReadPreservedWork = readPreserved })
	if err := l.runGCStep(t.Context(), &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if reads != 0 {
		t.Fatalf("unchanged idle fallback replayed ref history %d times", reads)
	}
	runGit(t, f.root, "update-ref", "refs/tillr/runs/changed-without-event", "HEAD")
	now = now.Add(gcSweepFallbackInterval)
	if err := l.runGCStep(t.Context(), &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if reads == 0 {
		t.Fatal("an out-of-band ref change did not reopen pruning")
	}
}

func TestTrunkProofStepSkipsIdleHeavyAdmissionAtGreen(t *testing.T) {
	f, l := passFixture(t, "idle-heavy-proof")
	l.gatePolicy.LandingStrategy = "after-merge"
	l.cfg.Steps = heavyTestSteps{judge: func(context.Context, string, string) ([]HeavyCheck, error) {
		return nil, fmt.Errorf("unexpected proof of an already-green tip")
	}}
	runGit(t, f.root, "update-ref", GreenRef, "HEAD")
	if err := l.runTrunkProofStep(t.Context(), &LoopResult{}, true); err != nil {
		t.Fatal(err)
	}
	appendIdleActorNoise(t, f)
	capture := store.StartQueryPressureCapture()
	err := l.runTrunkProofStep(t.Context(), &LoopResult{}, false)
	pressure := capture.Stop()
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range pressure.Statements {
		if strings.Contains(stmt.SQL, "FROM events WHERE kind='drain.heavy-fault'") {
			t.Fatalf("unchanged green tip reopened heavy admission history: %s", stmt.SQL)
		}
	}
}

func TestHeavyFaultOpenDoesNotReadUnrelatedAlarms(t *testing.T) {
	f, l := passFixture(t, "idle-unproved")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(99999,?,'commit','test-tip','{}')`, HeavyFaultKind)
		return err
	})
	capture := store.StartQueryPressureCapture()
	open := l.heavyFaultOpen(t.Context())
	pressure := capture.Stop()
	if !open {
		t.Fatal("heavy fault did not open")
	}
	if pressure.Queries > 3 {
		t.Fatalf("heavy admission issued %d queries to read one alarm", pressure.Queries)
	}
}
