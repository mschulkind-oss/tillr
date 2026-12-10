package heavycadence

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestReleaseModeStoreRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	st, err := ReadReleaseMode(ctx, storePath)
	if err != nil {
		t.Fatalf("initial ReadReleaseMode: %v", err)
	}
	if st.Enabled {
		t.Fatalf("initial Enabled = true, want false")
	}

	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	changes := 0
	changed, err := SetReleaseMode(ctx, storePath, true, "operator", "alice", t0, func(_ *store.Tx, prev *bool, next bool) error {
		changes++
		if prev != nil || !next {
			t.Fatalf("unexpected callback args: prev=%v next=%v", prev, next)
		}
		return nil
	})
	if err != nil || !changed || changes != 1 {
		t.Fatalf("enable: changed=%v changes=%d err=%v", changed, changes, err)
	}

	// Idempotent enable does not fire onChanged.
	changed, err = SetReleaseMode(ctx, storePath, true, "operator", "alice", t0.Add(time.Minute), func(_ *store.Tx, _ *bool, _ bool) error {
		changes++
		return nil
	})
	if err != nil || changed || changes != 1 {
		t.Fatalf("idempotent enable: changed=%v changes=%d err=%v", changed, changes, err)
	}

	st, err = ReadReleaseMode(ctx, storePath)
	if err != nil {
		t.Fatalf("ReadReleaseMode after enable: %v", err)
	}
	if !st.Enabled || st.Source != "operator" || st.UpdatedBy != "alice" {
		t.Fatalf("state = %+v", st)
	}

	changed, err = SetReleaseMode(ctx, storePath, false, "operator", "tillr-drain", t0.Add(2*time.Minute), func(_ *store.Tx, prev *bool, next bool) error {
		changes++
		if prev == nil || !*prev || next {
			t.Fatalf("unexpected disable args: prev=%v next=%v", prev, next)
		}
		return nil
	})
	if err != nil || !changed || changes != 2 {
		t.Fatalf("disable: changed=%v changes=%d err=%v", changed, changes, err)
	}

	st, err = ReadReleaseMode(ctx, storePath)
	if err != nil {
		t.Fatalf("ReadReleaseMode after disable: %v", err)
	}
	if st.Enabled {
		t.Fatalf("final Enabled = true, want false")
	}
}

func TestReleaseCutoffStoreRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var hasMilestone int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('items') WHERE name='roadmap_milestone'`).Scan(&hasMilestone); err == nil && hasMilestone == 0 {
			if _, err := tx.Exec(`ALTER TABLE items ADD COLUMN roadmap_milestone TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
		for _, row := range []struct{ id, rank, m string }{
			{"item-1", "a", "v0.9: Reliable local storage"},
			{"item-2", "am", "v0.9: Reliable local storage"},
			{"item-3", "b", "v1.0: Offline client"},
			{"item-unranked", "", ""},
		} {
			if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, rank, roadmap_milestone) VALUES(?,?,?,?,?,?)`, row.id, row.id, "in-queue", 1, row.rank, row.m); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	// 1. Item ID target.
	c, changed, err := SetReleaseCutoff(ctx, storePath, "item-1", "operator", "alice", t0, nil)
	if err != nil || !changed || c.Kind != "item" || c.Rank != "a" || c.ItemID != "item-1" {
		t.Fatalf("item cutoff = %+v changed=%v err=%v", c, changed, err)
	}

	// 2. Rank token target.
	c, changed, err = SetReleaseCutoff(ctx, storePath, "az", "operator", "alice", t0.Add(time.Minute), nil)
	if err != nil || !changed || c.Kind != "rank" || c.Rank != "az" {
		t.Fatalf("rank cutoff = %+v changed=%v err=%v", c, changed, err)
	}

	// 3. Milestone prefix ("v0.9") resolves to last item in milestone ("item-2", rank "am").
	c, changed, err = SetReleaseCutoff(ctx, storePath, "v0.9", "operator", "alice", t0.Add(2*time.Minute), nil)
	if err != nil || !changed || c.Kind != "milestone" || c.Rank != "am" || c.ItemID != "item-2" || c.Milestone != "v0.9: Reliable local storage" {
		t.Fatalf("milestone prefix cutoff = %+v changed=%v err=%v", c, changed, err)
	}

	// 4. Full ## milestone heading.
	c, changed, err = SetReleaseCutoff(ctx, storePath, "## v1.0: Offline client", "operator", "alice", t0.Add(3*time.Minute), nil)
	if err != nil || !changed || c.Kind != "milestone" || c.Rank != "b" || c.ItemID != "item-3" {
		t.Fatalf("full milestone cutoff = %+v changed=%v err=%v", c, changed, err)
	}

	st, err := ReadReleaseMode(ctx, storePath)
	if err != nil || st.Cutoff == nil || st.Cutoff.Rank != "b" || st.Enabled {
		t.Fatalf("ReadReleaseMode = %+v err=%v", st, err)
	}

	// 5. Error cases: unranked item, unknown milestone/target.
	if _, _, err := SetReleaseCutoff(ctx, storePath, "item-unranked", "operator", "alice", t0, nil); err == nil {
		t.Fatal("expected error for unranked item")
	}
	if _, _, err := SetReleaseCutoff(ctx, storePath, "## v9.9", "operator", "alice", t0, nil); err == nil {
		t.Fatal("expected error for unknown milestone")
	}

	// 6. Clear cutoff.
	cleared, err := ClearReleaseCutoff(ctx, storePath, nil)
	if err != nil || !cleared {
		t.Fatalf("ClearReleaseCutoff = %v err=%v", cleared, err)
	}
	st, err = ReadReleaseMode(ctx, storePath)
	if err != nil || st.Cutoff != nil {
		t.Fatalf("after clear ReadReleaseMode = %+v err=%v", st, err)
	}
}

func TestReleaseModeHoldsItemWithStatus(t *testing.T) {
	t.Parallel()
	if ReleaseModeHoldsItemWithStatus(nil, "fixer-main-abc123", "", false) {
		t.Fatal("stabilization item should never be held")
	}
	if ReleaseModeHoldsItemWithStatus(nil, "item-request-123", "", true) {
		t.Fatal("request item should not be held when release watermark is unjudged")
	}
	if !ReleaseModeHoldsItemWithStatus(nil, "item-request-123", "", false) {
		t.Fatal("request item should be held when release watermark is not unjudged")
	}
	if !ReleaseModeHoldsItemWithStatus(nil, "item-ordinary-1", "", true) {
		t.Fatal("ordinary item should be held even when release watermark is unjudged")
	}
}
