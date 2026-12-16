package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A held candidate whose lane stayed leased with no expiry and no live examiner,
// worker, or face must not pin the lane forever.
func TestIdleReleaseReclaimsStrandedHeldLease(t *testing.T) {
	t.Parallel()
	f, l, c := heldCandidateFixture(t)
	if err := l.holdItemFault(context.Background(), c, StopGateHarnessError, "stranded hold"); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state=?, retention_state='leased', run_id=?, leased_until=NULL WHERE lane_id=?`, run.LaneStateLeased, c.RunID, c.LaneID)
		return err
	})
	if err := l.releaseIdleHeldCandidates(context.Background()); err != nil {
		t.Fatal(err)
	}
	reader := openFixture(t, f.storePath)
	defer reader.Close()
	if err := reader.ReadTx(context.Background(), func(r *store.Reader) error {
		var state string
		var runID *string
		if err := r.QueryRow(`SELECT state,run_id FROM lanes WHERE lane_id=?`, c.LaneID).Scan(&state, &runID); err != nil {
			return err
		}
		if state != run.LaneStateIdle || runID != nil {
			t.Fatalf("stranded lease kept lane: %s/%v", state, runID)
		}
		works, err := readPending(r)
		if err != nil {
			return err
		}
		if !works[c.ItemID].LaneReleased {
			t.Fatalf("held candidate not released: %+v", works[c.ItemID])
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A lease whose run is active in this loop is left alone.
func TestIdleReleaseKeepsActiveRunLease(t *testing.T) {
	t.Parallel()
	f, l, c := heldCandidateFixture(t)
	if err := l.holdItemFault(context.Background(), c, StopGateHarnessError, "active hold"); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state=?, retention_state='leased', run_id=?, leased_until=NULL WHERE lane_id=?`, run.LaneStateLeased, c.RunID, c.LaneID)
		return err
	})
	l.mu.Lock()
	if l.examiningRuns == nil {
		l.examiningRuns = map[string]bool{}
	}
	l.examiningRuns[c.RunID] = true
	l.mu.Unlock()
	if err := l.releaseIdleHeldCandidates(context.Background()); err != nil {
		t.Fatal(err)
	}
	reader := openFixture(t, f.storePath)
	defer reader.Close()
	if err := reader.ReadTx(context.Background(), func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM lanes WHERE lane_id=?`, c.LaneID).Scan(&state); err != nil {
			return err
		}
		if state != run.LaneStateLeased {
			t.Fatalf("active examination lease released: %s", state)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
