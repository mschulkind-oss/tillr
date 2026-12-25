package readiness

import (
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestReadQueueDispositionInvalidatesOnlyAfterRelevantEvents(t *testing.T) {
	for _, kind := range []string{"item.add", "item.update", "item.conflict", "drain.hold-released", "drain.trunk-history-rewritten", "drain.quota-updated",
		"run.allocate", "run.finish", "run.resume", "drain.started", "drain.staged", "drain.examined", "drain.backend-outcome",
		"drain.node-ending", "drain.lane-released", "drain.inputs", "unknown.kind"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			writeEvents := func(kinds ...string) {
				t.Helper()
				if err := s.WriteTx(ctx, func(tx *store.Tx) error {
					for _, k := range kinds {
						if _, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,payload) VALUES (1,?,'run','{}')`, k); err != nil {
							return err
						}
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec(`CREATE TABLE queue_disposition (singleton INTEGER PRIMARY KEY, payload TEXT NOT NULL)`); err != nil {
					return err
				}
				_, err := tx.Exec(`INSERT INTO queue_disposition(singleton,payload) VALUES (1,'{"complete":true,"input_seq":0,"items":{"queued":{"runnable":true}}}')`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			writeEvents("run.child-session", "run.activity", "run.progress", "run.children-recorded", "statemachine.transition",
				"drain.examination-claimed", "drain.examination-released", "drain.examination.owner", "boundary.check",
				"drain.run-committed", "drain.run-committed-cleared", "run.worker-started", "run.offer-check")
			read := func(wantCurrent bool) {
				t.Helper()
				if err := s.ReadTx(ctx, func(r *store.Reader) error {
					summary, seq, err := ReadQueueDisposition(r, []string{"queued"})
					if (seq != nil) != wantCurrent || wantCurrent && summary.Runnable != 1 {
						t.Errorf("ReadQueueDisposition = %+v, %v; want current = %t", summary, seq, wantCurrent)
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			read(true)
			writeEvents(kind)
			read(false)
		})
	}
}
