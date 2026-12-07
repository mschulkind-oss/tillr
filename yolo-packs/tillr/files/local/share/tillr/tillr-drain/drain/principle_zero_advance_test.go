package drain

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestAdvanceNodePrincipleZeroPromotionOnAttemptOne(t *testing.T) {
	cases := []struct {
		name       string
		title      string
		category   string
		writePaths []string
		wantSeat   string
	}{
		{
			name:       "multi-package request promotes to design on attempt 1",
			title:      "chore: wire milestone across packages",
			category:   "maintenance",
			writePaths: []string{"tools/tillr-item/item/sync.go", "tools/tillr-drain/internal/planner/plan.go"},
			wantSeat:   "design",
		},
		{
			name:       "tactical fix stays on build on attempt 1",
			title:      "fix: nil pointer in sync",
			category:   "fix",
			writePaths: []string{"tools/tillr-item/item/sync.go"},
			wantSeat:   "build",
		},
		{
			name:       "doc-only write_paths stored as feature stays on build",
			title:      "Update sync reference",
			category:   "feature",
			writePaths: []string{"docs/reference/sync.md"},
			wantSeat:   "build",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRefusalLoopFixture(t, "item-a")
			itemID := "item-a"
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(
					`UPDATE items SET title = ?, category = ?, intake_source = 'request', roadmap_milestone = '', trunk_repair = 0, design_doc = '', seat = 'build', workflow = 'single-worker@v1' WHERE item_id = ?`,
					tc.title, tc.category, itemID,
				); err != nil {
					return err
				}
				body, err := json.Marshal(boundary.DeliveryDecision{
					Kind:       "repo",
					WritePaths: tc.writePaths,
				})
				if err != nil {
					return err
				}
				if _, err := tx.Append(event.Event{
					Kind:       boundary.DeliveryDecisionKind,
					ObjectType: "item",
					ObjectID:   &itemID,
					Payload:    body,
					At:         time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC),
				}); err != nil {
					return err
				}
				if _, err := tx.Exec(
					`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome) VALUES(?, 1, 'classify', 'run-item-a-a1-n1', 'passed')`,
					itemID,
				); err != nil {
					return err
				}
				at := time.Date(2026, 12, 7, 1, 0, 1, 0, time.UTC).Format(time.RFC3339Nano)
				return applyTerminal(tx, run.Record{
					RunID: "run-item-a-a1-n1", ItemID: itemID, LaneID: "lane-1",
					Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0),
					StartedAt: at, FinishedAt: at, ArtifactRefs: []run.ArtifactRef{},
				})
			})

			l := f.loop(t, &recordingSteps{}, &LaneStager{
				Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot,
				Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
			})
			l.cfg.Policy.Seats = map[string]string{"classify": "fixture", "build": "fixture", "design": "fixture"}
			ctx := context.Background()
			if err := l.stageLanes(ctx); err != nil {
				t.Fatal(err)
			}
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			wf := &Workflow{
				Name:    "single-worker",
				Version: 1,
				Stages: []WorkflowStage{
					{ID: "classify", Seat: "classify", Kind: "agent", Access: "read_only", Outputs: map[string]string{boundary.DeliveryOutput: "json"}},
					{ID: "work", Seat: "build", Kind: "agent", Access: "write"},
				},
				Edges: []WorkflowEdge{{From: "classify", To: "work"}},
			}
			d := Decision{
				ItemID: itemID, LaneID: "lane-1", Action: ActionDispatch, Attempt: 1,
				Workflow: wf, NodeIndex: 0, NodeBaseSHA: base,
				RunRequest: &run.Request{ItemID: itemID, LaneID: "lane-1", RunID: "run-item-a-a1-n1", Backend: "fixture", WorkingDir: WorktreeDir},
			}
			if err := l.advanceNode(ctx, d, base, ""); err != nil {
				t.Fatalf("advanceNode: %v", err)
			}
			w := advancedWork(t, f)
			if w.Decision.Seat != tc.wantSeat {
				t.Fatalf("advanced Seat = %q, want %q", w.Decision.Seat, tc.wantSeat)
			}
			if w.Decision.Workflow == nil || len(w.Decision.Workflow.Stages) < 2 || w.Decision.Workflow.Stages[1].Seat != tc.wantSeat {
				t.Fatalf("advanced workflow work stage Seat = %+v, want %q", w.Decision.Workflow, tc.wantSeat)
			}
		})
	}
}
