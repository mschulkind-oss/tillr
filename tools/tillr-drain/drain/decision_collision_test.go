package drain

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// The design dispatch for a raised conflict names the attempt its run id names. Measured
// 2026-11-18: an item whose earlier run was judged (so its prior-run count skips that run)
// planned run a13 under attempt 12, whose decision id was the a12 dispatch's, and the store's
// refusal of the second row faulted the loop at every start.
func TestAConflictsDesignDispatchNamesTheAttemptOfItsRun(t *testing.T) {
	t.Parallel()
	lanes := []string{"lane-1"}
	priors := make([]priorRun, 11)
	for i := range priors {
		priors[i] = priorRun{RunID: attemptRunID("item-a", i+1)}
	}
	p := planner{
		Tick:     Pass{AvailableLanes: &lanes},
		Policy:   &Policy{Seats: map[string]string{"build": "fixture", "design": "designer"}, Backends: map[string]Backend{"fixture": {Adapter: "fixture"}, "designer": {Adapter: "fixture"}}},
		Priors:   map[string][]priorRun{"item-a": priors},
		Attempts: map[string]int{"item-a": 13},
		Held:     map[string]bool{}, Assigned: map[string]bool{},
	}
	d := p.ConflictDecision(itemRow{ItemID: "item-a"}, item.Conflict{ConflictID: "conflict-run-item-a-a12", ItemID: "item-a", RunID: "run-item-a-a12", BodyRef: "docs/x.md#a", Text: "# run report", WaitingOn: "design", Status: "raised"})
	if d.Action != ActionDispatch || d.RunRequest == nil {
		t.Fatalf("no design dispatch: %+v", d)
	}
	if d.RunRequest.RunID != "run-item-a-a13" || d.Attempt != 13 || !strings.Contains(d.DecisionID, "-a13-") {
		t.Fatalf("run %s, attempt %d, decision %s: the decision must name its run's attempt", d.RunRequest.RunID, d.Attempt, d.DecisionID)
	}
}

// A landing repair carries its parent's run ID plus a suffix, but settles under its
// own attempt. A design redispatch must not use that attempt for a second settlement.
func TestConflictDesignSettlesAfterAnsweredWorkerAndLandingRepair(t *testing.T) {
	t.Run("review-progress-leaves-room-for-design", func(t *testing.T) {
		conflictDesignAfterLandingRepair(t, 8)
	})
	t.Run("five-non-converging-attempts-hold-before-design", func(t *testing.T) {
		conflictDesignAfterLandingRepair(t, 6)
	})
}

func conflictDesignAfterLandingRepair(t *testing.T, passedReviewAttempt int) {
	t.Helper()
	ctx := context.Background()
	f, l := passFixture(t)
	l.cfg.Policy.Seats = map[string]string{"build": "fixture", "design": "fixture"}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	at := l.cfg.Now()
	const id, bodyRef = "item-a", "docs/work.md#work"
	// Publish the body ref in the initial definition event, not just in the projection.
	// Otherwise the next state update appears to change the definition and resets the breaker.
	s, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	seedRefusalItemWithBodyRef(t, s, id, at, bodyRef)
	finish := func(tx *store.Tx, runID, lane string) error {
		return applyTerminal(tx, run.Record{RunID: runID, ItemID: id, LaneID: lane, Backend: "fixture",
			State: run.StateExited, ExitCode: code(0), StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{}, EndCause: run.EndNormalExit})
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for i := 1; i <= 10; i++ {
			if err := finish(tx, attemptRunID(id, i), "lane-1"); err != nil {
				return err
			}
		}
		// The high ordinals exercise allocation. Only the runs after the passing review
		// check count toward the current non-convergence streak.
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome, seat) VALUES(?, ?, 'check', ?, 'passed', 'review')`, id, passedReviewAttempt, attemptRunID(id, passedReviewAttempt)); err != nil {
			return err
		}
		return item.RecordConflict(tx, item.Conflict{ConflictID: "conflict-first", ItemID: id, RunID: attemptRunID(id, 10),
			BodyRef: bodyRef, Text: "The conflict is answered.", Status: "answered", WaitingOn: "build"}, at)
	})
	claim := func(p plannedApplication) *pendingWork {
		t.Helper()
		ok, work, err := l.applyPlan(ctx, p, base, at)
		if err != nil || !ok || work == nil {
			t.Fatalf("apply %s: ok=%v work=%v err=%v; next reason=%s", p.decision.DecisionID, ok, work, err, decisionFor(t, l, id).decision.Reason)
		}
		return work
	}
	settle := func(req *run.Request) Decision {
		t.Helper()
		fixtureWrite(t, f, func(tx *store.Tx) error { return finish(tx, req.RunID, req.LaneID) })
		p := decisionFor(t, l, id)
		if d := p.decision; d.Action != ActionSettle || d.To != "candidate" || d.RunRequest == nil || d.RunRequest.RunID != req.RunID {
			t.Fatalf("not settling %s to candidate: %+v", req.RunID, d)
		}
		claim(p)
		return p.decision
	}

	charged := 10 - passedReviewAttempt
	requireConflictBreaker(t, f, id, charged, 0, "", "")
	p := decisionFor(t, l, id)
	answered, _ := conflictOf(t, f, id)
	if d := p.decision; d.Action != ActionDispatch || d.Reason != ReasonConflictAnswered || d.Attempt != 11 || d.ConflictID != answered.ConflictID || answered.WaitingOn != "build" {
		t.Fatalf("not the answered worker's dispatch: %+v", d)
	}
	worker := claim(p).Decision
	settle(worker.RunRequest)
	trip := ""
	if passedReviewAttempt == 6 {
		trip = "non-converging"
	}
	requireConflictBreaker(t, f, id, charged+1, 0, trip, "")
	// Start where the squash-conflict handler hands the lane to its inline repair.
	// The worker has been judged; its row counts for repair allocation, not for priors.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, judgeRequestKind, worker.RunRequest.RunID, struct{}{}, at)
	})
	// The judge-owned terminal row no longer consumes a breaker slot, but the
	// ordinal allocator must not reuse its attempt number.
	requireConflictBreaker(t, f, id, charged, 0, "", "")
	ordinal, err := l.nextItemAttempt(ctx, id)
	if err != nil || ordinal != 12 {
		t.Fatalf("repair attempt = %d, err=%v", ordinal, err)
	}
	req := *worker.RunRequest
	req.RunID = req.RunID + "-repair"
	repair := Decision{ItemID: id, LaneID: worker.LaneID, From: "candidate", To: "running", Action: ActionDispatch,
		Reason: ReasonReturned, Seat: worker.Seat, Attempt: ordinal, RunRequest: &req}
	identifyDecision(&repair)
	if err := l.handoffRepair(ctx, Candidate{ItemID: id, RunID: worker.RunRequest.RunID}, repair, base); err != nil {
		t.Fatal(err)
	}
	repaired := settle(&req)
	if err := l.markExamined(ctx, repair); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return item.RecordConflict(tx, item.Conflict{ConflictID: "conflict-repair", ItemID: id, RunID: req.RunID,
			BodyRef: bodyRef, Text: "The repair conflicted again.", Status: "raised", WaitingOn: "design"}, at)
	})

	p = decisionFor(t, l, id)
	c, _ := conflictOf(t, f, id)
	if c.Status != "raised" || c.WaitingOn != "design" || c.RunID != req.RunID || p.decision.ConflictID != c.ConflictID {
		t.Fatalf("repair conflict lost its design mover: conflict=%+v decision=%+v", c, p.decision)
	}
	if passedReviewAttempt == 6 {
		cb := requireConflictBreaker(t, f, id, 5, 0, "non-converging", "")
		if d := p.decision; d.Action != ActionHold || d.Reason != cb.Reason() || d.SupersedesRunID != req.RunID || d.RunRequest != nil {
			t.Fatalf("non-convergence must preempt the persisted design route: %+v", d)
		}
		return
	}
	requireConflictBreaker(t, f, id, 3, 0, "", "")
	if d := p.decision; d.Action != ActionDispatch || d.Reason != ReasonConflictDesign || d.Seat != "design" {
		t.Fatalf("not the design redispatch: %+v", d)
	}
	design := claim(p).Decision
	settled := settle(design.RunRequest)
	requireConflictBreaker(t, f, id, 4, 0, "", "")
	if design.Attempt != 13 || settled.DecisionID == repaired.DecisionID {
		t.Fatalf("design reused the repair attempt: repair=%s design=%s", repaired.DecisionID, settled.DecisionID)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		for _, d := range []Decision{repaired, settled} {
			var runID string
			if err := r.QueryRow(`SELECT run_id FROM dispatches WHERE decision_id=? AND action='settle'`, d.DecisionID).Scan(&runID); err != nil {
				return err
			}
			if runID != d.RunRequest.RunID {
				t.Errorf("%s records %s, want %s", d.DecisionID, runID, d.RunRequest.RunID)
			}
		}
		faults, err := ReadItemFaults(r)
		if err == nil && faults[id].Seq != 0 {
			t.Errorf("settlement left an item fault: %+v", faults[id])
		}
		return err
	})
}

func requireConflictBreaker(t *testing.T, f refusalLoopFixture, id string, total, failed int, trippedBy, resetRun string) runhistory.CircuitBreakerState {
	t.Helper()
	var cb runhistory.CircuitBreakerState
	fixtureRead(t, f, func(r *store.Reader) error {
		states, err := runhistory.ReadCircuitBreakerStatesForItems(r, []string{id})
		cb = states[id]
		return err
	})
	if cb.ItemID != id || cb.TotalAttempts != total || cb.FailedAttempts != failed || cb.Tripped != (trippedBy != "") || cb.TrippedBy != trippedBy || cb.Reset.SupersededRunID != resetRun || (cb.Reset.AtMS != 0) != (resetRun != "") {
		t.Fatalf("breaker for %s = %+v, want %d total, %d failed, trip %q, reset %q", id, cb, total, failed, trippedBy, resetRun)
	}
	return cb
}

// A planned decision whose id the store already holds with other columns holds that one
// item with a named fault, and the loop goes on: it is never a loop fault.
func TestADecisionCollisionHoldsTheItemAndNotTheLoop(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	holdWALKeeper(t, f.storePath)
	base := commitBlock(t, f.root, "item-a", "- **c1:** the only version")
	runGit(t, f.root, "update-ref", GreenRef, base)
	p := decisionFor(t, l, "item-a")
	if p.decision.Action != ActionDispatch {
		t.Fatalf("no dispatch planned: %+v", p.decision)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO dispatches (decision_id, item_id, lane_id, run_id, action, reason, dispatched_at) VALUES (?, ?, 'lane-other', 'run-other', 'dispatch', 'earlier', 0)`, p.decision.DecisionID, p.decision.ItemID)
		return err
	})
	ok, work, err := l.applyPlan(context.Background(), p, base, l.cfg.Now())
	if err != nil || ok || work != nil {
		t.Fatalf("a decision collision reached the loop: ok=%v work=%v err=%v", ok, work, err)
	}
	next := decisionFor(t, l, "item-a")
	if next.decision.Action != ActionHold || next.decision.Reason != ReasonDecisionCollision {
		t.Fatalf("the item is not held for the collision: %+v", next.decision)
	}
}

func TestFirstNodeSettlesAfterQuotaReopens(t *testing.T) {
	for _, collide := range []bool{false, true} {
		t.Run(fmt.Sprintf("inject_collision=%t", collide), func(t *testing.T) {
			ctx := context.Background()
			f, l, _ := workflowLoopFixture(t, "")
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			at := l.cfg.Now().UTC().Truncate(time.Second)
			reset := at.Add(time.Hour)
			l.cfg.Now = func() time.Time { return at }
			finish := func(wantRun string, exit int, log string) plannedApplication {
				t.Helper()
				p := decisionFor(t, l, "item-a")
				if d := p.decision; d.Action != ActionDispatch || d.RunRequest == nil || d.RunRequest.RunID != wantRun || d.Attempt != 1 || d.NodeIndex != 0 || d.LaneID != "lane-1" {
					t.Fatalf("not the expected first node (%s): %+v", wantRun, d)
				}
				ok, work, err := l.applyPlan(ctx, p, base, at)
				if err != nil || !ok || work == nil {
					t.Fatalf("claim %s: ok=%v err=%v", wantRun, ok, err)
				}
				staged, err := l.stageDispatches(ctx, []Decision{work.Decision}, work.BaseSHA, &LoopResult{})
				if err != nil || len(staged) != 1 {
					t.Fatalf("stage %s: %+v / %v", wantRun, staged, err)
				}
				d := staged[0]
				path := filepath.Join(f.root, wantRun+".report")
				writeForkFile(t, path, log)
				rec := run.Record{RunID: wantRun, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend,
					State: run.StateExited, ExitCode: code(exit), StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
					ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: path}}}
				fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
				p = decisionFor(t, l, "item-a")
				if d := p.decision; d.Action != ActionSettle || d.RunRequest == nil || d.RunRequest.RunID != wantRun {
					t.Fatalf("not settling %s: %+v", wantRun, d)
				}
				return p
			}
			settle := func(p plannedApplication) {
				t.Helper()
				ok, work, err := l.applyPlan(ctx, p, base, at)
				if err != nil || !ok || work == nil {
					t.Fatalf("claim settlement %s: ok=%v err=%v; next: %+v", p.decision.DecisionID, ok, err, decisionFor(t, l, "item-a").decision)
				}
				out := l.examineClaimed(ctx, p.decision, work, at, &PassTiming{}, nil).outcome
				if out.err != nil || out.stop != "" {
					t.Fatalf("settle %s: %+v", p.decision.DecisionID, out)
				}
			}
			first := finish("run-item-a-a1-n1", 2, fmt.Sprintf("# run report\nrate limit kind: five-hour\nstatus: rejected\nfraction: 1\nreset: %d\n---\nquota exhausted\n", reset.Unix()))
			settle(first)
			if d := decisionFor(t, l, "item-a").decision; d.Reason != ReasonBackendWindow || d.LaneID != "" || !strings.Contains(d.BackendHoldCause, first.decision.RunRequest.RunID) {
				t.Fatalf("quota refusal did not release lane and name its run: %+v", d)
			}
			at = reset.Add(time.Second)
			second := finish("run-item-a-a1-n1-fresh", 1, "The retried step ran and reported failure.\nRESULT: failed\n")
			if !collide {
				settle(second)
				fixtureRead(t, f, func(r *store.Reader) error {
					var outcome string
					if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id=?`, second.decision.RunRequest.RunID).Scan(&outcome); err != nil {
						return err
					}
					if outcome != "failed" {
						t.Errorf("node outcome = %q, want failed", outcome)
					}
					return nil
				})
				if d := decisionFor(t, l, "item-b").decision; d.Action != ActionDispatch || d.LaneID != "lane-1" {
					t.Fatalf("settled node did not free its lane: %+v", d)
				}
				return
			}
			// Supply a genuine conflicting row, independently of the old quota bug.
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO dispatches (decision_id, item_id, action, reason, dispatched_at) VALUES (?, 'item-a', 'settle', 'different', 0)`, second.decision.DecisionID)
				return err
			})
			var report bytes.Buffer
			l.cfg.Report = &report
			if ok, work, err := l.applyPlan(ctx, second, base, at); ok || work != nil || err != nil {
				t.Fatalf("collision escaped its item: ok=%v work=%+v err=%v", ok, work, err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				faults, err := ReadItemFaults(r)
				if err != nil {
					return err
				}
				fault := faults["item-a"]
				answer, err := Why(r, Pass{Now: at.Format(time.RFC3339), AvailableLanes: &l.cfg.Lanes, StorePath: f.storePath}, l.cfg.Policy, nil)
				if err != nil {
					return err
				}
				command := fmt.Sprintf("tillr drain clear-fault --store '%s' --item 'item-a' --fault %d", f.storePath, fault.Seq)
				if !strings.Contains(report.String(), command) {
					t.Errorf("loop report omits %q: %s", command, &report)
				}
				for _, row := range answer.Rows {
					if row.ItemID != "item-a" {
						continue
					}
					if fault.Seq == 0 || row.Reason != ReasonDecisionCollision || !strings.Contains(row.Why, command) || !strings.Contains(row.Mover, command) ||
						(row.LaneStatus != "released" && !strings.Contains(row.LaneReason, second.decision.RunRequest.RunID)) {
						t.Errorf("expected collision hold with lane explanation and %q: %+v", command, row)
					}
					return nil
				}
				t.Fatal("why omitted item-a")
				return nil
			})
		})
	}
}

// A decision collision while settling one run holds that run's item with a named fault and
// the loop goes on; other settle errors keep their recorded rules.
func TestASettleErrorHoldsTheItemAndNotTheLoop(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	holdWALKeeper(t, f.storePath)
	base := commitBlock(t, f.root, "item-a", "- **c1:** the only version")
	runGit(t, f.root, "update-ref", GreenRef, base)
	result := &LoopResult{}
	stop, err := l.takeCompletion(runCompletion{id: "run-item-a-a1", itemID: "item-a", step: "settle", outcome: laneOutcome{err: &decisionCollisionError{ExitError: Internalf("the decision x is already recorded with different columns").(*ExitError), DecisionID: "x", ItemID: "item-a"}}}, result)
	if err != nil || stop != "" || result.StopItemID != "" {
		t.Fatalf("a settle error stopped the loop: stop=%q err=%v result=%+v", stop, err, result)
	}
	next := decisionFor(t, l, "item-a")
	if next.decision.Action != ActionHold || next.decision.Reason != ReasonDecisionCollision {
		t.Fatalf("the item is not held for its settle collision: %+v", next.decision)
	}
	// A settle error of another class keeps its recorded rule and ends the loop.
	if _, err := l.takeCompletion(runCompletion{id: "run-item-a-a2", itemID: "item-a", step: "run", outcome: laneOutcome{err: Internalf("reading the gate.plan payload failed")}}, &LoopResult{}); err == nil {
		t.Fatal("an unrecordable judgment was held on one item instead of failing the step")
	}
}

// Two runs of one workflow node at one attempt settle to the same position. Measured
// 2026-12-04: clearing a decision-collision fault re-recorded it on the next pass, because the
// settle's decision id named only attempt, node and positions, so the second run's settle
// met the first run's row with different columns. The settle's id names its run.
func TestSettleDecisionIDNamesItsRun(t *testing.T) {
	t.Parallel()
	settle := func(runID string) Decision {
		d := Decision{ItemID: "item-a", Action: ActionSettle, From: "running", To: "candidate", Attempt: 2, NodeIndex: 0,
			Workflow: &Workflow{}, RunRequest: &run.Request{RunID: runID}}
		identifyDecision(&d)
		return d
	}
	first, second := settle("run-item-a-a2-n1"), settle("run-item-a-a2-n1-retry")
	if first.DecisionID == second.DecisionID {
		t.Fatalf("two runs of one node share decision id %s", first.DecisionID)
	}
	if again := settle("run-item-a-a2-n1"); again.DecisionID != first.DecisionID {
		t.Fatalf("one run's settle changed id: %s then %s", first.DecisionID, again.DecisionID)
	}
}

func TestSettleAfterBackendMovedResumeDoesNotCollide(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixtureWithLanes(t, 1, "item-a")
	if err := os.MkdirAll(filepath.Join(f.root, "config/tillr/workflows"), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/single-worker@v1.json"), `{"name":"single-worker","version":1,"stages":[{"id":"work","kind":"agent","seat":"build","access":"write"}],"edges":[]}`)
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "single-worker workflow")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET workflow='single-worker@v1', seat='build', body_ref='' WHERE item_id='item-a'`)
		return err
	})
	stage := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
	l := f.loop(t, &recordingSteps{}, stage)
	holdWALKeeper(t, f.storePath)
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.DisableFilingRead = true
	l.cfg.Policy.Seats = map[string]string{"build": "backend-a"}
	l.cfg.Policy.Backends = map[string]Backend{
		"backend-a": {Adapter: "backend-a"},
		"backend-b": {Adapter: "backend-b"},
	}

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	at := l.cfg.Now().UTC().Truncate(time.Second)

	// 1. Dispatch run-item-a-a1-n1 on backend-a.
	dispatchPlan := decisionFor(t, l, "item-a")
	if d := dispatchPlan.decision; d.Action != ActionDispatch || d.RunRequest == nil || d.RunRequest.Backend != "backend-a" {
		t.Fatalf("initial plan = %+v, want ActionDispatch on backend-a", d)
	}
	ok, work, err := l.applyPlan(ctx, dispatchPlan, base, at)
	if err != nil || !ok || work == nil {
		t.Fatalf("claim dispatch: ok=%v work=%v err=%v", ok, work, err)
	}
	runID := work.Decision.RunRequest.RunID

	// 2. Run pauses on backend-a; ActionSettle records the settle row with backend = "backend-a".
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{
			RunID: runID, ItemID: "item-a", LaneID: "lane-1", Backend: "backend-a",
			State: run.StatePaused, EndCause: run.EndRestart,
			StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{},
		})
	})
	pauseSettle := decisionFor(t, l, "item-a")
	if d := pauseSettle.decision; d.Action != ActionSettle || d.RunRequest == nil || d.RunRequest.Backend != "backend-a" {
		t.Fatalf("pause settle plan = %+v, want ActionSettle on backend-a", d)
	}
	if ok, _, err := l.applyPlan(ctx, pauseSettle, base, at); err != nil || !ok {
		t.Fatalf("claim pause settle: ok=%v err=%v", ok, err)
	}

	// 3. Backend moves from backend-a to backend-b (drain.backend-moved) and run.resume
	// resumes the same run_id on backend-b in a fresh session.
	delete(l.cfg.Policy.Backends, "backend-a")
	l.cfg.Policy.Seats["build"] = "backend-b"
	resumedReq := *pauseSettle.decision.RunRequest
	resumedReq.Backend = "backend-b"
	resumedReq.Resume = true
	resumedReq.FreshSession = true
	if err := recordBackendMove(ctx, l.cfg.Store, BackendMove{
		ItemID:      "item-a",
		RunID:       runID,
		Seat:        "build",
		NodeID:      resumedReq.NodeID,
		FromBackend: "backend-a",
		ToBackend:   "backend-b",
		Reason:      ReasonBackendMissing,
	}, at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffectOn(tx, run.ResumeKind, "run", runID, map[string]any{
			"request":    resumedReq,
			"run_id":     runID,
			"item_id":    "item-a",
			"lane_id":    "lane-1",
			"backend":    "backend-b",
			"session_id": "33b5f2d2-0cd4-4a49-b293-c58f5635561f",
			"resumed_at": at.Add(2 * time.Second).Format(time.RFC3339),
		}, at.Add(2*time.Second)); err != nil {
			return err
		}
		return applyTerminal(tx, run.Record{
			RunID: runID, ItemID: "item-a", LaneID: "lane-1", Backend: "backend-b",
			State: run.StateExited, ExitCode: code(0), Resumed: true,
			StartedAt: at.Add(2 * time.Second).Format(time.RFC3339), FinishedAt: at.Add(3 * time.Second).Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{}, EndCause: run.EndNormalExit,
		})
	})

	// 4. Post-finish ActionSettle on backend-b must succeed without DecisionCollisionError.
	finishSettle := decisionFor(t, l, "item-a")
	if d := finishSettle.decision; d.Action != ActionSettle || d.RunRequest == nil || d.RunRequest.RunID != runID || d.RunRequest.Backend != "backend-b" {
		t.Fatalf("post-resume settle plan = %+v, want ActionSettle for %s on backend-b", d, runID)
	}
	if ok, _, err := l.applyPlan(ctx, finishSettle, base, at.Add(4*time.Second)); err != nil || !ok {
		t.Fatalf("post-resume ActionSettle failed: ok=%v err=%v; next=%+v", ok, err, decisionFor(t, l, "item-a").decision)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if faults["item-a"].Seq != 0 {
			t.Fatalf("unexpected item fault after post-resume settle: %+v", faults["item-a"])
		}
		var count int
		if err := r.QueryRow(`SELECT count(*) FROM dispatches WHERE item_id='item-a' AND action='settle' AND run_id=?`, runID).Scan(&count); err != nil {
			return err
		}
		if count != 2 {
			t.Fatalf("settle rows for %s = %d, want 2 (backend-a and backend-b)", runID, count)
		}
		return nil
	})
}
