package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// holdSettleFailedByHand plants the stale settle-failed hold a settlement once wrote on the
// run's item, the way the loop's own writes do.
func holdSettleFailedByHand(t *testing.T, p pendingTerminalFixture, l *Loop) {
	t.Helper()
	c := Candidate{ItemID: "item-a", RunID: p.runID, LaneID: "lane-1", HeadSHA: p.head}
	fixtureWrite(t, p.f, func(tx *store.Tx) error {
		return l.holdItemFaultTx(tx, c, ReasonSettleFailed, "stale settle hold")
	})
}

// settleFaultOf reads item-a's active item fault, if any.
func settleFaultOf(t *testing.T, storePath string) (ItemFault, bool) {
	t.Helper()
	s := openFixture(t, storePath)
	defer s.Close()
	var f ItemFault
	var ok bool
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		f, ok = faults["item-a"]
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return f, ok
}

// runDone reports the planner's fold of the run's examination: Done after a settlement.
func runDone(t *testing.T, storePath, runID string) bool {
	t.Helper()
	s := openFixture(t, storePath)
	defer s.Close()
	done := false
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		_, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		w := byRun[runID]
		done = w != nil && w.Done
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return done
}

// A settle-failed hold on a closed item is cleared by the trunk-proof sweep, and the item
// stays closed: clearing never reopens it.
func TestSettleFailedHoldOnClosedItemIsClearedWithoutReopen(t *testing.T) {
	p := newPendingTerminalFixture(t, true, "")
	l := p.replacement(t, &terminalSteps{})
	holdSettleFailedByHand(t, p, l)
	finishByHand(t, p.f, "closed")
	if err := l.releaseTerminalSettleFaults(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := settleFaultOf(t, p.f.storePath); ok {
		t.Fatal("settle-failed hold on a closed item was not cleared")
	}
	if got := itemStateOf(t, p.f.storePath, "item-a"); got != "closed" {
		t.Fatalf("item state %q after clearing, want closed", got)
	}
}

// A live item keeps its settle-failed hold: the sweep only touches finished items.
func TestSettleFailedHoldOnLiveItemIsKept(t *testing.T) {
	p := newPendingTerminalFixture(t, true, "")
	l := p.replacement(t, &terminalSteps{})
	holdSettleFailedByHand(t, p, l)
	if err := l.releaseTerminalSettleFaults(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f, ok := settleFaultOf(t, p.f.storePath); !ok || f.Reason != ReasonSettleFailed {
		t.Fatalf("live item's settle-failed hold was cleared: %+v %v", f, ok)
	}
}

// Settling a closed item's run clears its active settle-failed hold inside the settlement,
// before the terminal record is written, and nothing is judged.
func TestSettleTerminalItemClearsActiveSettleHold(t *testing.T) {
	p := newPendingTerminalFixture(t, true, "")
	steps := &terminalSteps{}
	l := p.replacement(t, steps)
	holdSettleFailedByHand(t, p, l)
	finishByHand(t, p.f, "closed")
	runOnePass(t, l)
	if steps.gates != 0 || steps.lands != 0 {
		t.Fatalf("judged a closed item: %+v", steps)
	}
	if _, ok := settleFaultOf(t, p.f.storePath); ok {
		t.Fatal("settle-failed hold survived the terminal settlement")
	}
	if got := itemStateOf(t, p.f.storePath, "item-a"); got != "closed" {
		t.Fatalf("item state %q, want closed", got)
	}
}

// A run whose hold is cleared while its item is closed, then settled, stays settled when the
// item is explicitly reopened: the candidate is not revived.
func TestClearedSettleHoldOnTerminalRunDoesNotReviveOnReopen(t *testing.T) {
	p := newPendingTerminalFixture(t, true, "")
	l := p.replacement(t, &terminalSteps{})
	holdSettleFailedByHand(t, p, l)
	finishByHand(t, p.f, "closed")
	if err := l.releaseTerminalSettleFaults(context.Background()); err != nil {
		t.Fatal(err)
	}
	runOnePass(t, l)
	if !runDone(t, p.f.storePath, p.runID) {
		t.Fatal("terminal run was not settled Done")
	}
	finishByHand(t, p.f, "in-queue")
	if !runDone(t, p.f.storePath, p.runID) {
		t.Fatal("clearing the hold reopened a terminal-settled run")
	}
}
