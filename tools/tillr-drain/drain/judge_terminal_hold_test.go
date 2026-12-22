package drain

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/postgatereview"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// A post-gate owner stop on an item another route already closed must settle the run as
// terminal, not write a blocked move out of the closed state (which needs a reason).
func TestStopPostGateForOwnerOnClosedItemSettlesTerminal(t *testing.T) {
	ctx := context.Background()
	f, l, _, c := prepareJudgeCandidate(t, "pass")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, c.ItemID, "closed by an earlier run", "operator", l.cfg.Now())
		return err
	})
	route := postgatereview.Route{Repeats: []string{"k"}, Objection: "o", WriterResponse: "w"}
	err := l.stopPostGateForOwner(ctx, c, "group", route, &LoopResult{})
	if terminal := asItemTerminal(err); terminal == nil {
		t.Fatalf("stopPostGateForOwner on closed item err = %v, want itemTerminalError", err)
	}
	var state string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, c.ItemID).Scan(&state)
	})
	if state != "closed" {
		t.Fatalf("item state = %q, want closed", state)
	}
}

// A blocked verdict on an item another route already closed must not write a blocked move
// out of the closed state; the run is settled as terminal.
func TestBlockedJudgeVerdictOnClosedItemSettlesTerminal(t *testing.T) {
	ctx := context.Background()
	f, l, s, c := prepareJudgeCandidate(t, "pass")
	s.entries = []item.JudgeEntry{{CriterionID: "c1", CriterionHash: item.CriterionHash("the first criterion of item-a"), Verdict: item.VerdictBlocked, ClaimClass: item.ClaimVerification, Reason: "needs a ruling", Evidence: []string{"diff:candidate.diff"}, WaitingOn: json.RawMessage(`{"waiter":"plan"}`)}}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, c.ItemID, "closed by an earlier run", "operator", l.cfg.Now())
		return err
	})
	_, _, err := l.judgeCandidate(ctx, c, &LoopResult{})
	if terminal := asItemTerminal(err); terminal == nil {
		t.Fatalf("blocked judge verdict on closed item err = %v, want itemTerminalError", err)
	}
	var state string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, c.ItemID).Scan(&state)
	})
	if state != "closed" {
		t.Fatalf("item state = %q, want closed", state)
	}
}

// A defective verdict on an item another route already closed must not record a close
// refusal or a judge hold; the run is settled as terminal and the item stays closed.
func TestDefectiveJudgeVerdictOnClosedItemSettlesTerminal(t *testing.T) {
	ctx := context.Background()
	f, l, s, c := prepareJudgeCandidate(t, "pass")
	s.entries = []item.JudgeEntry{{CriterionID: "c1", CriterionHash: item.CriterionHash("the first criterion of item-a"), Verdict: item.VerdictDefective, ClaimClass: item.ClaimVerification, Reason: "broken", Evidence: []string{"request:words"}}}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, c.ItemID, "closed by an earlier run", "operator", l.cfg.Now())
		return err
	})
	_, _, err := l.judgeCandidate(ctx, c, &LoopResult{})
	if terminal := asItemTerminal(err); terminal == nil {
		t.Fatalf("defective judge verdict on closed item err = %v, want itemTerminalError", err)
	}
	var state string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, c.ItemID).Scan(&state)
	})
	if state != "closed" {
		t.Fatalf("item state = %q, want closed", state)
	}
}
