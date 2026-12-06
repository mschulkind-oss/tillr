package statepartition

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestLeaseStateFromLaneRowAndVisit(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name            string
		retentionState  string
		legacyState     string
		hasExpiry       bool
		isReadOnlyGroup bool
		want            LeaseState
	}{
		{"ro-group-overrides", "leased", "leased", false, true, LeaseStateReadOnlyGroup},
		{"retaining-candidate", "retaining-candidate", "leased", false, false, LeaseStateRetainingCandidate},
		{"examining", "examining", "leased", false, false, LeaseStateExamining},
		{"preserved", "preserved", "leased", false, false, LeaseStatePreserved},
		{"reclaiming", "reclaiming", "leased", false, false, LeaseStateReclaiming},
		{"reclaimed", "reclaimed", "free", false, false, LeaseStateReclaimed},
		{"leased-with-expiry", "leased", "leased", true, false, LeaseStateLeased},
		{"leased-without-expiry", "leased", "leased", false, false, LeaseStateExamining},
		{"legacy-leased-with-expiry", "", "leased", true, false, LeaseStateLeased},
		{"legacy-leased-without-expiry", "", "leased", false, false, LeaseStateExamining},
		{"free", "", "free", false, false, LeaseStateFree},
		{"unknown-legacy-leased", "mystery", "leased", true, false, LeaseStateLeased},
		{"unknown-legacy-free", "mystery", "free", false, false, LeaseStateFree},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := LeaseStateFromLaneRow(tc.retentionState, tc.legacyState, tc.hasExpiry, tc.isReadOnlyGroup)
			if got != tc.want {
				t.Fatalf("LeaseStateFromLaneRow(%q, %q, %v, %v) = %q, want %q",
					tc.retentionState, tc.legacyState, tc.hasExpiry, tc.isReadOnlyGroup, got, tc.want)
			}
			if !got.Valid() {
				t.Fatalf("expected %q to be valid", got)
			}
		})
	}
	if LeaseState("invalid").Valid() {
		t.Fatal("expected invalid LeaseState to report Valid() == false")
	}
	if _, err := VisitLeaseState(LeaseState("invalid"), reconcileLeasePolicy{}); err == nil {
		t.Fatal("expected VisitLeaseState on invalid state to fail")
	}
	if _, err := VisitLeaseState[checkoutLeaseRules](LeaseStateLeased, nil); err == nil {
		t.Fatal("expected VisitLeaseState with nil visitor to fail")
	}
}

func TestReconcileReadOnlyGroupAndLeaseStates(t *testing.T) {
	t.Parallel()
	// Concurrent read-only group members on a lane leased to the group are valid.
	s := Snapshot{
		Items: []Item{{ItemID: "item-1", State: "in-queue"}},
		Runs: []Run{
			{RunID: "r1", ItemID: "item-1", LaneID: "lane-1", ReadOnlyGroup: "grp-1"},
			{RunID: "r2", ItemID: "item-1", LaneID: "lane-1", ReadOnlyGroup: "grp-1"},
		},
		Checkouts: []Checkout{
			{LaneID: "lane-1", RunID: "grp-1", ItemID: "item-1", Retained: true, LeaseState: LeaseStateReadOnlyGroup},
		},
	}
	if faults := Reconcile(s); len(faults) != 0 {
		t.Fatalf("expected zero faults for valid read-only group, got %+v", faults)
	}

	// Held item with a live leased checkout contradicts, whereas examining checkout does not.
	heldLeased := Snapshot{
		Items:     []Item{{ItemID: "item-2", State: "blocked"}},
		Checkouts: []Checkout{{LaneID: "lane-2", RunID: "r3", ItemID: "item-2", LeaseState: LeaseStateLeased}},
	}
	faults := Reconcile(heldLeased)
	if len(faults) != 1 || faults[0].Kind != FaultBlockedLeased {
		t.Fatalf("expected %s, got %+v", FaultBlockedLeased, faults)
	}

	heldExamining := Snapshot{
		Items:     []Item{{ItemID: "item-2", State: "blocked"}},
		Checkouts: []Checkout{{LaneID: "lane-2", RunID: "r3", ItemID: "item-2", Retained: true, LeaseState: LeaseStateExamining}},
	}
	if faults := Reconcile(heldExamining); len(faults) != 0 {
		t.Fatalf("expected zero faults for held item with examining checkout, got %+v", faults)
	}
}

func TestReadSnapshotAndForItemsReadOnlyRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		stmts := []string{
			`CREATE TABLE items (item_id TEXT PRIMARY KEY, state TEXT NOT NULL)`,
			`CREATE TABLE runs (run_id TEXT PRIMARY KEY, item_id TEXT, lane_id TEXT, state TEXT NOT NULL)`,
			`CREATE TABLE lanes (lane_id TEXT PRIMARY KEY, state TEXT NOT NULL, retention_state TEXT NOT NULL DEFAULT 'free', run_id TEXT, leased_until INTEGER)`,
			`CREATE TABLE read_only_runs (run_id TEXT PRIMARY KEY, group_id TEXT NOT NULL, item_id TEXT NOT NULL, lane_id TEXT NOT NULL, settled INTEGER NOT NULL DEFAULT 0)`,
			`INSERT INTO items (item_id, state) VALUES ('item-a', 'in-queue')`,
			`INSERT INTO runs (run_id, item_id, lane_id, state) VALUES ('ro-1', 'item-a', 'lane-a', 'running'), ('ro-2', 'item-a', 'lane-a', 'running')`,
			`INSERT INTO read_only_runs (run_id, group_id, item_id, lane_id, settled) VALUES ('ro-1', 'grp-a', 'item-a', 'lane-a', 0), ('ro-2', 'grp-a', 'item-a', 'lane-a', 0)`,
			`INSERT INTO lanes (lane_id, state, retention_state, run_id, leased_until) VALUES ('lane-a', 'leased', 'leased', 'grp-a', NULL)`,
		}
		for _, q := range stmts {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		snap, err := ReadSnapshot(r)
		if err != nil {
			return err
		}
		if len(snap.Checkouts) != 1 || snap.Checkouts[0].LeaseState != LeaseStateReadOnlyGroup {
			t.Fatalf("ReadSnapshot checkouts = %+v, want single checkout in %q", snap.Checkouts, LeaseStateReadOnlyGroup)
		}
		blast := AssessBlastRadius(snap)
		if blast.HasFaults() {
			t.Fatalf("ReadSnapshot AssessBlastRadius faults = %+v, want none", blast.Faults)
		}

		scoped, err := ReadSnapshotForItems(r, []string{"item-a"})
		if err != nil {
			return err
		}
		if len(scoped.Checkouts) != 1 || scoped.Checkouts[0].LeaseState != LeaseStateReadOnlyGroup {
			t.Fatalf("ReadSnapshotForItems checkouts = %+v, want single checkout in %q", scoped.Checkouts, LeaseStateReadOnlyGroup)
		}
		if part := PartitionOf(scoped); part.Of("item-a") != BucketActive {
			t.Fatalf("PartitionOf(item-a) = %q, want %q", part.Of("item-a"), BucketActive)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
