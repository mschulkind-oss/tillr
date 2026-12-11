package drain

import (
	"context"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A classify dispatch carries a finite wall timeout, so the lane lease it takes records a
// finite leased_until; once that passes, the lease reaper frees the lane and the item
// plans a clean classify dispatch again (owner ruling OQ-QB5).
func TestExpiredClassifyLeaseIsReapedAndTheItemReclassifies(t *testing.T) {
	ctx := context.Background()
	f, l := generatedFixture(t)
	l.cfg.ClassifyUnanchored = true
	id := fileFixtureRequest(t, f, "build", singleWorkerWorkflow, nil)
	d := planFor(t, l, id)
	if d.Action != ActionDispatch || d.Seat != "classify" || d.RunRequest == nil {
		t.Fatalf("expected classify dispatch, got action=%s seat=%s", d.Action, d.Seat)
	}
	if d.RunRequest.TimeoutMS <= 0 {
		t.Fatalf("classify TimeoutMS = %d, want a positive finite timeout", d.RunRequest.TimeoutMS)
	}
	runID, laneID := d.RunRequest.RunID, d.LaneID
	at := time.Now().UTC()
	until := at.Add(time.Duration(d.RunRequest.TimeoutMS) * time.Millisecond).UnixMilli()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := run.LeaseLane(tx, laneID, runID, &until, at)
		return err
	})
	if got := laneHolder(t, f, laneID); got != runID {
		t.Fatalf("lane %s holder = %q, want %q", laneID, got, runID)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var got *int64
		if err := r.QueryRow(`SELECT leased_until FROM lanes WHERE lane_id = ?`, laneID).Scan(&got); err != nil {
			return err
		}
		if got == nil || *got != until {
			t.Errorf("leased_until = %v, want finite %d", got, until)
		}
		return nil
	})

	// Before the expiry the reaper leaves the lease alone.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := run.ReapExpiredLeases(ctx, tx, at.Add(time.Duration(d.RunRequest.TimeoutMS-1000)*time.Millisecond))
		return err
	})
	if got := laneHolder(t, f, laneID); got != runID {
		t.Fatalf("lease reaped before its expiry: holder %q", got)
	}

	var released []run.Release
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var err error
		released, err = run.ReapExpiredLeases(ctx, tx, at.Add(time.Duration(d.RunRequest.TimeoutMS+1000)*time.Millisecond))
		return err
	})
	if len(released) != 1 {
		t.Fatalf("reaped %d leases, want 1", len(released))
	}
	if got := laneHolder(t, f, laneID); got != "" {
		t.Fatalf("lane %s still held by %q after the reap", laneID, got)
	}
	again := planFor(t, l, id)
	if again.Action != ActionDispatch || again.Seat != "classify" || again.RunRequest == nil || again.RunRequest.TimeoutMS <= 0 {
		t.Fatalf("after the reap expected a clean classify dispatch with a finite timeout, got action=%s seat=%s", again.Action, again.Seat)
	}
}
