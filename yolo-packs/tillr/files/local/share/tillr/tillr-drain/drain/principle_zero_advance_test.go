package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPrincipleZeroAdvanceNodePromotionOnAttemptOne(t *testing.T) {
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
			if tc.wantSeat == "design" {
				writeForkFile(t, filepath.Join(f.root, ".tillr.toml"), "[sync]\nroadmaps = [\"docs/alpha/roadmap.md\"]\n")
				l.cfg.PostLanding.Sync.Roadmaps = []string{"docs/alpha/roadmap.md"}
			}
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
			if tc.wantSeat == "design" {
				wantScope := []string{"tools/tillr-item/item/sync.go", "tools/tillr-drain/internal/planner/plan.go", "docs/design/", "docs/alpha/roadmap.md"}
				if got := w.Decision.Workflow.Stages[1].WriteScope.Paths; !slices.Equal(got, wantScope) {
					t.Fatalf("advanced custom-roadmap write scope = %v, want %v", got, wantScope)
				}
			}
		})
	}
}

func TestValidateRequestSkipsRoadmapForBlockConflictDesignStep(t *testing.T) {
	f, l := generatedFixture(t)
	var reqID string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		env, err := item.FileRequest(context.Background(), tx, item.RequestFiling{
			Words: []byte("Implement feature X.\n"), Title: "Implement feature X", Seat: "build", Workflow: item.SingleWorkerWorkflow,
			Destination: item.Destination{To: "first"}, At: time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), By: "owner", Via: "cli",
		})
		reqID = env.ID
		return err
	})
	ctx := context.Background()
	if err := l.stageLanes(ctx); err != nil {
		t.Fatal(err)
	}
	target := l.laneTarget("lane-1")
	base := runGit(t, target, "rev-parse", "HEAD")
	if err := os.MkdirAll(filepath.Join(target, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(target, "docs/design/example.md"), "# Example\n\nUpdated design.\n")
	runGit(t, target, "add", "docs/design/example.md")
	runGit(t, target, "commit", "-qm", "docs: answer definition obstacle")
	head := runGit(t, target, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(f.root, ".tillr.toml"), "[sync]\nroadmaps = [\"docs/tillr/roadmap.md\"]\n")

	// A non-conflict design candidate on a Principle-Zero-eligible feature request requires a roadmap touch.
	detail, err := l.validateRequest(ctx, Candidate{
		ItemID: reqID, LaneID: "lane-1", Seat: "design", Worktree: target, BaseSHA: base, HeadSHA: head,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(detail, docintake.RequestRoadmapRefusal) {
		t.Fatalf("non-conflict design candidate detail = %q, want prefix %q", detail, docintake.RequestRoadmapRefusal)
	}

	// A BlockConflict design candidate answers the definition obstacle without touching the roadmap.
	detail, err = l.validateRequest(ctx, Candidate{
		ItemID: reqID, LaneID: "lane-1", Seat: "design", Worktree: target, BaseSHA: base, HeadSHA: head,
		BlockConflict: &item.Conflict{ConflictID: "conflict-1", ItemID: reqID, ObstacleKind: "definition", WaitingOn: "design"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if detail != "" {
		t.Fatalf("BlockConflict design candidate detail = %q, want empty", detail)
	}
}
