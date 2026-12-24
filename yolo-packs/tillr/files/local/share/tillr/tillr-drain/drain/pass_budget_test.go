package drain

import (
	"context"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
)

func TestPassBudgetBlockedStageYieldsToUnrelatedItem(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Lanes = []string{"lane-1", "lane-2"}

	itemAEntered := make(chan struct{})
	releaseItemA := make(chan struct{})
	itemBRun := make(chan struct{})
	var enterOnce, bOnce sync.Once
	l.cfg.Stage = stagerFunc(func(ctx context.Context, spec StageSpec) error {
		if spec.ItemID != "item-a" {
			return nil
		}
		enterOnce.Do(func() { close(itemAEntered) })
		select {
		case <-releaseItemA:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	l.cfg.Steps = &stageLaunchTestSteps{
		store: f.storePath,
		onRun: func(req run.Request) {
			if req.ItemID == "item-b" {
				bOnce.Do(func() { close(itemBRun) })
			}
		},
	}

	done := make(chan error, 1)
	go func() {
		_, err := l.passMode(ctx, &LoopResult{})
		done <- err
	}()

	select {
	case <-itemAEntered:
	case <-ctx.Done():
		t.Fatal("item A never entered the blocked stage")
	}
	select {
	case <-itemBRun:
		// B was launched before A's barrier was released.
	case <-ctx.Done():
		close(releaseItemA)
		t.Fatal("item B did not receive service while item A's stage was blocked")
	}

	close(releaseItemA)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("pass returned: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("pass did not return after the blocked stage was released")
	}
}

type passBudgetGateSteps struct {
	*countingJudgeSteps
	itemAEntered chan struct{}
	releaseItemA chan struct{}
	itemBEntered chan struct{}
	aOnce        sync.Once
	bOnce        sync.Once
}

func (s *passBudgetGateSteps) Gate(ctx context.Context, candidate Candidate) (GateOutcome, error) {
	s.gates.Add(1)
	if candidate.ItemID == "item-a" {
		s.aOnce.Do(func() { close(s.itemAEntered) })
		select {
		case <-s.releaseItemA:
			return GateOutcome{Outcome: GatePassed}, nil
		case <-ctx.Done():
			return GateOutcome{}, ctx.Err()
		}
	}
	if candidate.ItemID == "item-b" {
		s.bOnce.Do(func() { close(s.itemBEntered) })
	}
	return GateOutcome{Outcome: GatePassed}, nil
}

func TestPassBudgetBlockedGateYieldsToUnrelatedItem(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	steps := &passBudgetGateSteps{
		countingJudgeSteps: &countingJudgeSteps{storePath: f.storePath},
		itemAEntered:       make(chan struct{}),
		releaseItemA:       make(chan struct{}),
		itemBEntered:       make(chan struct{}),
	}
	l.cfg.Steps = steps
	stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
	stageFinishedCandidateOnLane(t, f, l, "item-b", "lane-2")
	l.mu.Lock()
	l.gateLand.Gate.Active = true
	l.mu.Unlock()
	var settleResult LoopResult
	if stop, err := l.pass(ctx, &settleResult); err != nil || stop != "" {
		t.Fatalf("settle pass: stop=%q err=%v", stop, err)
	}
	drainOwned(t, l, &settleResult)
	l.examinations.Wait()

	l.scanAndGate(ctx, &LoopResult{})
	select {
	case <-steps.itemAEntered:
	case <-ctx.Done():
		t.Fatal("item A never entered the blocked gate")
	}
	select {
	case <-steps.itemBEntered:
		// B crossed the gate boundary before A's barrier was released.
	case <-ctx.Done():
		close(steps.releaseItemA)
		t.Fatal("item B did not enter its gate while item A was blocked")
	}
	close(steps.releaseItemA)
	l.examinations.Wait()
}

func TestPassFairnessFastFailureYieldsToHealthyItem(t *testing.T) {
	dispatch := func(itemID string) plannedApplication {
		return plannedApplication{decision: Decision{ItemID: itemID, Action: ActionDispatch}}
	}
	fresh := []plannedApplication{dispatch("item-a"), dispatch("item-b")}

	ordered := fairReentryPlans(fresh, map[string]bool{}, "item-a")
	if len(ordered) != 2 || ordered[0].decision.ItemID != "item-b" || ordered[1].decision.ItemID != "item-a" {
		t.Fatalf("re-entry order = %v, want item-b before item-a", []string{ordered[0].decision.ItemID, ordered[1].decision.ItemID})
	}
	if !canReenterSameItemPass(0) {
		t.Fatal("first same-item re-entry was refused")
	}
	if canReenterSameItemPass(maxSameItemPassReentries) {
		t.Fatal("same item was allowed to monopolize the rest of the pass")
	}
}
