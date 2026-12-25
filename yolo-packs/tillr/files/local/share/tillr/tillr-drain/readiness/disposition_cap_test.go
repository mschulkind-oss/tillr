package readiness

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// A hold for a capacity wait (lane, pool or any cap) is runnable in the planner's partition.
func TestPlannerQueueDispositionCapHoldsAreRunnable(t *testing.T) {
	for _, reason := range []string{"backend-capped", "seat-capped", "work-capped", "agent-limit", "no-lane"} {
		got, ok := PlannerQueueDisposition("hold", reason)
		if !ok || !got.Runnable {
			t.Errorf("PlannerQueueDisposition(hold, %q) = %+v, %v; want runnable", reason, got, ok)
		}
	}
	got, ok := PlannerQueueDisposition("hold", "blocked")
	if !ok || got.Runnable || got.Hold.Reason != "blocked" {
		t.Errorf("PlannerQueueDisposition(hold, blocked) = %+v, %v; want a held item for a non-capacity reason", got, ok)
	}
}

// The status line's queue partition counts items held for a backend, seat or work cap as
// ready, next to items held for a lane or the agent pool.
func TestReadQueueDispositionCountsCapHoldsAsReady(t *testing.T) {
	ctx := t.Context()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	items := map[string]QueueDispositionItem{}
	ids := []string{}
	for id, reason := range map[string]string{
		"item-backend": "backend-capped",
		"item-seat":    "seat-capped",
		"item-work":    "work-capped",
		"item-pool":    "agent-limit",
	} {
		d, ok := PlannerQueueDisposition("hold", reason)
		if !ok {
			t.Fatalf("PlannerQueueDisposition(hold, %q) unclassified", reason)
		}
		items[id] = d
		ids = append(ids, id)
	}
	payload, err := json.Marshal(QueueDisposition{Complete: true, Items: items})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE queue_disposition (singleton INTEGER PRIMARY KEY, payload TEXT NOT NULL)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO queue_disposition(singleton,payload) VALUES (1,?)`, string(payload))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		summary, seq, err := ReadQueueDisposition(r, ids)
		if err != nil {
			return err
		}
		if seq == nil {
			t.Fatal("ReadQueueDisposition returned no current partition")
		}
		if summary.Runnable != len(ids) || summary.Held != 0 {
			t.Errorf("summary = %+v, want all %d cap and pool holds runnable", summary, len(ids))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
