package drain

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestAuthorizeRetryClosesBypassedConflictAndReRaisesOnRepeat(t *testing.T) {
	ctx := context.Background()
	f, l, id := provenanceFixture(t, true, "build the thing")
	attachForegroundWatch(t, f, true)

	report := "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: breaks R-OD1\nRESULT: blocked"
	run1 := "run-first"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, exit_code, artifact_refs, started_at, finished_at) VALUES(?, ?, 'lane-1', 'fixture', ?, 0, '[]', 1, 1)`, run1, id, run.StateExited)
		return err
	})
	if err := l.reportedBlock(ctx, Decision{ItemID: id, RunRequest: &run.Request{RunID: run1}}, report); err != nil {
		t.Fatal(err)
	}
	c1, ok := conflictOf(t, f, id)
	if !ok || c1.Status != "whale" || c1.WaitingOn != "whale" || c1.DesignRunID != "" || c1.Mover != "whale" {
		t.Fatalf("initial conflict = %+v, ok=%v", c1, ok)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(ctx, tx, RetryRequest{
			ItemID: id,
			RunID:  run1,
			By:     "operator",
			Why:    "stay within R-OD1",
			At:     l.cfg.Now(),
		})
		return err
	})

	cClosed, ok := conflictOf(t, f, id)
	if !ok {
		t.Fatal("missing conflict after AuthorizeRetry")
	}
	if cClosed.Status != "closed" || cClosed.WaitingOn != "worker" || cClosed.Mover != "" {
		t.Fatalf("closed conflict = %+v, want Status=closed WaitingOn=worker Mover=\"\"", cClosed)
	}
	var state string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, id).Scan(&state)
	})
	if state != "in-queue" {
		t.Fatalf("item state = %q, want in-queue", state)
	}

	// Subsequent worker hits the same settled decision again: opens a fresh bypassed
	// conflict rather than triggering repeatedAnsweredObstacle.
	run2 := "run-second"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, exit_code, artifact_refs, started_at, finished_at) VALUES(?, ?, 'lane-1', 'fixture', ?, 0, '[]', 2, 2)`, run2, id, run.StateExited)
		return err
	})
	if err := l.reportedBlock(ctx, Decision{ItemID: id, RunRequest: &run.Request{RunID: run2}}, report); err != nil {
		t.Fatal(err)
	}
	c2, ok := conflictOf(t, f, id)
	if !ok {
		t.Fatal("missing second conflict")
	}
	if c2.ConflictID == c1.ConflictID || c2.Status != "whale" || c2.WaitingOn != "whale" || c2.DesignRunID != "" || c2.Mover != "whale" || len(c2.CitedDecisions) == 0 {
		t.Fatalf("re-raised conflict = %+v", c2)
	}
	var conflictCount int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, item.ConflictKind, id).Scan(&conflictCount)
	})
	if conflictCount != 3 {
		t.Fatalf("conflict event count = %d, want 3 (raised/whale -> closed -> re-raised/whale)", conflictCount)
	}
}

func TestAuthorizeRetryBudgetExhaustedRequiresUnjudgedAck(t *testing.T) {
	ctx := context.Background()
	f, l, id := provenanceFixture(t, true, "build the thing")
	run1 := "run-budget-1"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO runs(run_id, item_id, lane_id, backend, state, end_cause, exit_code, artifact_refs, started_at, finished_at)
			 VALUES(?, ?, 'lane-1', 'fixture', ?, ?, 0, '[]', 1, 1)`,
			run1, id, run.StateExited, run.EndBudgetExhausted,
		)
		return err
	})

	// Without --acknowledge unjudged, AuthorizeRetry must refuse.
	var noAckErr error
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, noAckErr = AuthorizeRetry(ctx, tx, RetryRequest{
			ItemID: id,
			RunID:  run1,
			By:     "operator",
			Why:    "inspected work",
			At:     l.cfg.Now(),
		})
		return nil
	})
	if noAckErr == nil || !strings.Contains(noAckErr.Error(), "--acknowledge unjudged") {
		t.Fatalf("AuthorizeRetry without ack err = %v, want --acknowledge unjudged refusal", noAckErr)
	}

	// With --acknowledge unjudged, AuthorizeRetry must accept.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(ctx, tx, RetryRequest{
			ItemID:      id,
			RunID:       run1,
			By:          "operator",
			Why:         "inspected work",
			Acknowledge: RetryAckUnjudged,
			At:          l.cfg.Now(),
		})
		return err
	})
}
