package runhistory

import (
	"database/sql"
	"encoding/json"

	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/store"
)

// ItemSpend is what an item's runs spent, with the parent sessions' share kept apart from
// their child sessions' share. Tokens and CostUSD are the totals (parent plus known child),
// the same figures the runs table holds in usage_tokens and usage_cost_usd. Every figure is
// nil when no run of the item reported it, because a sum of nothing is not a zero.
type ItemSpend struct {
	CostUnreported        int      `json:"cost_unreported"`
	TokensUnreported      int      `json:"tokens_unreported"`
	Runs                  int      `json:"runs"`
	Tokens                *int64   `json:"tokens"`
	CostUSD               *float64 `json:"cost_usd"`
	ParentTokens          *int64   `json:"parent_tokens"`
	ParentCostUSD         *float64 `json:"parent_cost_usd"`
	ChildRuns             *int64   `json:"child_runs"`
	ChildTokens           *int64   `json:"child_tokens"`
	ChildCostUSD          *float64 `json:"child_cost_usd"`
	ParentReadCalls       *int64   `json:"parent_read_calls"`
	ParentSearchBashCalls *int64   `json:"parent_search_bash_calls"`
}

// ReadItemSpends totals the runs of each named item in one query. A store written before a
// column existed (the child rollup, or the spend itself) reads that column as NULL rather
// than failing, so a minimal fixture answers with what it has. Items with no run are absent.
func ReadItemSpends(r *store.Reader, itemIDs []string) (map[string]*ItemSpend, error) {
	out := map[string]*ItemSpend{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	hasRuns, err := TableExists(r, "runs")
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	if !hasRuns {
		return out, nil
	}
	have := map[string]bool{}
	cols, err := r.Query(`SELECT name FROM pragma_table_info('runs')`)
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	for cols.Next() {
		var name string
		if err := cols.Scan(&name); err != nil {
			cols.Close()
			return nil, storelog.ReadFailure(err)
		}
		have[name] = true
	}
	cols.Close()
	if !have["item_id"] {
		return out, nil
	}
	col := func(name string) string {
		if have[name] {
			return name
		}
		return "NULL"
	}
	// The parent's share is the total less the child's, only on a run whose total is known.
	query := `SELECT item_id, COUNT(*),
 SUM(CASE WHEN ` + col("usage_cost_usd") + ` IS NULL AND COALESCE(` + col("backend") + `,'') != 'command' THEN 1 ELSE 0 END),
 SUM(CASE WHEN ` + col("usage_tokens") + ` IS NULL AND COALESCE(` + col("backend") + `,'') != 'command' THEN 1 ELSE 0 END),
 SUM(` + col("usage_tokens") + `), SUM(` + col("usage_cost_usd") + `),
 SUM(CASE WHEN ` + col("usage_tokens") + ` IS NOT NULL THEN ` + col("usage_tokens") + ` - COALESCE(` + col("child_tokens") + `, 0) END),
 SUM(CASE WHEN ` + col("usage_cost_usd") + ` IS NOT NULL THEN ` + col("usage_cost_usd") + ` - COALESCE(` + col("child_cost_usd") + `, 0) END),
 SUM(` + col("child_runs") + `), SUM(` + col("child_tokens") + `), SUM(` + col("child_cost_usd") + `),
 SUM(` + col("parent_read_calls") + `), SUM(` + col("parent_search_bash_calls") + `)
 FROM runs WHERE item_id IN (SELECT value FROM json_each(?)) GROUP BY item_id`
	ids, err := json.Marshal(itemIDs)
	if err != nil {
		return nil, err
	}
	rows, err := r.Query(query, string(ids))
	if err != nil {
		return nil, storelog.ReadFailure(err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id                              string
			s                               ItemSpend
			tokens, parentTokens, childRuns sql.NullInt64
			childTokens, reads, search      sql.NullInt64
			cost, parentCost, childCost     sql.NullFloat64
		)
		if err := rows.Scan(&id, &s.Runs, &s.CostUnreported, &s.TokensUnreported, &tokens, &cost, &parentTokens, &parentCost, &childRuns, &childTokens, &childCost, &reads, &search); err != nil {
			return nil, storelog.ReadFailure(err)
		}
		i64 := func(n sql.NullInt64) *int64 {
			if !n.Valid {
				return nil
			}
			v := n.Int64
			return &v
		}
		f64 := func(n sql.NullFloat64) *float64 {
			if !n.Valid {
				return nil
			}
			v := n.Float64
			return &v
		}
		s.Tokens, s.CostUSD = i64(tokens), f64(cost)
		s.ParentTokens, s.ParentCostUSD = i64(parentTokens), f64(parentCost)
		s.ChildRuns, s.ChildTokens, s.ChildCostUSD = i64(childRuns), i64(childTokens), f64(childCost)
		s.ParentReadCalls, s.ParentSearchBashCalls = i64(reads), i64(search)
		out[id] = &s
	}
	if err := rows.Err(); err != nil {
		return nil, storelog.ReadFailure(err)
	}
	return out, nil
}
