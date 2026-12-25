package main

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/readfacetiming"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/testbudgets"
)

func TestDrainReadsWithoutOptionalIndexes(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	path := filepath.Join(root, "tillr.db")
	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	pol := &policy.Policy{Root: root}
	const itemID, runID = "item-queued-0000", "run-item-queued-0000-1"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, updated_at) VALUES (?, 'Queued item', 'in-queue', 'build', 1)`, itemID); err != nil {
			return err
		}
		for _, e := range []struct{ kind, payload string }{
			{"boundary.check", `{"clean":false,"runs":[{"item_id":"` + itemID + `","run_id":"` + runID + `"}]}`},
			{storelog.GateStartedKind, `{"item_id":"` + itemID + `"}`},
			{storelog.FastGateTimingKind, `{"wall_ms":100}`},
		} {
			if _, err := tx.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, ?, 'run', ?, ?)`, now.UnixMilli(), e.kind, runID, e.payload); err != nil {
				return err
			}
		}
		for _, index := range []string{
			"items_plannable_terminal", "runs_plannable_terminal", "items_active",
			"events_boundary_dirty", "events_by_object", "events_by_kind",
		} {
			if _, err := tx.Exec("DROP INDEX " + index); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	type storeState struct{ schemaVersion, eventHead int64 }
	snapshot := func(s *store.Store) (state storeState) {
		t.Helper()
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			if err := r.QueryRow(`PRAGMA schema_version`).Scan(&state.schemaVersion); err != nil {
				return err
			}
			var err error
			state.eventHead, err = r.EventHeadSeq()
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := snapshot(s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if err := ro.ReadTx(ctx, func(r *store.Reader) error {
		tick := planner.Pass{Now: now.Format(time.RFC3339Nano), Root: root}
		if _, err := planner.Plan(r, tick, pol, nil); err != nil {
			return fmt.Errorf("Plan: %w", err)
		}
		holds, err := faults.ReadForItems(r, []string{itemID}, []string{runID})
		if err != nil {
			return fmt.Errorf("dirty boundary checks: %w", err)
		}
		if holds[itemID].RunID != runID {
			t.Errorf("dirty boundary check did not hold %s: %+v", itemID, holds)
		}
		if _, err := planner.CandidateHasFailedVerdict(r, runID); err != nil {
			return fmt.Errorf("gate verdict: %w", err)
		}
		var active, busy []planner.ExclusiveBlocker
		cutoff := now.UnixMilli() - 1
		if err := planner.AppendStoreGateBlockers(r, cutoff, nil, nil, map[string]bool{}, &active, &busy); err != nil {
			return fmt.Errorf("gate blockers: %w", err)
		}
		if len(busy) != 1 || busy[0].ItemID != itemID {
			t.Errorf("gate blockers = %+v, want blocker for %s", busy, itemID)
		}
		if err := planner.AppendStoreBaseReplayBlockers(r, cutoff, nil, &busy); err != nil {
			return fmt.Errorf("base replay blockers: %w", err)
		}
		if err := planner.AppendStoreTrunkProofBlockers(r, cutoff, "", &busy); err != nil {
			return fmt.Errorf("trunk proof blockers: %w", err)
		}
		if _, err := docintake.ReadItemContentVersion(r, docintake.VersionSchema{}, itemID); err != nil {
			return fmt.Errorf("item content version: %w", err)
		}
		rows, err := r.Query(readfacetiming.MedianQuery, "why", storelog.ReadFaceTimingKind)
		if err != nil {
			return fmt.Errorf("read-face median query: %w", err)
		}
		return rows.Close()
	}); err != nil {
		t.Fatal(err)
	}

	// With no timing sidecar, drift evaluation reads the historical gate timings
	// from events. No check artifacts or orphaned replays are seeded to write back.
	drift := testbudgets.Policy{Present: true, Drift: testbudgets.DriftPolicy{
		FileMaintenanceItem: true, WindowRuns: 2, MinOverTargetRuns: 1,
	}}
	if _, err := gatespans.EvaluateSlowCheckDrift(ctx, root, path, runID, drift, now); err != nil {
		t.Fatalf("gate timing drift: %v", err)
	}
	storelog.ReconcileOrphanedBaseReplays(ctx, path, "", nil, 0, now, t.Errorf)
	if after := snapshot(ro); after != before {
		t.Errorf("reads changed the store: before %+v, after %+v", before, after)
	}
}
