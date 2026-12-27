package drain

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// An unchanged trunk tick must not rerun the housekeeping sweep, and a store
// change must run it again on the same tick.
func TestTrunkProofStepSkipsUnchangedTicksAndRunsOnChange(t *testing.T) {
	f, l := passFixture(t, "sweep-a")
	ctx := context.Background()
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, true); err != nil {
		t.Fatal(err)
	}

	capture := store.StartQueryPressureCapture()
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, false); err != nil {
		t.Fatal(err)
	}
	unchanged := capture.Stop()
	if unchanged.Queries > 4 {
		t.Fatalf("unchanged trunk tick issued %d queries, want at most 4 (sweep skipped)", unchanged.Queries)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(99999, 'fixture.changed', 'item', 'sweep-a', '{}')`)
		return err
	})
	capture = store.StartQueryPressureCapture()
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, false); err != nil {
		t.Fatal(err)
	}
	changed := capture.Stop()
	if changed.Queries <= unchanged.Queries*4 {
		t.Fatalf("changed trunk tick issued %d queries, want a full sweep well above unchanged %d", changed.Queries, unchanged.Queries)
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
