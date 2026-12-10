package store_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestEventsRunIDIndexQueryPlan(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()

	const testKind = "test.run-id-index"
	_ = event.Register(testKind, "test")

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		now := time.Now().UTC()
		for i := 0; i < 10; i++ {
			runID := "run-target"
			if i%2 == 0 {
				runID = "run-other"
			}
			body, _ := json.Marshal(map[string]any{"run_id": runID, "seq": i})
			if _, err := tx.Append(event.Event{
				Kind:       testKind,
				ObjectType: "run",
				ObjectID:   &runID,
				Payload:    body,
				At:         now,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed events: %v", err)
	}

	queries := []struct {
		name  string
		query string
		args  []any
	}{
		{
			name:  "unscoped json_extract run_id lookup",
			query: `SELECT seq, payload FROM events WHERE json_extract(payload, '$.run_id') = ?`,
			args:  []any{"run-target"},
		},
		{
			name:  "covering seq json_extract run_id lookup",
			query: `SELECT seq FROM events WHERE json_extract(payload, '$.run_id') = ?`,
			args:  []any{"run-target"},
		},
		{
			name:  "json_valid guarded run_id lookup",
			query: `SELECT seq, payload FROM events WHERE json_valid(payload) AND json_extract(payload, '$.run_id') = ?`,
			args:  []any{"run-target"},
		},
		{
			name:  "kind plus json_extract run_id lookup",
			query: `SELECT seq, payload FROM events WHERE kind = ? AND json_extract(payload, '$.run_id') = ?`,
			args:  []any{testKind, "run-target"},
		},
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		for _, tc := range queries {
			rows, err := r.Query("EXPLAIN QUERY PLAN "+tc.query, tc.args...)
			if err != nil {
				return err
			}
			var plans []string
			for rows.Next() {
				var id, parent, notused int
				var detail string
				if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
					rows.Close()
					return err
				}
				plans = append(plans, detail)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
			joined := strings.Join(plans, " | ")
			if strings.Contains(joined, "SCAN events") {
				t.Errorf("%s: full table scan in plan: %s", tc.name, joined)
			}
			if !strings.Contains(joined, "idx_events_payload_run_id") || !strings.Contains(joined, "SEARCH events USING") {
				t.Errorf("%s: expected SEARCH events USING [COVERING] INDEX idx_events_payload_run_id in plan, got: %s", tc.name, joined)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read query plans: %v", err)
	}
}
