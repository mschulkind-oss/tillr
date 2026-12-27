package planner

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

// openItemFactsStore builds items covering each field the narrow item facts read: express by
// flag and by ID class, generated repairs, trunk repair, roadmap file, milestone, unranked rows,
// and terminal states.
func openItemFactsStore(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tillr.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		for _, row := range []struct {
			id, state, rank, milestone, intake, repair, roadmap, allowed string
			express, trunk                                               bool
		}{
			{id: "item-alpha", state: "in-queue", rank: "a0", milestone: "Milestone 1: Foundations", intake: "operator", allowed: `["internal/a"]`},
			{id: "item-idea-beta", state: "in-queue", rank: "b0", intake: "idea"},
			{id: "defect-gamma", state: "in-queue", rank: "c0", milestone: "Milestone 2: Active consumers", intake: "generated", repair: "defect", roadmap: "roadmap/active.md", allowed: `["x"]`},
			{id: "fixer-main-delta", state: "in-queue", intake: "generated", repair: "trunk-fixer", trunk: true},
			{id: "item-express-epsilon", state: "in-queue", rank: "d0", intake: "operator", express: true},
			{id: "item-closed-zeta", state: "closed", rank: "z0", intake: "operator", roadmap: "roadmap/active.md"},
			{id: "item-landed-eta", state: "landed", rank: "e0", intake: "operator"},
			{id: "item-plain-theta", state: "in-queue", rank: "c5", milestone: "Milestone 2: Active consumers"},
		} {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, seat, rank, express, intake_source, repair_kind, trunk_repair, roadmap_file, roadmap_milestone, design_doc, allowed_paths, updated_at)
				VALUES (?, ?, ?, 'build', ?, ?, ?, ?, ?, ?, ?, 'docs/design/facts.md', ?, 1)`,
				row.id, row.id, "in-queue", row.rank, row.express, row.intake, row.repair, row.trunk, row.roadmap, row.milestone, row.allowed); err != nil {
				return err
			}
			if row.state != "in-queue" {
				if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, row.state, row.id); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return st
}

func writeReleaseCutoffForTest(t *testing.T, st *store.Store, cutoff heavy.MilestoneCutoff) {
	t.Helper()
	raw, err := json.Marshal(cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS drain_runtime_config (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, source TEXT NOT NULL, updated_at TEXT NOT NULL, updated_by TEXT NOT NULL)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT OR REPLACE INTO drain_runtime_config (key, value_json, source, updated_at, updated_by) VALUES (?, ?, 'operator', '2026-12-07T00:00:00Z', 'test')`, heavy.CutoffKey, string(raw))
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestItemFactsMatchFullReadOnPlannerFields(t *testing.T) {
	st := openItemFactsStore(t)
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		full, err := readItems(r)
		if err != nil {
			return err
		}
		facts, err := readItemFacts(r, "")
		if err != nil {
			return err
		}
		if len(facts) != len(full) || len(full) != 8 {
			t.Fatalf("facts = %d rows, full = %d rows, want 8 each", len(facts), len(full))
		}
		for i, want := range full {
			got := facts[i]
			if got.ItemID != want.ItemID || got.Kind != want.Kind || got.IntakeSource != want.IntakeSource ||
				got.RepairKind != want.RepairKind || got.TrunkRepair != want.TrunkRepair || got.RoadmapFile != want.RoadmapFile ||
				got.State != want.State || got.Rank != want.Rank || got.Express != want.Express ||
				got.StoredExpress != want.StoredExpress || got.DesignDoc != want.DesignDoc {
				t.Errorf("row %d differs:\n facts %+v\n full  %+v", i, got, want)
			}
		}
		byID, err := readItemFacts(r, "WHERE item_id = ? ", "defect-gamma")
		if err != nil {
			return err
		}
		if len(byID) != 1 || byID[0].ItemID != "defect-gamma" || byID[0].RepairKind != "defect" {
			t.Errorf("by-ID facts = %+v, want the defect-gamma row", byID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMilestoneCutoffHoldsMatchFullReadPredicate(t *testing.T) {
	for name, cutoff := range map[string]heavy.MilestoneCutoff{
		"rank":      {Target: "c0", Kind: "rank", Rank: "c0"},
		"milestone": {Target: "Milestone 1: Foundations", Kind: "milestone", Milestone: "Milestone 1: Foundations"},
	} {
		t.Run(name, func(t *testing.T) {
			st := openItemFactsStore(t)
			writeReleaseCutoffForTest(t, st, cutoff)
			if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
				var state heavy.CutoffState
				if err := heavy.ReadCutoffFromReader(r, &state); err != nil {
					return err
				}
				full, err := readItems(r)
				if err != nil {
					return err
				}
				admitted, err := MilestoneAdmittedSet(r, state.Cutoff)
				if err != nil {
					return err
				}
				wantBelow := map[string]bool{}
				for _, it := range full {
					if !admitted[it.ItemID] && MilestoneCutoffHold(state.Cutoff, it) != "" {
						wantBelow[it.ItemID] = true
					}
				}
				if len(wantBelow) == 0 || len(wantBelow) == len(full) {
					t.Fatalf("fixture holds %d of %d items; want a partial hold", len(wantBelow), len(full))
				}
				gotBelow, active, err := BelowMilestoneCutoffIDs(r)
				if err != nil {
					return err
				}
				if !active || !reflect.DeepEqual(gotBelow, wantBelow) {
					t.Errorf("BelowMilestoneCutoffIDs = %v (active %v), want %v", gotBelow, active, wantBelow)
				}
				for _, it := range full {
					want := heldBehindCutoffSnapshot(state.Cutoff, admitted, it)
					got, err := HeldBehindMilestoneCutoffByID(r, it.ItemID)
					if err != nil {
						return err
					}
					if got != want {
						t.Errorf("HeldBehindMilestoneCutoffByID(%s) = %q, want %q", it.ItemID, got, want)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestMilestoneCutoffHoldsDoNotDecodeClosedItemFence(t *testing.T) {
	st := openItemFactsStore(t)
	writeReleaseCutoffForTest(t, st, heavy.MilestoneCutoff{Target: "c0", Kind: "rank", Rank: "c0"})
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths = '{not json' WHERE item_id = 'item-closed-zeta'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		if _, err := readItems(r); err == nil {
			t.Fatal("full read accepted the malformed fence; the fixture no longer exercises the decode")
		}
		below, active, err := BelowMilestoneCutoffIDs(r)
		if err != nil {
			return err
		}
		if !active || !below["item-closed-zeta"] {
			t.Errorf("BelowMilestoneCutoffIDs = %v (active %v), want the closed rank z0 held", below, active)
		}
		reason, err := HeldBehindMilestoneCutoffByID(r, "item-closed-zeta")
		if err != nil {
			return err
		}
		if reason == "" {
			t.Errorf("HeldBehindMilestoneCutoffByID(item-closed-zeta) is empty, want a hold")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
