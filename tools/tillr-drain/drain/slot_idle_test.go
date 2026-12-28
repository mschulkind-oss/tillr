package drain

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/aimd"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// latestSlotIdleSample reads the newest slot-idle sample from telemetry.db beside storePath.
func latestSlotIdleSample(t *testing.T, ctx context.Context, storePath string) telemetrydb.Sample {
	t.Helper()
	r, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(storePath))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	samples, err := r.ReadWindow(ctx, 0, math.MaxInt64, SlotIdleKind, SlotIdleClearedKind)
	if err != nil || len(samples) == 0 {
		t.Fatalf("slot-idle samples = (%d, %v), want at least one", len(samples), err)
	}
	return samples[len(samples)-1]
}

func TestObserveSlotIdleUsesWorkerSlotAccounting(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-ready")
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	// 0 active ordinary agents (limit 2 -> 2 free slots), 1 ready item waiting in queued position.
	waitingPlan := plannedApplication{
		decision: Decision{
			ItemID:   "item-ready",
			Action:   ActionHold,
			Reason:   ReasonWorktreeBound,
			Position: "queued",
		},
	}
	if err := l.observeSlotIdle(ctx, []plannedApplication{waitingPlan}, at); err != nil {
		t.Fatal(err)
	}

	sample := latestSlotIdleSample(t, ctx, f.storePath)
	if sample.Kind != SlotIdleKind {
		t.Fatalf("latest sample kind = %q, want %q", sample.Kind, SlotIdleKind)
	}
	var fact SlotIdleFact
	if err := json.Unmarshal(sample.Payload, &fact); err != nil {
		t.Fatal(err)
	}
	if fact.FreeSlots != 2 || fact.SlotLimit != 2 || fact.ActiveSlots != 0 || len(fact.ReadyItems) != 1 || fact.ReadyItems[0] != "item-ready" {
		t.Fatalf("SlotIdleFact = %+v, want free=2 limit=2 active=0 ready=[item-ready]", fact)
	}

	// Now clear when no ready item waits.
	if err := l.observeSlotIdle(ctx, nil, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if kind := latestSlotIdleSample(t, ctx, f.storePath).Kind; kind != SlotIdleClearedKind {
		t.Fatalf("latest sample kind after clear = %q, want %q", kind, SlotIdleClearedKind)
	}

	// Negative: no slot-idle event reached state.db.
	rd, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	var n int
	if err := rd.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind IN (?, ?)`, SlotIdleKind, SlotIdleClearedKind).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("state.db slot-idle events = %d, want 0", n)
	}
}

func TestObserveSlotIdleRespectsAIMDEffectiveLimit(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-ready")
	l.cfg.Lanes = []string{"lane-1", "lane-2", "lane-3", "lane-4"}
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	ctrl := aimd.NewController(aimd.DefaultConfig())
	ctrl.UpdateWithFloor(at, 1, 1, aimd.Signals{})
	l.scale.mu.Lock()
	l.scale.aimd = ctrl
	l.scale.mu.Unlock()

	waitingPlan := plannedApplication{
		decision: Decision{
			ItemID:   "item-ready",
			Action:   ActionHold,
			Reason:   ReasonAgentLimit,
			Position: "queued",
		},
	}
	if err := l.observeSlotIdle(ctx, []plannedApplication{waitingPlan}, at); err != nil {
		t.Fatal(err)
	}
	sample := latestSlotIdleSample(t, ctx, f.storePath)
	if sample.Kind != SlotIdleKind {
		t.Fatalf("latest sample kind = %q, want %q", sample.Kind, SlotIdleKind)
	}
	var fact SlotIdleFact
	if err := json.Unmarshal(sample.Payload, &fact); err != nil {
		t.Fatal(err)
	}
	if fact.SlotLimit != 1 || fact.FreeSlots != 1 {
		t.Fatalf("SlotIdleFact under AIMD target=1 = %+v, want SlotLimit=1 FreeSlots=1 (not ceiling 4)", fact)
	}

	// When AIMD backs off to 0 (matching 0 active slots), observeSlotIdle must clear instead of alerting.
	zeroFloor := 0
	l.scale.minLanes.Store(&zeroFloor)
	ctrl.UpdateWithFloor(at.Add(time.Minute), 0, 0, aimd.Signals{})
	if err := l.observeSlotIdle(ctx, []plannedApplication{waitingPlan}, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	cleared := latestSlotIdleSample(t, ctx, f.storePath)
	if cleared.Kind != SlotIdleClearedKind {
		t.Fatalf("latest sample kind when AIMD=0 = %q, want %q", cleared.Kind, SlotIdleClearedKind)
	}
	var clearedFact SlotIdleFact
	if err := json.Unmarshal(cleared.Payload, &clearedFact); err != nil {
		t.Fatal(err)
	}
	if clearedFact.SlotLimit != 0 || clearedFact.FreeSlots != 0 {
		t.Fatalf("cleared SlotIdleFact = %+v, want SlotLimit=0 FreeSlots=0", clearedFact)
	}
}

func TestObserveSlotIdleDiskWaitFollowsActiveWorkerAndOtherReasons(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-ready", "item-other")
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	const holder, runID = "item-holder", "run-holder"
	stageFixtureItemDir(t, f, holder, runID)
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	pid := os.Getpid()
	start, err := run.ProcessStart(pid)
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE runs SET state='running', started_at=?, finished_at=0, runner_pid=?, runner_start=? WHERE run_id=?`, at.UnixMilli(), pid, start, runID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE lanes SET state='leased', retention_state='leased', run_id=? WHERE lane_id=?`, runID, holder)
		return err
	})
	plans := []plannedApplication{
		{decision: Decision{ItemID: "item-ready", Action: ActionHold, Position: "queued", Reason: ReasonWorktreeBound}},
		{decision: Decision{ItemID: "item-other", Action: ActionHold, Position: "queued", Reason: "no-lane"}},
	}
	observe := func(when time.Time, active int, waiting bool) {
		t.Helper()
		if err := l.observeSlotIdle(ctx, plans, when); err != nil {
			t.Fatal(err)
		}
		sample := latestSlotIdleSample(t, ctx, f.storePath)
		var fact SlotIdleFact
		if err := json.Unmarshal(sample.Payload, &fact); err != nil {
			t.Fatal(err)
		}
		if sample.Kind != SlotIdleKind || sample.TS != when.UnixMilli() || fact.ActiveSlots != active || fact.WaitingOnDisk != waiting {
			t.Fatalf("sample %s at %d: %+v; want slot-idle at %s, active=%d, waiting_on_disk=%v", sample.Kind, sample.TS, fact, when, active, waiting)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(sample.Payload, &fields); err != nil {
			t.Fatal(err)
		}
		if _, present := fields["waiting_on_disk"]; present != waiting {
			t.Fatalf("waiting_on_disk presence = %t, want %t: %s", present, waiting, sample.Payload)
		}
	}
	observe(at, 1, false)
	plans[1].decision.Reason = ReasonIntakeSourcePaused + ": sync-plan"
	observe(at.Add(time.Millisecond), 1, true)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE runs SET state='exited', finished_at=? WHERE run_id=?`, at.Add(time.Minute).UnixMilli(), runID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE lanes SET state='idle', retention_state='free', run_id=NULL WHERE lane_id=?`, holder)
		return err
	})
	observe(at.Add(time.Minute), 0, false)

	r, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(f.storePath))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	samples, err := r.ReadWindow(ctx, 0, math.MaxInt64, SlotIdleKind, SlotIdleClearedKind)
	if err != nil || len(samples) != 5 {
		t.Fatalf("idle transitions = %+v, err=%v; want idle and two clear/new pairs", samples, err)
	}
	for i := 1; i < len(samples); i += 2 {
		if samples[i].Kind != SlotIdleClearedKind || samples[i+1].Kind != SlotIdleKind || samples[i].TS != samples[i+1].TS {
			t.Fatalf("samples %d and %d are not a clear/new pair: %+v", i, i+1, samples[i:i+2])
		}
	}
}

func TestObserveSlotIdleClearsWhenOnlyScopedOrParkedItemsRemain(t *testing.T) {
	f, l := passFixture(t, "item-ready")
	ctx := t.Context()
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	at := l.cfg.Now().UTC()
	reasons := []string{
		ReasonIntakeSourcePaused,                  // explicit dispatch scope
		ReasonIntakeSourcePaused + ": sync-plan",  // roadmap focus uses the same hold
		ReasonHeldBehindMilestoneCutoff + " v0.9", // beyond the admitted milestone
		ReasonBlocked, ReasonConflictOwner, ReasonQuestionOpen, ReasonConditionWait,
	}
	for _, reason := range reasons {
		t.Run(reason, func(t *testing.T) {
			plan := plannedApplication{decision: Decision{ItemID: "item-ready", Action: ActionHold, Position: "queued", Reason: ReasonNoLane}}
			if err := l.observeSlotIdle(ctx, []plannedApplication{plan}, at); err != nil {
				t.Fatal(err)
			}
			if got := latestSlotIdleSample(t, ctx, f.storePath).Kind; got != SlotIdleKind {
				t.Fatalf("capacity stall sample = %q, want %q", got, SlotIdleKind)
			}
			// A hold must not keep the old alarm timer alive even if the decision
			// still carries the queued position of a previously runnable item.
			plan.decision.Reason = reason
			if err := l.observeSlotIdle(ctx, []plannedApplication{plan}, at.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			if got := latestSlotIdleSample(t, ctx, f.storePath).Kind; got != SlotIdleClearedKind {
				t.Fatalf("only %q remains; sample = %q, want %q", reason, got, SlotIdleClearedKind)
			}
			at = at.Add(time.Minute)
		})
	}
}

func TestObserveSlotIdleIgnoresNonCapacityHoldsAndOutOfScopeItems(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outside bool
		reasons []string
	}{
		{"parked in scope", false, []string{ReasonBlocked, ReasonConflictOwner, ReasonRetryCircuitBreaker, ReasonObstacleTooling, ReasonObstacleTrunk, ReasonRunUnjudged, ReasonDefinitionSyncFailed, ReasonSettleFailed, ReasonCommandFault, ReasonIcebox}},
		{"outside scope despite capacity holds", true, []string{ReasonStaleBase, ReasonNoLane, ReasonObstacleTooling, ReasonRunUnjudged, ReasonRetryCircuitBreaker, ReasonSettleFailed, ReasonDefinitionSyncFailed, ReasonIcebox}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f, l := passFixture(t, "parked", "other")
			l.cfg.Lanes = []string{"lane-1", "lane-2", "lane-3", "lane-4", "lane-5"}
			at := l.cfg.Now().UTC()
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`UPDATE items SET intake_source = ?, state = ? WHERE item_id = 'parked'`, definition.IntakeSourceRequest, StateBlocked); err != nil {
					return err
				}
				_, err := tx.Exec(`UPDATE items SET intake_source = ? WHERE item_id = 'other'`, definition.IntakeSourceSyncDesign)
				return err
			})
			if _, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.DispatchIntakeSources, []string{definition.IntakeSourceRequest}, "whale", at, false); err != nil {
				t.Fatal(err)
			}
			byID := map[string]plannedApplication{}
			for _, plan := range mustPlan(t, l) {
				if plan.decision.Action != ActionHold {
					t.Fatalf("expected no runnable items, got %+v", plan.decision)
				}
				byID[plan.decision.ItemID] = plan
			}
			if len(byID) != 2 {
				t.Fatalf("expected two held plans, got %v", byID)
			}
			// Start a timer for an in-scope capacity stall, then make sure each
			// later hold clears it instead of keeping a false alert alive.
			stall := byID["parked"]
			stall.decision.Position, stall.decision.Reason = "queued", ReasonNoLane
			for _, reason := range tc.reasons {
				if err := l.observeSlotIdle(ctx, []plannedApplication{stall}, at); err != nil {
					t.Fatal(err)
				}
				if sample := latestSlotIdleSample(t, ctx, f.storePath); sample.Kind != SlotIdleKind {
					t.Fatalf("in-scope capacity stall: %s, want %s", sample.Kind, SlotIdleKind)
				}
				plan := byID["parked"]
				if tc.outside {
					plan = byID["other"]
				}
				// The planner may report an existing fault or continuation hold
				// instead of the scope hold. Keep its scope, vary the reported hold.
				plan.decision.Position, plan.decision.Reason = "queued", reason
				if err := l.observeSlotIdle(ctx, []plannedApplication{byID["parked"], plan}, at.Add(time.Second)); err != nil {
					t.Fatal(err)
				}
				if sample := latestSlotIdleSample(t, ctx, f.storePath); sample.Kind != SlotIdleClearedKind {
					t.Errorf("hold %q: %s %s, want %s", reason, sample.Kind, sample.Payload, SlotIdleClearedKind)
				}
				at = at.Add(time.Minute)
			}
		})
	}
}

func TestObserveSlotIdleIgnoresDeclinedConflictAnswer(t *testing.T) {
	f, l := passFixture(t, "item-conflict-answer")
	ctx := t.Context()
	at := l.cfg.Now()
	plan := plannedApplication{decision: Decision{
		ItemID: "item-conflict-answer", Action: ActionHold, Position: "queued", Reason: ReasonNoLane,
	}}
	if err := l.observeSlotIdle(ctx, []plannedApplication{plan}, at); err != nil {
		t.Fatal(err)
	}
	if got := latestSlotIdleSample(t, ctx, f.storePath).Kind; got != SlotIdleKind {
		t.Fatalf("genuine no-lane stall recorded %s, want %s", got, SlotIdleKind)
	}

	// Conflict-answer admission bypasses dispatch scope, but a dirty lane can
	// decline the launch (lane-holds-uncommitted-work). The next decision still
	// says no-lane even though an available worker cannot run the item.
	plan.dispatchDeclined = true
	if err := l.observeSlotIdle(ctx, []plannedApplication{plan}, at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := latestSlotIdleSample(t, ctx, f.storePath).Kind; got != SlotIdleClearedKind {
		t.Fatalf("declined no-lane stall recorded %s, want %s", got, SlotIdleClearedKind)
	}
}

func TestObserveSlotIdleIgnoresConflictAnswerPinnedToDirtyItemLane(t *testing.T) {
	const id = "item-conflict-answer"
	f, l := passFixture(t, id)
	ctx := t.Context()
	at := l.cfg.Now()
	l.cfg.ItemWorktrees = true
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	l.cfg.Policy.SeatLists = map[string][]string{"design": {"fixture"}}
	genuine := plannedApplication{decision: Decision{ItemID: id, Action: ActionHold, Position: "queued", Reason: ReasonNoLane}}
	if err := l.observeSlotIdle(ctx, []plannedApplication{genuine}, at); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateBlocked, id); err != nil {
			return err
		}
		return item.RecordConflict(tx, item.Conflict{
			ConflictID: "dirty-lane-conflict", ItemID: id, RunID: "run-conflict",
			Status: "raised", WaitingOn: "design", Text: "needs design answer",
		}, at)
	})
	if err := l.takeLaneOutOfRotation(ctx, asLaneRefusal(laneRefusalf(id, ReasonLaneUncommittedWork, "clean the worktree", "dirty worktree"))); err != nil {
		t.Fatal(err)
	}
	plan := decisionFor(t, l, id)
	if d := plan.decision; d.BlockConflict == nil || d.Action != ActionHold || d.Reason != ReasonNoLane || d.Position != "queued" {
		t.Fatalf("expected conflict-answer queued no-lane hold; got %+v", d)
	}
	if err := l.observeSlotIdle(ctx, []plannedApplication{plan}, at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := latestSlotIdleSample(t, ctx, f.storePath).Kind; got != SlotIdleClearedKind {
		t.Fatalf("dirty pinned lane recorded %s, want %s", got, SlotIdleClearedKind)
	}
}
