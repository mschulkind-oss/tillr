package drain

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func writeScopeTestAdapter(t *testing.T, root string) string {
	t.Helper()
	p := filepath.Join(root, "bin", "pi")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPendingDecisionDispatchScopeContinuationAndInFlight(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-design-1")
	s := openWritableFixture(t, f.storePath)
	defer s.Close()

	ctx := context.Background()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET intake_source = ? WHERE item_id = ?`, definition.IntakeSourceSyncDesign, "item-design-1")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	if _, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.DispatchIntakeSources, []string{definition.IntakeSourceRequest}, "whale", now, false); err != nil {
		t.Fatal(err)
	}

	wf := &Workflow{
		Name: "two-stage",
		Stages: []WorkflowStage{
			{ID: "build", Seat: "build", Kind: "agent"},
			{ID: "review", Seat: "review", Kind: "agent"},
		},
		Exit: &WorkflowExit{EvaluatorSlot: "review"},
	}
	adapterPath := writeScopeTestAdapter(t, f.root)
	pol := &Policy{
		Root:     f.root,
		Backends: map[string]Backend{"pi": {Adapter: adapterPath}},
		Seats:    map[string]string{"build": "pi", "review": "pi"},
	}
	baseDecision := Decision{
		ItemID:    "item-design-1",
		LaneID:    "lane-1",
		Seat:      "review",
		Workflow:  wf,
		NodeIndex: 1,
		Attempt:   1,
		RunRequest: &run.Request{
			ItemID:  "item-design-1",
			LaneID:  "lane-1",
			RunID:   "run-1-node-1",
			Backend: "pi",
			Seat:    "build",
		},
	}

	// In-flight non-evaluator run (Ready=false, NodeIndex=0) is not killed or parked while still running.
	inFlightDecision := baseDecision
	inFlightDecision.NodeIndex = 0
	inFlightDecision.Seat = "build"
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		d, err := pendingDecisionInternal(r, &pendingWork{Decision: inFlightDecision, Ready: false}, now, &RunInputs{}, nil, pol, nil, 0, "", "", false, nil, nil)
		if err != nil {
			return err
		}
		if d.Reason != ReasonRunLive {
			t.Fatalf("in-flight pendingDecisionInternal = %+v, want %s", d, ReasonRunLive)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Unlaunched evaluator node (Ready=false, rec=nil) parks on intake-source-paused instead of dispatching.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		d, err := pendingDecisionInternal(r, &pendingWork{Decision: baseDecision, Ready: false}, now, &RunInputs{}, nil, pol, nil, 0, "", "", false, nil, nil)
		if err != nil {
			return err
		}
		want := ReasonIntakeSourcePaused + ": " + definition.IntakeSourceSyncDesign
		if d.Action != ActionHold || d.Reason != want {
			t.Fatalf("unlaunched evaluator pendingDecisionInternal = %+v, want hold %q", d, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Next workflow node continuation (Ready=true) parks on intake-source-paused.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		d, err := pendingDecisionInternal(r, &pendingWork{Decision: baseDecision, Ready: true}, now, &RunInputs{}, nil, pol, nil, 0, "", "", false, nil, nil)
		if err != nil {
			return err
		}
		want := ReasonIntakeSourcePaused + ": " + definition.IntakeSourceSyncDesign
		if d.Action != ActionHold || d.Reason != want {
			t.Fatalf("ready continuation pendingDecisionInternal = %+v, want hold %q", d, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Manually unpausing item-design-1 admits the continuation without widening global scope.
	if _, err := runtimeconfig.UnpauseDispatchScopeTargets(ctx, f.storePath, []string{"item-design-1"}, "whale", now.Add(time.Second), false); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		d, err := pendingDecisionInternal(r, &pendingWork{Decision: baseDecision, Ready: true}, now, &RunInputs{}, nil, pol, nil, 0, "", "", false, nil, nil)
		if err != nil {
			return err
		}
		if d.Action != ActionDispatch || d.Reason != "workflow-next-node" {
			t.Fatalf("ready continuation after unpause = %+v, want dispatch workflow-next-node", d)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAlertTriageDispatchScopeAndManualUnpause(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-1")
	rules := triageTestRules()
	var ranIDs []string
	var runs atomic.Int32
	s := openWritableFixture(t, f.storePath)
	defer s.Close()
	eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return triageTestBaseNow }}

	steps := &triageSteps{
		onRun: func(ctx context.Context, req run.Request) (run.Record, string, error) {
			runs.Add(1)
			ranIDs = append(ranIDs, req.ItemID)
			if err := eval.RecordTriage(ctx, req.ItemID, watch.RecordTriageOptions{
				RunID:       req.RunID,
				Outcome:     "linked",
				OutcomeKind: "fix-fault",
				ItemID:      "item-1",
				Finding:     "linked",
			}); err != nil {
				t.Errorf("RecordTriage: %v", err)
			}
			code := 0
			return run.Record{RunID: req.RunID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit}, "", nil
		},
	}

	l := setupTriageLoop(t, f, steps, rules)
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s1", triageTestBaseNow.Add(time.Second))
	emitTriageFactAndEvaluate(t, f, rules, triageTestEventKind, "s2", triageTestBaseNow.Add(2*time.Second))

	var alertIDs []string
	readAlerts := func(q watch.StateQuerier) error {
		eps, err := watch.ReadEligibleTriageEpisodes(q, map[string]bool{rules[0].ID: true})
		if err != nil {
			return err
		}
		for _, ep := range eps {
			alertIDs = append(alertIDs, ep.AlertID)
		}
		return nil
	}
	if watch.HasSidecar(f.storePath) {
		if err := watch.ReadSidecarOrStore(context.Background(), f.storePath, nil, readAlerts); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			return readAlerts(r)
		}); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(alertIDs)
	if len(alertIDs) != 2 {
		t.Fatalf("expected 2 alerts, got %v", alertIDs)
	}

	ctx := context.Background()
	now := triageTestBaseNow.Add(3 * time.Second)
	if _, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.DispatchIntakeSources, []string{definition.IntakeSourceRequest}, "whale", now, false); err != nil {
		t.Fatal(err)
	}

	// Restricted scope without alert-triage pauses all alrt-* episodes by default.
	l.dispatchAlertTriage(ctx)
	l.triageWG.Wait()
	if runs.Load() != 0 {
		t.Fatalf("expected 0 triage runs under request-only scope, got %d (%v)", runs.Load(), ranIDs)
	}

	// Manually unpausing alertIDs[0] admits only alertIDs[0], without widening dispatch_intake_sources.
	if _, err := runtimeconfig.UnpauseDispatchScopeTargets(ctx, f.storePath, []string{alertIDs[0]}, "whale", now.Add(time.Second), false); err != nil {
		t.Fatal(err)
	}
	l.dispatchAlertTriage(ctx)
	l.triageWG.Wait()
	if !slices.Equal(ranIDs, []string{alertIDs[0]}) {
		t.Fatalf("ranIDs after manual unpause = %v, want [%s]", ranIDs, alertIDs[0])
	}
	sources, err := runtimeconfig.ReadDispatchIntakeSources(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sources, []string{definition.IntakeSourceRequest}) {
		t.Fatalf("dispatch_intake_sources was widened to %v", sources)
	}

	// Including alert-triage in dispatch_intake_sources admits the remaining alertIDs[1].
	if _, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.DispatchIntakeSources, []string{definition.IntakeSourceRequest, definition.IntakeSourceAlertTriage}, "whale", now.Add(2*time.Second), false); err != nil {
		t.Fatal(err)
	}
	l.dispatchAlertTriage(ctx)
	l.triageWG.Wait()
	if !slices.Equal(ranIDs, alertIDs) {
		t.Fatalf("ranIDs after adding alert-triage = %v, want %v", ranIDs, alertIDs)
	}
}

func TestWhyReportsScopePausedItems(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-design-paused")
	s := openWritableFixture(t, f.storePath)
	defer s.Close()

	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET intake_source = ? WHERE item_id = ?`, definition.IntakeSourceSyncDesign, "item-design-paused"); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, rank, express, intake_source, updated_at) VALUES ('heavy-repair-paused', 'heavy repair', 'in-queue', 'build', 'a-00010', 1, '', 1)`); err != nil {
			return err
		}
		return appendEffectOn(tx, item.AddKind, "item", "heavy-repair-paused", map[string]any{"item_id": "heavy-repair-paused", "state": "in-queue"}, now)
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := runtimeconfig.Set(ctx, f.storePath, runtimeconfig.DispatchIntakeSources, []string{definition.IntakeSourceRequest}, "whale", now, false); err != nil {
		t.Fatal(err)
	}

	adapterPath := writeScopeTestAdapter(t, f.root)
	pol := &Policy{
		Root:     f.root,
		Backends: map[string]Backend{"pi": {Adapter: adapterPath}},
		Seats:    map[string]string{"build": "pi"},
	}
	var ans WhyAnswer
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		ans, err = why(r, Pass{Now: now.Format(time.RFC3339)}, pol, nil, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	byID := map[string]WhyRow{}
	for _, row := range ans.Rows {
		byID[row.ItemID] = row
	}
	for _, id := range []string{"item-design-paused", "heavy-repair-paused"} {
		row, ok := byID[id]
		if !ok {
			t.Fatalf("why missing row for %s", id)
		}
		if !strings.HasPrefix(row.Reason, ReasonIntakeSourcePaused) || row.Class != "parked" {
			t.Fatalf("why[%s] = %+v, want Class=parked and Reason prefix %q", id, row, ReasonIntakeSourcePaused)
		}
	}
}
