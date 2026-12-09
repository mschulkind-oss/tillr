package store_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// The 2026-11-18 log that never restarted: every lane's tillr-run polls its pause request
// ten times a second, and with no index but seq that poll scanned the whole event log
// backwards. Ten lanes kept a reader slot share-locked for minutes, so no checkpoint
// could copy past its mark. The polls, and the other per-object and per-kind reads, now
// search an index; a plan that scans the events table is the defect returning.
func TestPerObjectAndPerKindEventReadsUseAnIndex(t *testing.T) {
	s := writeStore(t)
	cases := []struct {
		query     string
		wantIndex string
		args      []any
	}{
		{
			// tillr-run's pendingPause, the 100 ms poll.
			query:     `SELECT kind, payload FROM events WHERE object_type = 'run' AND object_id = ? AND kind IN (?, ?, ?) ORDER BY seq DESC LIMIT 1`,
			wantIndex: "USING INDEX events_by_object",
			args:      []any{"a", "b", "c", "d"},
		},
		{
			query:     `SELECT payload FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ? ORDER BY seq DESC LIMIT 1`,
			wantIndex: "idx_events_object_kind_seq",
			args:      []any{"a", "b"},
		},
		{
			query:     `SELECT payload FROM events WHERE kind = ? AND object_id = ? ORDER BY seq DESC LIMIT 1`,
			wantIndex: "idx_events_object_kind_seq",
			args:      []any{"a", "b"},
		},
		{
			query:     `SELECT payload FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1`,
			wantIndex: "idx_events_kind_seq",
			args:      []any{"a"},
		},
		{
			query:     `SELECT payload FROM events WHERE kind = ? ORDER BY seq`,
			wantIndex: "USING INDEX ",
			args:      []any{"a"},
		},
		{
			query:     `SELECT COALESCE(object_id, ''), ts, payload FROM events WHERE kind = ? AND ts >= ? ORDER BY ts DESC`,
			wantIndex: "idx_events_kind_ts",
			args:      []any{"drain.heavy-progress", 1000},
		},
	}
	for _, tc := range cases {
		var plan []string
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			rows, err := r.Query("EXPLAIN QUERY PLAN "+tc.query, tc.args...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					return err
				}
				plan = append(plan, detail)
			}
			return rows.Err()
		}); err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(plan, "; ")
		if strings.Contains(joined, "SCAN events") {
			t.Errorf("%s\n  plans as %q, which scans events", tc.query, joined)
		}
		if !strings.Contains(joined, tc.wantIndex) {
			t.Errorf("%s\n  plans as %q, want %q", tc.query, joined, tc.wantIndex)
		}
	}
}

// A store migrated before the indexes existed gains them on its next migrating open,
// and repeated migrating opens remain idempotent.
func TestAnExistingStoreGainsTheEventIndexes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.sqlite3")
	s, err := store.InitFixture(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`
			DROP INDEX events_by_object;
			DROP INDEX events_by_kind;
			DROP INDEX idx_events_object_kind_seq;
			DROP INDEX idx_events_kind_seq;
			DROP INDEX idx_events_kind_ts;
		`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	for attempt := 1; attempt <= 2; attempt++ {
		reopened, err := store.Open(context.Background(), path, true)
		if err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
		var n int
		if err := reopened.ReadTx(context.Background(), func(r *store.Reader) error {
			return r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name IN (
				'events_by_object',
				'events_by_kind',
				'idx_events_object_kind_seq',
				'idx_events_kind_seq',
				'idx_events_kind_ts'
			)`).Scan(&n)
		}); err != nil {
			reopened.Close()
			t.Fatal(err)
		}
		reopened.Close()
		if n != 5 {
			t.Fatalf("attempt %d: reopened store has %d of the 5 event indexes", attempt, n)
		}
	}
}
