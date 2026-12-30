package mechanic

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/restart"
	_ "github.com/mschulkind-oss/tillr-drain/schema"
	"github.com/mschulkind-oss/tillr/store"
)

// A request naming a run is what sends a projection looking for that run's item.
func TestRequestRestartAgainstOlderSchema(t *testing.T) {
	older := store.SchemaVersion - 1
	for name, runID := range map[string]string{"run with a row": "run-m1", "run without a row": "run-unknown"} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			path, opts := restartFixture(t, "v1")
			opts.MechanicRunID = runID
			s, err := store.Open(ctx, path, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES('run-m1', 'item-m1', 'lane-1', 'test', 'finished', 0, 0);
					DROP TABLE active_item_pending_events;
					DROP TABLE active_item_work;
					DROP INDEX events_pending_item;
					DELETE FROM meta WHERE key IN ('projection_head_seq', 'pending_projection_rebuild_v2')
						OR key LIKE 'schema.applied.%';
					DELETE FROM schema_migrations`); err != nil {
					return err
				}
				_, err := tx.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES(?, 0)`, older)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}

			req, err := RequestRestart(ctx, opts)
			if err != nil {
				t.Fatal(err)
			}
			if req.RunID != runID {
				t.Errorf("request run = %q, want %q", req.RunID, runID)
			}
			if n := countKind(t, path, `kind = ? AND json_extract(payload, '$.run_id') = ?`, restart.RequestKind, runID); n != 1 {
				t.Errorf("requests = %d, want 1", n)
			}
			r, err := store.OpenRead(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			if got, err := r.SchemaVersion(); err != nil || got != older {
				t.Errorf("schema version = %d (%v), want %d", got, err, older)
			}
		})
	}
}
