package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/statedending"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func providerTimeoutRecord(runID, itemID, laneID, backend, msg string) run.Record {
	return run.Record{
		RunID:         runID,
		ItemID:        itemID,
		LaneID:        laneID,
		Backend:       backend,
		State:         run.StateExited,
		EndCause:      run.EndProviderError,
		ProviderError: msg,
		ExitCode:      code(1),
		StartedAt:     "2026-12-10T10:00:00Z",
		FinishedAt:    "2026-12-10T10:01:30Z",
	}
}

// A terminal provider timeout on a workflow node records a structured stalled
// node_exception and immediately holds the item with an explicit provider-timeout
// fault rather than restarting blindly or falling into silent run-unjudged.
func TestProviderTimeoutWorkflowNodePropagatesStalledHold(t *testing.T) {
	for _, tc := range []struct {
		name string
		msg  string
	}{
		{"header-timeout", "request timeout: response headers timed out"},
		{"body-timeout", "request body timeout"},
		{"pi-stream-idle-timeout", "Provider stream timed out: no data for 60000ms (streamIdleTimeoutMs)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, _ := workflowLoopFixture(t, "")
			ctx := context.Background()
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			p := mustPlan(t, l)[0]
			if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
				t.Fatalf("claim: %v %v", ok, err)
			}
			d := p.decision
			d.Seat = "build"
			runGit(t, l.laneTarget(d.LaneID), "reset", "--hard", base)
			rec := providerTimeoutRecord(d.RunRequest.RunID, d.ItemID, d.LaneID, "fixture", tc.msg)
			fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })

			result := &LoopResult{}
			handled, err := l.settleNode(ctx, d, rec, "", base, result, false)
			if err != nil || !handled {
				t.Fatalf("settleNode = (%v, %v), want (true, nil)", handled, err)
			}
			if result.InfraFailures != 1 {
				t.Fatalf("InfraFailures = %d, want 1", result.InfraFailures)
			}

			fixtureRead(t, f, func(r *store.Reader) error {
				var exKind, exObs string
				if err := r.QueryRow(
					`SELECT kind, observation FROM node_exceptions WHERE item_id = ? AND run_id = ? ORDER BY id DESC LIMIT 1`,
					d.ItemID, rec.RunID,
				).Scan(&exKind, &exObs); err != nil {
					t.Fatalf("reading node_exceptions: %v", err)
				}
				if exKind != statedending.ExceptionStalled {
					t.Errorf("node_exceptions.kind = %q, want %q", exKind, statedending.ExceptionStalled)
				}
				if exObs != "provider-timeout: "+tc.msg {
					t.Errorf("node_exceptions.observation = %q, want %q", exObs, "provider-timeout: "+tc.msg)
				}

				var endingCount int
				if err := r.QueryRow(
					`SELECT COUNT(*) FROM node_endings WHERE item_id = ? AND run_id = ?`,
					d.ItemID, rec.RunID,
				).Scan(&endingCount); err != nil {
					return err
				}
				if endingCount != 0 {
					t.Errorf("node_endings count = %d, want 0 for stalled provider-timeout exception", endingCount)
				}

				faults, err := ReadItemFaults(r)
				if err != nil {
					return err
				}
				fault := faults[d.ItemID]
				if fault.Reason != ReasonInfrastructureRepeat {
					t.Errorf("item fault reason = %q, want %q", fault.Reason, ReasonInfrastructureRepeat)
				}
				if !strings.Contains(fault.Detail, "stalled (provider-timeout):") || !strings.Contains(fault.Detail, tc.msg) {
					t.Errorf("item fault detail = %q, want stalled (provider-timeout) and %q", fault.Detail, tc.msg)
				}
				return nil
			})

			var itemADecision *Decision
			for _, pl := range mustPlan(t, l) {
				if pl.decision.ItemID == d.ItemID {
					dec := pl.decision
					itemADecision = &dec
					break
				}
			}
			if itemADecision == nil || itemADecision.Action != ActionHold || itemADecision.Reason != ReasonInfrastructureRepeat {
				t.Fatalf("next plan for %s = %+v, want ActionHold/%s (never %s)", d.ItemID, itemADecision, ReasonInfrastructureRepeat, ReasonRunUnjudged)
			}
		})
	}
}

// A single-run item (no multi-stage workflow) ending with a terminal provider
// timeout is held immediately with an explicit stalled provider-timeout fault
// rather than an opaque failure or silent run-unjudged.
func TestProviderTimeoutSingleRunHoldsStalled(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	const timeoutMsg = "request body timeout: modelTimeoutException"
	steps := &funcSteps{
		Steps: &recordingSteps{},
		run: func(ctx context.Context, req run.Request) (run.Record, string, error) {
			rec := providerTimeoutRecord(req.RunID, req.ItemID, req.LaneID, req.Backend, timeoutMsg)
			fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
			return rec, "", nil
		},
	}
	l := f.loop(t, steps, stubStager{})
	l.cfg.ExitOnStalled = true
	l.cfg.ExitWhenDrained = false

	res, err := l.Run(context.Background())
	if err != nil {
		t.Fatalf("Loop.Run: %v", err)
	}
	if res.Stop != StopQueueStalled {
		t.Fatalf("Loop.Run stop = %q (detail=%q), want %q", res.Stop, res.Detail, StopQueueStalled)
	}
	if StopExitCode(res.Stop) != 1 {
		t.Fatalf("StopExitCode(%q) = %d, want 1", res.Stop, StopExitCode(res.Stop))
	}
	if !strings.Contains(res.Detail, "item-a ("+ReasonInfrastructureRepeat+")") {
		t.Fatalf("Loop.Run detail = %q, want item-a (%s)", res.Detail, ReasonInfrastructureRepeat)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		fault := faults["item-a"]
		if fault.Reason != ReasonInfrastructureRepeat {
			t.Errorf("item fault reason = %q, want %q", fault.Reason, ReasonInfrastructureRepeat)
		}
		if !strings.Contains(fault.Detail, "stalled (provider-timeout):") || !strings.Contains(fault.Detail, timeoutMsg) {
			t.Errorf("item fault detail = %q, want stalled (provider-timeout) and %q", fault.Detail, timeoutMsg)
		}
		return nil
	})
}

func TestExitOnStalledSignalsWhenAllWorkHeld(t *testing.T) {
	holdItemWithFault := func(t *testing.T, f refusalLoopFixture, l *Loop, itemID string) {
		t.Helper()
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return l.holdItemFaultTx(tx, Candidate{ItemID: itemID, LaneID: "lane-1", RunID: "run-1"}, ReasonInfrastructureRepeat,
				"stalled (provider-timeout): request timeout: response headers timed out")
		})
	}

	t.Run("ExitOnStalled exits queue-stalled with exit code 1 when all work is held", func(t *testing.T) {
		f := newRefusalLoopFixture(t, "item-stalled")
		l := f.loop(t, &recordingSteps{}, stubStager{})
		l.cfg.ExitOnStalled = true
		l.cfg.ExitWhenDrained = false
		holdItemWithFault(t, f, l, "item-stalled")

		res, err := l.Run(context.Background())
		if err != nil {
			t.Fatalf("Loop.Run: %v", err)
		}
		if res.Stop != StopQueueStalled {
			t.Fatalf("stop = %q (detail=%q), want %q", res.Stop, res.Detail, StopQueueStalled)
		}
		if got := StopExitCode(res.Stop); got != 1 {
			t.Fatalf("StopExitCode = %d, want 1", got)
		}
		if expl := ExplainStop(res, time.Unix(1700000000, 0)); expl == nil || expl.Reason != StopQueueStalled || expl.Step != "plan" {
			t.Fatalf("ExplainStop = %+v, want reason %q step %q", expl, StopQueueStalled, "plan")
		}
	})

	t.Run("default daemon behavior stays alive when ExitOnStalled is unset", func(t *testing.T) {
		f := newRefusalLoopFixture(t, "item-stalled")
		l := f.loop(t, &recordingSteps{}, stubStager{})
		l.cfg.ExitOnStalled = false
		l.cfg.ExitWhenDrained = false
		l.cfg.NoNotify = true
		l.cfg.StorePollInterval = 25 * time.Millisecond
		holdItemWithFault(t, f, l, "item-stalled")

		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		res, err := l.Run(ctx)
		if err != nil {
			t.Fatalf("Loop.Run: %v", err)
		}
		if res.Stop != StopOperatorStop {
			t.Fatalf("stop = %q (detail=%q), want %q (daemon must not exit when ExitOnStalled is unset)", res.Stop, res.Detail, StopOperatorStop)
		}
	})

	t.Run("ExitOnStalled alone stays alive on empty queue with no held items", func(t *testing.T) {
		f := newRefusalLoopFixture(t)
		l := f.loop(t, &recordingSteps{}, stubStager{})
		l.cfg.ExitOnStalled = true
		l.cfg.ExitWhenDrained = false
		l.cfg.NoNotify = true
		l.cfg.StorePollInterval = 25 * time.Millisecond

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		passed := false
		// Stop only after passMode has evaluated the empty queue, not on a startup deadline.
		l.beforeRecordLoopPass = func() {
			passed = true
			cancel()
		}
		res, err := l.Run(ctx)
		if !passed {
			t.Fatal("loop did not complete a pass")
		}
		if err != nil {
			t.Fatalf("Loop.Run: %v", err)
		}
		if res.Stop != StopOperatorStop {
			t.Fatalf("stop = %q (detail=%q), want %q (empty queue is not stalled)", res.Stop, res.Detail, StopOperatorStop)
		}
	})

	t.Run("ExitOnStalled plus ExitWhenDrained returns queue-drained on empty queue and queue-stalled on held work", func(t *testing.T) {
		fEmpty := newRefusalLoopFixture(t)
		lEmpty := fEmpty.loop(t, &recordingSteps{}, stubStager{})
		lEmpty.cfg.ExitOnStalled = true
		lEmpty.cfg.ExitWhenDrained = true
		resEmpty, err := lEmpty.Run(context.Background())
		if err != nil {
			t.Fatalf("empty Loop.Run: %v", err)
		}
		if resEmpty.Stop != StopQueueDrained || StopExitCode(resEmpty.Stop) != 0 {
			t.Fatalf("empty queue stop = %q (exit %d), want %q (exit 0)", resEmpty.Stop, StopExitCode(resEmpty.Stop), StopQueueDrained)
		}

		fHeld := newRefusalLoopFixture(t, "item-stalled")
		lHeld := fHeld.loop(t, &recordingSteps{}, stubStager{})
		lHeld.cfg.ExitOnStalled = true
		lHeld.cfg.ExitWhenDrained = true
		holdItemWithFault(t, fHeld, lHeld, "item-stalled")
		resHeld, err := lHeld.Run(context.Background())
		if err != nil {
			t.Fatalf("held Loop.Run: %v", err)
		}
		if resHeld.Stop != StopQueueStalled || StopExitCode(resHeld.Stop) != 1 {
			t.Fatalf("held queue stop = %q (exit %d), want %q (exit 1)", resHeld.Stop, StopExitCode(resHeld.Stop), StopQueueStalled)
		}
	})
}

// A Pi stream-idle timeout holds the item on its first terminal timeout, and the
// hold clears automatically once the backend reopens on a passing probe after the failure.
func TestProviderTimeoutStalledHoldClearsWhenBackendRecovers(t *testing.T) {
	const timeoutMsg = "Provider stream timed out: no data for 60000ms (streamIdleTimeoutMs)"
	f := newRefusalLoopFixture(t, "item-a")
	steps := &funcSteps{
		Steps: &recordingSteps{},
		run: func(ctx context.Context, req run.Request) (run.Record, string, error) {
			rec := providerTimeoutRecord(req.RunID, req.ItemID, req.LaneID, req.Backend, timeoutMsg)
			fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
			return rec, "", nil
		},
	}
	l := f.loop(t, steps, stubStager{})
	l.cfg.ExitOnStalled = true
	l.cfg.ExitWhenDrained = false
	res, err := l.Run(context.Background())
	if err != nil {
		t.Fatalf("Loop.Run: %v", err)
	}
	if res.Stop != StopQueueStalled {
		t.Fatalf("Loop.Run stop = %q (detail=%q), want %q", res.Stop, res.Detail, StopQueueStalled)
	}
	assertInfrastructureRepeatHeld(t, f, "item-a", true)

	// Before any backend evidence the hold stays.
	if err := l.releaseRecoveredInfrastructureRepeatFaults(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertInfrastructureRepeatHeld(t, f, "item-a", true)

	// The backend reopens on a passing probe after the failure: the hold clears automatically.
	appendBackendProbe(t, f, "fixture", policy.BackendProbePayload{Success: true, Actor: policy.ProbeActorDrain,
		Trigger: policy.ProbeTriggerInputChange, InputsDigest: "digest-recovered"})
	if err := l.releaseRecoveredInfrastructureRepeatFaults(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertInfrastructureRepeatHeld(t, f, "item-a", false)
}

// A concurrent non-infrastructure run.finish that has not yet been persisted to
// backend_outcomes reopens ReadInfrastructureClosedFrom; releaseRecoveredInfrastructureRepeatFaults
// must persist unsaved outcomes before evaluating recovery so the hold clears automatically
// rather than leaving the fault open for retryItemFaultAdmissions to file an investigation.
func TestProviderTimeoutStalledHoldClearsOnUnsavedBackendOutcomeWithoutAdmission(t *testing.T) {
	const timeoutMsg = "Provider stream timed out: no data for 60000ms (streamIdleTimeoutMs)"
	f, l := passFixture(t, "item-a")
	admissionLoop(t, f, l)
	ctx := context.Background()
	d := Decision{ItemID: "item-a", LaneID: "lane-1", Seat: "design", RunRequest: &run.Request{Node: "work"}}

	failed := providerTimeoutRecord("run-timeout-1", d.ItemID, d.LaneID, "fixture", timeoutMsg)
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, failed) })
	if held, err := l.recordInfrastructureFailure(ctx, d, failed, ""); err != nil || !held {
		t.Fatalf("recordInfrastructureFailure = (%v, %v), want held", held, err)
	}
	if err := RecordBackendOutcomes(ctx, f.storePath); err != nil {
		t.Fatalf("RecordBackendOutcomes: %v", err)
	}

	// Another run finishes cleanly on the same backend, still unsaved in backend_outcomes.
	recovered := run.Record{
		RunID: "run-other-ok", ItemID: "item-other", LaneID: "lane-2", Backend: "fixture", Route: "model",
		State: run.StateExited, ExitCode: code(0), EndCause: run.EndNormalExit,
		StartedAt: "2026-12-27T00:00:00Z", FinishedAt: "2026-12-27T00:01:00Z",
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, recovered) })

	if err := l.releaseRecoveredInfrastructureRepeatFaults(ctx); err != nil {
		t.Fatalf("releaseRecoveredInfrastructureRepeatFaults: %v", err)
	}
	passStep(t, l)
	assertInfrastructureRepeatHeld(t, f, d.ItemID, false)
	if n := investigationCount(t, f, "drain-hold:infrastructure-repeat"); n != 0 {
		t.Fatalf("investigation count = %d, want 0 after automatic recovery on unsaved non-infra run.finish", n)
	}
}

// Returning-fault history resets after an intervening non-infrastructure run for the item on
// the same backend or after a landed/resolved-elsewhere repair clears the fault, while
// cancelled investigations and immediate back-to-back recurrences stay guarded.
func TestProviderTimeoutReturningBoundaryResetsOnInterveningRunAndLandedRepair(t *testing.T) {
	const timeoutMsg = "Provider stream timed out: no data for 60000ms (streamIdleTimeoutMs)"
	ctx := context.Background()

	recordTimeout := func(t *testing.T, f refusalLoopFixture, l *Loop, d Decision, runID string) {
		t.Helper()
		rec := providerTimeoutRecord(runID, d.ItemID, d.LaneID, "fixture", timeoutMsg)
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		if held, err := l.recordInfrastructureFailure(ctx, d, rec, ""); err != nil || !held {
			t.Fatalf("recordInfrastructureFailure(%s) = (%v, %v), want held", runID, held, err)
		}
	}
	closingProbe := func(t *testing.T, f refusalLoopFixture, digest string) {
		t.Helper()
		appendBackendProbe(t, f, "fixture", policy.BackendProbePayload{
			Success: true, Actor: policy.ProbeActorDrain, Trigger: policy.ProbeTriggerClosingOutcome, InputsDigest: digest,
		})
	}

	t.Run("intervening non-infrastructure run resets returning boundary", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		d := Decision{ItemID: "item-a", LaneID: "lane-1", Seat: "design", RunRequest: &run.Request{Node: "work"}}

		// First timeout auto-clears on a closing-outcome probe.
		recordTimeout(t, f, l, d, "run-t1")
		closingProbe(t, f, "digest-1")
		if err := l.releaseRecoveredInfrastructureRepeatFaults(ctx); err != nil {
			t.Fatal(err)
		}
		assertInfrastructureRepeatHeld(t, f, d.ItemID, false)

		// The item completes a non-infrastructure run on the same backend.
		okRec := run.Record{
			RunID: "run-ok", ItemID: d.ItemID, LaneID: d.LaneID, Backend: "fixture", Route: "model",
			State: run.StateExited, ExitCode: code(0), EndCause: run.EndNormalExit,
			StartedAt: "2026-12-27T00:00:00Z", FinishedAt: "2026-12-27T00:01:00Z",
		}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, okRec) })

		// A later timeout after real progress is a fresh episode and clears on a closing-outcome probe.
		recordTimeout(t, f, l, d, "run-t2")
		closingProbe(t, f, "digest-1")
		if err := l.releaseRecoveredInfrastructureRepeatFaults(ctx); err != nil {
			t.Fatal(err)
		}
		assertInfrastructureRepeatHeld(t, f, d.ItemID, false)
	})

	t.Run("landed repair clear resets boundary while cancelled repair and back-to-back repeat stay guarded", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		d := Decision{ItemID: "item-a", LaneID: "lane-1", Seat: "design", RunRequest: &run.Request{Node: "work"}}

		// First timeout auto-clears.
		recordTimeout(t, f, l, d, "run-l1")
		closingProbe(t, f, "digest-1")
		if err := l.releaseRecoveredInfrastructureRepeatFaults(ctx); err != nil {
			t.Fatal(err)
		}
		assertInfrastructureRepeatHeld(t, f, d.ItemID, false)

		// Second immediate timeout is returning; an unchanged closing-outcome probe does not clear it.
		recordTimeout(t, f, l, d, "run-l2")
		closingProbe(t, f, "digest-1")
		if err := l.releaseRecoveredInfrastructureRepeatFaults(ctx); err != nil {
			t.Fatal(err)
		}
		assertInfrastructureRepeatHeld(t, f, d.ItemID, true)

		// A cancelled investigation clear attributed to "drain" must NOT reset the returning boundary.
		active, ok := faultOf(t, f, d.ItemID)
		if !ok {
			t.Fatal("expected active fault before cancelled clear")
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return clearItemFaultWith(tx, active, time.Now().UTC(), "drain", map[string]any{
				"blocker_item": "item-inv-cancelled",
				"resolution":   "cancelled",
			})
		})
		recordTimeout(t, f, l, d, "run-l3")
		closingProbe(t, f, "digest-1")
		if err := l.releaseRecoveredInfrastructureRepeatFaults(ctx); err != nil {
			t.Fatal(err)
		}
		assertInfrastructureRepeatHeld(t, f, d.ItemID, true)

		// A landed investigation clear attributed to "drain" DOES reset the returning boundary.
		active, ok = faultOf(t, f, d.ItemID)
		if !ok {
			t.Fatal("expected active fault before landed clear")
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return clearItemFaultWith(tx, active, time.Now().UTC(), "drain", map[string]any{
				"blocker_item": "item-inv-landed",
				"resolution":   "landed",
			})
		})
		recordTimeout(t, f, l, d, "run-l4")
		closingProbe(t, f, "digest-1")
		if err := l.releaseRecoveredInfrastructureRepeatFaults(ctx); err != nil {
			t.Fatal(err)
		}
		assertInfrastructureRepeatHeld(t, f, d.ItemID, false)

		// An immediate back-to-back repeat after that post-repair clear stays guarded again.
		recordTimeout(t, f, l, d, "run-l5")
		closingProbe(t, f, "digest-1")
		if err := l.releaseRecoveredInfrastructureRepeatFaults(ctx); err != nil {
			t.Fatal(err)
		}
		assertInfrastructureRepeatHeld(t, f, d.ItemID, true)
	})
}

// Terminal provider timeouts on a resumed desk run (with an empty log) or on a workflow
// evaluator node must not be exempted by AnsweredByAnotherRule, so the backend closes and
// automatic probing can reopen it.
func TestProviderTimeoutClosesBackendForResumedDeskAndEvaluatorRuns(t *testing.T) {
	const timeoutMsg = "Provider stream timed out: no data for 60000ms (streamIdleTimeoutMs)"
	logPath := filepath.Join(t.TempDir(), "empty.log")
	if err := os.WriteFile(logPath, []byte("\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	deskRec := providerTimeoutRecord("run-desk-timeout", "item-a", "desk-escalation-ladder", "pi-high", timeoutMsg)
	deskRec.ArtifactRefs = []run.ArtifactRef{{Kind: "log", Ref: logPath}}
	byRun := map[string]*internalplanner.PendingWork{
		deskRec.RunID: {Decision: internalplanner.Decision{ItemID: "item-a", DesignerReason: "resumed-warm"}},
	}
	if internalplanner.AnsweredByAnotherRule(deskRec, nil, byRun) {
		t.Fatal("AnsweredByAnotherRule = true for resumed desk provider-timeout; want false so backend closes")
	}

	evalRec := providerTimeoutRecord("run-eval-timeout", "item-a", "lane-1", "pi-high", timeoutMsg)
	wf := &workflow.Workflow{
		Stages: []workflow.WorkflowStage{{ID: "review", Kind: "agent", Seat: "review", Access: "read-only"}},
		Exit:   &workflow.WorkflowExit{EvaluatorSlot: "review"},
	}
	byRun[evalRec.RunID] = &internalplanner.PendingWork{
		Decision: internalplanner.Decision{ItemID: "item-a", Workflow: wf, NodeIndex: 0},
	}
	if internalplanner.AnsweredByAnotherRule(evalRec, nil, byRun) {
		t.Fatal("AnsweredByAnotherRule = true for evaluator provider-timeout; want false so backend closes")
	}

	// Normal evaluator exit (judged from its verdict file) stays exempted.
	normalEval := run.Record{
		RunID: evalRec.RunID, ItemID: "item-a", LaneID: "lane-1", Backend: "pi-high",
		State: run.StateExited, ExitCode: code(1), EndCause: run.EndNormalExit,
	}
	if !internalplanner.AnsweredByAnotherRule(normalEval, nil, byRun) {
		t.Fatal("AnsweredByAnotherRule = false for normal-exit evaluator; want true")
	}
}
