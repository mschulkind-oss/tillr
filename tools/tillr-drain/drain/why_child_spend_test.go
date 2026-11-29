package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// TestWhyChildSpendRollupNamesParentAndChildShares: the why row for an item carries its
// runs' total spend with the parent and child shares and the parent's read and non-check
// shell call counts, and an item with no run carries no spend at all.
func TestWhyChildSpendRollupNamesParentAndChildShares(t *testing.T) {
	f, l := passFixture(t, "spent", "idle")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO lanes(lane_id,state) VALUES ('lane-1','idle');
INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,usage_tokens,usage_cost_usd,child_runs,child_tokens,child_cost_usd,parent_read_calls,parent_search_bash_calls)
VALUES ('run-spent','spent','lane-1','claude','exited',1,2,1000,2.5,3,400,0.5,6,9)`)
		return err
	})
	s := openFixture(t, f.storePath)
	defer s.Close()
	err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		answer, err := Why(r, Pass{}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		seen := 0
		for _, row := range answer.Rows {
			switch row.ItemID {
			case "spent":
				seen++
				sp := row.Spend
				if sp == nil || sp.Runs != 1 || *sp.Tokens != 1000 || *sp.CostUSD != 2.5 || *sp.ParentTokens != 600 || *sp.ParentCostUSD != 2.0 ||
					*sp.ChildRuns != 3 || *sp.ChildTokens != 400 || *sp.ChildCostUSD != 0.5 || *sp.ParentReadCalls != 6 || *sp.ParentSearchBashCalls != 9 {
					t.Fatalf("spend: %+v", sp)
				}
			case "idle":
				seen++
				if row.Spend != nil {
					t.Fatalf("an item with no run has no spend: %+v", row.Spend)
				}
			}
		}
		if seen != 2 {
			t.Fatalf("rows seen = %d, want 2", seen)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
