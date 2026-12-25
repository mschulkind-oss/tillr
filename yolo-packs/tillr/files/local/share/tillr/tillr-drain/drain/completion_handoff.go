package drain

import (
	"context"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// markStepActive requires mu so callers can register cancellation atomically.
func (l *Loop) markStepActive(itemID, runID string) {
	if l.active == nil {
		l.active = map[string]bool{}
	}
	l.active[runID] = true
	if l.activeItems == nil {
		l.activeItems = map[string]string{}
	}
	l.activeItems[itemID] = runID
	l.stageLaunch.MarkOffered(itemID)
}

func (l *Loop) planStillActive(p plannedApplication) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	d := p.decision
	// A parallel group can replace its primary run before its shared boundary
	// closes. Its item remains active even though the current pending ID changed.
	return l.activeItems[d.ItemID] != "" || l.stageLaunch.HasItem(d.ItemID) || l.examiningItems[d.ItemID] > 0 || l.gateLand.HasItem(d.ItemID) ||
		l.active[p.parentRunID] || l.stageLaunch.HasRun(p.parentRunID) || l.examiningRuns[p.parentRunID] || l.gateLand.HasRun(p.parentRunID) ||
		((d.Action == ActionSettle || d.Action == ActionJudge) && d.RunRequest != nil && (l.active[d.RunRequest.RunID] || l.stageLaunch.HasRun(d.RunRequest.RunID) || l.examiningRuns[d.RunRequest.RunID] || l.gateLand.HasRun(d.RunRequest.RunID)))
}

func (l *Loop) pendingCompletions() int {
	return l.completions.Len()
}

func (l *Loop) pushCompletion(c runCompletion) {
	l.completions.Push(c)
}

func (l *Loop) tryRecvCompletion() (runCompletion, bool) {
	return l.completions.TryPop()
}

func (l *Loop) recvCompletion(ctx context.Context) (runCompletion, bool) {
	for {
		if c, ok := l.completions.TryPop(); ok {
			return c, true
		}
		select {
		case <-l.completions.Wake():
		case <-ctx.Done():
			return runCompletion{}, false
		}
	}
}

func (l *Loop) waitCompletion(timeout time.Duration) (runCompletion, bool) {
	if timeout <= 0 {
		return l.tryRecvCompletion()
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		if c, ok := l.completions.TryPop(); ok {
			return c, true
		}
		select {
		case <-l.completions.Wake():
		case <-timer.C:
			return runCompletion{}, false
		}
	}
}

// The unbounded queue never blocks a finishing worker, so a completion is always
// recorded for the pass or its successor; ctx is kept for the callers' signature.
func (l *Loop) sendCompletion(_ context.Context, c runCompletion) {
	l.completions.Push(c)
}

func (l *Loop) drainCompletions(ctx context.Context, result *LoopResult) (string, error) {
	_, stop, err := l.drainCompletionsCount(ctx, result)
	return stop, err
}

func (l *Loop) handleTransientStartBusy(ctx context.Context, err error) {
	l.reportf("loop: store busy during pass; will retry on a later pass: %v\n", err)
	l.recordBusyWrite("start", 0, l.cfg.Now())
	delay := l.cfg.BackoffBase
	if delay <= 0 {
		delay = time.Second
	}
	time.AfterFunc(delay, func() {
		if ctx.Err() == nil {
			l.signalStageWake()
			l.signalLaunchWake()
		}
	})
}

func (l *Loop) drainCompletionsCount(ctx context.Context, result *LoopResult) (int, string, error) {
	// Drain only the completions already queued at entry so newly arriving
	// completions wait for the next pass instead of postponing planning.
	ctx = withPassStepTimer(ctx, l.passTimer)
	limit := l.pendingCompletions()
	if limit == 0 {
		if c, ok := l.tryRecvCompletion(); ok {
			endStep := startPassStep(ctx, "finish_run_step")
			stop, err := l.finishRunStepHandoff(ctx, c, result, false)
			endStep()
			if stop == "" && err != nil && c.step == "start" && isStoreBusyError(err) && ctx.Err() == nil {
				l.handleTransientStartBusy(ctx, err)
				return 1, "", nil
			}
			if stop != "" || err != nil {
				return 1, stop, err
			}
			l.signalCompletionGC(ctx)
			return 1, "", nil
		}
		return 0, "", nil
	}
	drained := 0
	for drained < limit {
		c, ok := l.tryRecvCompletion()
		if !ok {
			break
		}
		drained++
		endStep := startPassStep(ctx, "finish_run_step")
		// The pass drain only records each outcome: a handoff plans every open item,
		// and the pass's own plan follows this drain and advances the reservation.
		stop, err := l.finishRunStepHandoff(ctx, c, result, false)
		endStep()
		if stop == "" && err != nil && c.step == "start" && isStoreBusyError(err) && ctx.Err() == nil {
			l.handleTransientStartBusy(ctx, err)
			continue
		}
		if stop != "" || err != nil {
			return drained, stop, err
		}
	}
	if drained > 0 {
		l.signalCompletionGC(ctx)
	}
	return drained, "", nil
}

func (l *Loop) signalCompletionGC(ctx context.Context) {
	if l.cfg.ItemWorktrees && !l.nonLanding && !l.pollOnly {
		endSignal := startPassStep(ctx, "signal_gc_collect")
		l.signalGCWake()
		endSignal()
	}
}

// finishRunStep lets a completion advance its own retained reservation. The
// handoff cannot offer a fresh lane: readPassPlans binds it to unfinished work
// on the same lane. Fresh starts belong to the coordinator; the pass still reaps
// and does queue-wide maintenance.
func (l *Loop) finishRunStep(ctx context.Context, c runCompletion, result *LoopResult) (stop string, err error) {
	stop, err = l.finishRunStepHandoff(ctx, c, result, true)
	// waitForTrigger consumes this completion before the pass can drain it.
	// Once idle, an unchanged store lets the GC actor skip its fallback scan.
	if stop == "" && err == nil {
		l.signalCompletionGC(ctx)
	}
	return stop, err
}

// finishRunStepHandoff is finishRunStep; handoff false takes the completion and stops
// there. The handoff costs one full plan, so a drain of N queued completions that
// handed off each would cost N plans and hold the loop's next dispatch back for all of them.
func (l *Loop) finishRunStepHandoff(ctx context.Context, c runCompletion, result *LoopResult, handoff bool) (stop string, err error) {
	endTake := startPassStep(ctx, "take_completion")
	stop, err = l.takeCompletion(c, result)
	endTake()
	if stop != "" || err != nil {
		return stop, err
	}
	if !handoff || l.pollOnly || c.itemID == "" || c.outcome.err != nil || c.outcome.stop != "" || c.laneRefusal != nil {
		return "", nil
	}
	if l.actorsActive() {
		// The coordinators and the pure pass schedule ready work from cached inputs. Replanning
		// here ran uncached git and vantage-check subprocesses inside an open read transaction.
		return "", nil
	}
	if err := l.checkStopRequested(ctx); err != nil {
		return "", err
	}
	if err := l.refreshPolicy(); err != nil {
		return "", err
	}
	var mainSHA string
	if !l.nonLanding {
		mainSHA, err = l.revParse(ctx, l.cfg.Root, l.trunkRef())
		if err != nil {
			return "", err
		}
	}
	at := l.cfg.Now().UTC()
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return "", err
	}
	var plans []plannedApplication
	var watched []string
	epochs := l.idleLaneEpochs()
	if err = l.readPassPlansStore(ctx, s, at, c.itemID, nil, &plans, nil, nil, nil); err != nil || len(plans) == 0 {
		s.Close()
		return "", err
	}
	var busy map[string]bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		busy, err = readLanes(r, at)
		if err != nil {
			return err
		}
		works, err := readPending(r)
		if err != nil {
			return err
		}
		for _, work := range works {
			if !work.Done && !work.LaneReleased {
				busy[work.Decision.LaneID] = true
			}
		}
		return nil
	})
	s.Close()
	if err != nil {
		return "", err
	}
	for _, lane := range l.lanes() {
		if busy[lane] {
			continue
		}
		if l.hasLaneCondition(lane, "") {
			if _, err := os.Stat(l.lanePath(lane)); os.IsNotExist(err) {
				continue
			}
		}
		watched = append(watched, lane)
	}
	p := plans[0]
	d := p.decision
	if (!isDispatch(d) && d.Action != ActionSettle && d.Action != ActionJudge) || l.planStillActive(p) {
		return "", nil
	}
	if d.Action == ActionJudge && l.coordinatorOwnsJudge(p.work) {
		return "", nil
	}
	if isDispatch(d) {
		if _, ok := l.scale.reopenRamp.AllowParallelDispatch(l.unfinishedDecisionProbeBackends(ctx, d), at); !ok {
			return "", nil
		}
	}
	answers, counts, err := passAnswers(plans)
	if err != nil {
		return "", err
	}
	timing := &PassTiming{AtMS: at.UnixMilli(), GateBudgetMS: l.gateBudget.Milliseconds(), DecisionCounts: counts}
	_, _, err = l.applyReadyPlan(ctx, p, &mainSHA, at, timing, &laneWatch{watched, epochs}, result)
	if timing.TickID != "" {
		l.countGeneration(result, timing.TickID)
		if recordErr := l.observePass(timing, answers); err == nil {
			err = recordErr
		}
	}
	return "", err
}

// Item handoffs can allocate a generation inside a pass that already has one.
// Their observations need not be published in generation order.
func (l *Loop) countGeneration(result *LoopResult, tickID string) {
	if result == nil || tickID == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	result.Ticks++
	id := strings.TrimPrefix(tickID, "gen-")
	n, _ := strconv.ParseInt(id, 10, 64)
	first, _ := strconv.ParseInt(result.FirstGeneration, 10, 64)
	last, _ := strconv.ParseInt(result.LastGeneration, 10, 64)
	if result.FirstGeneration == "" || n < first {
		result.FirstGeneration = id
	}
	if result.LastGeneration == "" || n > last {
		result.LastGeneration = id
	}
}
