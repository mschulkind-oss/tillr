package heavy

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestReadCutoffRefreshesMilestoneToLastOpenRankedMember(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	const milestone = "Milestone 2: Active consumers"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE items(
			item_id TEXT PRIMARY KEY, title TEXT NOT NULL, state TEXT NOT NULL,
			updated_at INTEGER NOT NULL, rank TEXT NOT NULL, roadmap_milestone TEXT NOT NULL
		)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE drain_runtime_config(
			key TEXT PRIMARY KEY, value_json TEXT NOT NULL, source TEXT NOT NULL,
			updated_at TEXT NOT NULL, updated_by TEXT NOT NULL
		)`); err != nil {
			return err
		}
		for _, row := range []struct {
			id, state, rank string
		}{
			{"item-open-first", "in-queue", "r-00070"},
			{"item-open-boundary", "blocked", "r-00080"},
			{"item-legacy-open", "in-queue", "z0000000"},
			{"item-closed-boundary", "closed", "r-00090"},
			{"item-landed-boundary", "landed", "r-00100"},
			{"item-resolved-boundary", "resolved-elsewhere", "r-00110"},
		} {
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,rank,roadmap_milestone) VALUES(?,?,?,?,?,?)`,
				row.id, row.id, row.state, 1, row.rank, milestone); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by) VALUES(?,?,?,?,?)`,
			CutoffKey,
			`{"target":"Milestone 2","kind":"milestone","rank":"r-00090","item_id":"item-closed-boundary","milestone":"`+milestone+`"}`,
			"operator", "1", "owner")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	state, err := ReadCutoff(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	if state.Cutoff == nil {
		t.Fatal("cutoff is nil")
	}
	if state.Cutoff.ItemID != "item-open-boundary" || state.Cutoff.Rank != "r-00080" {
		t.Fatalf("refreshed cutoff = %+v, want item-open-boundary at r-00080", state.Cutoff)
	}
}
