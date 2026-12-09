package readiness

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestReadForItemsMatchesReadAndUsesCoveringIndexes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		stmts := []string{
			`CREATE TABLE IF NOT EXISTS retries (
				retry_id TEXT PRIMARY KEY,
				item_id TEXT NOT NULL,
				supersedes_run_id TEXT NOT NULL,
				requested_at INTEGER NOT NULL
			)`,
			// Queued fresh item (known, never ran) -> dispatchable
			`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (1, 'item.add', 'item', 'item-fresh', '{"state":"in-queue"}')`,
			// Queued item with a gate-failed run + valid retry ack -> dispatchable
			`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (2, 'item.add', 'item', 'item-retried', '{"state":"in-queue"}')`,
			`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (3, 'gate.verdict', 'run', 'run-retried-1', '{"run_id":"run-retried-1","result":"fail"}')`,
			`INSERT INTO retries (retry_id, item_id, supersedes_run_id, requested_at) VALUES ('retry-1', 'item-retried', 'run-retried-1', 4)`,
			`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (5, 'drain.retry.ack', 'retry', 'retry-1', '{"acknowledge":"gate-failed"}')`,
			// Queued item with a returned refusal step -> dispatchable
			`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (6, 'item.add', 'item', 'item-refused', '{"state":"in-queue"}')`,
			`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (7, 'drain.refusal', 'run', 'run-refused-1', '{"step":"gate"}')`,
			// Queued item that previously ran without retry or returned refusal -> not dispatchable
			`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (8, 'item.add', 'item', 'item-ran', '{"state":"in-queue"}')`,
			// Finished noise item that must not affect scoped reads
			`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (9, 'item.add', 'item', 'item-done', '{"state":"landed"}')`,
			`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (10, 'gate.verdict', 'run', 'run-done-1', '{"run_id":"run-done-1","result":"pass"}')`,
		}
		for _, q := range stmts {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	runs := []Run{
		{RunID: "run-retried-1", ItemID: "item-retried", State: "exited"},
		{RunID: "run-refused-1", ItemID: "item-refused", State: "exited"},
		{RunID: "run-ran-1", ItemID: "item-ran", State: "exited"},
		{RunID: "run-done-1", ItemID: "item-done", State: "exited"},
	}
	queuedIDs := []string{"item-fresh", "item-retried", "item-refused", "item-ran"}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		full, err := Read(r, runs)
		if err != nil {
			return err
		}
		scoped, err := ReadForItems(r, runs, queuedIDs)
		if err != nil {
			return err
		}
		for _, id := range queuedIDs {
			it := Item{ItemID: id, State: "in-queue"}
			want := full.Dispatchable(it, nil, nil, "", nil)
			got := scoped.Dispatchable(it, nil, nil, "", nil)
			if got != want {
				t.Errorf("%s: ReadForItems.Dispatchable = %v, Read.Dispatchable = %v", id, got, want)
			}
		}

		// Verify EXPLAIN QUERY PLAN for the scoped readiness event queries uses covering indexes.
		queries := []struct {
			name      string
			sql       string
			args      []any
			wantIndex string
		}{
			{
				name:      "gate verdicts for runs",
				sql:       `SELECT seq, COALESCE(object_id, ''), payload FROM events WHERE object_id IN (?, ?) AND kind IN ('gate.verdict', 'drain.gate-verdict') AND object_type = 'run'`,
				args:      []any{"run-retried-1", "run-refused-1"},
				wantIndex: "USING INDEX idx_events_object_kind_seq",
			},
			{
				name:      "refusals for runs",
				sql:       `SELECT seq, COALESCE(object_id, ''), COALESCE(json_extract(payload, '$.step'), '') FROM events WHERE object_id IN (?, ?) AND kind = 'drain.refusal' AND object_type = 'run'`,
				args:      []any{"run-retried-1", "run-refused-1"},
				wantIndex: "USING INDEX idx_events_object_kind_seq",
			},
			{
				name:      "retry acks for retry ids",
				sql:       `SELECT seq, COALESCE(object_id, ''), payload FROM events WHERE object_id IN (?) AND kind = ? AND object_type = 'retry'`,
				args:      []any{"retry-1", retryAckKind},
				wantIndex: "USING INDEX idx_events_object_kind_seq",
			},
		}
		for _, q := range queries {
			rows, err := r.Query("EXPLAIN QUERY PLAN "+q.sql, q.args...)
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
				t.Errorf("%s: scanned events: %q", q.name, joined)
			}
			if !strings.Contains(joined, q.wantIndex) {
				t.Errorf("%s: plan = %q, want %q", q.name, joined, q.wantIndex)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
