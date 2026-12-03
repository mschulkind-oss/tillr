package amendment

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestEditTrackerTracksAndDetectsStaleRuns(t *testing.T) {
	ctx := context.Background()
	s, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "item.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	var itemID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       []byte("Initial request wording."),
			Title:       "Initial title",
			Criteria:    []string{"initial criterion"},
			Destination: item.Destination{To: "last"},
			At:          t0,
		})
		if err != nil {
			return err
		}
		itemID = env.ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	tracker := NewEditTracker()
	tracker.Track("run-1", itemID, 0)
	if rev, ok := tracker.TrackedRevision("run-1"); !ok || rev != 0 {
		t.Fatalf("TrackedRevision = (%d, %v), want (0, true)", rev, ok)
	}

	// Metadata-only edit (title) does NOT bump edit_revision: must NOT be stale.
	newTitle := "Updated title only"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.EditItem(ctx, tx, item.EditItemInput{
			ItemID: itemID,
			By:     "operator",
			Reason: "metadata-only title tweak",
			Title:  &newTitle,
			At:     t0.Add(time.Minute),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		stale, err := tracker.StaleRuns(r)
		if err != nil {
			return err
		}
		if len(stale) != 0 {
			t.Fatalf("expected 0 stale runs after metadata-only edit, got %+v", stale)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Wording edit bumps edit_revision to 1: must detect run-1 as stale.
	newWords := "Updated request wording with new scope."
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.EditItem(ctx, tx, item.EditItemInput{
			ItemID:       itemID,
			By:           "operator",
			Reason:       "clarify wording",
			RequestWords: &newWords,
			At:           t0.Add(2 * time.Minute),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		stale, err := tracker.StaleRuns(r)
		if err != nil {
			return err
		}
		if len(stale) != 1 || stale[0].RunID != "run-1" || stale[0].ItemID != itemID || stale[0].EditRevision != 0 {
			t.Fatalf("expected [run-1 at rev 0] stale, got %+v", stale)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Untrack removes run-1; tracking at rev 1 reports no stale runs.
	tracker.Untrack("run-1")
	if _, ok := tracker.TrackedRevision("run-1"); ok {
		t.Fatalf("expected run-1 untracked")
	}
	tracker.Track("run-2", itemID, 1)
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		stale, err := tracker.StaleRuns(r)
		if err != nil {
			return err
		}
		if len(stale) != 0 {
			t.Fatalf("expected 0 stale runs for run-2 at current rev 1, got %+v", stale)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Criteria edit bumps edit_revision to 2: must detect run-2 as stale.
	newCriteria := []string{"updated criterion"}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.EditItem(ctx, tx, item.EditItemInput{
			ItemID:   itemID,
			By:       "planner",
			Reason:   "update criterion",
			Criteria: &newCriteria,
			At:       t0.Add(3 * time.Minute),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		stale, err := tracker.StaleRuns(r)
		if err != nil {
			return err
		}
		if len(stale) != 1 || stale[0].RunID != "run-2" || stale[0].EditRevision != 1 {
			t.Fatalf("expected [run-2 at rev 1] stale, got %+v", stale)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
