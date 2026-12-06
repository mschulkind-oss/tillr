package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// failedRun gives item a finished run that no judge or landing accounts for, which
// the planner holds as a post-run hold carrying a cause statement.
func failedRun(t *testing.T, f refusalLoopFixture, l *Loop, itemID string) {
	t.Helper()
	runID := "run-" + itemID + "-a1-n1"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		at := l.cfg.Now()
		if err := appendEffect(tx, inputRecordedKind, runID, Decision{Inputs: &RunInputs{ItemBlock: "b"}}, at); err != nil {
			return err
		}
		stamp := at.Format("2006-01-02T15:04:05Z07:00")
		return applyTerminal(tx, run.Record{RunID: runID, ItemID: itemID, LaneID: "lane-" + itemID, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: stamp, FinishedAt: stamp, ArtifactRefs: []run.ArtifactRef{}, EndCause: run.EndNormalExit})
	})
}

// recordHolds records every hold decision of a pass, the way the loop's tick does.
func recordHolds(t *testing.T, f refusalLoopFixture, l *Loop) map[string]Decision {
	t.Helper()
	held := map[string]Decision{}
	plans := mustPlan(t, l)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, p := range plans {
			if p.decision.Action != ActionHold {
				continue
			}
			held[p.decision.ItemID] = p.decision
			if err := recordPassDecision(tx, p.decision, l.cfg.Now()); err != nil {
				return err
			}
		}
		return nil
	})
	return held
}

func diagDecisionFor(t *testing.T, plans []plannedApplication, itemID string) Decision {
	t.Helper()
	for _, p := range plans {
		if p.decision.ItemID == itemID {
			return p.decision
		}
	}
	t.Fatalf("no plan for %s", itemID)
	return Decision{}
}

func countRows(t *testing.T, f refusalLoopFixture, query string, args ...any) int {
	t.Helper()
	s := openFixture(t, f.storePath)
	defer s.Close()
	var n int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(query, args...).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

// c1: a run that fails through a post-run hold is recorded, and the next pass holds
// the item on its ticket.
func TestDiagnosisFailedRunIsHeldByTicketOnNextPass(t *testing.T) {
	f, l := passFixture(t, "item-a")
	failedRun(t, f, l, "item-a")
	first := recordHolds(t, f, l)["item-a"]
	if first.Action != ActionHold || first.Reason == ReasonDiagnosisTicketHeld || first.Cause == nil {
		t.Fatalf("first pass: %+v, want the ordinary post-run hold", first)
	}
	if n := countRows(t, f, `SELECT COUNT(*) FROM failure_observations WHERE item_id = 'item-a'`); n != 1 {
		t.Fatalf("observations = %d, want 1", n)
	}
	if n := countRows(t, f, `SELECT COUNT(*) FROM diagnosis_tickets WHERE status = 'open'`); n != 1 {
		t.Fatalf("open tickets = %d, want 1", n)
	}
	second := diagDecisionFor(t, mustPlan(t, l), "item-a")
	if second.Action != ActionHold || second.Reason != ReasonDiagnosisTicketHeld || second.DeferredBy == "" {
		t.Fatalf("second pass: %+v, want diagnosis-ticket-held", second)
	}
}

// c2: three distinct items failing alike in one session suspend a fresh item that
// shares their inputs hash.
func TestDiagnosisFleetTripSuspendsAFreshItem(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b", "item-c", "item-d")
	l.sessionID = "session-fleet"
	// One shared fence keeps the unrelated-failure stop (a different mechanism) out of it.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths = '["docs/shared.md"]'`)
		return err
	})
	for _, id := range []string{"item-a", "item-b", "item-c"} {
		failedRun(t, f, l, id)
	}
	recordHolds(t, f, l)
	d := diagDecisionFor(t, mustPlan(t, l), "item-d")
	if d.Action != ActionHold || d.Reason != ReasonDiagnosisFleetSuspended || d.DeferredBy == "" {
		t.Fatalf("fresh item: action=%s reason=%s by=%s, want diagnosis-fleet-suspended", d.Action, d.Reason, d.DeferredBy)
	}
}

// c3: an item held by a stored timestamp is migrated once, not on every pass.
func TestDiagnosisMigrationRunsOncePerTimestampHold(t *testing.T) {
	f, l := passFixture(t, "item-w")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`DROP TRIGGER IF EXISTS items_sm_update`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state = 'held', waiting_on = '2099-01-01T00:00:00Z' WHERE item_id = 'item-w'`)
		return err
	})
	for i := 0; i < 3; i++ {
		mustPlan(t, l)
	}
	if n := countRows(t, f, `SELECT COUNT(*) FROM failure_observations WHERE item_id = 'item-w'`); n != 1 {
		t.Fatalf("observations = %d after three passes, want 1", n)
	}
}
