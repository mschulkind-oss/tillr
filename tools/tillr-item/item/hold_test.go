package item

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

func TestHoldMachineTypedCausesMoversAndInputDigestGuard(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	storePath := filepath.Join(t.TempDir(), "store.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Invalid cause is refused.
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := RecordHold(tx, HoldRecord{
			ItemID:          "item-a",
			Cause:           "bogus-cause",
			AuthorizedMover: "operator",
		}, now)
		return err
	})
	if err == nil {
		t.Fatal("expected error for invalid hold cause")
	}

	// Record conflict-design hold with input_digest.
	var holdID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		holdID, err = RecordHold(tx, HoldRecord{
			HoldID:              "hold-1",
			ItemID:              "item-a",
			Cause:               HoldCauseConflictDesign,
			AuthorizedMover:     "design",
			ReleasePredicate:    "input-digest-changed",
			ReleaseAfterAttempt: 2,
			InputDigest:         "digest-v1",
		}, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if holdID != "hold-1" {
		t.Fatalf("holdID = %q, want hold-1", holdID)
	}

	// Repeated identical input digest is refused.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		err := CheckRepeatInputDigest(r, "item-a", HoldCauseConflictDesign, "digest-v1")
		var refErr *statemachine.RefusalError
		if !errors.As(err, &refErr) {
			t.Fatalf("CheckRepeatInputDigest(same) = %v, want *statemachine.RefusalError", err)
		}
		if err := CheckRepeatInputDigest(r, "item-a", HoldCauseConflictDesign, "digest-v2"); err != nil {
			t.Fatalf("CheckRepeatInputDigest(changed) = %v, want nil", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Unauthorized mover cannot clear the hold.
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		return ClearHold(tx, "hold-1", "worker", "digest-v2", now.Add(time.Second))
	})
	var refErr *statemachine.RefusalError
	if !errors.As(err, &refErr) {
		t.Fatalf("unauthorized ClearHold = %v, want *statemachine.RefusalError", err)
	}

	// Authorized mover with unchanged input digest cannot clear the hold.
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		return ClearHold(tx, "hold-1", "design", "digest-v1", now.Add(time.Second))
	})
	if !errors.As(err, &refErr) {
		t.Fatalf("unchanged-digest ClearHold = %v, want *statemachine.RefusalError", err)
	}

	// Authorized mover with changed input digest clears the hold.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return ClearHold(tx, "hold-1", "design", "digest-v2", now.Add(2*time.Second))
	}); err != nil {
		t.Fatalf("ClearHold(changed) = %v", err)
	}

	var state string
	var gen int64
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state, generation FROM holds WHERE hold_id='hold-1'`).Scan(&state, &gen)
	}); err != nil {
		t.Fatal(err)
	}
	if state != HoldStateCleared || gen != 2 {
		t.Fatalf("got (%q, %d), want (%q, 2)", state, gen, HoldStateCleared)
	}

	// Recording a second active hold on the same (item_id, cause) supersedes the first.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := RecordHold(tx, HoldRecord{
			HoldID:          "hold-2",
			ItemID:          "item-a",
			Cause:           HoldCauseTrunkRed,
			AuthorizedMover: "trunk-proof",
			ReleaseTipSHA:   "sha-red",
		}, now.Add(3*time.Second)); err != nil {
			return err
		}
		_, err := RecordHold(tx, HoldRecord{
			HoldID:          "hold-3",
			ItemID:          "item-a",
			Cause:           HoldCauseTrunkRed,
			AuthorizedMover: "trunk-proof",
			ReleaseTipSHA:   "sha-red-2",
		}, now.Add(4*time.Second))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM holds WHERE hold_id='hold-2'`).Scan(&state)
	}); err != nil {
		t.Fatal(err)
	}
	if state != HoldStateSuperseded {
		t.Fatalf("hold-2 state = %q, want %q", state, HoldStateSuperseded)
	}

	// ClearTrunkRedHolds clears hold-3 when a descendant tip is proved.
	var cleared int
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		cleared, err = ClearTrunkRedHolds(tx, "sha-green", func(a, d string) (bool, error) {
			return a == "sha-red-2" && d == "sha-green", nil
		}, now.Add(5*time.Second))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if cleared != 1 {
		t.Fatalf("ClearTrunkRedHolds cleared = %d, want 1", cleared)
	}
}

// An active conflict-owner hold clears with an unchanged input digest: only re-raising
// a duplicate checks the digest.
func TestClearHoldConflictOwnerUnchangedDigest(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "store.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Unix(1700000000, 0)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := RecordHold(tx, HoldRecord{
			HoldID: "hold-co", ItemID: "item-a", Cause: HoldCauseConflictOwner,
			AuthorizedMover: "operator", InputDigest: "digest-v1",
		}, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return ClearHold(tx, "hold-co", "operator", "digest-v1", now.Add(time.Second))
	}); err != nil {
		t.Fatalf("ClearHold(conflict-owner, unchanged digest) = %v, want nil", err)
	}
	var state string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM holds WHERE hold_id='hold-co'`).Scan(&state)
	}); err != nil {
		t.Fatal(err)
	}
	if state != HoldStateCleared {
		t.Fatalf("state = %q, want cleared", state)
	}
}
