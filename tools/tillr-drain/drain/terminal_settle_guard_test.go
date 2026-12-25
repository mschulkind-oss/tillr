package drain

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
)

// A closed item's failed settle must settle as terminal. Recording a settle-failed hold
// against it, even a runless one, is the residual hold this guard closes.
func TestHoldSettleFailureOnClosedItemRecordsNoFault(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	finishByHand(t, f, "closed")
	l := f.loop(t, &ProcessSteps{Store: f.storePath}, &itemContentStager{})

	held := l.holdSettleFailure(runCompletion{
		id: "run-a-1", itemID: "item-a", laneID: "lane-1", step: "judge", commandStep: true,
		outcome: laneOutcome{err: errors.New("judge: verdict program failed")},
	})
	if !held {
		t.Fatal("holdSettleFailure on a closed item = false, want true (consumed as terminal)")
	}
	if fault, ok := faultOf(t, f, "item-a"); ok {
		t.Fatalf("a closed item recorded a settle fault: %+v", fault)
	}
}

// Re-stating an item's closed state is not a move, but it still names a finished item: the
// preflight must answer it as terminal rather than let the subprocess decide.
func TestItemStateSameStateClosedSettlesTerminal(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-a")
	finishByHand(t, f, "closed")
	// The binary must never run: a same-state write on a closed item is refused by the
	// preflight. /bin/false would answer a plain external failure if it were reached.
	steps := &ProcessSteps{Store: f.storePath, ItemBin: "/bin/false"}

	err := steps.ItemState(ctx, "item-a", "run-a-1", "closed")
	if asItemTerminal(err) == nil {
		t.Fatalf("ItemState(closed) on closed item err = %v, want itemTerminalError", err)
	}
	if got := itemStateOf(t, f.storePath, "item-a"); got != "closed" {
		t.Fatalf("item-a state %q, want closed", got)
	}
}

// Between the preflight read and the subprocess write, the item can go terminal. The
// subprocess then rejects the move with a closed-use-reopen or state-terminal record, which
// must settle as terminal, not as an external failure that becomes settle-failed.
func TestItemStateSubprocessTerminalRejectionSettlesTerminal(t *testing.T) {
	for _, rule := range []string{"closed-use-reopen", "state-terminal"} {
		t.Run(rule, func(t *testing.T) {
			ctx := context.Background()
			f := newRefusalLoopFixture(t, "item-a")
			// The store still shows the item open, so the preflight passes; the fake item
			// binary plays the write that found the item already terminal.
			dir := scratchUnderDurable(t)
			bin := filepath.Join(dir, "tillr-item-"+rule)
			body := `{"kind":"` + item.RejectionKind + `","payload":{"item_id":"item-a","rule":"` + rule + `","reason":"item \"item-a\" is terminal"}}`
			script := "#!/bin/sh\ncat <<'EOF'\n" + body + "\nEOF\nexit 1\n"
			if err := writeForkSafe(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			steps := &ProcessSteps{Store: f.storePath, ItemBin: bin, Now: func() time.Time { return time.Unix(0, 0).UTC() }}

			err := steps.ItemState(ctx, "item-a", "run-a-1", "blocked", item.WaitingOn{Waiter: "item:item-z", Reason: "r"})
			if asItemTerminal(err) == nil {
				t.Fatalf("ItemState with subprocess %s rejection err = %v, want itemTerminalError", rule, err)
			}
		})
	}
}
