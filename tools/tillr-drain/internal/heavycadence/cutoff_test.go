package heavycadence

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	coreheavy "github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

func TestMilestoneCutoffUsesOpenRankedMembers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	const milestone = "Milestone 2: Active consumers"
	const laterMilestone = "Milestone 4: Later work"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, row := range []struct {
			id, state, rank, milestone string
		}{
			{"item-open-first", "in-queue", "r-00070", milestone},
			{"item-open-boundary", "blocked", "r-00080", milestone},
			{"item-open-legacy-rank", "in-queue", "z0000000", milestone},
			{"item-closed-boundary", "landed", "r-00090", milestone},
			{"item-later-milestone", "in-queue", "r-00090", laterMilestone},
			{"item-legacy-rank", "in-queue", "z0000000", laterMilestone},
		} {
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,rank,roadmap_milestone) VALUES(?,?,?,?,?,?)`,
				row.id, row.id, "in-queue", 1, row.rank, row.milestone); err != nil {
				return err
			}
			if row.state != "in-queue" {
				if _, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, row.state, row.id); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	seedRoadmapMilestones(t, storePath, "docs/roadmap.md",
		coreheavy.RoadmapMilestone{Position: 1, Heading: milestone, ID: "ms-active-consumers", Line: 10},
		coreheavy.RoadmapMilestone{Position: 2, Heading: laterMilestone, ID: "ms-later-work", Line: 20},
	)

	cutoff, _, err := SetCutoff(ctx, storePath, "Milestone 2", "operator", "alice", time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if cutoff.ItemID != "item-open-boundary" || cutoff.Rank != "r-00080" {
		t.Fatalf("initial cutoff = %+v, want current open boundary item-open-boundary at r-00080", cutoff)
	}

	if err := func() error {
		s, err := store.Open(ctx, storePath, false)
		if err != nil {
			return err
		}
		defer s.Close()
		return s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-open-boundary'`)
			return err
		})
	}(); err != nil {
		t.Fatal(err)
	}
	state, err := ReadCutoff(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	if state.Cutoff == nil || state.Cutoff.ItemID != "item-open-first" || state.Cutoff.Rank != "r-00070" {
		t.Fatalf("refreshed cutoff = %+v, want remaining open boundary item-open-first at r-00070", state.Cutoff)
	}
}

func TestMilestoneCutoffRejectsMilestoneWithoutOpenRankedMembers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,rank,roadmap_milestone) VALUES('closed','closed','in-queue',1,'r-00010','Empty milestone')`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='closed'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	seedRoadmapMilestones(t, storePath, "docs/roadmap.md",
		coreheavy.RoadmapMilestone{Position: 1, Heading: "Empty milestone", ID: "ms-empty", Line: 10},
	)

	if _, _, err := SetCutoff(ctx, storePath, "Empty milestone", "operator", "alice", time.Now(), nil); err == nil {
		t.Fatal("expected error for milestone without open ranked members")
	}
}

func TestMilestoneCutoffStoreRoundTrip(t *testing.T) {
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

	seedRoadmapMilestones(t, storePath, "docs/roadmap.md",
		coreheavy.RoadmapMilestone{Position: 1, Heading: "v0.9: Reliable local storage", ID: "ms-reliable-local-storage", Line: 10},
		coreheavy.RoadmapMilestone{Position: 2, Heading: "v1.0: Offline client", ID: "ms-offline-client", Line: 20},
	)

	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	// 1. Item ID target.
	c, changed, err := SetCutoff(ctx, storePath, "item-1", "operator", "alice", t0, nil)
	if err != nil || !changed || c.Kind != "item" || c.Rank != "a" || c.ItemID != "item-1" {
		t.Fatalf("item cutoff = %+v changed=%v err=%v", c, changed, err)
	}

	// 2. Rank token target.
	c, changed, err = SetCutoff(ctx, storePath, "az", "operator", "alice", t0.Add(time.Minute), nil)
	if err != nil || !changed || c.Kind != "rank" || c.Rank != "az" {
		t.Fatalf("rank cutoff = %+v changed=%v err=%v", c, changed, err)
	}

	// 3. Milestone prefix ("v0.9") resolves to last item in milestone ("item-2", rank "am").
	c, changed, err = SetCutoff(ctx, storePath, "v0.9", "operator", "alice", t0.Add(2*time.Minute), nil)
	if err != nil || !changed || c.Kind != "milestone" || c.Rank != "am" || c.ItemID != "item-2" || c.Milestone != "v0.9: Reliable local storage" {
		t.Fatalf("milestone prefix cutoff = %+v changed=%v err=%v", c, changed, err)
	}

	// 4. Full ## milestone heading.
	c, changed, err = SetCutoff(ctx, storePath, "## v1.0: Offline client", "operator", "alice", t0.Add(3*time.Minute), nil)
	if err != nil || !changed || c.Kind != "milestone" || c.Rank != "b" || c.ItemID != "item-3" {
		t.Fatalf("full milestone cutoff = %+v changed=%v err=%v", c, changed, err)
	}

	st, err := ReadCutoff(ctx, storePath)
	if err != nil || st.Cutoff == nil || st.Cutoff.Rank != "b" {
		t.Fatalf("ReadCutoff = %+v err=%v", st, err)
	}

	// 5. Error cases: unranked item, unknown milestone/target.
	if _, _, err := SetCutoff(ctx, storePath, "item-unranked", "operator", "alice", t0, nil); err == nil {
		t.Fatal("expected error for unranked item")
	}
	if _, _, err := SetCutoff(ctx, storePath, "## v9.9", "operator", "alice", t0, nil); err == nil {
		t.Fatal("expected error for unknown milestone")
	}

	// 6. Clear cutoff.
	cleared, err := ClearCutoff(ctx, storePath, nil)
	if err != nil || !cleared {
		t.Fatalf("ClearCutoff = %v err=%v", cleared, err)
	}
	st, err = ReadCutoff(ctx, storePath)
	if err != nil || st.Cutoff != nil {
		t.Fatalf("after clear ReadCutoff = %+v err=%v", st, err)
	}
}
