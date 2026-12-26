package schema

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"testing"

	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/store"
)

// seedUpgradeItem stores one item and, when filedBy is set, the item.add event that records
// who filed it.
func seedUpgradeItem(t *testing.T, tx *store.Tx, id, intake, state, filedBy string) {
	t.Helper()
	if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at, intake_source) VALUES (?, ?, ?, 1, ?)`, id, id, state, intake); err != nil {
		t.Fatalf("insert item %s: %v", id, err)
	}
	if filedBy == "" {
		return
	}
	if _, err := tx.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (1, 'item.add', 'item', ?, ?)`,
		id, fmt.Sprintf(`{"filed_by":%q}`, filedBy)); err != nil {
		t.Fatalf("insert item.add for %s: %v", id, err)
	}
}

func readUpgradeKinds(t *testing.T, s *store.Store, ids ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, id := range ids {
		var kind string
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			return r.QueryRow(`SELECT repair_kind FROM items WHERE item_id = ?`, id).Scan(&kind)
		}); err != nil {
			t.Fatalf("read repair_kind of %s: %v", id, err)
		}
		out[id] = kind
	}
	return out
}

// TestRepairKindBackfillGivesOnlyRecordedLoopRepairsAKind pins the upgrade: an unfinished
// generated item gets the kind its ID prefix names only when its item.add event records the
// loop (drain) or sync as the filer. Anything else keeps no kind.
func TestRepairKindBackfillGivesOnlyRecordedLoopRepairsAKind(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	want := map[string]string{}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		// One recorded loop repair per kind, named by the prefix the loop uses.
		prefixes := cutoffadmission.RepairKindPrefixes()
		kinds := make([]string, 0, len(prefixes))
		for kind := range prefixes {
			kinds = append(kinds, kind)
		}
		sort.Strings(kinds)
		for _, kind := range kinds {
			id := prefixes[kind] + "sample"
			seedUpgradeItem(t, tx, id, "generated", "in-queue", "drain")
			want[id] = kind
		}
		// Recorded by sync rather than the loop still counts (the disabled-test repair path).
		seedUpgradeItem(t, tx, "repair-disabled-by-sync", "generated", "in-queue", "sync")
		want["repair-disabled-by-sync"] = cutoffadmission.RepairDisabledTest

		// Not given a kind: the name matches, but the record does not show the loop or sync.
		seedUpgradeItem(t, tx, "defect-by-operator", "generated", "in-queue", "operator")
		seedUpgradeItem(t, tx, "defect-without-event", "generated", "in-queue", "")
		// Not given a kind: finished, or not generated, or an owner-comment follow-up.
		seedUpgradeItem(t, tx, "defect-landed", "generated", "landed", "drain")
		seedUpgradeItem(t, tx, "defect-applied", "apply", "in-queue", "drain")
		seedUpgradeItem(t, tx, "item-followup-owner", "generated", "in-queue", "drain")
		want["defect-by-operator"] = ""
		want["defect-without-event"] = ""
		want["defect-landed"] = ""
		want["defect-applied"] = ""
		want["item-followup-owner"] = ""

		// The backfill, exactly as the store runs it once.
		if _, err := tx.Exec(RepairKindBackfill); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	ids := make([]string, 0, len(want))
	for id := range want {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	got := readUpgradeKinds(t, s, ids...)
	for _, id := range ids {
		if got[id] != want[id] {
			t.Errorf("repair_kind(%s) = %q, want %q", id, got[id], want[id])
		}
	}
}

// TestRepairKindBackfillRunsOnceWhenTheColumnIsAdded pins that the backfill is a one-time
// upgrade step: it runs when the column is added to an existing store, and a later open of the
// same store does not give a kind again.
func TestRepairKindBackfillRunsOnceWhenTheColumnIsAdded(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	// An older store: the repair_kind column is absent, and the unfinished repair predates it.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		seedUpgradeItem(t, tx, "defect-old", "generated", "in-queue", "drain")
		_, err := tx.Exec(`ALTER TABLE items DROP COLUMN repair_kind`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// The first open after upgrade adds the column and runs the backfill once.
	s, err = store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := readUpgradeKinds(t, s, "defect-old")["defect-old"]; got != cutoffadmission.RepairDefect {
		t.Fatalf("after upgrade repair_kind = %q, want %q", got, cutoffadmission.RepairDefect)
	}
	// Clear the kind, then reopen: the backfill must not run again on an existing column.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET repair_kind = '' WHERE item_id = 'defect-old'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := readUpgradeKinds(t, s, "defect-old")["defect-old"]; got != "" {
		t.Fatalf("second open gave repair_kind %q again, want the backfill to have run once", got)
	}
}
