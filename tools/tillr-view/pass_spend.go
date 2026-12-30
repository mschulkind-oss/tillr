package main

import (
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

type passSpend struct {
	CostUSD          float64 `json:"cost_usd"`
	Tokens           int64   `json:"tokens"`
	Runs             int     `json:"runs"`
	Unreported       int     `json:"unreported"`
	TokensUnreported int     `json:"tokens_unreported"`
	CostUnreported   int     `json:"cost_unreported"`
	// Totals above include the child sessions' known spend. ParentTokens and ParentCostUSD
	// are the parent sessions' share of them, ChildRuns, ChildTokens and ChildCostUSD the
	// children's, and the call counts are the parent sessions' own `read` calls and
	// non-check shell calls. A run that reported none of a figure adds nothing to it.
	ParentTokens          int64   `json:"parent_tokens"`
	ParentCostUSD         float64 `json:"parent_cost_usd"`
	ChildRuns             int64   `json:"child_runs"`
	ChildTokens           int64   `json:"child_tokens"`
	ChildCostUSD          float64 `json:"child_cost_usd"`
	ParentReadCalls       int64   `json:"parent_read_calls"`
	ParentSearchBashCalls int64   `json:"parent_search_bash_calls"`
}

func (s passSpend) String() string {
	qualifier := ""
	if s.TokensUnreported > 0 || s.CostUnreported > 0 {
		qualifier = "lower bound: "
	}
	cost, tokens := fmt.Sprintf("$%f", s.CostUSD), fmt.Sprintf("%d tokens", s.Tokens)
	parentCost, parentTokens := fmt.Sprintf("$%f", s.ParentCostUSD), fmt.Sprintf("%d tokens", s.ParentTokens)
	if s.Runs > 0 && s.CostUnreported == s.Runs {
		cost, parentCost = "cost unknown", "cost unknown"
	}
	if s.Runs > 0 && s.TokensUnreported == s.Runs {
		tokens, parentTokens = "tokens unknown", "tokens unknown"
	}
	if s.Unreported == s.Runs {
		qualifier = ""
	}
	return fmt.Sprintf("%s%s, %s; %d unreported run(s); %d token-unreported, %d cost-unreported; parent %s %s, %d child run(s) %d tokens $%f; parent calls: %d read, %d non-check shell", qualifier, cost, tokens, s.Unreported, s.TokensUnreported, s.CostUnreported, parentTokens, parentCost, s.ChildRuns, s.ChildTokens, s.ChildCostUSD, s.ParentReadCalls, s.ParentSearchBashCalls)
}

func readPassSpend(r *store.Reader, decisions []passDecision) (*passSpend, *passSpend, error) {
	exists, err := hasTable(r, "drain_pass_spend")
	if err != nil || !exists {
		return nil, nil, err
	}
	ids := map[string]bool{}
	var args []any
	var marks []string
	for _, d := range decisions {
		if d.passID != "" && !ids[d.passID] {
			ids[d.passID] = true
			args = append(args, d.passID)
			marks = append(marks, "?")
		}
	}
	if len(args) == 0 {
		return nil, nil, nil
	}
	// The child rollup lives on the runs row, not in the pass snapshot: a store or fixture
	// written before those columns existed reads them as NULL.
	have := map[string]bool{}
	cols, err := r.Query(`SELECT name FROM pragma_table_info('runs')`)
	if err != nil {
		return nil, nil, err
	}
	for cols.Next() {
		var name string
		if err := cols.Scan(&name); err != nil {
			cols.Close()
			return nil, nil, err
		}
		have[name] = true
	}
	cols.Close()
	col := func(name string) string {
		if have[name] {
			return "rr." + name
		}
		return "NULL"
	}
	// A pass keeps a historical usage snapshot. Only an explicit correction of
	// that run's exact pair invalidates it; later resumes or other changed usage
	// must not reprice history. The event kind is owned by tillr-run.
	rows, err := r.Query(`WITH attributed AS (
 SELECT p.*, EXISTS (SELECT 1 FROM events e WHERE e.kind='run.usage.copied'
  AND e.object_type='run' AND e.object_id=p.run_id
  AND json_extract(e.payload,'$.tokens')=p.usage_tokens
  AND json_extract(e.payload,'$.cost_usd')=p.usage_cost_usd) AS copied,
  `+col("child_runs")+` AS c_runs, `+col("child_tokens")+` AS c_tokens, `+col("child_cost_usd")+` AS c_cost,
  `+col("parent_read_calls")+` AS p_reads, `+col("parent_search_bash_calls")+` AS p_search
 FROM drain_pass_spend p LEFT JOIN runs rr ON rr.run_id=p.run_id WHERE p.pass_id IN (`+strings.Join(marks, ",")+`)
 ), measured AS (
 SELECT carried_over, CASE WHEN copied THEN NULL ELSE usage_tokens END AS usage_tokens,
  CASE WHEN copied THEN NULL ELSE usage_cost_usd END AS usage_cost_usd,
  CASE WHEN copied THEN NULL ELSE c_runs END AS c_runs, CASE WHEN copied THEN NULL ELSE c_tokens END AS c_tokens,
  CASE WHEN copied THEN NULL ELSE c_cost END AS c_cost, CASE WHEN copied THEN NULL ELSE p_reads END AS p_reads,
  CASE WHEN copied THEN NULL ELSE p_search END AS p_search FROM attributed
 ) SELECT carried_over,COALESCE(SUM(usage_cost_usd),0),COALESCE(SUM(usage_tokens),0),COUNT(*),
 SUM(usage_cost_usd IS NULL AND usage_tokens IS NULL), SUM(usage_tokens IS NULL), SUM(usage_cost_usd IS NULL),
 COALESCE(SUM(CASE WHEN usage_tokens IS NOT NULL THEN usage_tokens-COALESCE(c_tokens,0) END),0),
 COALESCE(SUM(CASE WHEN usage_cost_usd IS NOT NULL THEN usage_cost_usd-COALESCE(c_cost,0) END),0),
 COALESCE(SUM(c_runs),0), COALESCE(SUM(c_tokens),0), COALESCE(SUM(c_cost),0), COALESCE(SUM(p_reads),0), COALESCE(SUM(p_search),0)
 FROM measured GROUP BY carried_over`, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	started, carried := &passSpend{}, &passSpend{}
	seen := false
	for rows.Next() {
		var sum passSpend
		var carry bool
		if err := rows.Scan(&carry, &sum.CostUSD, &sum.Tokens, &sum.Runs, &sum.Unreported, &sum.TokensUnreported, &sum.CostUnreported,
			&sum.ParentTokens, &sum.ParentCostUSD, &sum.ChildRuns, &sum.ChildTokens, &sum.ChildCostUSD, &sum.ParentReadCalls, &sum.ParentSearchBashCalls); err != nil {
			return nil, nil, err
		}
		seen = true
		if carry {
			*carried = sum
		} else {
			*started = sum
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if !seen {
		return nil, nil, nil
	}
	return started, carried, nil
}
