package drain

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/gateland"
)

// A stale-base fault holds its item, and a faulted coordinator judge is set aside by
// laneSaturatedExcept: neither offers a lane, so they must not make a saturated pass
// look busy. Before the fix the faulted judge counted as dispatchable and the pass
// returned at once, re-planning the whole ready queue on every turn.
func TestLaneSaturatedExceptSetsAsideInertJudges(t *testing.T) {
	hold := func(reason string) plannedApplication {
		return plannedApplication{decision: Decision{Action: ActionHold, Reason: reason}}
	}
	judge := plannedApplication{decision: Decision{Action: ActionJudge, ItemID: "item-faulted", LaneID: "lane-1"}}
	plans := []plannedApplication{hold(ReasonNoLane), judge}
	if laneSaturated(plans) {
		t.Fatal("a judge is not a berth wait; without setting it aside the pass is not saturated")
	}
	if !laneSaturatedExcept(plans, map[int]bool{1: true}) {
		t.Fatal("a faulted judge set aside beside a no-lane hold must leave the pass saturated")
	}
	if laneSaturatedExcept([]plannedApplication{judge}, map[int]bool{0: true}) {
		t.Fatal("with every plan set aside there is no berth wait, so the pass is not saturated")
	}
}

// Stale-base faulted judges beside an active writer hold both lanes while a ready
// item waits on no-lane. Each saturated pass must plan once, set the faulted judge
// aside without waking a gate coordinator, and wait for one trigger: a bounded count
// of passes and wakes, never a hot loop re-planning the queue.
func TestSaturatedFaultedJudgeWaitsBoundedWithActiveWorker(t *testing.T) {
	_, l, c := judgeFixtureWithIDs(t, "item-a", "item-b", "item-c")
	l.cfg.NoNotify = true
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	gate := make(chan struct{}, 64)
	l.mu.Lock()
	l.gateLand.Gate.Active = true
	l.gateLand.Gate.Wake = gate
	l.active["run-a1"] = true
	l.mu.Unlock()

	// Before the fault, c is a judge the gate coordinator would take.
	var judgePlanned bool
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == c.ItemID && p.decision.Action == ActionJudge {
			judgePlanned = true
		}
	}
	if !judgePlanned {
		t.Fatalf("%s was not planned as a judge beside the active writer", c.ItemID)
	}
	if err := l.holdItemFault(context.Background(), c, ReasonStaleBase, "restage base did not advance"); err != nil {
		t.Fatal(err)
	}

	const passes = 5
	// The trigger stub fires at once, so each pass ends in exactly one wait. Gate
	// wakes made while planning are counted before that wait; the fallback wakes
	// a fired timer sends afterwards are drained so they do not count against a pass.
	waits := 0
	planWakes := 0
	l.triggerTimer = func(time.Duration) (<-chan time.Time, func()) {
		waits++
		planWakes += len(gate)
		ch := make(chan time.Time, 1)
		ch <- l.cfg.Now()
		return ch, func() {}
	}
	for pass := 1; pass <= passes; pass++ {
		var result LoopResult
		before := waits
		stop, err := l.passMode(context.Background(), &result)
		if err != nil || stop != "" {
			t.Fatalf("pass %d: stop=%q err=%v", pass, stop, err)
		}
		if waits-before != 1 {
			t.Fatalf("pass %d waited %d times, want exactly 1 trigger per saturated pass", pass, waits-before)
		}
		for len(gate) > 0 {
			<-gate
		}
	}
	if planWakes != 0 {
		t.Fatalf("faulted candidate woke the gate coordinator %d times while planning %d passes, want none", planWakes, passes)
	}
}

// Pass-level bookkeeping (hold writes) must not self-wake the trigger, while the same
// event written by an ordinary transaction does. The control proves the event would
// publish a wake if it were not suppressed.
func TestPassBookkeepingWriteDoesNotSelfWakeTrigger(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", socketRuntimeDir(t))
	f, l := passFixture(t, "item-a")
	l.cfg.StorePollInterval = DefaultFallbackPollInterval
	startInProcessRelay(t, f.storePath)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopNotify := l.startTriggerNotify(ctx)
	defer stopNotify()

	waitWoke := func() <-chan error {
		woke := make(chan error, 1)
		go func() {
			var result LoopResult
			stop, err := l.waitForTrigger(ctx, nil, l.cfg.Now(), &result)
			if err == nil && stop != "" {
				err = errors.New("unexpected stop: " + stop)
			}
			woke <- err
		}()
		return woke
	}
	bookkeeping := func(tx *store.Tx) error {
		return appendEffectOn(tx, "drain.heavy-progress", "item", "item-a", map[string]any{"item_id": "item-a", "phase": "ended"}, l.cfg.Now().UTC())
	}

	control := waitWoke()
	fixtureWrite(t, f, bookkeeping)
	select {
	case err := <-control:
		if err != nil {
			t.Fatalf("control waitForTrigger: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("control: an unsuppressed store event did not wake waitForTrigger; the bookkeeping check is not meaningful")
	}

	quiet := waitWoke()
	if err := l.writeHolds(ctx, []*holdWrite{{itemID: "item-a", reason: "test", write: bookkeeping}}); err != nil {
		t.Fatalf("writeHolds: %v", err)
	}
	select {
	case err := <-quiet:
		t.Fatalf("pass bookkeeping self-woke the trigger (err=%v)", err)
	case <-time.After(150 * time.Millisecond):
	}
}

// Recording a pass's timing row is telemetry: it must not self-wake the trigger, or a
// pass that waits on a trigger wakes itself on every pass it records. The control proves
// an ordinary store event would wake the same listener.
func TestPassTimingRecordDoesNotSelfWakeTrigger(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", socketRuntimeDir(t))
	f, l := passFixture(t, "item-a")
	l.cfg.StorePollInterval = DefaultFallbackPollInterval
	startInProcessRelay(t, f.storePath)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopNotify := l.startTriggerNotify(ctx)
	defer stopNotify()

	waitWoke := func() <-chan error {
		woke := make(chan error, 1)
		go func() {
			var result LoopResult
			stop, err := l.waitForTrigger(ctx, nil, l.cfg.Now(), &result)
			if err == nil && stop != "" {
				err = errors.New("unexpected stop: " + stop)
			}
			woke <- err
		}()
		return woke
	}

	control := waitWoke()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffectOn(tx, "drain.heavy-progress", "item", "item-a", map[string]any{"item_id": "item-a", "phase": "ended"}, l.cfg.Now().UTC())
	})
	select {
	case err := <-control:
		if err != nil {
			t.Fatalf("control waitForTrigger: %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("control: an unsuppressed store event did not wake waitForTrigger; the timing check is not meaningful")
	}

	quiet := waitWoke()
	timing := drainmodel.PassTiming{
		TickID:         "gen-timing-probe",
		AtMS:           l.cfg.Now().UnixMilli(),
		EndMS:          l.cfg.Now().UnixMilli(),
		DecisionCounts: map[string]int{ActionHold: 1},
	}
	if err := drainmodel.RecordAccumulatedPassTiming(ctx, f.storePath, &timing); err != nil {
		t.Fatalf("RecordAccumulatedPassTiming: %v", err)
	}
	select {
	case err := <-quiet:
		t.Fatalf("pass timing record self-woke the trigger (err=%v)", err)
	case <-time.After(150 * time.Millisecond):
	}
}

// A pass whose only plans are holds, such as a backend-window hold beside a live worker,
// re-plans to the same holds. It has nothing to dispatch, so it must wait for a trigger
// rather than return at once. An inert judge set aside does not count as dispatchable.
func TestZeroProgressReplanBoundParksAtUnchangedFrontier(t *testing.T) {
	f, l := passFixture(t, "item-a")
	ctx := context.Background()

	if allowed, err := l.allowZeroProgressReplan(ctx, 0); err != nil || !allowed {
		t.Fatalf("first speculative replan: allowed=%v err=%v, want allowed", allowed, err)
	}
	timing := drainmodel.PassTiming{TickID: "gen-zero-progress-test", AtMS: l.cfg.Now().UnixMilli(), EndMS: l.cfg.Now().UnixMilli()}
	if err := drainmodel.RecordAccumulatedPassTiming(ctx, f.storePath, &timing); err != nil {
		t.Fatalf("RecordAccumulatedPassTiming: %v", err)
	}
	if allowed, err := l.allowZeroProgressReplan(ctx, 0); err != nil || allowed {
		t.Fatalf("telemetry must not advance the semantic frontier: allowed=%v err=%v, want parked", allowed, err)
	}
}

func TestZeroProgressReplanBoundResetsOnSemanticFrontierAdvance(t *testing.T) {
	f, l := passFixture(t, "item-a")
	ctx := context.Background()

	if allowed, err := l.allowZeroProgressReplan(ctx, 0); err != nil || !allowed {
		t.Fatalf("initial speculative replan: allowed=%v err=%v", allowed, err)
	}
	if allowed, err := l.allowZeroProgressReplan(ctx, 0); err != nil || allowed {
		t.Fatalf("unchanged frontier: allowed=%v err=%v, want parked", allowed, err)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffectOn(tx, "drain.heavy-progress", "item", "item-a", map[string]any{"item_id": "item-a", "phase": "completed"}, l.cfg.Now().UTC())
	})
	if allowed, err := l.allowZeroProgressReplan(ctx, 0); err != nil || !allowed {
		t.Fatalf("semantic completion must immediately admit replanning: allowed=%v err=%v", allowed, err)
	}
}

func TestZeroProgressReplanIgnoresPassBookkeepingButWakesOnInputChange(t *testing.T) {
	bookkeeping := []struct {
		kind       string
		objectType string
	}{
		{"drain.examination-claimed", "run"},
		{"drain.examination-released", "run"},
		{"drain.lane-released", "lane"},
		{"statemachine.transition", "item"},
	}
	for _, tc := range bookkeeping {
		t.Run(tc.kind, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			ctx := context.Background()
			if allowed, err := l.allowZeroProgressReplan(ctx, 0); err != nil || !allowed {
				t.Fatalf("initial speculative replan: allowed=%v err=%v", allowed, err)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				return appendEffectOn(tx, tc.kind, tc.objectType, "bookkeeping", map[string]any{"pass": "zero-progress"}, l.cfg.Now().UTC())
			})
			if allowed, err := l.allowZeroProgressReplan(ctx, 0); err != nil || allowed {
				t.Fatalf("pass bookkeeping replenished the speculative replan allowance: allowed=%v err=%v, want parked", allowed, err)
			}
		})
	}

	t.Run("external item update", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		ctx := context.Background()
		if allowed, err := l.allowZeroProgressReplan(ctx, 0); err != nil || !allowed {
			t.Fatalf("initial speculative replan: allowed=%v err=%v", allowed, err)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return appendEffectOn(tx, "item.update", "item", "item-a", map[string]any{"state": "ready"}, l.cfg.Now().UTC())
		})
		if allowed, err := l.allowZeroProgressReplan(ctx, 0); err != nil || !allowed {
			t.Fatalf("real item input change must immediately admit replanning: allowed=%v err=%v", allowed, err)
		}
	})
}

func TestHoldOnlyPassHasNoDispatchableWork(t *testing.T) {
	hold := func(reason string) plannedApplication {
		return plannedApplication{decision: Decision{Action: ActionHold, Reason: reason}}
	}
	judge := plannedApplication{decision: Decision{Action: ActionJudge, ItemID: "item-faulted", LaneID: "lane-1"}}
	plans := []plannedApplication{hold(ReasonBackendWindow), hold(ReasonBlocked)}
	if hasDispatchablePlan(plans, nil) {
		t.Fatal("holds only: a re-plan has nothing to act on, so the pass must wait for a trigger")
	}
	if hasDispatchablePlan([]plannedApplication{hold(ReasonRunLive), judge}, map[int]bool{1: true}) {
		t.Fatal("an inert judge set aside is not dispatchable work")
	}
	dispatchable := []plannedApplication{hold(ReasonBackendWindow), judge}
	if !hasDispatchablePlan(dispatchable, nil) {
		t.Fatal("a judge the coordinator would take is dispatchable work")
	}
	if !passNeedsImmediateReplan(0, "pass-with-dispatchable-work", false, false, dispatchable, nil) {
		t.Fatal("dispatchable work without a live worker should re-plan immediately")
	}
	if passNeedsImmediateReplan(0, "pass-beside-live-worker", false, true, dispatchable, nil) {
		t.Fatal("a live worker must own the next trigger despite a dispatchable-looking plan and pass alarms")
	}
}

// A judge whose item is already under examination is set aside by the pass: the
// completion owns its next decision. It must not count as dispatchable work, or the pass
// returns at once and re-plans the same judge on every turn. The pass must wait for one
// trigger instead.
func TestInFlightExaminationPassWaitsForTrigger(t *testing.T) {
	_, l, c := judgeFixtureWithIDs(t, "item-a", "item-b", "item-c")
	l.cfg.NoNotify = true
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	gate := make(chan struct{}, 64)
	l.mu.Lock()
	l.gateLand.Gate.Active = true
	l.gateLand.Gate.Wake = gate
	l.active["run-a1"] = true
	l.ensureExamineStateLocked()
	l.examiningRuns["run-examining"] = true
	l.examiningItems[c.ItemID] = 1
	l.mu.Unlock()

	var judgePlanned bool
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == c.ItemID && p.decision.Action == ActionJudge {
			judgePlanned = true
		}
	}
	if !judgePlanned {
		t.Fatalf("%s was not planned as a judge beside its in-flight examination", c.ItemID)
	}

	waits := 0
	l.triggerTimer = func(time.Duration) (<-chan time.Time, func()) {
		waits++
		ch := make(chan time.Time, 1)
		ch <- l.cfg.Now()
		return ch, func() {}
	}
	var result LoopResult
	stop, err := l.passMode(context.Background(), &result)
	if err != nil || stop != "" {
		t.Fatalf("stop=%q err=%v", stop, err)
	}
	if waits != 1 {
		t.Fatalf("pass waited %d times, want exactly 1 trigger beside an in-flight examination; a pass that returns at once spins", waits)
	}
}

// A plan that applied nothing, was not cancelled, and did not go stale is a held claim:
// it comes back on every re-plan, so it is set aside. Only an applied, cancelled, or
// stale plan keeps the pass re-planning, and a claim-time decline is always set aside.
func TestPlanInertAfterApply(t *testing.T) {
	cases := []struct {
		name                         string
		declined, cancelled, changed bool
		beforeApplied, afterApplied  int
		want                         bool
	}{
		{"declined", true, false, false, 0, 0, true},
		{"held", false, false, false, 0, 0, true},
		{"applied", false, false, false, 0, 1, false},
		{"stale", false, false, true, 0, 0, false},
		{"cancelled", false, true, false, 0, 0, false},
	}
	for _, c := range cases {
		if got := planInertAfterApply(c.declined, c.cancelled, c.changed, c.beforeApplied, c.afterApplied); got != c.want {
			t.Errorf("%s: planInertAfterApply = %v, want %v", c.name, got, c.want)
		}
	}

	plans := []plannedApplication{
		{decision: Decision{Action: ActionJudge, ItemID: "item-held", LaneID: "lane-1"}},
	}
	if !hasDispatchablePlan(plans, nil) {
		t.Fatal("a judge the coordinator would take is dispatchable before it is marked inert")
	}
	if hasDispatchablePlan(plans, map[int]bool{0: true}) {
		t.Fatal("a held plan marked inert must not be dispatchable work")
	}
}

// reapDeadExaminerTick records a dead examiner on the run, so the next pass reaps it
// inline. The reap allocates the pass's generation, which makes timing.TickID non-empty:
// a real pass that reaped something carries a tick, and a pass with a tick is the one that
// returns at once when a plan looks dispatchable.
func reapDeadExaminerTick(t *testing.T, f refusalLoopFixture, l *Loop, runID string) {
	t.Helper()
	dead := deadOwner(t)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		works, err := readPending(tx.Reader())
		if err != nil {
			return err
		}
		work := *works["item-a"]
		work.Owner = &dead
		if err := appendEffect(tx, dispatchStartedKind, runID, work, l.cfg.Now()); err != nil {
			return err
		}
		return appendEffect(tx, examinationOwnerKind, runID, &dead, l.cfg.Now())
	})
}

// A judge the gate coordinator owns is handed to it and set aside: the pass must wait for
// the coordinator's trigger, not re-plan at once. The pass reaps a dead examiner first, so
// it carries a tick, the case that returns at once while the judge looks dispatchable.
func TestCoordinatorOwnedJudgePassWaitsForTrigger(t *testing.T) {
	f, l, c := judgeFixtureWithIDs(t, "item-a", "item-b", "item-c")
	l.cfg.NoNotify = true
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	gate := make(chan struct{}, 64)
	l.mu.Lock()
	l.gateLand.Gate.Active = true
	l.gateLand.Gate.Wake = gate
	l.mu.Unlock()

	var judgePlanned bool
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == c.ItemID && p.decision.Action == ActionJudge {
			judgePlanned = true
		}
	}
	if !judgePlanned {
		t.Fatalf("%s was not planned as a judge beside the active writer", c.ItemID)
	}
	reapDeadExaminerTick(t, f, l, "run-a1")

	waits := 0
	l.triggerTimer = func(time.Duration) (<-chan time.Time, func()) {
		waits++
		ch := make(chan time.Time, 1)
		ch <- l.cfg.Now()
		return ch, func() {}
	}
	var result LoopResult
	stop, err := l.passMode(context.Background(), &result)
	if err != nil || stop != "" {
		t.Fatalf("stop=%q err=%v", stop, err)
	}
	if waits != 1 {
		t.Fatalf("pass waited %d times, want exactly 1 trigger while the gate coordinator owns the judge; a pass that returns at once spins", waits)
	}
}

// A judge that waits on a pending restart is held: the pass must wait for the restart's
// trigger, not re-plan at once while the held judge looks dispatchable.
func TestRestartHeldJudgePassWaitsForTrigger(t *testing.T) {
	f, l, c := judgeFixtureWithIDs(t, "item-a", "item-b", "item-c")
	l.cfg.NoNotify = true
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	l.restartReplaced.Store(true)

	var judgePlanned bool
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == c.ItemID && p.decision.Action == ActionJudge {
			judgePlanned = true
		}
	}
	if !judgePlanned {
		t.Fatalf("%s was not planned as a judge", c.ItemID)
	}
	reapDeadExaminerTick(t, f, l, "run-a1")

	waits := 0
	l.triggerTimer = func(time.Duration) (<-chan time.Time, func()) {
		waits++
		ch := make(chan time.Time, 1)
		ch <- l.cfg.Now()
		return ch, func() {}
	}
	var result LoopResult
	stop, err := l.passMode(context.Background(), &result)
	if err != nil || stop != "" {
		t.Fatalf("stop=%q err=%v", stop, err)
	}
	if waits != 1 {
		t.Fatalf("pass waited %d times, want exactly 1 trigger while a restart holds the judge; a pass that returns at once spins", waits)
	}
}

// A gate or land coordinator that exits before claiming its candidate did no work. It
// must clear its tracking without advancing the completion epoch or waking the other
// coordinator; otherwise a pass that snapshotted the epoch sees a completion, skips its
// trigger wait, and re-wakes the gate forever (the 2-core ping-pong).
func TestUnclaimedCoordinatorExitDoesNotBumpEpoch(t *testing.T) {
	newUnclaimedLoop := func(t *testing.T) *Loop {
		t.Helper()
		l := &Loop{nonLanding: true}
		l.cfg.Now = time.Now
		l.gateLand = gateland.NewState()
		l.gateLand.Gate.Active = true
		l.gateLand.Gate.Wake = make(chan struct{}, 1)
		l.gateLand.Land.Active = true
		l.gateLand.Land.Wake = make(chan struct{}, 1)
		return l
	}

	t.Run("gate", func(t *testing.T) {
		l := newUnclaimedLoop(t)
		l.mu.Lock()
		l.gateLand.Gate.MarkStart("item-a", "run-a")
		l.mu.Unlock()
		l.examinations.Add(1)
		l.runCoordinatedGate(context.Background(), "item-a", "run-a", &LoopResult{})
		if got := l.coordinatorCompletionEpochLocked(); got != 0 {
			t.Fatalf("completion epoch=%d after unclaimed gate exit, want 0", got)
		}
		if l.gateLand.Gate.Items["item-a"] > 0 || l.gateLand.Gate.Runs["run-a"] {
			t.Fatalf("gate still tracks the unclaimed candidate")
		}
		if len(l.gateLand.Land.Wake) != 0 {
			t.Fatalf("unclaimed gate exit woke the land coordinator")
		}
	})

	t.Run("land", func(t *testing.T) {
		l := newUnclaimedLoop(t)
		l.mu.Lock()
		l.gateLand.Land.MarkStart("item-a", "run-a")
		l.mu.Unlock()
		l.examinations.Add(1)
		if l.runCoordinatedLand(context.Background(), "item-a", "run-a", &LoopResult{}) {
			t.Fatalf("unclaimed land reported landing work")
		}
		if got := l.coordinatorCompletionEpochLocked(); got != 0 {
			t.Fatalf("completion epoch=%d after unclaimed land exit, want 0", got)
		}
		if l.gateLand.Land.Items["item-a"] > 0 || l.gateLand.Land.Runs["run-a"] {
			t.Fatalf("land still tracks the unclaimed candidate")
		}
	})
}

func TestReopenProbeHeldReviewPassesWaitWithoutReplayingAdvance(t *testing.T) {
	f, l, steps := reopenedReviewFixture(t, "item-a", "item-b")
	exerciseReopenReviewPasses(t, f, l, steps, 3)
}

func exerciseReopenReviewPasses(t *testing.T, f refusalLoopFixture, l *Loop, steps *selectiveReleaseSteps, heldTurns int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	for _, id := range []string{"item-a", "item-b"} {
		steps.releaseByItem[id] = make(chan struct{})
	}
	var result LoopResult
	t.Cleanup(func() {
		for _, ch := range steps.releaseByItem {
			select {
			case <-ch:
			default:
				close(ch)
			}
		}
		l.workers.Wait()
	})
	waits := 0
	l.triggerTimer = func(time.Duration) (<-chan time.Time, func()) {
		waits++
		ch := make(chan time.Time, 1)
		ch <- l.cfg.Now().Add(l.fallbackReplanInterval())
		return ch, func() {}
	}
	pass := func() {
		t.Helper()
		if stop, err := l.passMode(ctx, &result); err != nil || stop != "" {
			t.Fatalf("pass: stop=%q err=%v", stop, err)
		}
	}
	started := func() string {
		t.Helper()
		select {
		case id := <-steps.started:
			return id
		case <-ctx.Done():
			t.Fatal("review did not start")
			return ""
		}
	}
	counts := func() [2][3]int {
		t.Helper()
		var counts [2][3]int
		fixtureRead(t, f, func(r *store.Reader) error {
			for i, id := range []string{"run-item-a-a1-n2", "run-item-b-a1-n2"} {
				for j, kind := range []string{dispatchStartedKind, "drain.inputs", nodeAdvancedKind} {
					if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE object_id=? AND kind=?`, id, kind).Scan(&counts[i][j]); err != nil {
						return err
					}
				}
			}
			return nil
		})
		return counts
	}
	pass()
	first := started()
	if result.Dispatched != 1 {
		t.Fatalf("initial pass dispatched %d reviews, want one probe", result.Dispatched)
	}
	before := counts()
	for _, row := range before {
		if row[1] > 1 || row[2] != 1 {
			t.Fatalf("first pass duplicated or lost review transition events: %v", before)
		}
	}
	for i := 0; i < heldTurns; i++ {
		waits = 0
		pass()
		if waits != 1 || result.Dispatched != 1 {
			t.Fatalf("held turn %d: waits=%d dispatched=%d, want one wait and only the first probe", i, waits, result.Dispatched)
		}
		if got := counts(); got != before {
			t.Fatalf("held turn %d replayed review transition events: before=%v after=%v", i, before, got)
		}
	}
	select {
	case id := <-steps.started:
		t.Fatalf("second review %s started before probe completion", id)
	default:
	}
	firstItem := "item-a"
	if first == "run-item-b-a1-n2" {
		firstItem = "item-b"
	} else if first != "run-item-a-a1-n2" {
		t.Fatalf("unexpected first probe %s", first)
	}
	close(steps.releaseByItem[firstItem])
	l.pushCompletion(receiveHandoffCompletion(t, l))
	pass()
	if second := started(); second == first || result.Dispatched != 2 {
		t.Fatalf("after probe completion: first=%s second=%s dispatched=%d", first, second, result.Dispatched)
	}
}
