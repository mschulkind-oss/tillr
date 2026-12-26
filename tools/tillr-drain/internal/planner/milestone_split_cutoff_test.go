package planner

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestMilestoneCutoffAdmissionsIncludeSplitChildren(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	parent := "item-parent"
	child := item.SplitPartID(parent, "required")
	prerequisite := "item-split-prerequisite"
	statement, err := json.Marshal(item.SplitStatement{Parts: []item.SplitPart{{Label: "required", ItemID: child}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, row := range []struct{ id, milestone string }{
			{"item-milestone-one", "M1"},
			{parent, "Milestone 2: Active consumers"},
			{child, ""},
			{prerequisite, ""},
		} {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, roadmap_milestone, updated_at) VALUES (?, ?, 'in-queue', 'build', ?, 1)`, row.id, row.id, row.milestone); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO item_splits(parent_id, statement) VALUES(?, ?)`, parent, statement); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_edges(item_id, blocked_by) VALUES(?, ?)`, child, prerequisite)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var admitted map[string]bool
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		admitted, err = MilestoneAdmittedSet(r, &heavy.MilestoneCutoff{Kind: "milestone", Milestone: "Milestone 2: Active consumers"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"item-milestone-one", parent, child, prerequisite} {
		if !admitted[id] {
			t.Errorf("milestone cutoff did not admit %s: %#v", id, admitted)
		}
	}
}
