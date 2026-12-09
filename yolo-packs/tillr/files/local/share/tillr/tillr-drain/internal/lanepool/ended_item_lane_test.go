package lanepool

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestItemHasLiveOrInterruptedNode(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	type testCase struct {
		name         string
		insertItem   bool
		itemState    string
		nodeOutcome  string
		extraNode    string
		runState     string
		leasedRunIDs map[string]bool
		activeRunIDs map[string]bool
		want         bool
	}

	cases := []testCase{
		{
			name:        "closed item with historical interrupted node and timed-out run",
			insertItem:  true,
			itemState:   "closed",
			nodeOutcome: "interrupted",
			runState:    run.StateTimedOut,
			want:        false,
		},
		{
			name:        "landed item with historical interrupted node and exited run",
			insertItem:  true,
			itemState:   drainmodel.StateLanded,
			nodeOutcome: "interrupted",
			runState:    run.StateExited,
			want:        false,
		},
		{
			name:        "resolved-elsewhere item with historical interrupted node and failed-to-start run",
			insertItem:  true,
			itemState:   "resolved-elsewhere",
			nodeOutcome: "interrupted",
			runState:    run.StateFailedToStart,
			want:        false,
		},
		{
			name:        "landed item with historical interrupted run",
			insertItem:  true,
			itemState:   drainmodel.StateLanded,
			nodeOutcome: "interrupted",
			runState:    run.StateInterrupted,
			want:        false,
		},
		{
			name:        "closed item with historical paused run",
			insertItem:  true,
			itemState:   "closed",
			nodeOutcome: "interrupted",
			runState:    run.StatePaused,
			want:        false,
		},
		{
			name:        "resolved-elsewhere item with historical interrupted node and interrupted run",
			insertItem:  true,
			itemState:   "resolved-elsewhere",
			nodeOutcome: "interrupted",
			runState:    run.StateInterrupted,
			want:        false,
		},
		{
			name:         "landed item with historical interrupted run that is still leased",
			insertItem:   true,
			itemState:    drainmodel.StateLanded,
			nodeOutcome:  "interrupted",
			runState:     run.StateInterrupted,
			leasedRunIDs: map[string]bool{"run-1": true},
			want:         true,
		},
		{
			name:         "closed item with historical paused run that is still active",
			insertItem:   true,
			itemState:    "closed",
			nodeOutcome:  "interrupted",
			runState:     run.StatePaused,
			activeRunIDs: map[string]bool{"run-1": true},
			want:         true,
		},
		{
			name:         "closed item with interrupted node and leased run",
			insertItem:   true,
			itemState:    "closed",
			nodeOutcome:  "interrupted",
			runState:     run.StateTimedOut,
			leasedRunIDs: map[string]bool{"run-1": true},
			want:         true,
		},
		{
			name:         "landed item with interrupted node and active run",
			insertItem:   true,
			itemState:    drainmodel.StateLanded,
			nodeOutcome:  "interrupted",
			runState:     run.StateTimedOut,
			activeRunIDs: map[string]bool{"run-1": true},
			want:         true,
		},
		{
			name:        "resolved-elsewhere item with interrupted node and still-running run",
			insertItem:  true,
			itemState:   "resolved-elsewhere",
			nodeOutcome: "interrupted",
			runState:    run.StateRunning,
			want:        true,
		},
		{
			name:        "closed item with interrupted node and another running node",
			insertItem:  true,
			itemState:   "closed",
			nodeOutcome: "interrupted",
			extraNode:   "running",
			runState:    run.StateExited,
			want:        true,
		},
		{
			name:        "unfinished in-queue item with interrupted node",
			insertItem:  true,
			itemState:   "in-queue",
			nodeOutcome: "interrupted",
			runState:    run.StateTimedOut,
			want:        true,
		},
		{
			name:        "unfinished blocked item with interrupted node",
			insertItem:  true,
			itemState:   "blocked",
			nodeOutcome: "interrupted",
			runState:    run.StateExited,
			want:        true,
		},
		{
			name:        "missing item row with interrupted node",
			insertItem:  false,
			nodeOutcome: "interrupted",
			runState:    run.StateTimedOut,
			want:        true,
		},
		{
			name:         "unfinished item with done node and leased run",
			insertItem:   true,
			itemState:    "in-queue",
			nodeOutcome:  "done",
			runState:     run.StateExited,
			leasedRunIDs: map[string]bool{"run-1": true},
			want:         true,
		},
		{
			name:         "unfinished item with done node and active run",
			insertItem:   true,
			itemState:    "in-queue",
			nodeOutcome:  "done",
			runState:     run.StateExited,
			activeRunIDs: map[string]bool{"run-1": true},
			want:         true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, err := store.Open(ctx, filepath.Join(t.TempDir(), "store.db"), true)
			if err != nil {
				t.Fatalf("store.Open: %v", err)
			}
			defer s.Close()

			const itemID = "item-1"
			const runID = "run-1"
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				if tc.insertItem {
					if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES(?,?,?,1)`, itemID, itemID, "in-queue"); err != nil {
						return err
					}
					if tc.itemState != "in-queue" {
						if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, tc.itemState, itemID); err != nil {
							return err
						}
					}
				}
				if _, err := tx.Exec(`INSERT INTO lanes(lane_id,state) VALUES(?,?)`, itemID, run.LaneStateIdle); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,event_seq) VALUES(?,?,?,?,?,?,?,?)`,
					runID, itemID, itemID, "fixture", tc.runState, 1, 2, 1); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,?,?,?,?)`,
					itemID, 1, "build", runID, tc.nodeOutcome); err != nil {
					return err
				}
				if tc.extraNode != "" {
					if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES(?,?,?,?,?)`,
						itemID, 1, "verify", "run-2", tc.extraNode); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("seed store: %v", err)
			}

			var got bool
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				var err error
				got, err = ItemHasLiveOrInterruptedNode(r, itemID, tc.leasedRunIDs, tc.activeRunIDs)
				return err
			}); err != nil {
				t.Fatalf("ItemHasLiveOrInterruptedNode: %v", err)
			}
			if got != tc.want {
				t.Fatalf("ItemHasLiveOrInterruptedNode() = %v, want %v", got, tc.want)
			}
		})
	}
}
