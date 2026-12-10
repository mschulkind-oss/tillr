package drain

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type classifyDeliverySteps struct {
	*workflowSteps
	deliveryJSON string
	report       string
	endCause     string
	exitCode     int
	requests     []run.Request
}

func (s *classifyDeliverySteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.requests = append(s.requests, req)
	laneDir := filepath.Join(s.f.laneRoot, req.LaneID)
	outDir := nodeOutputsDir(s.f.root, req.RunID)
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return run.Record{}, "", err
	}
	if s.deliveryJSON != "" {
		writeForkFile(s.t, filepath.Join(outDir, deliveryOutput), s.deliveryJSON)
	}
	reportPath := filepath.Join(laneDir, "report.md")
	writeForkFile(s.t, reportPath, s.report)
	rec := run.Record{
		RunID:        req.RunID,
		ItemID:       req.ItemID,
		LaneID:       req.LaneID,
		Backend:      req.Backend,
		State:        run.StateExited,
		ExitCode:     countPtr(s.exitCode),
		EndCause:     s.endCause,
		StartedAt:    "2026-11-22T12:39:00Z",
		FinishedAt:   "2026-11-22T12:39:05Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
	}
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, s.report, nil
}

func setupUnanchoredClassifyFixture(t *testing.T, steps *classifyDeliverySteps) (refusalLoopFixture, *Loop, *bytes.Buffer) {
	t.Helper()
	f, l, baseSteps := workflowLoopFixture(t, "")
	l.cfg.ClassifyUnanchored = true
	l.cfg.Policy.Seats["classify"] = "fixture"
	l.cfg.Policy.Seats["build"] = "fixture"
	var out bytes.Buffer
	l.cfg.Report = &out

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='item-b'`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET workflow='', allowed_paths='[]' WHERE item_id='item-a'`)
		return err
	})

	steps.workflowSteps = baseSteps
	l.cfg.Steps = steps
	return f, l, &out
}

func TestClassifyValidDeliveryBudgetExhaustedAdvancesWithoutHitTheWall(t *testing.T) {
	cases := []struct {
		name     string
		endCause string
		report   string
	}{
		{
			name:     "exit-0-budget-exhausted-with-footer",
			endCause: run.EndBudgetExhausted,
			report:   "RESULT: done\n",
		},
		{
			name:     "exit-0-budget-exhausted-without-footer",
			endCause: run.EndBudgetExhausted,
			report:   "",
		},
		{
			name:     "exit-0-normal-with-footer",
			endCause: run.EndNormalExit,
			report:   "RESULT: done\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			steps := &classifyDeliverySteps{
				deliveryJSON: `{"kind":"repo","write_paths":["a.txt"]}`,
				report:       tc.report,
				endCause:     tc.endCause,
				exitCode:     0,
			}
			f, l, out := setupUnanchoredClassifyFixture(t, steps)

			// Pass 1 dispatches classify; Pass 2 settles classify.
			var result LoopResult
			graphPass(t, l, &result)
			graphPass(t, l, &result)

			if len(steps.requests) != 1 {
				t.Fatalf("classify ran %d times, want 1 (must not continue after valid delivery artifact); log:\n%s", len(steps.requests), out.String())
			}
			if steps.requests[0].Resume {
				t.Fatalf("classify request must not be a resume")
			}
			if strings.Contains(out.String(), "hit the wall before committing") {
				t.Fatalf("read-only classify entered hit-the-wall continuation:\n%s", out.String())
			}

			fixtureRead(t, f, func(r *store.Reader) error {
				var outcome string
				if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE item_id='item-a' AND node_id='classify' ORDER BY rowid DESC LIMIT 1`).Scan(&outcome); err != nil {
					return err
				}
				if outcome != "passed" {
					t.Fatalf("classify node outcome = %q, want passed", outcome)
				}
				return nil
			})

			delivery, err := l.recordedDelivery(context.Background(), "item-a")
			if err != nil {
				t.Fatalf("recordedDelivery: %v", err)
			}
			if delivery.Kind != "repo" || len(delivery.WritePaths) != 1 || delivery.WritePaths[0] != "a.txt" {
				t.Fatalf("recorded delivery = %+v, want kind=repo write_paths=[a.txt]", delivery)
			}

			// Next plan must advance to the work node, never hold as run-unjudged.
			plans := mustPlan(t, l)
			var next *Decision
			for i := range plans {
				if plans[i].decision.ItemID == "item-a" {
					d := plans[i].decision
					next = &d
					break
				}
			}
			if next == nil {
				t.Fatal("missing next plan decision for item-a")
			}
			if next.Action != ActionDispatch {
				t.Fatalf("next action = %s (reason=%s), want %s (must not hold as %s)", next.Action, next.Reason, ActionDispatch, ReasonRunUnjudged)
			}
			if next.Workflow == nil || next.NodeIndex >= len(next.Workflow.Stages) || next.Workflow.Stages[next.NodeIndex].ID != "work" {
				t.Fatalf("next stage = %+v (index %d), want work", next.Workflow, next.NodeIndex)
			}
		})
	}
}

func TestClassifyBudgetExhaustedWithoutValidDeliveryStillUnjudged(t *testing.T) {
	cases := []struct {
		name         string
		deliveryJSON string
	}{
		{name: "missing-delivery", deliveryJSON: ""},
		{name: "invalid-delivery", deliveryJSON: `"repo"`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			steps := &classifyDeliverySteps{
				deliveryJSON: tc.deliveryJSON,
				report:       "RESULT: done\n",
				endCause:     run.EndBudgetExhausted,
				exitCode:     0,
			}
			f, l, _ := setupUnanchoredClassifyFixture(t, steps)

			var result LoopResult
			graphPass(t, l, &result)
			graphPass(t, l, &result)

			fixtureRead(t, f, func(r *store.Reader) error {
				var outcome string
				if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE item_id='item-a' AND node_id='classify' ORDER BY rowid DESC LIMIT 1`).Scan(&outcome); err != nil {
					return err
				}
				if outcome != "unjudged" {
					t.Fatalf("classify node outcome = %q, want unjudged when delivery artifact is invalid/missing", outcome)
				}
				return nil
			})
		})
	}
}
