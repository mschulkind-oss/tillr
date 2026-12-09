package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mschulkind-oss/tillr-drain/schema"
	"github.com/mschulkind-oss/tillr/store"
)

func TestSnapshotHotEventQueriesUseCoveringAndPartialIndexes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	cases := []struct {
		name      string
		query     string
		args      []any
		wantIndex string
	}{
		{
			name:      "readAllocationsFor run lookup",
			query:     `SELECT payload FROM events WHERE kind = 'run.allocate' AND json_valid(payload) AND json_extract(payload, '$.run_id') = ? ORDER BY seq`,
			args:      []any{"run-1"},
			wantIndex: "USING INDEX events_run_allocate_run",
		},
		{
			name:      "readStartedNodeKindsFor active runs",
			query:     `SELECT seq, object_id, payload FROM events WHERE object_id IN (?, ?) AND kind = 'drain.started' AND object_type = 'run'`,
			args:      []any{"run-1", "run-2"},
			wantIndex: "USING INDEX idx_events_object_kind_seq",
		},
		{
			name:      "readHeldByLane drain.started lookup",
			query:     `SELECT seq, payload FROM events WHERE kind = 'drain.started' AND json_valid(payload) AND json_extract(payload, '$.decision.item_id') = ?`,
			args:      []any{"item-1"},
			wantIndex: "USING INDEX events_drain_started_item",
		},
		{
			name:      "readHeldByLane drain.node-advanced lookup",
			query:     `SELECT seq, payload FROM events WHERE kind = 'drain.node-advanced' AND json_valid(payload) AND json_extract(payload, '$.decision.item_id') = ?`,
			args:      []any{"item-1"},
			wantIndex: "USING INDEX events_node_advanced_item",
		},
		{
			name:      "readHeldByLane drain.graph-changed lookup",
			query:     `SELECT seq, payload FROM events WHERE kind = 'drain.graph-changed' AND json_valid(payload) AND json_extract(payload, '$.decision.item_id') = ?`,
			args:      []any{"item-1"},
			wantIndex: "USING INDEX events_graph_changed_item",
		},
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		for _, tc := range cases {
			rows, err := r.Query("EXPLAIN QUERY PLAN "+tc.query, tc.args...)
			if err != nil {
				return err
			}
			var plan []string
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					rows.Close()
					return err
				}
				plan = append(plan, detail)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			joined := strings.Join(plan, "; ")
			if strings.Contains(joined, "SCAN events") {
				t.Errorf("%s: scanned events: %q", tc.name, joined)
			}
			if !strings.Contains(joined, tc.wantIndex) {
				t.Errorf("%s: plan = %q, want %q", tc.name, joined, tc.wantIndex)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
