package lanelease

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A retired lane row is history. The drain's reclaim path must neither mark it
// eligible nor delete it.
func TestDrainReclaimKeepsRetiredLaneRow(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "tillr.db"), true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = s.Close() }()
	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := run.EnsureLaneFree(tx, "lane-1"); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE lanes SET lifecycle = 'retired' WHERE lane_id = 'lane-1'`)
		return err
	}); err != nil {
		t.Fatalf("retire lane-1: %v", err)
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, h, err := ReadTxSnapshot(tx, "lane-1", "group-1")
		if err != nil {
			return err
		}
		if h.Lifecycle != run.LaneLifecycleRetired {
			t.Fatalf("snapshot lifecycle = %q, want retired", h.Lifecycle)
		}
		eligible, err := h.LaneEligibleForReclaim(ctx, BeginReclaimInput{LaneID: "lane-1", LeaseEpoch: h.Epoch + 1})
		if err != nil {
			return err
		}
		if eligible {
			t.Fatalf("retired lane reported eligible for reclaim")
		}
		// Reclaim deletion, forced past eligibility: the DELETE itself must keep the row.
		epoch, err := run.TransitionLane(tx, "lane-1", run.LaneRetentionFree, run.LaneRetentionReclaiming, h.Epoch, nil, nil, now)
		if err != nil {
			return err
		}
		forced := &TxHandlers{Tx: tx, At: now, RetState: run.LaneRetentionReclaiming, Epoch: epoch, Found: true, Lifecycle: run.LaneLifecycleRetired}
		out, err := forced.DeleteReclaimedLane(ctx, CompleteReclaimInput{LaneID: "lane-1"})
		if err != nil {
			return err
		}
		if out.Deleted {
			t.Fatalf("DeleteReclaimedLane deleted a retired row")
		}
		return nil
	}); err != nil {
		t.Fatalf("WriteTx: %v", err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		lc, err := run.ReadLaneLifecycle(r, "lane-1")
		if err != nil || lc != run.LaneLifecycleRetired {
			t.Fatalf("retired row lost: lifecycle=%q err=%v", lc, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("ReadTx: %v", err)
	}
}
