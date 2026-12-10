package planner

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPlanExpressFastPathToBuild(t *testing.T) {
	scoutWF := &flowgraph.Workflow{
		Name:    "scout-then-build",
		Version: 1,
		Stages: []flowgraph.WorkflowStage{
			{ID: "scout", Kind: "agent", Seat: "scout", Access: "read_only"},
			{ID: "work", Kind: "agent", Seat: "build", Access: "write"},
		},
		Edges: []flowgraph.WorkflowEdge{{From: "scout", To: "work"}},
	}

	cases := []struct {
		name             string
		words            string
		allowed          []string
		designDoc        string
		withDep          bool
		selectWF         func(ItemRow) (*flowgraph.Workflow, string, string)
		wantAction       string
		wantSeat         string
		wantSelectedWF   string
		wantFirstStageID string
	}{
		{
			name:    "express anchored request skips classify",
			words:   "Quick express build fix.\n",
			allowed: []string{"tools/tillr-drain/internal/planner/types.go"},
			selectWF: func(ItemRow) (*flowgraph.Workflow, string, string) {
				return nil, flowgraph.SingleWorkerWorkflow, "implicit"
			},
			wantAction:     drainmodel.ActionDispatch,
			wantSeat:       "build",
			wantSelectedWF: flowgraph.SingleWorkerWorkflow,
		},
		{
			name:    "express default scout-then-build routes directly to build single-worker",
			words:   "Quick express fix in tools/tillr-drain/internal/planner/types.go.\n",
			allowed: []string{"tools/tillr-drain/internal/planner/types.go"},
			selectWF: func(ItemRow) (*flowgraph.Workflow, string, string) {
				return scoutWF, "scout-then-build@v1", "default"
			},
			wantAction:       drainmodel.ActionDispatch,
			wantSeat:         "build",
			wantSelectedWF:   flowgraph.SingleWorkerWorkflow,
			wantFirstStageID: "work",
		},
		{
			name:    "express explicit block scout-then-build is respected",
			words:   "Quick express fix in tools/tillr-drain/internal/planner/types.go.\n",
			allowed: []string{"tools/tillr-drain/internal/planner/types.go"},
			selectWF: func(ItemRow) (*flowgraph.Workflow, string, string) {
				return scoutWF, "scout-then-build@v1", "block"
			},
			wantAction:       drainmodel.ActionDispatch,
			wantSeat:         "scout",
			wantSelectedWF:   "scout-then-build@v1",
			wantFirstStageID: "scout",
		},
		{
			name:      "express item with design doc does not fast-path",
			words:     "Quick express fix in tools/tillr-drain/internal/planner/types.go.\n",
			allowed:   []string{"tools/tillr-drain/internal/planner/types.go"},
			designDoc: "docs/design/foo.md",
			selectWF: func(ItemRow) (*flowgraph.Workflow, string, string) {
				return nil, flowgraph.SingleWorkerWorkflow, "implicit"
			},
			wantAction: drainmodel.ActionHold,
		},
		{
			name:    "express item with dependency does not fast-path",
			words:   "Quick express fix in tools/tillr-drain/internal/planner/types.go.\n",
			allowed: []string{"tools/tillr-drain/internal/planner/types.go"},
			withDep: true,
			selectWF: func(ItemRow) (*flowgraph.Workflow, string, string) {
				return nil, flowgraph.SingleWorkerWorkflow, "implicit"
			},
			wantAction: drainmodel.ActionHold,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prevSelect := selectWorkflowFn
			selectWorkflowFn = func(_ *store.Reader, _ string, row ItemRow, _ map[string]string, _ *policyPkg.Policy) (*flowgraph.Workflow, string, string, error) {
				w, sel, src := tc.selectWF(row)
				return w, sel, src, nil
			}
			defer func() { selectWorkflowFn = prevSelect }()

			ctx := context.Background()
			dbPath := filepath.Join(t.TempDir(), "state.db")
			st, err := store.Open(ctx, dbPath, true)
			if err != nil {
				t.Fatalf("open store: %v", err)
			}
			defer st.Close()

			at := time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC)
			var itemID string
			if err := st.WriteTx(ctx, func(tx *store.Tx) error {
				env, err := item.FileRequest(ctx, tx, item.RequestFiling{
					Words:       []byte(tc.words),
					Title:       "fix: express build item",
					Seat:        "build",
					Category:    "fix",
					Destination: item.Destination{To: "last"},
					At:          at,
					By:          "owner",
					Via:         "cli",
				})
				if err != nil {
					return err
				}
				itemID = env.ID
				if len(tc.allowed) > 0 {
					rawAllowed, err := json.Marshal(tc.allowed)
					if err != nil {
						return err
					}
					if _, err := tx.Exec(`UPDATE items SET allowed_paths = ? WHERE item_id = ?`, string(rawAllowed), itemID); err != nil {
						return err
					}
				}
				if tc.designDoc != "" {
					if _, err := tx.Exec(`UPDATE items SET design_doc = ? WHERE item_id = ?`, tc.designDoc, itemID); err != nil {
						return err
					}
				}
				if tc.withDep {
					if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, rank, updated_at) VALUES ('item-dep-1', 'Prereq', 'in-queue', 'build', 'a-00001', 1)`); err != nil {
						return err
					}
					if _, err := tx.Exec(`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES (?, 'item-dep-1', 'blocked_by')`, itemID); err != nil {
						return err
					}
				}
				_, err = tx.Exec(`INSERT INTO lanes (lane_id, state) VALUES ('lane-1', 'free'), ('lane-2', 'free')`)
				return err
			}); err != nil {
				t.Fatalf("seed store: %v", err)
			}

			pol := &policyPkg.Policy{
				Root:     t.TempDir(),
				Backends: map[string]policyPkg.Backend{"pi": {Adapter: "bin/pi"}},
				Seats:    map[string]string{"build": "pi", "scout": "pi", "classify": "pi"},
			}
			var envs []record.Envelope
			if err := st.ReadTx(ctx, func(r *store.Reader) error {
				var rerr error
				envs, rerr = Plan(r, Pass{Now: "2026-12-08T01:01:00Z", ClassifyUnanchored: true}, pol, nil)
				return rerr
			}); err != nil {
				t.Fatalf("Plan: %v", err)
			}
			var dec Decision
			found := false
			for _, env := range envs {
				var d Decision
				if err := json.Unmarshal(env.Payload, &d); err == nil && d.ItemID == itemID {
					dec = d
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("no decision found for %s in %d envelopes", itemID, len(envs))
			}
			if dec.Action != tc.wantAction {
				t.Fatalf("Action = %q (reason=%q), want %q", dec.Action, dec.Reason, tc.wantAction)
			}
			if tc.wantSeat != "" && dec.Seat != tc.wantSeat {
				t.Fatalf("Seat = %q, want %q (workflow=%+v)", dec.Seat, tc.wantSeat, dec.Workflow)
			}
			if tc.wantSelectedWF != "" && dec.SelectedWorkflow != tc.wantSelectedWF {
				t.Fatalf("SelectedWorkflow = %q, want %q", dec.SelectedWorkflow, tc.wantSelectedWF)
			}
			if tc.wantFirstStageID != "" {
				if dec.Workflow == nil || len(dec.Workflow.Stages) == 0 || dec.Workflow.Stages[dec.NodeIndex].ID != tc.wantFirstStageID {
					t.Fatalf("Workflow stage = %+v (index=%d), want stage ID %q", dec.Workflow, dec.NodeIndex, tc.wantFirstStageID)
				}
			}
		})
	}
}

func TestPlanTrivialSingleFileRequestFastPathAndClassifyFiniteTimeout(t *testing.T) {
	prevSelect := selectWorkflowFn
	selectWorkflowFn = func(_ *store.Reader, _ string, row ItemRow, _ map[string]string, _ *policyPkg.Policy) (*flowgraph.Workflow, string, string, error) {
		return nil, flowgraph.SingleWorkerWorkflow, "implicit", nil
	}
	defer func() { selectWorkflowFn = prevSelect }()

	cases := []struct {
		name          string
		title         string
		words         string
		category      string
		allowed       []string
		wantSeat      string
		wantTimeoutMS int
	}{
		{
			name:     "short single-file fix via allowed_paths skips classify",
			title:    "fix: guard nil pointer",
			words:    "Add a nil check before dereferencing req.\n",
			category: "fix",
			allowed:  []string{"tools/tillr-drain/internal/planner/types.go"},
			wantSeat: "build",
		},
		{
			name:     "short single-file fix named in words skips classify",
			title:    "fix: comment typo",
			words:    "Fix the typo in tools/tillr-drain/internal/planner/types.go.\n",
			category: "fix",
			wantSeat: "build",
		},
		{
			name:          "multi-file request stays on classify with finite 15m lease timeout",
			title:         "fix: update two files",
			words:         "Update tools/tillr-drain/internal/planner/types.go and tools/tillr-drain/internal/planner/plan.go.\n",
			category:      "fix",
			wantSeat:      "classify",
			wantTimeoutMS: DefaultClassifyTimeoutMS,
		},
		{
			name:          "generic unanchored request stays on classify with finite 15m lease timeout",
			title:         "fix: investigate planner behavior",
			words:         "Work request.\n",
			category:      "fix",
			wantSeat:      "classify",
			wantTimeoutMS: DefaultClassifyTimeoutMS,
		},
		{
			name:          "single-file feature request keeps classify for Principle Zero",
			title:         "feat: add new command",
			words:         "Add a new feature in tools/tillr-drain/internal/planner/types.go.\n",
			category:      "feature",
			allowed:       []string{"tools/tillr-drain/internal/planner/types.go"},
			wantSeat:      "classify",
			wantTimeoutMS: DefaultClassifyTimeoutMS,
		},
		{
			name:          "long single-file request keeps classify with finite timeout",
			title:         "fix: complex refactor",
			words:         "Refactor tools/tillr-drain/internal/planner/types.go.\n" + strings.Repeat("Detailed step-by-step constraint that makes this request non-trivial. ", 10) + "\n",
			category:      "fix",
			allowed:       []string{"tools/tillr-drain/internal/planner/types.go"},
			wantSeat:      "classify",
			wantTimeoutMS: DefaultClassifyTimeoutMS,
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

			at := time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)
			if err := st.WriteTx(ctx, func(tx *store.Tx) error {
				env, err := item.FileRequest(ctx, tx, item.RequestFiling{
					Words:       []byte(tc.words),
					Title:       tc.title,
					Seat:        "build",
					Category:    tc.category,
					Ordinary:    true,
					Destination: item.Destination{To: "last"},
					At:          at,
					By:          "owner",
					Via:         "cli",
				})
				if err != nil {
					return err
				}
				if len(tc.allowed) > 0 {
					rawAllowed, err := json.Marshal(tc.allowed)
					if err != nil {
						return err
					}
					if _, err := tx.Exec(`UPDATE items SET allowed_paths = ? WHERE item_id = ?`, string(rawAllowed), env.ID); err != nil {
						return err
					}
				}
				_, err = tx.Exec(`INSERT INTO lanes (lane_id, state) VALUES ('lane-1', 'free')`)
				return err
			}); err != nil {
				t.Fatalf("seed store: %v", err)
			}

			pol := &policyPkg.Policy{
				Root:     t.TempDir(),
				Backends: map[string]policyPkg.Backend{"pi": {Adapter: "bin/pi"}},
				Seats:    map[string]string{"build": "pi", "classify": "pi"},
			}
			var envs []record.Envelope
			if err := st.ReadTx(ctx, func(r *store.Reader) error {
				var rerr error
				envs, rerr = Plan(r, Pass{Now: "2026-12-08T02:01:00Z", ClassifyUnanchored: true}, pol, nil)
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
			if dec.Action != drainmodel.ActionDispatch {
				t.Fatalf("Action = %q (reason=%q), want dispatch", dec.Action, dec.Reason)
			}
			if dec.Seat != tc.wantSeat {
				t.Fatalf("Seat = %q, want %q (workflow=%+v)", dec.Seat, tc.wantSeat, dec.Workflow)
			}
			if tc.wantTimeoutMS > 0 {
				if dec.RunRequest == nil {
					t.Fatalf("RunRequest = nil, want non-nil with TimeoutMS=%d", tc.wantTimeoutMS)
				}
				if dec.RunRequest.TimeoutMS != tc.wantTimeoutMS {
					t.Fatalf("RunRequest.TimeoutMS = %d, want %d", dec.RunRequest.TimeoutMS, tc.wantTimeoutMS)
				}
				if dec.RunRequest.MaxTurns != DefaultClassifyMaxTurns {
					t.Fatalf("RunRequest.MaxTurns = %d, want %d", dec.RunRequest.MaxTurns, DefaultClassifyMaxTurns)
				}
			}
		})
	}
}
