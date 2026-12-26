package readiness_test

import (
	"context"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

const identityRoadmap = "docs/roadmap.md"

// writeIdentityRoadmap stores the roadmap rows and the item milestone headings the way roadmap
// sync does: each heading keeps its ID and its place in the file, and only the text changes.
func writeIdentityRoadmap(t *testing.T, storePath string, headings map[string]string) {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rows := []heavy.RoadmapMilestone{
		// A ## section that is not a milestone comes first; its work must not be admitted by position.
		{RoadmapFile: identityRoadmap, Position: 1, Heading: "Ordering basis", Line: 1},
		{RoadmapFile: identityRoadmap, Position: 2, Heading: headings["ticket"], ID: "ms-ticket-zero", Line: 3},
		{RoadmapFile: identityRoadmap, Position: 3, Heading: headings["landing"], ID: "ms-reliable-landing", Line: 9},
		{RoadmapFile: identityRoadmap, Position: 4, Heading: headings["later"], ID: "ms-later-work", Line: 15},
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := heavy.ReplaceRoadmapMilestones(tx, []string{identityRoadmap}, rows); err != nil {
			return err
		}
		for item, heading := range map[string]string{"item-ticket": headings["ticket"], "item-landing": headings["landing"], "item-later": headings["later"], "item-ordering": "Ordering basis"} {
			if _, err := tx.Exec(`UPDATE items SET roadmap_milestone = ? WHERE item_id = ?`, heading, item); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func identityAdmitted(t *testing.T, storePath string, cutoff *heavy.MilestoneCutoff) []string {
	t.Helper()
	s, err := store.Open(context.Background(), storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var ids []string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		set, err := readiness.MilestoneAdmittedSet(r, cutoff)
		for id := range set {
			ids = append(ids, id)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(ids)
	return ids
}

func TestRenamingOrRenumberingAnIDCutoffKeepsHeldSet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var hasFile int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('items') WHERE name='roadmap_file'`).Scan(&hasFile); err != nil {
			return err
		}
		if hasFile == 0 {
			if _, err := tx.Exec(`ALTER TABLE items ADD COLUMN roadmap_file TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
		for _, row := range []struct{ id, rank string }{{"item-ordering", "r-00005"}, {"item-ticket", "r-00010"}, {"item-landing", "r-00020"}, {"item-later", "r-00030"}} {
			if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, rank, roadmap_file) VALUES(?,?,?,?,?,?)`,
				row.id, row.id, "in-queue", 1, row.rank, identityRoadmap); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	// The stored cutoff keeps the heading it was set with. Membership must come from the ID alone.
	cutoff := &heavy.MilestoneCutoff{
		Kind: "milestone", Milestone: "Milestone 2 — Reliable landing", MilestoneID: "ms-reliable-landing",
		RoadmapFile: identityRoadmap, Position: 3,
	}
	writeIdentityRoadmap(t, storePath, map[string]string{
		"ticket": "Milestone 1 — Ticket zero", "landing": "Milestone 2 — Reliable landing", "later": "Milestone 3 — Later work",
	})
	want := []string{"item-landing", "item-ticket"}
	if got := identityAdmitted(t, storePath, cutoff); !reflect.DeepEqual(got, want) {
		t.Fatalf("held set before rename = %v, want %v", got, want)
	}

	writeIdentityRoadmap(t, storePath, map[string]string{
		"ticket": "Milestone 1 — Ticket zero", "landing": "Milestone 2 — Dependable landing", "later": "Milestone 3 — Later work",
	})
	if got := identityAdmitted(t, storePath, cutoff); !reflect.DeepEqual(got, want) {
		t.Fatalf("held set after rename = %v, want %v", got, want)
	}

	writeIdentityRoadmap(t, storePath, map[string]string{
		"ticket": "Milestone 1 — Ticket zero", "landing": "Milestone 9 — Dependable landing", "later": "Milestone 3 — Later work",
	})
	if got := identityAdmitted(t, storePath, cutoff); !reflect.DeepEqual(got, want) {
		t.Fatalf("held set after renumber = %v, want %v", got, want)
	}
}
