package drain

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// A second conflict-owner hold at an unchanged digest names the conflict-owner cause, which the
// planner keeps as a hold for the owner instead of a settle-failed fault.
func TestCheckHoldRepeatDigestNamesDuplicateConflictOwnerHold(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "store.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Date(2026, 12, 5, 11, 30, 0, 0, time.UTC)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.RecordHold(tx, item.HoldRecord{
			ItemID: "item-a", Cause: item.HoldCauseConflictOwner, AuthorizedMover: "operator",
			ReleasePredicate: "input-digest-changed", InputDigest: "digest-v1",
		}, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		cause, err := checkHoldRepeatDigest(r, "item-a", "digest-v1")
		if err == nil || cause != item.HoldCauseConflictOwner {
			t.Fatalf("same digest = (%q, %v), want conflict-owner refusal", cause, err)
		}
		if cause, err := checkHoldRepeatDigest(r, "item-a", "digest-v2"); err != nil || cause != "" {
			t.Fatalf("changed digest = (%q, %v), want none", cause, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
