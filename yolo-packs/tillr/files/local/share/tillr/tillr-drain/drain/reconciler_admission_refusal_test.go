package drain

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/statepartition"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type admissionProbeSteps struct {
	recordingSteps
	mu      sync.Mutex
	started []string
	ran     chan string
}

func (s *admissionProbeSteps) Run(_ context.Context, req run.Request) (run.Record, string, error) {
	s.mu.Lock()
	s.started = append(s.started, req.ItemID)
	s.mu.Unlock()
	if s.ran != nil {
		select {
		case s.ran <- req.ItemID:
		default:
		}
	}
	code := 0
	return run.Record{RunID: req.RunID, State: run.StateExited, ExitCode: &code}, "", nil
}

func (s *admissionProbeSteps) Started() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.started))
	copy(out, s.started)
	return out
}

func TestReconcilerAdmissionRefusal(t *testing.T) {
	t.Run("per-item-quarantine-and-inflight-settlement", func(t *testing.T) {
		steps := &admissionProbeSteps{ran: make(chan string, 8)}
		f := newRefusalLoopFixture(t, "item-bad", "item-dep", "item-ok", "item-inflight")
		l := f.loop(t, steps, &itemContentStager{})
		holdWALKeeper(t, f.storePath)
		ctx := context.Background()

		var result LoopResult

		// Seed:
		// - item-bad: landed with no final receipt (FaultLandedNoReceipt, per-item contradiction)
		// - item-dep: in-queue, blocked by item-bad (planner sees blocker as terminal, so only subgraph quarantine stops it)
		// - item-ok: in-queue, independent (must continue!)
		// - item-inflight: already running with a queued completion (must settle cleanly!)
		s, err := store.Open(ctx, f.storePath, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			for _, q := range []string{
				`UPDATE items SET state='landed' WHERE item_id='item-bad'`,
				`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES ('item-dep', 'item-bad', 'blocked_by')`,
				`INSERT INTO runs (run_id,item_id,lane_id,backend,state,started_at,finished_at) VALUES ('run-inflight','item-inflight','lane-1','fixture','running',1,0)`,
			} {
				if _, err := tx.Exec(q); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			s.Close()
			t.Fatal(err)
		}
		s.Close()

		// Queue an in-flight worker completion for item-inflight.
		l.completions <- runCompletion{
			id:      "run-inflight",
			itemID:  "item-inflight",
			laneID:  "lane-1",
			step:    ActionSettle,
			outcome: laneOutcome{},
		}

		stop, err := l.pass(ctx, &result)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("pass 1 stop=%q result=%+v", stop, result)

		// Wait for the dispatched goroutine (item-ok) to invoke Steps.Run.
		select {
		case <-steps.ran:
		case <-time.After(hangGuard):
			t.Fatal("timed out waiting for independent item-ok run")
		}
		started := steps.Started()
		for _, id := range started {
			if id == "item-bad" || id == "item-dep" {
				t.Fatalf("quarantined item %s was admitted during fault: started=%v", id, started)
			}
		}
		foundOK := false
		for _, id := range started {
			if id == "item-ok" {
				foundOK = true
			}
		}
		if !foundOK {
			t.Fatalf("independent item-ok should have been admitted, started=%v", started)
		}

		// Verify: structured reconciliation fault event emitted, item-bad row untouched, and
		// item-inflight completion was drained cleanly.
		if len(l.completions) != 0 {
			t.Fatalf("in-flight completion was not drained cleanly")
		}
		s2, err := store.Open(ctx, f.storePath, false)
		if err != nil {
			t.Fatal(err)
		}
		defer s2.Close()
		var evCount int
		var badState, rawPayload string
		if err := s2.ReadTx(ctx, func(r *store.Reader) error {
			if err := r.QueryRow(`SELECT state FROM items WHERE item_id='item-bad'`).Scan(&badState); err != nil {
				return err
			}
			if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, statepartition.ReconciliationFaultKind).Scan(&evCount); err != nil {
				return err
			}
			return r.QueryRow(`SELECT payload FROM events WHERE kind=? ORDER BY seq DESC LIMIT 1`, statepartition.ReconciliationFaultKind).Scan(&rawPayload)
		}); err != nil {
			t.Fatal(err)
		}
		if badState != "landed" {
			t.Fatalf("reconciler mutated item-bad state to %q, want landed", badState)
		}
		if evCount != 1 {
			t.Fatalf("reconciliation fault event count = %d, want 1", evCount)
		}
		var payload statepartition.ReconciliationEventPayload
		if err := json.Unmarshal([]byte(rawPayload), &payload); err != nil {
			t.Fatal(err)
		}
		if payload.GlobalHalt || len(payload.Faults) == 0 {
			t.Fatalf("unexpected payload: %+v", payload)
		}
	})

	t.Run("shared-state-global-halt-until-cleared", func(t *testing.T) {
		steps := &admissionProbeSteps{}
		f := newRefusalLoopFixture(t, "item-ok")
		l := f.loop(t, steps, &itemContentStager{})
		holdWALKeeper(t, f.storePath)
		ctx := context.Background()

		var result LoopResult

		// Seed a shared-state Backend closure contradiction.
		s, err := store.Open(ctx, f.storePath, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO backend_windows (backend, kind, fraction, status, reset_at, run_id, closure_state, window_gen) VALUES ('fixture-other', 'five_hour', 1.0, 'rejected', 0, 'r-bad', 'closed', 1)`)
			return err
		}); err != nil {
			s.Close()
			t.Fatal(err)
		}
		s.Close()

		stop1, err := l.pass(ctx, &result)
		if err != nil {
			t.Fatal(err)
		}
		if result.Dispatched != 0 || stop1 == "" {
			t.Fatalf("expected global halt to refuse all admissions, stop=%q dispatched=%d", stop1, result.Dispatched)
		}

		// Clear the shared-state contradiction and verify item-ok is admitted on the next pass.
		s2, err := store.Open(ctx, f.storePath, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := s2.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`DELETE FROM backend_windows WHERE backend='fixture-other'`)
			return err
		}); err != nil {
			s2.Close()
			t.Fatal(err)
		}
		s2.Close()

		l.idleState = nil
		if _, err := l.pass(ctx, &result); err != nil {
			t.Fatal(err)
		}
		if result.Dispatched != 1 {
			t.Fatalf("expected item-ok to be admitted after clearing fault, dispatched=%d", result.Dispatched)
		}
	})
}
