package gatespans

import (
	"context"
	"testing"
	"time"
)

// TestRollingGateSlotCapsHeavyRunsAtOne proves that heavy-tree runs of different checks and
// different revisions in one process never hold the slot at once: the second run waits until
// the first releases it, instead of starting beside it.
func TestRollingGateSlotCapsHeavyRunsAtOne(t *testing.T) {
	t.Parallel()
	c := newRollingGateCoordinator()
	ctx := context.Background()
	_, releaseFirst, err := c.acquire(ctx, "", t.TempDir(), "check-a", "rev-a", false)
	if err != nil {
		t.Fatal(err)
	}
	acquired := make(chan func(), 1)
	go func() {
		_, rel, err := c.acquire(ctx, "", t.TempDir(), "check-b", "rev-b", false)
		if err != nil {
			t.Error(err)
		}
		acquired <- rel
	}()
	select {
	case <-acquired:
		t.Fatal("second heavy-tree run started while the first held the slot")
	case <-time.After(200 * time.Millisecond):
	}
	releaseFirst()
	select {
	case rel := <-acquired:
		rel()
	case <-time.After(5 * time.Minute):
		t.Fatal("second heavy-tree run never started after the first released the slot")
	}
}

// A waiter cancelled while the slot is taken leaves no active entry behind.
func TestRollingGateSlotCancelledWaiterLeavesNoEntry(t *testing.T) {
	t.Parallel()
	c := newRollingGateCoordinator()
	_, releaseFirst, err := c.acquire(context.Background(), "", t.TempDir(), "check-a", "rev-a", false)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseFirst()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, _, err := c.acquire(ctx, "", t.TempDir(), "check-b", "rev-b", false)
		done <- err
	}()
	cancel()
	if err := <-done; err == nil {
		t.Fatal("cancelled waiter acquired the slot")
	}
	c.mu.Lock()
	n := len(c.active)
	c.mu.Unlock()
	if n != 1 {
		t.Fatalf("active entries after cancelled waiter = %d, want 1 (only the holder)", n)
	}
}
