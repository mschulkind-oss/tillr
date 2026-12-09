package whyview

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mschulkind-oss/tillr-drain/schema"
	"github.com/mschulkind-oss/tillr/store"
)

func TestScopedHotEventQueriesUsePartialAndCoveringIndexes(t *testing.T) {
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
			name:      "why_refusals item_id lookup",
			query:     `SELECT seq, object_type, object_id, payload FROM events WHERE kind = 'drain.refusal' AND json_valid(payload) AND json_extract(payload,'$.item_id') = ?`,
			args:      []any{"item-a"},
			wantIndex: "USING INDEX events_drain_refusal_item",
		},
		{
			name:      "lanestate drain.started item lookup",
			query:     `SELECT object_id FROM events WHERE kind = 'drain.started' AND json_valid(payload) AND json_extract(payload,'$.decision.item_id') = ?`,
			args:      []any{"item-a"},
			wantIndex: "USING INDEX events_drain_started_item",
		},
		{
			name:      "lanestate drain.node-advanced item lookup",
			query:     `SELECT object_id FROM events WHERE kind = 'drain.node-advanced' AND json_valid(payload) AND json_extract(payload,'$.decision.item_id') = ?`,
			args:      []any{"item-a"},
			wantIndex: "USING INDEX events_node_advanced_item",
		},
		{
			name:      "lanestate drain.graph-changed item lookup",
			query:     `SELECT object_id FROM events WHERE kind = 'drain.graph-changed' AND json_valid(payload) AND json_extract(payload,'$.decision.item_id') = ?`,
			args:      []any{"item-a"},
			wantIndex: "USING INDEX events_graph_changed_item",
		},
		{
			name:      "faults dirty boundary.check lookup",
			query:     `SELECT seq, ts, kind, COALESCE(object_type, ''), object_id, revision, payload FROM events INDEXED BY events_boundary_dirty WHERE kind = 'boundary.check' AND json_valid(payload) AND json_extract(payload, '$.clean') = 0 AND seq > ? ORDER BY seq`,
			args:      []any{0},
			wantIndex: "USING INDEX events_boundary_dirty",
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
