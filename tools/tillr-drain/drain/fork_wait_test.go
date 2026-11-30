package drain

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestForkHeldContinuationLeavesLaneForNextItem(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b", "item-c")
	l.cfg.Policy.Seats = map[string]string{"plan": "fixture", "build": "fixture"}
	ctx := context.Background()
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return recordFixtureFork(tx, "item-b")
	})
	// Start the holder before the earlier item is ready to claim the same fork.
	holder := mustPlan(t, l)[1]
	if holder.decision.ItemID != "item-b" || holder.decision.LaneID != "lane-2" {
		t.Fatalf("unexpected holder plan: %+v", holder.decision)
	}
	if ok, _, err := l.applyPlan(ctx, holder, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("holder dispatch = %v, %v", ok, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := recordFixtureFork(tx, "item-a"); err != nil {
			return err
		}
		// The classifier finished and released its lane. The successor has
		// not claimed a fork or staged a checkout yet.
		d := f.decisions()[0]
		d.Workflow = &Workflow{Stages: []WorkflowStage{
			{ID: "classify", Seat: "plan", Access: "read_only", Outputs: map[string]string{deliveryOutput: "json"}},
			{ID: "build", Seat: "build", Access: "write"},
		}}
		d.Attempt, d.NodeIndex, d.Seat = 1, 1, "build"
		d.Reason, d.NodeBaseSHA = "workflow-next-node", base
		d.RunRequest.RunID = "run-item-a-a1-n2"
		return appendEffect(tx, nodeAdvancedKind, d.RunRequest.RunID, pendingWork{
			Decision: d, BaseSHA: base, Ready: true, LaneReleased: true, ParentRunID: "run-item-a-a1-n1",
		}, l.cfg.Now())
	})

	plans := mustPlan(t, l)
	wait := plans[0].decision
	if wait.ItemID != "item-a" || wait.Action != ActionHold || wait.Reason != ReasonForkHeld || wait.DeferredBy != "item-b" || wait.LaneID != "" || wait.RunRequest != nil {
		t.Fatalf("earlier item should wait on item-b without a lane or launch: %+v", wait)
	}
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		answer, err := Why(r, Pass{Now: l.cfg.Now().Format(time.RFC3339Nano), AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		if row := answer.Rows[0]; row.ItemID != "item-a" || row.Class != "waits on work" || !strings.Contains(row.Why, "fork pi held by item-b") || !strings.Contains(row.Mover, "item-b") || !strings.Contains(row.Mover, holder.decision.RunRequest.RunID) || !slices.Equal(row.WaitingOn, []string{"item-b"}) {
			t.Fatalf("why should name what holds the fork and who can release it: %+v", row)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	plain := plans[2]
	if d := plain.decision; d.ItemID != "item-c" || !isDispatch(d) || d.LaneID != "lane-1" {
		t.Fatalf("plain item should get the sole free lane in the same pass: %+v", d)
	}
	if ok, _, err := l.applyPlan(ctx, plain, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("plain item dispatch = %v, %v", ok, err)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		d := holder.decision
		at := l.cfg.Now().Format(time.RFC3339Nano)
		return applyTerminal(tx, run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: at, FinishedAt: at, ArtifactRefs: []run.ArtifactRef{}})
	})
	if err := l.markExamined(ctx, holder.decision); err != nil {
		t.Fatal(err)
	}
	resumed := mustPlan(t, l)[0]
	if d := resumed.decision; d.ItemID != "item-a" || !isDispatch(d) || d.LaneID != "lane-2" {
		t.Fatalf("waiter should resume as soon as the fork is released: %+v", d)
	}
}

func TestSecondForkItemDeferredWhileFirstBetweenNodes(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Policy.Seats = map[string]string{"plan": "fixture", "build": "fixture"}
	ctx := context.Background()
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	wf := &Workflow{Stages: []WorkflowStage{
		{ID: "plan", Seat: "plan", Access: "read_only", Outputs: map[string]string{deliveryOutput: "json"}},
		{ID: "build", Seat: "build", Access: "write"},
	}}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := recordFixtureFork(tx, "item-a", "item-b"); err != nil {
			return err
		}
		// Put item-b ahead of item-a in queue order so item-b would start first
		// if item-a did not hold its fork while between plan and build.
		if _, err := tx.Exec(`UPDATE items SET rank = 1 WHERE item_id = 'item-b'; UPDATE items SET rank = 2 WHERE item_id = 'item-a'`); err != nil {
			return err
		}
		d := f.decisions()[0]
		d.Workflow = wf
		d.Attempt, d.NodeIndex, d.Seat = 1, 1, "build"
		d.Reason, d.NodeBaseSHA = "workflow-next-node", base
		d.RunRequest.RunID = "run-item-a-a1-n2"
		return appendEffect(tx, nodeAdvancedKind, d.RunRequest.RunID, pendingWork{
			Decision: d, BaseSHA: base, Ready: true, LaneReleased: true, ParentRunID: "run-item-a-a1-n1",
		}, l.cfg.Now())
	})

	plans := mustPlan(t, l)
	bPlan := plannedFor(t, plans, "item-b")
	if bPlan.decision.Action != ActionHold || bPlan.decision.Reason != ReasonForkHeld || bPlan.decision.DeferredBy != "item-a" {
		t.Fatalf("second item on fork should be deferred while first is between nodes: %+v", bPlan.decision)
	}
	aPlan := plannedFor(t, plans, "item-a")
	if !isDispatch(aPlan.decision) || aPlan.decision.LaneID == "" {
		t.Fatalf("first item between nodes should be dispatched: %+v", aPlan.decision)
	}

	// Even if an old/forged plan tries to claim item-b on lane-2 while item-a is
	// between nodes, applyPlan must decline it.
	forged := bPlan
	forged.decision.Action = ActionDispatch
	forged.decision.Reason = "ready"
	forged.decision.From, forged.decision.To = "queued", "running"
	forged.decision.LaneID = "lane-2"
	forged.decision.RunRequest = l.cfg.Policy.Request("item-b", "lane-2", "run-item-b-a1", "fixture")
	if ok, _, err := l.applyPlan(ctx, forged, base, l.cfg.Now()); err != nil || ok {
		t.Fatalf("applyPlan(item-b) while item-a is between nodes = %v, %v; want declined", ok, err)
	}
}

func TestWaitCycleResolvedByFixedRuleAndRecordsWhy(t *testing.T) {
	for _, tc := range []struct {
		name        string
		firstHolder string
		secondHold  string
	}{
		{name: "a-first", firstHolder: "item-a", secondHold: "item-b"},
		{name: "b-first", firstHolder: "item-b", secondHold: "item-a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l := passFixture(t, "item-a", "item-b")
			l.cfg.Policy.Seats = map[string]string{"plan": "fixture", "build": "fixture"}
			ctx := context.Background()
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			wf := &Workflow{Stages: []WorkflowStage{
				{ID: "plan", Seat: "plan", Access: "read_only"},
				{ID: "build", Seat: "build", Access: "write"},
			}}
			recordReady := func(tx *store.Tx, id string, idx int, tOffset time.Duration) error {
				d := f.decisions()[idx]
				d.Workflow = wf
				d.Attempt, d.NodeIndex, d.Seat = 1, 1, "build"
				d.Reason, d.NodeBaseSHA = "workflow-next-node", base
				d.RunRequest.RunID = "run-" + id + "-a1-n2"
				return appendEffect(tx, nodeAdvancedKind, d.RunRequest.RunID, pendingWork{
					Decision: d, BaseSHA: base, Ready: true, LaneReleased: true, ParentRunID: "run-" + id + "-a1-n1",
				}, l.cfg.Now().Add(tOffset))
			}
			idxOf := map[string]int{"item-a": 0, "item-b": 1}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if err := recordFixtureFork(tx, "item-a", "item-b"); err != nil {
					return err
				}
				if err := recordReady(tx, tc.firstHolder, idxOf[tc.firstHolder], 0); err != nil {
					return err
				}
				return recordReady(tx, tc.secondHold, idxOf[tc.secondHold], time.Second)
			})

			plans := mustPlan(t, l)
			winner := plannedFor(t, plans, tc.firstHolder)
			loser := plannedFor(t, plans, tc.secondHold)
			if !isDispatch(winner.decision) || winner.decision.LaneID == "" {
				t.Fatalf("cycle winner %s should proceed: %+v", tc.firstHolder, winner.decision)
			}
			if !strings.Contains(winner.decision.CycleResolution, "broke wait cycle") || !strings.Contains(winner.decision.CycleResolution, tc.firstHolder) {
				t.Fatalf("cycle winner %s should record why it proceeded: %+v", tc.firstHolder, winner.decision)
			}
			if loser.decision.Action != ActionHold || loser.decision.Reason != ReasonForkHeld || loser.decision.DeferredBy != tc.firstHolder {
				t.Fatalf("cycle loser %s should wait on %s: %+v", tc.secondHold, tc.firstHolder, loser.decision)
			}
			if ok, _, err := l.applyPlan(ctx, winner, base, l.cfg.Now()); err != nil || !ok {
				t.Fatalf("applyPlan(winner %s) = %v, %v; want accepted", tc.firstHolder, ok, err)
			}
		})
	}
}
