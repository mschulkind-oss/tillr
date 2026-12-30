package statepartition

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"strings"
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

func TestReadSnapshotCanonicalAndLegacyRunStates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cases := []struct {
		name     string
		runState string
		wantLive bool
	}{
		{"canonical-staged", "staged", true},
		{"canonical-running", "running", true},
		{"canonical-stopping", "stopping", true},
		{"canonical-succeeded", "succeeded", false},
		{"canonical-failed", "failed", false},
		{"canonical-interrupted", "interrupted", false},
		{"canonical-cancelled", "cancelled", false},
		{"legacy-exited", "exited", false},
		{"legacy-failed-to-start", "failed-to-start", false},
		{"legacy-timed-out", "timed-out", false},
		{"legacy-paused", "paused", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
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
					`CREATE TABLE node_runs (item_id TEXT NOT NULL, attempt INTEGER NOT NULL, node_id TEXT NOT NULL, run_id TEXT NOT NULL, outcome TEXT NOT NULL)`,
					`INSERT INTO items (item_id, state) VALUES ('item-1', 'in-queue')`,
					`INSERT INTO node_runs (item_id, attempt, node_id, run_id, outcome) VALUES ('item-1', 1, 'build', 'run-1', 'running')`,
				}
				for _, q := range stmts {
					if _, err := tx.Exec(q); err != nil {
						return err
					}
				}
				if _, err := tx.Exec(`INSERT INTO runs (run_id, item_id, lane_id, state) VALUES ('run-1', 'item-1', 'lane-1', ?)`, tc.runState); err != nil {
					return err
				}
				if tc.wantLive {
					if _, err := tx.Exec(`INSERT INTO lanes (lane_id, state, retention_state, run_id, leased_until) VALUES ('lane-1', 'leased', 'leased', 'run-1', 9999999999999)`); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				snap, err := ReadSnapshot(r)
				if err != nil {
					return err
				}
				scoped, err := ReadSnapshotForItems(r, []string{"item-1"})
				if err != nil {
					return err
				}
				for _, pair := range []struct {
					label string
					s     Snapshot
				}{
					{"ReadSnapshot", snap},
					{"ReadSnapshotForItems", scoped},
				} {
					if got := len(pair.s.Runs) > 0; got != tc.wantLive {
						t.Fatalf("%s(%s): runs live=%v, want %v (runs=%+v)", pair.label, tc.runState, got, tc.wantLive, pair.s.Runs)
					}
					if got := len(pair.s.Attempts) > 0; got != tc.wantLive {
						t.Fatalf("%s(%s): node_runs attempts live=%v, want %v (attempts=%+v)", pair.label, tc.runState, got, tc.wantLive, pair.s.Attempts)
					}
					wantBucket := BucketReady
					if tc.wantLive {
						wantBucket = BucketActive
					}
					if got := PartitionOf(pair.s).Of("item-1"); got != wantBucket {
						t.Fatalf("%s(%s): bucket=%q, want %q", pair.label, tc.runState, got, wantBucket)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReconcileAwaitingConflictRun(t *testing.T) {
	t.Parallel()

	t.Run("blocked_item_with_matching_awaiting_conflict_run_has_no_faults", func(t *testing.T) {
		t.Parallel()
		s := Snapshot{
			Items:     []Item{{ItemID: "item-ca", State: "blocked"}},
			Runs:      []Run{{RunID: "run-ca-5", ItemID: "item-ca", LaneID: "lane-ca", Seat: "design"}},
			Attempts:  []Attempt{{ItemID: "item-ca", Attempt: 5, RunID: "run-ca-5"}},
			Checkouts: []Checkout{{LaneID: "lane-ca", RunID: "run-ca-5", ItemID: "item-ca", LeaseState: LeaseStateLeased}},
			AwaitingConflictRuns: map[string]string{
				"item-ca": "run-ca-5",
			},
		}
		if faults := Reconcile(s); len(faults) != 0 {
			t.Fatalf("expected zero faults for active conflict-answer run, got %+v", faults)
		}
		part := PartitionOf(s)
		if got := part.Of("item-ca"); got != BucketActive {
			t.Fatalf("PartitionOf(item-ca) = %q, want %q", got, BucketActive)
		}
	})

	t.Run("blocked_item_with_matching_conflict_ro_group_has_no_faults", func(t *testing.T) {
		t.Parallel()
		s := Snapshot{
			Items: []Item{{ItemID: "item-ca", State: "blocked"}},
			Runs: []Run{
				{RunID: "run-review-1", ItemID: "item-ca", LaneID: "lane-ca", ReadOnlyGroup: "run-ca-5", Seat: "review"},
			},
			Checkouts: []Checkout{{LaneID: "lane-ca", RunID: "run-ca-5", ItemID: "item-ca", Retained: true, LeaseState: LeaseStateReadOnlyGroup}},
			AwaitingConflictRuns: map[string]string{
				"item-ca": "run-ca-5",
			},
		}
		if faults := Reconcile(s); len(faults) != 0 {
			t.Fatalf("expected zero faults for conflict-answer read-only group, got %+v", faults)
		}
	})

	t.Run("blocked_item_with_awaiting_conflict_still_flags_unrelated_orphan_run_and_lease", func(t *testing.T) {
		t.Parallel()
		s := Snapshot{
			Items: []Item{{ItemID: "item-ca", State: "blocked"}},
			Runs: []Run{
				{RunID: "run-ca-5", ItemID: "item-ca", LaneID: "lane-ca", Seat: "design"},
				{RunID: "run-orphan-4", ItemID: "item-ca", LaneID: "lane-old", Seat: "build"},
			},
			Attempts: []Attempt{
				{ItemID: "item-ca", Attempt: 5, RunID: "run-ca-5"},
				{ItemID: "item-ca", Attempt: 4, RunID: "run-orphan-4"},
			},
			Checkouts: []Checkout{
				{LaneID: "lane-ca", RunID: "run-ca-5", ItemID: "item-ca", LeaseState: LeaseStateLeased},
				{LaneID: "lane-old", RunID: "run-orphan-4", ItemID: "item-ca", LeaseState: LeaseStateLeased},
			},
			AwaitingConflictRuns: map[string]string{
				"item-ca": "run-ca-5",
			},
		}
		faults := Reconcile(s)
		if len(faults) != 2 {
			t.Fatalf("expected 2 faults for orphan run+lease, got %+v", faults)
		}
		if faults[0].Kind != FaultBlockedLeased || faults[1].Kind != FaultBlockedRunning {
			t.Fatalf("fault kinds = (%s, %s), want (%s, %s)", faults[0].Kind, faults[1].Kind, FaultBlockedLeased, FaultBlockedRunning)
		}
	})

	t.Run("paused_item_is_never_exempted", func(t *testing.T) {
		t.Parallel()
		s := Snapshot{
			Items:     []Item{{ItemID: "item-paused", State: "paused"}},
			Runs:      []Run{{RunID: "run-ca-5", ItemID: "item-paused", LaneID: "lane-ca"}},
			Attempts:  []Attempt{{ItemID: "item-paused", Attempt: 5, RunID: "run-ca-5"}},
			Checkouts: []Checkout{{LaneID: "lane-ca", RunID: "run-ca-5", ItemID: "item-paused", LeaseState: LeaseStateLeased}},
			AwaitingConflictRuns: map[string]string{
				"item-paused": "run-ca-5",
			},
		}
		faults := Reconcile(s)
		if len(faults) != 2 {
			t.Fatalf("expected 2 faults for paused item, got %+v", faults)
		}
	})
}

func TestReadSnapshotAndForItemsAwaitingConflictRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	conflictItemID := "item-ca"
	ordinaryItemID := "item-ordinary"

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		stmts := []string{
			`CREATE TABLE items (item_id TEXT PRIMARY KEY, state TEXT NOT NULL)`,
			`CREATE TABLE runs (run_id TEXT PRIMARY KEY, item_id TEXT, lane_id TEXT, state TEXT NOT NULL, seat TEXT NOT NULL DEFAULT '')`,
			`CREATE TABLE lanes (lane_id TEXT PRIMARY KEY, state TEXT NOT NULL, retention_state TEXT NOT NULL DEFAULT 'free', run_id TEXT, leased_until INTEGER)`,
			`CREATE TABLE node_runs (item_id TEXT NOT NULL, attempt INTEGER NOT NULL, node_id TEXT NOT NULL, run_id TEXT NOT NULL, outcome TEXT NOT NULL)`,
			`INSERT INTO items (item_id, state) VALUES ('item-ca', 'blocked'), ('item-ordinary', 'blocked')`,
			`INSERT INTO runs (run_id, item_id, lane_id, state, seat) VALUES ('run-ca-5', 'item-ca', 'lane-ca', 'running', 'design'), ('run-ord-1', 'item-ordinary', 'lane-ord', 'running', 'build')`,
			`INSERT INTO node_runs (item_id, attempt, node_id, run_id, outcome) VALUES ('item-ca', 5, 'answer', 'run-ca-5', 'running'), ('item-ordinary', 1, 'build', 'run-ord-1', 'running')`,
			`INSERT INTO lanes (lane_id, state, retention_state, run_id, leased_until) VALUES ('lane-ca', 'leased', 'leased', 'run-ca-5', 9999999999999), ('lane-ord', 'leased', 'leased', 'run-ord-1', 9999999999999)`,
			// Seed raised -> awaiting transition for item-ca.
			`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (1, 'item.conflict', 'item', 'item-ca', '{"conflict_id":"c-1","item_id":"item-ca","status":"raised","waiting_on":"design"}')`,
			`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (2, 'item.conflict', 'item', 'item-ca', '{"conflict_id":"c-1","item_id":"item-ca","status":"awaiting","waiting_on":"design","design_run_id":"run-ca-5"}')`,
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

	check := func(t *testing.T, wantCAFaults bool) {
		t.Helper()
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			full, err := ReadSnapshot(r)
			if err != nil {
				return err
			}
			scoped, err := ReadSnapshotForItems(r, []string{conflictItemID, ordinaryItemID})
			if err != nil {
				return err
			}
			for _, pair := range []struct {
				label string
				snap  Snapshot
			}{
				{"ReadSnapshot", full},
				{"ReadSnapshotForItems", scoped},
			} {
				blast := AssessBlastRadius(pair.snap)
				part := PartitionOf(pair.snap)
				if wantCAFaults {
					if blast.AllowsItem(conflictItemID) {
						t.Errorf("%s: expected %s quarantined after conflict left awaiting, faults=%+v", pair.label, conflictItemID, blast.Faults)
					}
					if got := part.Of(conflictItemID); got != BucketInvalid {
						t.Errorf("%s: %s bucket = %q, want %q", pair.label, conflictItemID, got, BucketInvalid)
					}
				} else {
					if !blast.AllowsItem(conflictItemID) {
						t.Errorf("%s: expected %s allowed during conflict-answer, faults=%+v", pair.label, conflictItemID, blast.Faults)
					}
					if got := part.Of(conflictItemID); got != BucketActive {
						t.Errorf("%s: %s bucket = %q, want %q", pair.label, conflictItemID, got, BucketActive)
					}
				}
				// Ordinary blocked item must always fault.
				if blast.AllowsItem(ordinaryItemID) {
					t.Errorf("%s: expected ordinary blocked item %s quarantined, faults=%+v", pair.label, ordinaryItemID, blast.Faults)
				}
				if got := part.Of(ordinaryItemID); got != BucketInvalid {
					t.Errorf("%s: %s bucket = %q, want %q", pair.label, ordinaryItemID, got, BucketInvalid)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	check(t, false)

	// Once the conflict moves out of awaiting (e.g. escalated to owner), any lingering live
	// run or lease on the blocked item must immediately fault again.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (3, 'item.conflict', 'item', 'item-ca', '{"conflict_id":"c-1","item_id":"item-ca","status":"owner","waiting_on":"owner","design_run_id":"run-ca-5"}')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	check(t, true)
}

func TestReadSnapshotConflictQueryUsesCoveringIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`EXPLAIN QUERY PLAN SELECT payload FROM events WHERE object_id = ? AND kind = 'item.conflict' ORDER BY seq DESC LIMIT 1`, "item-a")
		if err != nil {
			return err
		}
		defer rows.Close()
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				return err
			}
			plan = append(plan, detail)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		joined := strings.Join(plan, "; ")
		if strings.Contains(joined, "SCAN events") {
			t.Fatalf("query scanned events: %q", joined)
		}
		if !strings.Contains(joined, "USING INDEX idx_events_object_kind_seq") {
			t.Fatalf("query plan = %q, want USING INDEX idx_events_object_kind_seq", joined)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReconcileSplitClosingRunOnBlockedSplitParent(t *testing.T) {
	t.Parallel()

	runningFault := func(faults []Fault) bool {
		for _, f := range faults {
			if f.Kind == FaultBlockedRunning {
				return true
			}
		}
		return false
	}

	t.Run("blocked_split_parent_with_live_closing_run_has_no_running_fault", func(t *testing.T) {
		t.Parallel()
		s := Snapshot{
			Items:              []Item{{ItemID: "item-sp", State: "blocked"}},
			SplitRequiredParts: map[string][]string{"item-sp": {"item-sp-a"}},
			Runs:               []Run{{RunID: "closing-item-sp-3", ItemID: "item-sp", LaneID: "lane-sp"}},
			Attempts:           []Attempt{{ItemID: "item-sp", Attempt: 3, RunID: "closing-item-sp-3"}},
		}
		if faults := Reconcile(s); runningFault(faults) {
			t.Fatalf("expected no blocked-with-running-attempt for split parent closing run, got %+v", faults)
		}
	})

	t.Run("blocked_split_parent_with_live_closing_extend_run_has_no_running_fault", func(t *testing.T) {
		t.Parallel()
		s := Snapshot{
			Items:              []Item{{ItemID: "item-sp", State: "blocked"}},
			SplitRequiredParts: map[string][]string{"item-sp": {"item-sp-a"}},
			Runs:               []Run{{RunID: "closing-extend-item-sp-4", ItemID: "item-sp", LaneID: "lane-sp"}},
			Attempts:           []Attempt{{ItemID: "item-sp", Attempt: 4, RunID: "closing-extend-item-sp-4"}},
		}
		if faults := Reconcile(s); runningFault(faults) {
			t.Fatalf("expected no blocked-with-running-attempt for split parent closing-extend run, got %+v", faults)
		}
	})

	t.Run("blocked_split_parent_with_non_closing_run_still_raises_running_fault", func(t *testing.T) {
		t.Parallel()
		s := Snapshot{
			Items:              []Item{{ItemID: "item-sp", State: "blocked"}},
			SplitRequiredParts: map[string][]string{"item-sp": {"item-sp-a"}},
			Runs:               []Run{{RunID: "run-sp-5", ItemID: "item-sp", LaneID: "lane-sp"}},
			Attempts:           []Attempt{{ItemID: "item-sp", Attempt: 5, RunID: "run-sp-5"}},
		}
		if faults := Reconcile(s); !runningFault(faults) {
			t.Fatalf("expected blocked-with-running-attempt for non-closing run on split parent, got %+v", faults)
		}
	})

	t.Run("blocked_non_split_item_with_closing_named_run_still_raises_running_fault", func(t *testing.T) {
		t.Parallel()
		s := Snapshot{
			Items:    []Item{{ItemID: "item-ns", State: "blocked"}},
			Runs:     []Run{{RunID: "closing-item-ns-2", ItemID: "item-ns", LaneID: "lane-ns"}},
			Attempts: []Attempt{{ItemID: "item-ns", Attempt: 2, RunID: "closing-item-ns-2"}},
		}
		if faults := Reconcile(s); !runningFault(faults) {
			t.Fatalf("expected blocked-with-running-attempt for non-split blocked item, got %+v", faults)
		}
	})

	t.Run("blocked_non_split_item_with_running_attempt_raises_running_fault", func(t *testing.T) {
		t.Parallel()
		s := Snapshot{
			Items:    []Item{{ItemID: "item-ns", State: "blocked"}},
			Runs:     []Run{{RunID: "run-ns-1", ItemID: "item-ns", LaneID: "lane-ns"}},
			Attempts: []Attempt{{ItemID: "item-ns", Attempt: 1, RunID: "run-ns-1"}},
		}
		if faults := Reconcile(s); !runningFault(faults) {
			t.Fatalf("expected blocked-with-running-attempt for non-split blocked item, got %+v", faults)
		}
	})
}

func TestReadSnapshotForItemsMatchesFullQuarantine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// item-ghost is blocked with a running attempt and a final landed receipt: a blocked-with-
	// running-attempt fault plus a contradictory receipt. item-dep is open and blocked by
	// item-ghost, so the quarantine must reach item-dep through the blocker edge. item-ghost
	// is not an open item, so only the dependency closure brings its faults into scope.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		stmts := []string{
			`CREATE TABLE items (item_id TEXT PRIMARY KEY, state TEXT NOT NULL)`,
			`CREATE TABLE item_edges (item_id TEXT NOT NULL, blocked_by TEXT NOT NULL, kind TEXT NOT NULL DEFAULT 'blocked_by')`,
			`CREATE TABLE landings (item_id TEXT NOT NULL, result TEXT NOT NULL, kind TEXT NOT NULL DEFAULT 'final')`,
			`CREATE TABLE runs (run_id TEXT PRIMARY KEY, item_id TEXT, lane_id TEXT, state TEXT NOT NULL, seat TEXT NOT NULL DEFAULT '')`,
			`CREATE TABLE node_runs (item_id TEXT NOT NULL, attempt INTEGER NOT NULL, node_id TEXT NOT NULL, run_id TEXT NOT NULL, outcome TEXT NOT NULL)`,
			`INSERT INTO items (item_id, state) VALUES ('item-ghost', 'blocked'), ('item-dep', 'in-queue'), ('item-free', 'in-queue')`,
			`INSERT INTO item_edges (item_id, blocked_by) VALUES ('item-dep', 'item-ghost')`,
			`INSERT INTO landings (item_id, result, kind) VALUES ('item-ghost', 'landed', 'final')`,
			`INSERT INTO runs (run_id, item_id, lane_id, state, seat) VALUES ('run-ghost-1', 'item-ghost', '', 'running', 'build')`,
			`INSERT INTO node_runs (item_id, attempt, node_id, run_id, outcome) VALUES ('item-ghost', 1, 'build', 'run-ghost-1', 'running')`,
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

	open := []string{"item-dep", "item-free"}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		full, err := ReadSnapshot(r)
		if err != nil {
			return err
		}
		scopedBlast, err := AssessSnapshotForItems(r, open)
		if err != nil {
			return err
		}
		fullBlast := AssessBlastRadius(full)
		for _, id := range open {
			if fullBlast.AllowsItem(id) != scopedBlast.AllowsItem(id) {
				t.Errorf("AllowsItem(%s): full=%v scoped=%v", id, fullBlast.AllowsItem(id), scopedBlast.AllowsItem(id))
			}
			if got, want := scopedBlast.QuarantineRoots(id), fullBlast.QuarantineRoots(id); strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("QuarantineRoots(%s): scoped=%v full=%v", id, got, want)
			}
		}
		if fullBlast.AllowsItem("item-dep") {
			t.Errorf("full: item-dep should be quarantined through its blocker item-ghost")
		}
		if !fullBlast.AllowsItem("item-free") {
			t.Errorf("full: item-free should stay allowed")
		}
		fullPart := PartitionOf(full)
		scopedSnap, err := ReadSnapshotForItems(r, open)
		if err != nil {
			return err
		}
		scopedPart := PartitionOf(scopedSnap)
		for _, id := range open {
			if fullPart.Of(id) != scopedPart.Of(id) {
				t.Errorf("bucket(%s): full=%q scoped=%q", id, fullPart.Of(id), scopedPart.Of(id))
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRequiredSplitPartIDsSupportReadableAndLegacyStatements(t *testing.T) {
	const parent = "item-parent"
	readable, err := requiredSplitPartIDs(parent, []byte(`{"parts":[{"label":"build","item_id":"item-part-build-cache","required":true}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(readable) != 1 || readable[0] != "item-part-build-cache" {
		t.Fatalf("readable split parts = %v", readable)
	}
	legacy, err := requiredSplitPartIDs(parent, []byte(`{"parts":[{"label":"build","required":true}]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("item-part-%x", sha256.Sum256([]byte(parent+"\x00build")))
	if len(legacy) != 1 || legacy[0] != want {
		t.Fatalf("legacy split parts = %v, want %s", legacy, want)
	}
}

func TestInFlightLandingSuppressesFinalReceiptOnOpenItem(t *testing.T) {
	s := Snapshot{
		Items:    []Item{{ItemID: "item-landing", State: "in-queue"}},
		Receipts: []Receipt{{ItemID: "item-landing", Result: "landed", Kind: "final"}},
		Runs:     []Run{{RunID: "run-landing-1", ItemID: "item-landing", LaneID: "lane-1"}},
	}
	for _, f := range Reconcile(s) {
		if f.Kind == FaultFinalReceiptOpen && f.ItemID == "item-landing" {
			t.Fatalf("unexpected %s fault while landing run is still active: %+v", FaultFinalReceiptOpen, f)
		}
	}
}
