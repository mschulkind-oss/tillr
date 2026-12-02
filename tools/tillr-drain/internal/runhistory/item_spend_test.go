package runhistory

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestReadItemSpendsSplitsParentAndChild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openRunHistoryTestStore(t)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, q := range []string{
			`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,usage_tokens,usage_cost_usd,child_runs,child_tokens,child_cost_usd,parent_read_calls,parent_search_bash_calls)
			 VALUES('r1','item-a','l','b','exited',1,2,1000,2.0,2,300,0.5,4,7)`,
			`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,usage_tokens,usage_cost_usd,child_runs,child_tokens,child_cost_usd,parent_read_calls,parent_search_bash_calls)
			 VALUES('r2','item-a','l','b','exited',3,4,100,0.25,0,NULL,NULL,1,2)`,
			`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at) VALUES('r3','item-b','l','b','exited',1,2)`,
		} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		got, err := ReadItemSpends(r, []string{"item-a", "item-b", "item-none"})
		if err != nil {
			return err
		}
		a := got["item-a"]
		if a == nil || a.Runs != 2 || *a.Tokens != 1100 || *a.CostUSD != 2.25 || *a.ParentTokens != 800 || *a.ParentCostUSD != 1.75 ||
			*a.ChildRuns != 2 || *a.ChildTokens != 300 || *a.ChildCostUSD != 0.5 || *a.ParentReadCalls != 5 || *a.ParentSearchBashCalls != 9 {
			t.Fatalf("item-a: %+v", a)
		}
		b := got["item-b"]
		if b == nil || b.Runs != 1 || b.Tokens != nil || b.CostUSD != nil || b.ParentTokens != nil || b.ChildRuns != nil || b.ParentReadCalls != nil {
			t.Fatalf("an unreported run must stay nil, not zero: %+v", b)
		}
		if _, ok := got["item-none"]; ok {
			t.Fatal("an item with no run has no spend")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReadItemSpendsOnMinimalRunsTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openRunHistoryTestStore(t)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, q := range []string{
			`DROP TABLE runs`,
			`CREATE TABLE runs(run_id TEXT PRIMARY KEY, item_id TEXT, usage_tokens INTEGER)`,
			`INSERT INTO runs VALUES('r1','item-a',50)`,
		} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		got, err := ReadItemSpends(r, []string{"item-a"})
		if err != nil {
			return err
		}
		a := got["item-a"]
		if a == nil || *a.Tokens != 50 || *a.ParentTokens != 50 || a.CostUSD != nil || a.ChildRuns != nil || a.ChildTokens != nil {
			t.Fatalf("minimal runs table: %+v", a)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
