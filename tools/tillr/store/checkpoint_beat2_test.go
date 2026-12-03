package store

import (
	"context"
	"testing"
)

// When Beat 1 drains at the end of the cycle's budget (leaving 0 for Beat 2), Beat 2 must
// still close the fence (if idle) or report FenceTimedOut (if a read is open), never
// leaving the fence open for restart-write with FenceTimedOut false.
func TestBeat2ClosesFenceOrTimesOutWhenBeat1LeavesZeroBudget(t *testing.T) {
	path := cycleStore(t)
	ctx := context.Background()
	owner, err := OwnCheckpoints(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)

	prevBudget := cycleFenceBudget
	cycleFenceBudget = 0
	defer func() { cycleFenceBudget = prevBudget }()

	// Case 1: no reads open at Beat 2; Beat 2 still closes the fence so restart-write
	// restarts the log with no timeout.
	c, err := owner.Checkpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Restarted || c.FenceTimedOut {
		t.Fatalf("idle Beat 2 with zero budget answered %+v, want Restarted with no FenceTimedOut", c)
	}

	// Case 2: a read opens during PASSIVE and stays open into Beat 2; Beat 2 must report
	// FenceTimedOut rather than leaving the fence open with FenceTimedOut false.
	var release func()
	afterCheckpoint = func() {
		if release == nil {
			release = holdStuckRead(t, path)
		}
	}
	defer func() {
		afterCheckpoint = nil
		if release != nil {
			release()
		}
	}()
	c, err = owner.Checkpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !c.FenceTimedOut {
		t.Fatalf("occupied Beat 2 with zero budget answered %+v, want FenceTimedOut=true", c)
	}
}
