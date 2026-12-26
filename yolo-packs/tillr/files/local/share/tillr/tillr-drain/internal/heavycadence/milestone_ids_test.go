package heavycadence

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coreheavy "github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

// seedRoadmapMilestones writes the milestone rows of one roadmap, as roadmap sync does, and gives
// every item with no roadmap file yet that same file.
func seedRoadmapMilestones(t *testing.T, storePath, file string, rows ...coreheavy.RoadmapMilestone) {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i := range rows {
		rows[i].RoadmapFile = file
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
		if _, err := tx.Exec(`UPDATE items SET roadmap_file = ? WHERE roadmap_file = ''`, file); err != nil {
			return err
		}
		return coreheavy.ReplaceRoadmapMilestones(tx, []string{file}, rows)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSetCutoffRefusesHeadingWithoutIDWithLineToAdd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,rank,roadmap_milestone) VALUES('item-a','item-a','in-queue',1,'r-00010','Milestone 3: Reliable landing')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	seedRoadmapMilestones(t, storePath, "docs/roadmap.md", coreheavy.RoadmapMilestone{
		Position: 1, Heading: "Milestone 3: Reliable landing", Line: 41,
	})

	_, _, err = SetCutoff(ctx, storePath, "Milestone 3", "operator", "alice", time.Now(), nil)
	if err == nil {
		t.Fatal("a heading with no ID made a cutoff; want a refusal")
	}
	for _, want := range []string{"docs/roadmap.md:41", `<a id="ms-milestone-3-reliable-landing"></a>`} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q does not contain %q", err.Error(), want)
		}
	}
	if state, err := ReadCutoff(ctx, storePath); err != nil || state.Cutoff != nil {
		t.Fatalf("refused cutoff was stored: %+v err=%v", state.Cutoff, err)
	}
}

func TestSetCutoffByIDStoresIDAndPlace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,rank,roadmap_milestone) VALUES('item-b','item-b','in-queue',1,'r-00020','Milestone 2: Reliable landing')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	seedRoadmapMilestones(t, storePath, "docs/roadmap.md",
		coreheavy.RoadmapMilestone{Position: 1, Heading: "Milestone 1: Ticket zero", ID: "ms-ticket-zero", Line: 10},
		coreheavy.RoadmapMilestone{Position: 2, Heading: "Milestone 2: Reliable landing", ID: "ms-reliable-landing", Line: 40},
	)

	c, changed, err := SetCutoff(ctx, storePath, "ms-reliable-landing", "operator", "alice", time.Now(), nil)
	if err != nil || !changed {
		t.Fatalf("cutoff by ID = %+v changed=%v err=%v", c, changed, err)
	}
	if c.Kind != "milestone" || c.MilestoneID != "ms-reliable-landing" || c.RoadmapFile != "docs/roadmap.md" || c.Position != 2 || c.ItemID != "item-b" {
		t.Fatalf("cutoff by ID stored %+v; want milestone ms-reliable-landing at docs/roadmap.md position 2 with item-b", c)
	}
}
