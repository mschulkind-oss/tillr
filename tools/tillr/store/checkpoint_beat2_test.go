package store

import (
	"context"
	"testing"
)

// A fenced restart that cannot drain its readers must still make PASSIVE checkpoint
// progress without issuing the restart write. That write cannot restart while the reader
// is open and would only append another frame on every attempted cycle.
func TestTimedOutFenceFallsBackToPassiveWithoutRestartWrite(t *testing.T) {
	path := cycleStore(t)
	ctx := context.Background()
	writer, err := Open(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	growLog(t, writer, "passive-fallback", 4)

	release := holdStuckRead(t, path)
	defer release()
	owner, err := OwnCheckpoints(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)

	prevBudget := cycleFenceBudget
	cycleFenceBudget = 0
	defer func() { cycleFenceBudget = prevBudget }()

	before := cycleWrites(t, path)
	c, err := owner.Checkpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !c.FenceTimedOut {
		t.Fatalf("checkpoint answered %+v, want fenced fallback", c)
	}
	if !c.Complete() && c.CopiedFrames <= 0 {
		t.Fatalf("PASSIVE fallback copied no existing frames: %+v", c)
	}
	if c.CopiedFrames >= c.LogFrames {
		t.Fatalf("test did not hold back the owner pre-write: %+v", c)
	}
	if got := cycleWrites(t, path) - before; got != 1 {
		t.Fatalf("fenced fallback issued %d cycle writes, want only the pre-write", got)
	}
	if c.Restarted {
		t.Fatalf("fenced fallback restarted despite the open reader: %+v", c)
	}
}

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
	beforeWrites := cycleWrites(t, path)
	c, err = owner.Checkpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := cycleWrites(t, path) - beforeWrites; got != 1 {
		t.Fatalf("Beat 2 fallback issued %d cycle writes, want only the pre-write", got)
	}
	if !c.FenceTimedOut {
		t.Fatalf("occupied Beat 2 with zero budget answered %+v, want FenceTimedOut=true", c)
	}
}
