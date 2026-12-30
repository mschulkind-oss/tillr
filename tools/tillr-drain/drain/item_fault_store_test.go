package drain

import (
	"context"
	"os"
	"slices"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

func TestFaultRecordedAfterPlanningPreventsApplication(t *testing.T) {
	_, l := passFixture(t, "item-a")
	plan := mustPlan(t, l)[0]
	if err := l.holdItemFault(context.Background(), Candidate{ItemID: "item-a"}, ReasonDefinitionSyncFailed, "new finding"); err != nil {
		t.Fatal(err)
	}
	before := eventCount(t, l.cfg.Store)
	ok, work, err := l.applyPlan(context.Background(), plan, runGit(t, l.cfg.Root, "rev-parse", TrunkRef), l.cfg.Now())
	if err != nil || ok || work != nil {
		t.Fatalf("stale plan advanced a held item: applied=%v work=%+v err=%v", ok, work, err)
	}
	assertOnlyDispatchDecline(t, l.cfg.Store, before, plan.decision, "item or lane state changed since planning")
}

func TestClearingOneKindOfFaultDoesNotReleaseAnother(t *testing.T) {
	f, l := passFixture(t, "item-a")
	ctx := context.Background()
	c := Candidate{ItemID: "item-a", RunID: "run-fault", LaneID: "lane-1"}
	if err := l.holdItemFault(ctx, c, ReasonDefinitionSyncFailed, "bad definition"); err != nil {
		t.Fatal(err)
	}
	if err := l.holdItemFault(ctx, c, StopGateHarnessError, "gate unavailable"); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		faults, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		if faults[c.ItemID].Reason != StopGateHarnessError {
			t.Fatalf("latest fault missing: %+v", faults)
		}
		return ClearItemFault(tx, c.ItemID, faults[c.ItemID].Seq, l.cfg.Now())
	})
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if faults[c.ItemID].Reason != ReasonDefinitionSyncFailed {
			t.Errorf("clear lost independent fault: %+v", faults)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCompletionMeasurementWriteFailureIsAGlobalFault(t *testing.T) {
	f, l := passFixture(t, "item-a")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TRIGGER refuse_measurements BEFORE UPDATE ON drain_passes BEGIN SELECT RAISE(ABORT,'fixture store write failure'); END;
   INSERT INTO drain_passes(tick_id,started_at,stage_ms,dispatch_ms,gate_ms,land_ms,gate_budget_ms,gate_over_budget) VALUES('gen-1',1,0,0,0,0,100,0)`)
		return err
	})
	_, err := l.takeCompletion(runCompletion{id: "fixture", timing: &PassTiming{TickID: "gen-1", Gates: 1, GateMS: 1}}, &LoopResult{})
	if err == nil {
		t.Fatal("store write failure was swallowed instead of stopping the loop")
	}
	// The failure is global; it is not attributed to an arbitrary queue item.
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if len(faults) != 0 {
			t.Errorf("global fault held items: %+v", faults)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPilotAdmissionRemovedRootDeclinesClaim(t *testing.T) {
	f, l := passFixture(t, "pilot-a", "pilot-b")
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := heavy.ReplaceRoadmapMilestones(tx, nil, []heavy.RoadmapMilestone{{ID: "ms-pilot", Heading: "Pilot", RoadmapFile: "docs/roadmap.md", Position: 1}}); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET rank=CASE item_id WHEN 'pilot-a' THEN 'r-00010' ELSE 'r-00020' END,roadmap_file='docs/roadmap.md',roadmap_milestone='Pilot'`)
		return err
	})
	if _, _, err := SetCutoff(context.Background(), f.storePath, "ms-pilot"); err != nil {
		t.Fatal(err)
	}
	setRoots := func(raw string) {
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by) VALUES('dispatch_pilot',?,'operator','','test') ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json`, raw)
			return err
		})
	}
	setRoots(`{"state":"active","milestone_id":"ms-pilot","root_ids":["pilot-a","pilot-b"]}`)
	plan := mustPlanItem(t, l, "pilot-a")
	if !isDispatch(plan.decision) {
		t.Fatalf("pilot-a did not plan dispatch: %+v", plan.decision)
	}
	setRoots(`{"state":"active","milestone_id":"ms-pilot","root_ids":["pilot-b"]}`)
	before := eventCount(t, f.storePath)
	ok, work, err := l.applyPlan(context.Background(), plan, runGit(t, f.root, "rev-parse", TrunkRef), l.cfg.Now())
	if err != nil || ok || work != nil {
		t.Fatalf("removed root reached claim: applied=%v work=%v err=%v", ok, work, err)
	}
	assertOnlyDispatchDecline(t, f.storePath, before, plan.decision, ReasonIntakeSourcePaused+": strict pilot dispatch scope")
}

func TestPilotAdmissionClaimsAndPauseAcrossRestart(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "pilot-a", "pilot-b", "linked-repair", "ordinary", "express", "global-defect", "linked-uncredentialed", "fixer-main-unrelated")
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	l.cfg.Lanes = []string{"lane-1", "lane-2", "lane-3", "lane-4"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := heavy.ReplaceRoadmapMilestones(tx, nil, []heavy.RoadmapMilestone{
			{ID: "ms-pilot", Heading: "Pilot", RoadmapFile: "docs/roadmap.md", Position: 1},
			{ID: "ms-backlog", Heading: "Backlog", RoadmapFile: "docs/roadmap.md", Position: 2},
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET rank='r-00010', roadmap_file='docs/roadmap.md', roadmap_milestone='Pilot' WHERE item_id IN ('pilot-a','pilot-b');
  UPDATE items SET rank='r-00030', roadmap_file='docs/roadmap.md', roadmap_milestone='Backlog' WHERE item_id='ordinary';
  UPDATE items SET rank='', express=1, intake_source='request' WHERE item_id='express';
  UPDATE items SET intake_source='generated',repair_kind='defect' WHERE item_id IN ('global-defect','linked-repair');
  UPDATE items SET intake_source='generated',repair_kind='trunk-fixer',trunk_repair=1 WHERE item_id='fixer-main-unrelated'`); err != nil {
			return err
		}
		for _, id := range []string{"linked-repair", "linked-uncredentialed"} {
			if err := item.AddDerivedFromEdge(ctx, tx, id, "pilot-a"); err != nil {
				return err
			}
		}
		return nil
	})
	if _, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.DispatchIntakeSources, []string{}, "test", l.cfg.Now(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := runtimeconfig.SetDispatchScopeUnpaused(ctx, f.storePath, []string{"ordinary"}, "test", l.cfg.Now(), false); err != nil {
		t.Fatal(err)
	}
	prior, _, err := SetCutoff(ctx, f.storePath, "ms-backlog")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := SetCutoff(ctx, f.storePath, "ms-pilot"); err != nil {
		t.Fatal(err)
	}
	pilot := &runtimeconfig.DispatchPilot{State: runtimeconfig.PilotActive, MilestoneID: "ms-pilot", RootIDs: []string{"pilot-a", "pilot-b"}}
	if _, err := runtimeconfig.SetDispatchPilot(ctx, f.storePath, pilot, "test", l.cfg.Now(), false); err != nil {
		t.Fatal(err)
	}
	assertDispatches := func(loop *Loop, want []string) {
		t.Helper()
		var got []string
		for _, p := range mustPlan(t, loop) {
			if isDispatch(p.decision) {
				got = append(got, p.decision.ItemID)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("dispatches %v, want %v", got, want)
		}
	}
	assertDispatches(l, []string{"linked-repair", "pilot-a", "pilot-b"})
	trunk := runGit(t, f.root, "rev-parse", TrunkRef)
	var live *run.Request
	for _, id := range []string{"pilot-a", "pilot-b", "linked-repair"} {
		plan := mustPlanItem(t, l, id)
		ok, _, err := l.applyPlan(ctx, plan, trunk, l.cfg.Now())
		if err != nil || !ok {
			t.Fatalf("claim %s: applied=%v err=%v", id, ok, err)
		}
		if id == "pilot-a" {
			live = plan.decision.RunRequest
		}
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		start, err := run.ProcessStart(os.Getpid())
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq,runner_pid,runner_start) VALUES(?,?,?,?,?,1,0,'[]',0,?,?)`, live.RunID, live.ItemID, live.LaneID, live.Backend, run.StateRunning, os.Getpid(), start)
		return err
	})
	for _, id := range []string{"ordinary", "pilot-b"} {
		if err := l.holdItemFault(ctx, Candidate{ItemID: id}, ReasonDefinitionSyncFailed, "preserve "+id); err != nil {
			t.Fatal(err)
		}
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		reason, err := heldByDispatchScope(r, "pilot-b")
		if reason != "" {
			t.Errorf("fault removed pilot-b from scope: %s", reason)
		}
		return err
	})
	if _, err := runtimeconfig.SetDispatchPilot(ctx, f.storePath, nil, "test", l.cfg.Now(), false); err != nil {
		t.Fatal(err)
	}
	_, restarted := passFixtureForExisting(t, f)
	restarted.cfg.Policy.Seats = l.cfg.Policy.Seats
	restarted.cfg.TmpUsagePath = t.TempDir()
	assertDispatches(restarted, nil)
	if _, _, err := SetCutoff(ctx, f.storePath, prior.Target); err != nil {
		t.Fatal(err)
	}
	assertDispatches(restarted, nil)
	if _, err := runtimeconfig.LeaveDispatchPilot(ctx, f.storePath, "test", l.cfg.Now(), false); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		sources, set, err := runtimeconfig.ReadDispatchIntakeSourcesPresenceFromReader(r)
		if err != nil {
			return err
		}
		unpaused, err := runtimeconfig.ReadDispatchScopeUnpausedFromReader(r)
		if err != nil {
			return err
		}
		if !set || len(sources) != 0 || !slices.Equal(unpaused, []string{"ordinary"}) {
			t.Errorf("ordinary scope changed: %v %v %v", sources, set, unpaused)
		}
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		for _, id := range []string{"ordinary", "pilot-b"} {
			if faults[id].Detail != "preserve "+id {
				t.Errorf("fault evidence lost for %s: %+v", id, faults[id])
			}
		}
		var state, rank string
		if err = r.QueryRow(`SELECT runs.state, items.rank FROM runs JOIN items ON items.item_id=runs.item_id WHERE run_id=?`, live.RunID).Scan(&state, &rank); err != nil {
			return err
		}
		if state != run.StateRunning || rank != "r-00010" {
			t.Errorf("live run or rank changed: %s %s", state, rank)
		}
		if err = r.QueryRow(`SELECT rank FROM items WHERE item_id='ordinary'`).Scan(&rank); err != nil {
			return err
		}
		if rank != "r-00030" {
			t.Errorf("ordinary rank changed: %s", rank)
		}
		return nil
	})
}
