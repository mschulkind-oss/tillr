package drain

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

type missingVPPlanSteps struct {
	*workflowSteps
	plans int
}

func (s *missingVPPlanSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	if req.NodeID == "plan" {
		s.plans++
		outDir := nodeOutputsDir(s.f.root, req.RunID)
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			s.t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outDir, "verification_plan"), []byte(`{"steps":[]}`), 0o644); err != nil {
			s.t.Fatal(err)
		}
	}
	return s.workflowSteps.Run(ctx, req)
}

func TestNodeInputMissingRetryRestartsFromPlanWithoutRetainingMissingOutput(t *testing.T) {
	wfRaw := `{
		"name": "plan-work",
		"version": 1,
		"stages": [
			{"id": "plan", "kind": "agent", "seat": "plan", "access": "read_only", "outputs": {"verification_plan": "json"}},
			{"id": "work", "kind": "agent", "seat": "build", "access": "write", "inputs": {"verification_plan": "json"}}
		],
		"edges": [
			{"from_node": "plan", "from_output": "verification_plan", "to_node": "work", "to_input": "verification_plan"}
		],
		"exit": {"requires_nodes": ["work"], "requires_candidate": "commit_required"}
	}`
	f, l, base := workflowLoopFixtureSetup(t, 1, "", func(f refusalLoopFixture) {
		writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/plan-work@v1.json"), wfRaw)
		runGit(t, f.root, "add", "config/tillr/workflows/plan-work@v1.json")
	}, `UPDATE items SET workflow='plan-work@v1', body_ref='' WHERE item_id='item-a'; UPDATE items SET state='closed' WHERE item_id='item-b'`)
	l.cfg.Policy.Seats["plan"] = "fixture"
	l.cfg.Policy.Seats["build"] = "fixture"
	steps := &missingVPPlanSteps{workflowSteps: base}
	l.cfg.Steps = steps

	// Run plan (n1) cleanly and wait until node_runs records it as passed, then delete plan.verification_plan from node_artifacts.
	res := &LoopResult{}
	planPassed := false
	for i := 0; i < 6 && !planPassed; i++ {
		graphPass(t, l, res)
		fixtureRead(t, f, func(r *store.Reader) error {
			var n int
			if err := r.QueryRow(`SELECT COUNT(*) FROM node_runs WHERE item_id='item-a' AND node_id='plan' AND outcome='passed'`).Scan(&n); err != nil {
				return err
			}
			planPassed = n > 0
			return nil
		})
	}
	if !planPassed {
		t.Fatalf("expected plan node_runs row with outcome='passed' (steps.plans=%d)", steps.plans)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM node_artifacts WHERE item_id='item-a' AND node_id='plan'`)
		return err
	})

	// Subsequent passes attempt to stage work (n2) and hold with stage-failed (node-input-missing).
	var faultItem ItemFault
	var held bool
	for i := 0; i < 4 && !held; i++ {
		graphPass(t, l, res)
		fixtureRead(t, f, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			faultItem, held = faults["item-a"]
			return nil
		})
	}
	if !held || faultItem.Reason != ReasonStageFailed || !strings.Contains(faultItem.Detail, "node-input-missing") {
		t.Fatalf("expected stage-failed node-input-missing hold, got held=%v fault=%+v (dispatched=%d infra=%d)", held, faultItem, res.Dispatched, res.InfraFailures)
	}

	// Authorizing retry on the stage-failed n2 run must clear stage-failed and restart at plan (NodeIndex 0),
	// not retain plan and loop back into work (NodeIndex 1).
	at := l.cfg.Now()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(context.Background(), tx, RetryRequest{
			ItemID: "item-a",
			RunID:  faultItem.RunID,
			By:     "operator",
			Why:    "re-run plan to produce missing verification_plan",
			At:     at.Add(2 * time.Minute),
		})
		return err
	})

	plans, _, err := l.passPlans(context.Background(), at.Add(3*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	var d Decision
	var found bool
	for _, p := range plans {
		if p.decision.ItemID == "item-a" {
			d = p.decision
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("no plan for item-a among %d plans", len(plans))
	}
	if d.Action != ActionRetry {
		t.Fatalf("decision action = %s (reason=%s), want %s", d.Action, d.Reason, ActionRetry)
	}
	if d.NodeIndex != 0 || len(d.ReusedNodes) != 0 {
		t.Fatalf("retry decision = (node=%d, reused=%v), want (0, []) so plan re-runs instead of looping on work", d.NodeIndex, d.ReusedNodes)
	}
}

type writeCandidateFailSteps struct {
	*missingVPPlanSteps
	works int
	gated int
}

func (s *writeCandidateFailSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	if req.NodeID == "work" {
		s.works++
		if s.works > 1 {
			target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
			_ = os.MkdirAll(filepath.Join(target, "tools/item-a"), 0o755)
			writeForkFile(s.t, filepath.Join(target, fmt.Sprintf("tools/item-a/work-%d.txt", s.works)), fmt.Sprintf("work-%d\n", s.works))
		}
	}
	return s.missingVPPlanSteps.Run(ctx, req)
}

func (s *writeCandidateFailSteps) Gate(_ context.Context, _ Candidate) (GateOutcome, error) {
	s.gated++
	return GateOutcome{Outcome: GateFailed}, nil
}

func TestOperatorRetryOfWriteNodeCarriesPlanArtifactsOrRestartsPlan(t *testing.T) {
	wfRaw := `{
		"name": "plan-work",
		"version": 1,
		"stages": [
			{"id": "plan", "kind": "agent", "seat": "plan", "access": "read_only", "outputs": {"verification_plan": "json"}},
			{"id": "work", "kind": "agent", "seat": "build", "access": "write", "inputs": {"verification_plan": "json"}}
		],
		"edges": [
			{"from_node": "plan", "from_output": "verification_plan", "to_node": "work", "to_input": "verification_plan"}
		],
		"exit": {"requires_nodes": ["work"], "requires_candidate": "commit_required"}
	}`

	runScenario := func(t *testing.T, deletePlanArtifact bool) {
		t.Helper()
		f, l, base := workflowLoopFixtureSetup(t, 2, "", func(f refusalLoopFixture) {
			writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/plan-work@v1.json"), wfRaw)
			runGit(t, f.root, "add", "config/tillr/workflows/plan-work@v1.json")
		}, `UPDATE items SET workflow='plan-work@v1', body_ref='' WHERE item_id='item-a'; UPDATE items SET state='closed' WHERE item_id='item-b'`)
		l.cfg.Policy.Seats["plan"] = "fixture"
		l.cfg.Policy.Seats["build"] = "fixture"
		steps := &writeCandidateFailSteps{missingVPPlanSteps: &missingVPPlanSteps{workflowSteps: base}}
		l.cfg.Steps = steps

		res := &LoopResult{}
		for i := 0; i < 8 && steps.gated < 2; i++ {
			graphPass(t, l, res)
		}
		// One more pass to settle the second failed gate verdict so the item is ready for operator retry.
		graphPass(t, l, res)
		if steps.plans != 1 || steps.works != 2 || steps.gated != 2 {
			t.Fatalf("after gate failures: plans=%d works=%d gated=%d", steps.plans, steps.works, steps.gated)
		}
		var workRunID string
		fixtureRead(t, f, func(r *store.Reader) error {
			return r.QueryRow(`SELECT run_id FROM runs WHERE item_id='item-a' ORDER BY rowid DESC LIMIT 1`).Scan(&workRunID)
		})
		if workRunID == "" {
			t.Fatal("expected work run_id in runs")
		}

		if deletePlanArtifact {
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`DELETE FROM node_artifacts WHERE item_id='item-a' AND node_id='plan'`)
				return err
			})
		}

		at := l.cfg.Now()
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := AuthorizeRetry(context.Background(), tx, RetryRequest{
				ItemID: "item-a",
				RunID:  workRunID,
				By:     "operator",
				Why:    "retry failed work candidate",
				At:     at.Add(2 * time.Minute),
			})
			return err
		})

		plans, _, err := l.passPlans(context.Background(), at.Add(3*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		var d Decision
		var found bool
		for _, p := range plans {
			if p.decision.ItemID == "item-a" {
				d = p.decision
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("no plan for item-a among %d plans", len(plans))
		}
		if d.Action != ActionRetry {
			t.Fatalf("decision action = %s (reason=%s), want %s", d.Action, d.Reason, ActionRetry)
		}
		if deletePlanArtifact {
			if d.NodeIndex != 0 || len(d.ReusedNodes) != 0 {
				t.Fatalf("with missing plan artifact: decision=(node=%d, reused=%v), want (0, [])", d.NodeIndex, d.ReusedNodes)
			}
		} else {
			if d.NodeIndex != 1 {
				t.Fatalf("with intact plan artifact: decision=(node=%d, reused=%v), want node=1", d.NodeIndex, d.ReusedNodes)
			}
			now := at.Add(3 * time.Minute)
			l.cfg.Now = func() time.Time { return now }
			for i := 0; i < 4 && steps.works < 3; i++ {
				graphPass(t, l, res)
			}
			if steps.plans != 1 || steps.works != 3 {
				t.Fatalf("after intact retry dispatch: plans=%d works=%d, want (1, 3) so work stages without node-input-missing (infra=%d)", steps.plans, steps.works, res.InfraFailures)
			}
		}
	}

	t.Run("carries plan artifact into work retry when present", func(t *testing.T) {
		runScenario(t, false)
	})
	t.Run("restarts from plan when plan artifact is missing", func(t *testing.T) {
		runScenario(t, true)
	})
}

type noSplitPlanWorkVerifySteps struct {
	*missingVPPlanSteps
	works    int
	verifies int
	designs  int
}

func (s *noSplitPlanWorkVerifySteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	exit0 := 0
	rec := run.Record{
		RunID:      req.RunID,
		ItemID:     req.ItemID,
		LaneID:     req.LaneID,
		Backend:    req.Backend,
		State:      run.StateExited,
		ExitCode:   &exit0,
		StartedAt:  "2026-11-15T00:00:00Z",
		FinishedAt: "2026-11-15T00:00:00Z",
	}
	switch req.NodeID {
	case "plan":
		s.plans++
		outDir := nodeOutputsDir(s.f.root, req.RunID)
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			s.t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outDir, "verification_plan"), []byte(`{"steps":[]}`), 0o644); err != nil {
			s.t.Fatal(err)
		}
		return s.terminalize(ctx, req, rec, "Plan complete.\nRESULT: done\n")
	case "work":
		s.works++
		target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
		_ = os.MkdirAll(filepath.Join(target, "tools/item-a"), 0o755)
		writeForkFile(s.t, filepath.Join(target, fmt.Sprintf("tools/item-a/work-%d-a.txt", s.works)), "a\n")
		writeForkFile(s.t, filepath.Join(target, fmt.Sprintf("tools/item-a/work-%d-b.txt", s.works)), "b\n")
		runGit(s.t, target, "add", ".")
		runGit(s.t, target, "commit", "-qm", fmt.Sprintf("work-%d", s.works))
		return s.terminalize(ctx, req, rec, "Work complete.\nRESULT: done\n")
	case "verify":
		s.verifies++
		return s.terminalize(ctx, req, rec, "Verify complete.\nRESULT: done\n")
	}
	s.designs++
	rec.EndCause = run.EndNormalExit
	return s.terminalize(ctx, req, rec, "SPLIT-ANSWER: no-split\nREASON: one cohesive change\n")
}

func (s *noSplitPlanWorkVerifySteps) terminalize(ctx context.Context, req run.Request, rec run.Record, report string) (run.Record, string, error) {
	laneDir := filepath.Join(s.f.laneRoot, req.LaneID)
	path := filepath.Join(run.DurableDir(laneDir, req.RunID), "report.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return rec, report, err
	}
	writeForkFile(s.t, path, report)
	rec.ArtifactRefs = []run.ArtifactRef{{Kind: "report", Ref: path}}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, report, err
	}
	defer st.Close()
	if err := st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) }); err != nil {
		return rec, report, err
	}
	return rec, report, nil
}

func (s *noSplitPlanWorkVerifySteps) Gate(_ context.Context, _ Candidate) (GateOutcome, error) {
	return GateOutcome{Outcome: GatePassed}, nil
}

func TestNoSplitResumeCarriesPredecessorNodeReusedForVerify(t *testing.T) {
	wfRaw := `{
		"name": "plan-work-verify",
		"version": 1,
		"stages": [
			{"id": "plan", "kind": "agent", "seat": "plan", "access": "read_only", "outputs": {"verification_plan": "json"}},
			{"id": "work", "kind": "agent", "seat": "build", "access": "write", "inputs": {"verification_plan": "json"}},
			{"id": "verify", "kind": "agent", "seat": "verify", "access": "read_only", "judge_classes": ["verification-only"], "inputs": {"verification_plan": "json"}}
		],
		"edges": [
			{"from_node": "plan", "from_output": "verification_plan", "to_node": "work", "to_input": "verification_plan"},
			{"from_node": "plan", "from_output": "verification_plan", "to_node": "verify", "to_input": "verification_plan"},
			{"from_node": "work", "to_node": "verify"}
		],
		"exit": {"requires_nodes": ["work", "verify"], "requires_candidate": "commit_required", "evaluator_slot": "verify"}
	}`

	runScenario := func(t *testing.T, deletePlanArtifact bool) {
		t.Helper()
		f, l, base := workflowLoopFixtureSetup(t, 2, "", func(f refusalLoopFixture) {
			writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/plan-work-verify@v1.json"), wfRaw)
			writeForkFile(t, filepath.Join(f.root, "config/tillr/plan-guidance.md"), "cheap models\n")
			runGit(t, f.root, "add", "config/tillr/workflows/plan-work-verify@v1.json", "config/tillr/plan-guidance.md")
		}, `UPDATE items SET workflow='plan-work-verify@v1', body_ref='' WHERE item_id='item-a'; UPDATE items SET state='closed' WHERE item_id='item-b'`)
		l.cfg.Policy.Seats["plan"] = "fixture"
		l.cfg.Policy.Seats["build"] = "fixture"
		l.cfg.Policy.Seats["verify"] = "fixture"
		l.cfg.Policy.Seats["design"] = "fixture"
		l.cfg.CandidateSizeLimits = &settings.CandidateSizeLimits{FileLimit: 0, AddedLineLimit: 0}
		steps := &noSplitPlanWorkVerifySteps{missingVPPlanSteps: &missingVPPlanSteps{workflowSteps: base}}
		l.cfg.Steps = steps

		res := &LoopResult{}
		var answeredNoSplit bool
		for i := 0; i < 12 && !answeredNoSplit; i++ {
			plans, _, pErr := l.passPlans(context.Background(), l.cfg.Now())
			if pErr != nil {
				t.Fatal(pErr)
			}
			for _, p := range plans {
				if p.decision.ItemID == "item-a" && p.decision.Action == ActionHold && p.decision.Reason != ReasonRunLive && p.decision.Reason != ReasonNoLane {
					t.Fatalf("pass %d held item-a before no-split: reason=%s plans=%d works=%d designs=%d", i, p.decision.Reason, steps.plans, steps.works, steps.designs)
				}
			}
			graphPass(t, l, res)
			fixtureRead(t, f, func(r *store.Reader) error {
				calls, err := readAllSplitCallsForTest(r, "item-a")
				if err != nil {
					return err
				}
				answeredNoSplit = len(calls) == 1 && calls[0].Status == "no-split"
				return nil
			})
		}
		if !answeredNoSplit || steps.plans != 1 || steps.works != 1 || steps.designs != 1 {
			var callsSummary string
			fixtureRead(t, f, func(r *store.Reader) error {
				calls, _ := readAllSplitCallsForTest(r, "item-a")
				faults, _ := ReadItemFaults(r)
				callsSummary = fmt.Sprintf("calls=%+v faults=%+v", calls, faults)
				return nil
			})
			t.Fatalf("after no-split: answered=%v plans=%d works=%d designs=%d verifies=%d (%s infra=%d)", answeredNoSplit, steps.plans, steps.works, steps.designs, steps.verifies, callsSummary, res.InfraFailures)
		}

		if deletePlanArtifact {
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`DELETE FROM node_artifacts WHERE item_id='item-a' AND node_id='plan'`)
				return err
			})
		}

		plans, _, err := l.passPlans(context.Background(), l.cfg.Now().Add(2*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		var d Decision
		var found bool
		for _, p := range plans {
			if p.decision.ItemID == "item-a" {
				d = p.decision
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("no plan for item-a among %d plans", len(plans))
		}
		if deletePlanArtifact {
			if d.NodeIndex != 0 || d.ReusedAttempt != 0 {
				t.Fatalf("with missing plan artifact: decision=(node=%d, reusedAttempt=%d), want (0, 0)", d.NodeIndex, d.ReusedAttempt)
			}
			return
		}
		if d.NodeIndex != 2 || d.ReusedAttempt != 1 {
			t.Fatalf("with intact plan artifact: decision=(node=%d, reusedAttempt=%d), want (2, 1)", d.NodeIndex, d.ReusedAttempt)
		}

		now := l.cfg.Now().Add(2 * time.Minute)
		l.cfg.Now = func() time.Time { return now }
		for i := 0; i < 4 && steps.verifies == 0; i++ {
			graphPass(t, l, res)
			fixtureRead(t, f, func(r *store.Reader) error {
				faults, err := ReadItemFaults(r)
				if err != nil {
					return err
				}
				if fault, ok := faults["item-a"]; ok {
					t.Fatalf("unexpected fault after no-split: %+v", fault)
				}
				return nil
			})
		}
		if steps.verifies != 1 || steps.plans != 1 {
			t.Fatalf("with intact plan artifact: plans=%d verifies=%d, want (1, 1) via node_reused (infra=%d)", steps.plans, steps.verifies, res.InfraFailures)
		}
	}

	t.Run("carries plan node_reused into verify after no-split", func(t *testing.T) {
		runScenario(t, false)
	})
	t.Run("restarts from plan when plan artifact is missing after no-split", func(t *testing.T) {
		runScenario(t, true)
	})
}

func readAllSplitCallsForTest(r *store.Reader, itemID string) ([]struct{ Status string }, error) {
	rows, err := r.Query(`SELECT status FROM split_calls WHERE item_id=? ORDER BY rowid`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []struct{ Status string }
	for rows.Next() {
		var row struct{ Status string }
		if err := rows.Scan(&row.Status); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}
