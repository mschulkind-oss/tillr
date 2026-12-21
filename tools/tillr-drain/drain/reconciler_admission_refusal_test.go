package drain

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/statepartition"
	"github.com/mschulkind-oss/tillr/store"
)

type admissionProbeSteps struct {
	recordingSteps
	mu      sync.Mutex
	started []string
	ran     chan string
	release chan struct{}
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
	if s.release != nil {
		<-s.release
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
		release := make(chan struct{})
		steps := &admissionProbeSteps{ran: make(chan string, 8), release: release}
		f := newRefusalLoopFixture(t, "item-bad", "item-dep", "item-ok", "item-inflight")
		l := f.loop(t, steps, &itemContentStager{})
		l.staleRunsRepaired = true
		dispatched := false
		defer func() {
			close(release)
			if dispatched {
				_, _ = l.waitCompletion(hangGuard)
			}
		}()
		holdWALKeeper(t, f.storePath)
		ctx := context.Background()

		var result LoopResult

		// Seed:
		// - item-bad: blocked while a run is live (an active per-item contradiction)
		// - item-dep: in-queue, blocked by item-bad
		// - item-ok: in-queue, independent (must continue!)
		// - item-inflight: already running with a queued completion (must settle cleanly!)
		s, err := store.Open(ctx, f.storePath, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			for _, q := range []string{
				`UPDATE items SET state='blocked' WHERE item_id='item-bad'`,
				`INSERT INTO runs (run_id,item_id,lane_id,backend,state,started_at,finished_at) VALUES ('run-bad','item-bad','lane-bad','fixture','running',1,0)`,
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
		l.pushCompletion(runCompletion{
			id:      "run-inflight",
			itemID:  "item-inflight",
			laneID:  "lane-1",
			step:    ActionSettle,
			outcome: laneOutcome{},
		})

		stop, err := l.pass(ctx, &result)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("pass 1 stop=%q result=%+v", stop, result)

		// Wait for the dispatched goroutine (item-ok) to invoke Steps.Run.
		select {
		case <-steps.ran:
			dispatched = true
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

		// Verify item-bad stayed untouched and in-flight settlement still drained.
		if l.pendingCompletions() != 0 {
			t.Fatalf("in-flight completion was not drained cleanly")
		}
		s2, err := store.Open(ctx, f.storePath, false)
		if err != nil {
			t.Fatal(err)
		}
		defer s2.Close()
		var badState string
		if err := s2.ReadTx(ctx, func(r *store.Reader) error {
			if err := r.QueryRow(`SELECT state FROM items WHERE item_id='item-bad'`).Scan(&badState); err != nil {
				return err
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if badState != "blocked" {
			t.Fatalf("reconciler mutated item-bad state to %q, want blocked", badState)
		}
	})

	t.Run("terminal-history-does-not-quarantine-dependent", func(t *testing.T) {
		steps := &admissionProbeSteps{ran: make(chan string, 4)}
		f := newRefusalLoopFixture(t, "item-historical", "item-dependent")
		l := f.loop(t, steps, &itemContentStager{})
		holdWALKeeper(t, f.storePath)
		ctx := context.Background()

		fixtureWrite(t, f, func(tx *store.Tx) error {
			for _, q := range []string{
				`UPDATE items SET state='landed' WHERE item_id='item-historical'`,
				`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES ('item-dependent', 'item-historical', 'blocked_by')`,
				`INSERT INTO events (ts,kind,object_type,object_id,payload) VALUES (1,'drain.item-fault','item','item-historical','{"item_id":"item-historical","reason":"stage-failed","detail":"cleared historical hold"}')`,
				`INSERT INTO events (ts,kind,object_type,object_id,payload) VALUES (2,'drain.item-fault-cleared','item','item-historical','{"item_id":"item-historical","reason":"stage-failed"}')`,
			} {
				if _, err := tx.Exec(q); err != nil {
					return err
				}
			}
			return nil
		})

		active, err := store.OpenRead(ctx, f.storePath)
		if err != nil {
			t.Fatal(err)
		}
		if err := active.ReadTx(ctx, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			if len(faults) != 0 {
				t.Fatalf("cleared historical fault remained active: %+v", faults)
			}
			return nil
		}); err != nil {
			active.Close()
			t.Fatal(err)
		}
		active.Close()

		if _, err := l.pass(ctx, &LoopResult{}); err != nil {
			t.Fatal(err)
		}
		select {
		case id := <-steps.ran:
			if id != "item-dependent" {
				t.Fatalf("started %q, want item-dependent", id)
			}
		case <-time.After(hangGuard):
			t.Fatal("terminal historical contradiction quarantined item-dependent")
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
			_, err := tx.Exec(`UPDATE backend_windows SET closure_state = 'open', status = 'open', window_gen = window_gen + 1 WHERE backend='fixture-other'`)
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

	t.Run("blocked-with-dead-run-settled-before-reconcile", func(t *testing.T) {
		steps := &admissionProbeSteps{ran: make(chan string, 4)}
		f := newRefusalLoopFixture(t, "item-blocked", "item-ok")
		l := f.loop(t, steps, &itemContentStager{})
		l.staleRunsRepaired = true
		holdWALKeeper(t, f.storePath)
		ctx := context.Background()

		// Seed item-blocked as blocked with a running run and node_runs row whose
		// worker process is dead and whose lane lease is already absent/free.
		s, err := store.Open(ctx, f.storePath, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			for _, q := range []string{
				`UPDATE items SET state='blocked' WHERE item_id='item-blocked'`,
				`INSERT INTO runs (run_id,item_id,lane_id,backend,state,started_at,finished_at) VALUES ('run-blocked-dead','item-blocked','lane-1','fixture','running',1,0)`,
				`INSERT INTO node_runs (item_id,attempt,node_id,run_id,outcome) VALUES ('item-blocked',1,'build','run-blocked-dead','running')`,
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

		var result LoopResult
		if _, err := l.pass(ctx, &result); err != nil {
			t.Fatal(err)
		}
		select {
		case <-steps.ran:
		case <-time.After(hangGuard):
			t.Fatal("timed out waiting for independent item-ok run")
		}

		s2, err := store.Open(ctx, f.storePath, false)
		if err != nil {
			t.Fatal(err)
		}
		defer s2.Close()
		var runState, endCause, nodeOutcome string
		var faultCount int
		if err := s2.ReadTx(ctx, func(r *store.Reader) error {
			if err := r.QueryRow(`SELECT state, COALESCE(end_cause,'') FROM runs WHERE run_id='run-blocked-dead'`).Scan(&runState, &endCause); err != nil {
				return err
			}
			if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id='run-blocked-dead'`).Scan(&nodeOutcome); err != nil {
				return err
			}
			return r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, statepartition.ReconciliationFaultKind).Scan(&faultCount)
		}); err != nil {
			t.Fatal(err)
		}
		if runState != run.StateTimedOut || endCause != run.EndLeaseReclaimed {
			t.Fatalf("dead run settled as (%q, %q), want (%q, %q)", runState, endCause, run.StateTimedOut, run.EndLeaseReclaimed)
		}
		if nodeOutcome != "interrupted" {
			t.Fatalf("node_runs outcome = %q, want interrupted", nodeOutcome)
		}
		if faultCount != 0 {
			t.Fatalf("reconciliation fault event count = %d, want 0 (cleared before reconcile)", faultCount)
		}
	})

	t.Run("blocked-with-live-run-remains-quarantined", func(t *testing.T) {
		steps := &admissionProbeSteps{ran: make(chan string, 4)}
		f := newRefusalLoopFixture(t, "item-blocked-live", "item-ok")
		l := f.loop(t, steps, &itemContentStager{})
		holdWALKeeper(t, f.storePath)
		ctx := context.Background()

		storeID, err := run.ProcessStoreIdentity(f.storePath)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sleep", "30")
		cmd.Env = append(os.Environ(),
			"TILLR_RUN_ID=run-blocked-live",
			"TILLR_LOOP_STORE="+storeID,
		)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
		})

		// Seed item-blocked-live as blocked with a running run whose worker process
		// is still alive, even though no lane lease is held.
		s, err := store.Open(ctx, f.storePath, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			for _, q := range []string{
				`UPDATE items SET state='blocked' WHERE item_id='item-blocked-live'`,
				`INSERT INTO runs (run_id,item_id,lane_id,backend,state,started_at,finished_at) VALUES ('run-blocked-live','item-blocked-live','lane-1','fixture','running',1,0)`,
				`INSERT INTO node_runs (item_id,attempt,node_id,run_id,outcome) VALUES ('item-blocked-live',1,'build','run-blocked-live','running')`,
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

		var result LoopResult
		if _, err := l.pass(ctx, &result); err != nil {
			t.Fatal(err)
		}

		s2, err := store.Open(ctx, f.storePath, false)
		if err != nil {
			t.Fatal(err)
		}
		defer s2.Close()
		var runState, nodeOutcome, rawPayload string
		var faultCount int
		if err := s2.ReadTx(ctx, func(r *store.Reader) error {
			if err := r.QueryRow(`SELECT state FROM runs WHERE run_id='run-blocked-live'`).Scan(&runState); err != nil {
				return err
			}
			if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id='run-blocked-live'`).Scan(&nodeOutcome); err != nil {
				return err
			}
			if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, statepartition.ReconciliationFaultKind).Scan(&faultCount); err != nil {
				return err
			}
			return r.QueryRow(`SELECT payload FROM events WHERE kind=? ORDER BY seq DESC LIMIT 1`, statepartition.ReconciliationFaultKind).Scan(&rawPayload)
		}); err != nil {
			t.Fatal(err)
		}
		if runState != run.StateRunning {
			t.Fatalf("live run state = %q, want running", runState)
		}
		if nodeOutcome != "running" {
			t.Fatalf("live node_runs outcome = %q, want running", nodeOutcome)
		}
		if faultCount != 1 {
			t.Fatalf("reconciliation fault event count = %d, want 1", faultCount)
		}
		var payload statepartition.ReconciliationEventPayload
		if err := json.Unmarshal([]byte(rawPayload), &payload); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, flt := range payload.Faults {
			if flt.Kind == statepartition.FaultBlockedRunning && flt.ItemID == "item-blocked-live" {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected %s fault for item-blocked-live, got %+v", statepartition.FaultBlockedRunning, payload.Faults)
		}
	})
}
