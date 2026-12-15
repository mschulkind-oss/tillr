package planner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPlanItemsPrincipleZeroPromotion(t *testing.T) {
	prevSelect := selectWorkflowFn
	selectWorkflowFn = func(_ *store.Reader, _ string, row ItemRow, _ map[string]string, _ *policyPkg.Policy) (*flowgraph.Workflow, string, string, error) {
		return nil, flowgraph.SingleWorkerWorkflow, "implicit", nil
	}
	defer func() { selectWorkflowFn = prevSelect }()

	cases := []struct {
		name       string
		title      string
		category   string
		writePaths []string
		wantSeat   string
	}{
		{
			name:       "classified multi-package request promotes to design",
			title:      "chore: wire milestone across packages",
			category:   "maintenance",
			writePaths: []string{"tools/tillr-item/item/sync.go", "tools/tillr-drain/internal/planner/plan.go"},
			wantSeat:   "design",
		},
		{
			name:       "classified tactical fix stays on build",
			title:      "fix: nil pointer in sync",
			category:   "fix",
			writePaths: []string{"tools/tillr-item/item/sync.go"},
			wantSeat:   "build",
		},
		{
			name:       "classified doc-only request stored as feature stays on build",
			title:      "Update sync reference",
			category:   "feature",
			writePaths: []string{"docs/reference/sync.md"},
			wantSeat:   "build",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dbPath := filepath.Join(t.TempDir(), "state.db")
			st, err := store.Open(ctx, dbPath, true)
			if err != nil {
				t.Fatalf("open store: %v", err)
			}
			defer st.Close()

			at := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
			var itemID string
			if err := st.WriteTx(ctx, func(tx *store.Tx) error {
				env, err := item.FileRequest(ctx, tx, item.RequestFiling{
					Words:       []byte("Work request.\n"),
					Title:       tc.title,
					Seat:        "build",
					Category:    tc.category,
					Destination: item.Destination{To: "last"},
					At:          at,
					By:          "owner",
					Via:         "cli",
				})
				if err != nil {
					return err
				}
				itemID = env.ID
				body, err := json.Marshal(boundary.DeliveryDecision{
					Kind:       "repo",
					WritePaths: tc.writePaths,
				})
				if err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO lanes (lane_id, state) VALUES ('lane-1', 'free')`); err != nil {
					return err
				}
				_, err = tx.Append(event.Event{
					Kind:       boundary.DeliveryDecisionKind,
					ObjectType: "item",
					ObjectID:   &itemID,
					Payload:    body,
					At:         at.Add(time.Second),
				})
				return err
			}); err != nil {
				t.Fatalf("seed store: %v", err)
			}

			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[sync]\nroadmaps = [\"docs/alpha/roadmap.md\"]\n"), 0o644); err != nil {
				t.Fatalf("write .tillr.toml: %v", err)
			}
			pol := &policyPkg.Policy{
				Root:     root,
				Backends: map[string]policyPkg.Backend{"pi": {Adapter: "bin/pi"}},
				Seats:    map[string]string{"build": "pi", "design": "pi", "classify": "pi"},
			}
			var envs []record.Envelope
			if err := st.ReadTx(ctx, func(r *store.Reader) error {
				var rerr error
				envs, rerr = Plan(r, Pass{Now: "2026-12-07T01:01:00Z", Root: root, ClassifyUnanchored: true}, pol, nil)
				return rerr
			}); err != nil {
				t.Fatalf("Plan: %v", err)
			}
			if len(envs) != 1 {
				t.Fatalf("got %d decisions, want 1", len(envs))
			}
			var dec Decision
			if err := json.Unmarshal(envs[0].Payload, &dec); err != nil {
				t.Fatalf("unmarshal decision: %v", err)
			}
			if dec.Seat != tc.wantSeat {
				t.Fatalf("planned Action=%q Reason=%q Seat=%q Workflow=%+v, want Seat=%q", dec.Action, dec.Reason, dec.Seat, dec.Workflow, tc.wantSeat)
			}
			if tc.wantSeat == "design" {
				if dec.Workflow == nil || len(dec.Workflow.Stages) != 1 {
					t.Fatalf("promoted workflow = %+v, want one design work stage", dec.Workflow)
				}
				if got := dec.Workflow.Stages[0].WriteScope.Paths; len(got) == 0 || got[len(got)-1] != "docs/alpha/roadmap.md" {
					t.Fatalf("promoted write scope = %v, want custom roadmap docs/alpha/roadmap.md", got)
				}
			}
		})
	}
}
