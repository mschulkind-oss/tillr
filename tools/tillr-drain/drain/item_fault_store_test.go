package drain

import (
	"context"
	"os"
	"slices"
	"testing"

	pilotfaults "github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr-drain/internal/contextdag"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	internalpolicy "github.com/mschulkind-oss/tillr-drain/internal/policy"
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

func TestPilotRungsAndCord(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "ladder", "direct", "high", "live", "low", "broken-a", "broken-b", "broken-c", "parked-a", "parked-b", "parked-c", "repair")
	l.cfg.Policy.Seats = map[string]string{"build": "fixture", "tricky": "fixture", "design": "fixture", "spike": "fixture"}
	catalog, err := internalpolicy.LoadSeatCatalog("../../..")
	if err != nil || catalog == nil {
		t.Fatalf("load shipped seat contract: %v", err)
	}
	l.cfg.Policy.SeatContracts = catalog.Contracts
	l.cfg.Lanes = []string{"lane-1", "lane-2", "lane-3", "lane-4", "lane-5", "lane-6", "lane-7", "lane-8", "lane-9", "lane-10"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := heavy.ReplaceRoadmapMilestones(tx, nil, []heavy.RoadmapMilestone{{ID: "ms-pilot", Heading: "Pilot", RoadmapFile: "docs/roadmap.md", Position: 1}}); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET rank=CASE item_id WHEN 'high' THEN 'r-00001' WHEN 'live' THEN 'r-00080' WHEN 'low' THEN 'r-00090' WHEN 'repair' THEN 'r-00091' ELSE 'r-00030' END,roadmap_file='docs/roadmap.md',roadmap_milestone='Pilot';
 UPDATE items SET intake_source='generated',repair_kind='defect' WHERE item_id='repair'`); err != nil {
			return err
		}
		return item.AddDerivedFromEdge(ctx, tx, "repair", "broken-a")
	})
	if _, _, err := SetCutoff(ctx, f.storePath, "ms-pilot"); err != nil {
		t.Fatal(err)
	}
	if _, err := runtimeconfig.SetDispatchPilot(ctx, f.storePath, &runtimeconfig.DispatchPilot{State: runtimeconfig.PilotActive, MilestoneID: "ms-pilot", RootIDs: []string{"ladder", "direct", "high", "live", "low", "broken-a", "broken-b", "broken-c"}}, "test", l.cfg.Now(), false); err != nil {
		t.Fatal(err)
	}
	read := func(fn func(*store.Reader) error) {
		t.Helper()
		s := openFixture(t, f.storePath)
		defer s.Close()
		if err := s.ReadTx(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	reject := func(id, runID, seat, want string) {
		t.Helper()
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := applyTerminal(tx, run.Record{RunID: runID, ItemID: id, LaneID: "lane-1", Backend: "fixture", Seat: seat, State: run.StateExited, ExitCode: countPtr(0), EndCause: run.EndNormalExit, StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:01Z", ArtifactRefs: []run.ArtifactRef{}}); err != nil {
				return err
			}
			p := refusalPayload{ItemID: id, Seat: seat, Step: RefusalGate, Checks: []EndingCheck{{CheckID: "unit"}}}
			candidate := Candidate{ItemID: id, RunID: runID, HeadSHA: "candidate", BaseSHA: "base"}
			if charged, err := recordPilotCandidateRejection(tx, candidate, p); charged || err != nil {
				t.Fatalf("unattributed gate charged: %t %v", charged, err)
			}
			candidate.BaseGreenChecks = []string{"unit"}
			if charged, err := recordPilotCandidateRejection(tx, candidate, p); !charged || err != nil {
				t.Fatalf("attributed rejection not consumed: %t %v", charged, err)
			}
			return appendEffectOn(tx, RefusalKind, "run", runID, p, l.cfg.Now().UTC())
		})
		read(func(r *store.Reader) error {
			row, _, err := readItemByID(r, id)
			if err != nil {
				return err
			}
			rung, err := internalplanner.ReadPilotRung(r, row)
			if rung.Next != want {
				t.Fatalf("rung for %s = %+v, want %s", id, rung, want)
			}
			return err
		})
	}
	reject("ladder", "build-1", "build", "build")
	reject("ladder", "build-1", "build", "build")
	reject("ladder", "build-2", "build", "tricky")
	reject("ladder", "tricky-1", "tricky", "design")
	reject("direct", "direct-tricky", "tricky", "design")
	design := planPilotTestItem(t, l, "ladder").decision
	if design.Seat != "design" || !pilotDesignDecision(design) || !isDispatch(design) {
		t.Fatalf("forced design not planned: %+v", design)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		row, _, err := readItemByID(tx.Reader(), "ladder")
		if err != nil {
			return err
		}
		if hold, err := claimPilotRung(tx, row, design, false); hold != "" || err != nil {
			t.Fatalf("claim = %q, %v", hold, err)
		}
		_, err = tx.Exec(`UPDATE items SET generation=generation+1,title='Same brief, reformatted' WHERE item_id='ladder'`)
		return err
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		row, _, err := readItemByID(tx.Reader(), "ladder")
		if err != nil {
			return err
		}
		if hold, err := claimPilotRung(tx, row, design, false); hold != internalplanner.PilotRungSpent || err != nil {
			t.Fatalf("duplicate claim = %q, %v", hold, err)
		}
		return nil
	})
	t.Run("spike-finishes-same-move", func(t *testing.T) {
		req := spikeRequest{Version: 1, Mode: "research", Question: "Which receipt is authoritative?", Method: "Trace the writer", Stop: "Stop at the first matching receipt"}
		stage, err := req.stage()
		if err != nil {
			t.Fatal(err)
		}
		at := l.cfg.Now().UTC()
		fixtureWrite(t, f, func(tx *store.Tx) error { return admitSpike(ctx, tx, design, req, stage, at) })
		read(func(r *store.Reader) error {
			var child string
			if err := r.QueryRow(`SELECT child_id FROM recovery_episodes WHERE item_id=? AND slot=?`, design.ItemID, spikeSlot).Scan(&child); err != nil {
				return err
			}
			admitted, err := internalplanner.ReadPilotAdmission(r)
			if err != nil {
				return err
			}
			if !admitted[child] {
				t.Fatalf("forced spike child %s was parked outside its parent's pilot", child)
			}
			return nil
		})
		fixtureWrite(t, f, func(tx *store.Tx) error {
			var spike string
			if err := tx.QueryRow(`SELECT episode_id FROM recovery_episodes WHERE item_id=? AND slot=?`, design.ItemID, spikeSlot).Scan(&spike); err != nil {
				return err
			}
			return finishSpike(tx, spike, design.ItemID, "answered", contextdag.SpikeReference{Episode: spike, Question: req.Question, SHA256: "test-result"}, at)
		})
		resumed := design
		next := *design.RunRequest
		next.RunID = markRunID(next.RunID, spikeRestart)
		resumed.RunRequest = &next
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := applyTerminal(tx, run.Record{RunID: next.RunID, ItemID: design.ItemID, LaneID: design.LaneID, Backend: "fixture", Seat: "design", State: run.StateExited, ExitCode: countPtr(0), EndCause: run.EndNormalExit, StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:01Z", ArtifactRefs: []run.ArtifactRef{}}); err != nil {
				return err
			}
			return l.finishPilotDesign(ctx, tx, resumed, `OWNER_QUESTION: {"question":"Which behavior should remain?","choices":["Keep compatibility","Adopt the new behavior"],"evidence":"Spike found both receipts."}`, "head", true, at)
		})
		read(func(r *store.Reader) error {
			var got string
			if err := r.QueryRow(`SELECT forced_outcome FROM pilot_rung_episodes WHERE item_id=? AND forced_run=?`, design.ItemID, design.RunRequest.RunID).Scan(&got); err != nil {
				return err
			}
			if got != "owner-question" {
				t.Fatalf("spike did not complete original move: %s", got)
			}
			var pending int
			if err := r.QueryRow(`SELECT COUNT(*) FROM owner_notification_obligations WHERE item_id=? AND state='pending'`, design.ItemID).Scan(&pending); err != nil {
				return err
			}
			if pending != 1 {
				t.Fatalf("owner notification count = %d", pending)
			}
			return nil
		})
	})

	raise := func(id, reason string) int64 {
		t.Helper()
		var seq int64
		fixtureWrite(t, f, func(tx *store.Tx) error {
			var err error
			seq, err = l.writeItemFaultRowsTx(tx, ItemFault{ItemID: id, Reason: reason, Detail: "test evidence"})
			return err
		})
		return seq
	}
	raise("broken-c", ReasonDefinitionSyncFailed)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at) VALUES('ask','direct','lane-1','fixture','exited',1,2)`); err != nil {
			return err
		}
		return publishRecoveryOwnerQuestion(tx, item.Conflict{ItemID: "direct", ConflictID: "ordinary-owner-ask", RunID: "ask", Status: "owner", WaitingOn: "owner", Text: "Choose whether to retain the compatibility behavior."}, true, l.cfg.Now())
	})
	first := raise("broken-a", ReasonBoundaryScopeEscape)
	duplicate := raise("broken-a", ReasonBoundaryScopeEscape)
	second := raise("broken-b", ReasonBoundaryScopeEscape)
	for _, id := range []string{"parked-a", "parked-b", "parked-c"} {
		raise(id, ReasonBoundaryScopeEscape)
	}
	pressure := func(admitted, cords int) {
		t.Helper()
		read(func(r *store.Reader) error {
			got, err := pilotfaults.ReadPilotPressure(r)
			if err != nil {
				return err
			}
			if got.AdmittedBroken != admitted || got.Parked != 3 || len(got.Cords) != cords {
				t.Fatalf("pressure = %+v", got)
			}
			return nil
		})
	}
	pressure(2, 0)
	live := planPilotTestItem(t, l, "live")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	if ok, work, err := l.applyPlan(ctx, live, tip, l.cfg.Now()); err != nil || !ok || work == nil {
		t.Fatalf("start in-flight control: %v %+v %v", ok, work, err)
	}
	before := planPilotTestItem(t, l, "low")
	if !isDispatch(before.decision) {
		t.Fatalf("bucket A/B or parked faults blocked low: %+v", before.decision)
	}
	raise("broken-c", ReasonBoundaryScopeEscape)
	pressure(3, 1)
	for _, id := range []string{"high", "repair"} {
		if d := planPilotTestItem(t, l, id).decision; !isDispatch(d) {
			t.Fatalf("%s held by cord: %s", id, d.Reason)
		}
	}
	if d := planPilotTestItem(t, l, "live").decision; d.Reason == pilotfaults.PilotCordHold {
		t.Fatal("cord stopped existing execution")
	}
	if got := planPilotTestItem(t, l, "low").decision; got.Reason != pilotfaults.PilotCordHold {
		t.Fatalf("cap did not hold low: %+v", got)
	}
	if ok, work, err := l.applyPlan(ctx, before, runGit(t, f.root, "rev-parse", TrunkRef), l.cfg.Now()); err != nil || ok || work != nil {
		t.Fatalf("stale dispatch crossed cap: %v %+v %v", ok, work, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := ClearItemFault(tx, "broken-a", duplicate, l.cfg.Now()); err != nil {
			return err
		}
		for _, x := range []struct {
			id  string
			seq int64
		}{{"broken-a", first}, {"broken-b", second}} {
			if _, err := l.recordPilotBroken(tx, "episode:"+x.id, x.id, "self-healing-stalled", true, x.seq, l.cfg.Now()); err != nil {
				return err
			}
		}
		return nil
	})
	pressure(3, 3)
	if d := planPilotTestItem(t, l, "repair").decision; d.Reason != pilotfaults.PilotCordHold {
		t.Fatalf("repair bypassed the unrelated second cord: %s", d.Reason)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return pilotfaults.ReleasePilotFaultProof(tx, "broken-a", first) })
	pressure(3, 2) // The duplicate fault is independently unresolved.
	fixtureWrite(t, f, func(tx *store.Tx) error { return pilotfaults.ReleasePilotFaultProof(tx, "broken-b", second) })
	pressure(2, 0)
	if d := planPilotTestItem(t, l, "repair").decision; !isDispatch(d) {
		t.Fatalf("repair not resumed after matching proofs: %s", d.Reason)
	}
}

func planPilotTestItem(t *testing.T, l *Loop, id string) plannedApplication {
	t.Helper()
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == id {
			return p
		}
	}
	t.Fatalf("no plan for %s", id)
	return plannedApplication{}
}
