package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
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
