package drain

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func landedWaitFixture(t *testing.T, earlierRun bool) (refusalLoopFixture, *Loop, string, string) {
	t.Helper()
	f, l := passFixture(t, "blocker")
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	l.cfg.Policy.SeatLists = map[string][]string{"build": {"fixture"}}
	id := fileFixtureRequestWith(t, f, "Wait for the blocker to deliver its fix\n", "build", item.SingleWorkerWorkflow, requestFence, false)
	ctx, at := context.Background(), l.cfg.Now()
	var designRun string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if earlierRun {
			designRun = "ended-design-run"
			if err := applyTerminal(tx, run.Record{RunID: designRun, ItemID: id, LaneID: "lane-1", Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339), ArtifactRefs: []run.ArtifactRef{}}); err != nil {
				return err
			}
			c := item.Conflict{ConflictID: "conflict-waiter", ItemID: id, RunID: "ended-build-run", DesignRunID: designRun, Text: "needs design", Status: "awaiting", WaitingOn: "design"}
			if err := item.RecordConflict(tx, c, at); err != nil {
				return err
			}
			c.Status, c.DesignRunID = "raised", ""
			if err := item.RecordConflict(tx, c, at); err != nil {
				return err
			}
		}
		_, err := item.SetState(ctx, tx, id, StateBlocked, at, item.WaitingOn{Waiter: "item:blocker", Reason: "needs the delivered fix"})
		return err
	})
	return f, l, id, designRun
}

func landWaitBlocker(t *testing.T, f refusalLoopFixture, l *Loop) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='blocker'`); err != nil {
			return err
		}
		return appendEffect(tx, "item.update", "blocker", struct {
			ItemID string `json:"item_id"`
			State  string `json:"state"`
		}{ItemID: "blocker", State: StateLanded}, l.cfg.Now())
	})
}

func assertLandedWaitReleased(t *testing.T, f refusalLoopFixture, l *Loop, id, runID string) {
	t.Helper()
	fixtureRead(t, f, func(r *store.Reader) error {
		var state, waiting string
		if err := r.QueryRow(`SELECT state, waiting_on FROM items WHERE item_id=?`, id).Scan(&state, &waiting); err != nil {
			return err
		}
		if state != StateInQueue || waiting != "" {
			t.Fatalf("wait not released: %s / %s", state, waiting)
		}
		events, err := r.EventsOfKind(0, "item.wait-released")
		if err != nil {
			return err
		}
		if len(events) != 1 || events[0].ObjectID == nil || *events[0].ObjectID != id {
			t.Fatalf("expected one release for %s: %+v", id, events)
		}
		var p struct {
			Blocker string `json:"blocker"`
			RunID   string `json:"run_id"`
			Reason  string `json:"reason"`
		}
		if err := json.Unmarshal(events[0].Payload, &p); err != nil {
			return err
		}
		if p.Blocker != "blocker" || p.RunID != runID || !strings.Contains(p.Reason, "landed") {
			t.Fatalf("release did not record its evidence: %+v", p)
		}
		return nil
	})
	if d := decisionFor(t, l, id).decision; d.Action != ActionDispatch || d.BlockConflict != nil {
		t.Fatalf("released item does not have an ordinary dispatch: %+v", d)
	}
}

func TestPassReleasesWaitForLandedItem(t *testing.T) {
	for _, tc := range []struct {
		name       string
		earlierRun bool
	}{{"without a run", false}, {"with an unanswered run", true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f, l, id, runID := landedWaitFixture(t, tc.earlierRun)
			if err := l.runTrunkProofStep(ctx, &LoopResult{}, false); err != nil {
				t.Fatal(err)
			}
			if d := decisionFor(t, l, id).decision; d.Action != ActionHold || d.Reason != ReasonBlocked {
				t.Fatalf("item did not wait for the unlanded blocker: %+v", d)
			}
			landWaitBlocker(t, f, l)
			// Trunk-proof actor steps release waits without dispatching the item.
			for range 2 {
				if err := l.runTrunkProofStep(ctx, &LoopResult{}, false); err != nil {
					t.Fatal(err)
				}
				assertLandedWaitReleased(t, f, l, id, runID)
			}
		})
	}
}

func TestRetryNamesWorkingStateCommandForLandedWait(t *testing.T) {
	ctx := context.Background()
	f, l, id, runID := landedWaitFixture(t, true)
	landWaitBlocker(t, f, l)
	s, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(ctx, tx, RetryRequest{ItemID: id, RunID: runID, By: "operator", Why: "blocker landed", At: l.cfg.Now()})
		return err
	})
	cmd := "tillr item state --item " + id + " --state in-queue"
	if err == nil || !strings.Contains(err.Error(), "No retry command is accepted") || !strings.Contains(err.Error(), cmd) {
		t.Errorf("retry refusal did not name the state command %q: %v", cmd, err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetState(ctx, tx, id, StateInQueue, l.cfg.Now())
		return err
	})
	if err != nil {
		t.Fatalf("state command was refused: %v", err)
	}
	assertLandedWaitReleased(t, f, l, id, runID)

	// The release answers only the run that preceded it, not an unanswered run
	// that ends after the item was admitted again.
	later := l.cfg.Now().Add(time.Minute).Format(time.RFC3339)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{RunID: "later-run", ItemID: id, LaneID: "lane-1", Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: later, FinishedAt: later, ArtifactRefs: []run.ArtifactRef{}})
	})
	if d := decisionFor(t, l, id).decision; d.Action != ActionHold {
		t.Fatalf("an old release authorized a newer run: %+v", d)
	}
}

func TestReplacesLinkFollowsClosedAndRefiledBlockerInPlanAndWhy(t *testing.T) {
	f, l := passFixture(t, "old-blocker", "new-blocker", "waiter")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`
			UPDATE items SET state='closed' WHERE item_id='old-blocker';
			INSERT INTO item_edges(item_id, blocked_by, kind) VALUES
				('waiter', 'old-blocker', 'blocked_by'),
				('new-blocker', 'old-blocker', 'replaces');
			INSERT INTO lanes(lane_id, state) VALUES ('lane-1', 'idle');
		`)
		return err
	})
	s := openFixture(t, f.storePath)
	defer s.Close()

	// While new-blocker is in-queue, new-blocker is dispatchable (not blocked by old-blocker)
	// and waiter is held on new-blocker (not on operator for a closed blocker).
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		envs, err := Plan(r, Pass{}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		decisions := map[string]Decision{}
		for _, env := range envs {
			var d Decision
			if err := json.Unmarshal(env.Payload, &d); err != nil {
				return err
			}
			decisions[d.ItemID] = d
		}
		if got := decisions["new-blocker"]; got.Action != ActionDispatch {
			t.Fatalf("new-blocker planned %+v, want dispatch (replaces link must not block replacement)", got)
		}
		if got := decisions["waiter"]; got.Action != ActionHold || got.Reason != ReasonBlocked {
			t.Fatalf("waiter planned %+v, want hold (%s)", got, ReasonBlocked)
		}
		answer, err := Why(r, Pass{}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		for _, row := range answer.Rows {
			if row.ItemID == "waiter" {
				if row.Class == "needs you" || strings.Contains(row.Why, "closed without landing") || strings.Contains(row.Mover, "operator") {
					t.Fatalf("waiter row should follow new-blocker rather than holding on operator: %+v", row)
				}
				if len(row.WaitingOn) != 1 || row.WaitingOn[0] != "new-blocker" {
					t.Fatalf("waiter WaitingOn = %v, want [new-blocker]", row.WaitingOn)
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Once new-blocker lands, waiter becomes dispatchable automatically.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='new-blocker'`)
		return err
	})
	if d := decisionFor(t, l, "waiter").decision; d.Action != ActionDispatch {
		t.Fatalf("waiter after replacement landed = %+v, want dispatch", d)
	}
}

func TestReplacesLinkReleasesNamedItemWaitWhenReplacementLands(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "old-blocker", "mid-blocker", "new-blocker")
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	l.cfg.Policy.SeatLists = map[string][]string{"build": {"fixture"}}
	id := fileFixtureRequestWith(t, f, "Wait for refiled blocker\n", "build", item.SingleWorkerWorkflow, requestFence, false)
	at := l.cfg.Now()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`
			UPDATE items SET state='closed' WHERE item_id='old-blocker';
			UPDATE items SET state='closed' WHERE item_id='mid-blocker';
			INSERT INTO item_edges(item_id, blocked_by, kind) VALUES
				('mid-blocker', 'old-blocker', 'replaces'),
				('new-blocker', 'mid-blocker', 'replaces');
		`); err != nil {
			return err
		}
		_, err := item.SetState(ctx, tx, id, StateBlocked, at, item.WaitingOn{Waiter: "item:old-blocker", Reason: "needs fix"})
		return err
	})

	if err := l.runTrunkProofStep(ctx, &LoopResult{}, false); err != nil {
		t.Fatal(err)
	}
	if d := decisionFor(t, l, id).decision; d.Action != ActionHold || d.Reason != ReasonBlocked {
		t.Fatalf("waiter did not stay blocked while replacement is open: %+v", d)
	}
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		answer, err := Why(r, Pass{}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		for _, row := range answer.Rows {
			if row.ItemID == id {
				if row.Class == "needs you" || strings.Contains(row.Why, "closed without landing") {
					t.Fatalf("waiter row should follow new-blocker rather than closed old-blocker: %+v", row)
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='new-blocker'`); err != nil {
			return err
		}
		return appendEffect(tx, "item.update", "new-blocker", struct {
			ItemID string `json:"item_id"`
			State  string `json:"state"`
		}{ItemID: "new-blocker", State: StateLanded}, l.cfg.Now())
	})
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, false); err != nil {
		t.Fatal(err)
	}
	if d := decisionFor(t, l, id).decision; d.Action != ActionDispatch || d.BlockConflict != nil {
		t.Fatalf("waiter was not released after replacement landed: %+v", d)
	}
}
