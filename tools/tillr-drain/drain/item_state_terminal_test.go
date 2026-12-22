package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
)

// A move out of a closed item is a closed-use-reopen rejection from tillr-item. The drain's
// own item-state step must answer it as the item being terminal before it runs the
// subprocess, so the run settles as item-already-terminal rather than settle-failed, and
// the closed item keeps its state.
func TestItemStateMoveFromClosedItemSettlesTerminal(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-a")
	finishByHand(t, f, "closed")
	steps := &ProcessSteps{Store: f.storePath}

	for _, state := range []string{StateBlocked, StateLanded} {
		err := steps.ItemState(ctx, "item-a", "run-a-1", state, item.WaitingOn{Waiter: "item:item-z", Reason: "r"})
		if asItemTerminal(err) == nil {
			t.Fatalf("ItemState(%s) on closed item err = %v, want itemTerminalError", state, err)
		}
	}
	if got := itemStateOf(t, f.storePath, "item-a"); got != "closed" {
		t.Fatalf("item-a state %q, want closed", got)
	}
}
