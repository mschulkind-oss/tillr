package store

import (
	"database/sql/driver"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// QueryPressureStatement is one normalized SQL skeleton and a representative set of
// bound values from a captured test operation.
type QueryPressureStatement struct {
	SQL        string
	Executions int64
	Rows       int64
	Args       []any
}

// QueryPressureSnapshot is the deterministic part of one captured operation: statement
// multiplicity and the store's result-row counters. It intentionally excludes wall time.
type QueryPressureSnapshot struct {
	Statements []QueryPressureStatement
	Queries    int64
	Rows       int64
}

// QueryPressurePlan is one EXPLAIN QUERY PLAN row for a captured statement.
type QueryPressurePlan struct {
	SQL              string
	ID, Parent, Used int
	Detail           string
}

// QueryPressureCapture records store statements while a structural pressure test runs.
// Only one process-wide capture may be active; Stop is idempotent.
type QueryPressureCapture struct {
	mu            sync.Mutex
	active        atomic.Bool
	queries, rows int64
	statements    map[string]*QueryPressureStatement
}

var activeQueryPressure atomic.Pointer[QueryPressureCapture]

func StartQueryPressureCapture() *QueryPressureCapture {
	c := &QueryPressureCapture{
		queries: SQLQueriesIssued(), rows: SQLRowsRead(),
		statements: map[string]*QueryPressureStatement{},
	}
	if previous := activeQueryPressure.Swap(c); previous != nil {
		previous.active.Store(false)
	}
	c.active.Store(true)
	return c
}

func (c *QueryPressureCapture) Stop() QueryPressureSnapshot {
	if c == nil {
		return QueryPressureSnapshot{}
	}
	if c.active.CompareAndSwap(true, false) {
		activeQueryPressure.CompareAndSwap(c, nil)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := QueryPressureSnapshot{
		Queries: SQLQueriesIssued() - c.queries,
		Rows:    SQLRowsRead() - c.rows,
	}
	for _, stmt := range c.statements {
		copy := *stmt
		copy.Args = append([]any(nil), stmt.Args...)
		out.Statements = append(out.Statements, copy)
	}
	sort.Slice(out.Statements, func(i, j int) bool { return out.Statements[i].SQL < out.Statements[j].SQL })
	return out
}

func recordQueryPressure(query string, args []driver.NamedValue) {
	c := activeQueryPressure.Load()
	if c == nil || !c.active.Load() {
		return
	}
	skeleton := normalizeSQLSkeleton(query)
	if skeleton == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if stmt := c.statements[skeleton]; stmt != nil {
		stmt.Executions++
		return
	}
	values := make([]any, len(args))
	for i := range args {
		values[i] = args[i].Value
	}
	c.statements[skeleton] = &QueryPressureStatement{SQL: strings.TrimSpace(query), Executions: 1, Args: values}
}

func recordQueryPressureRow(query string) {
	c := activeQueryPressure.Load()
	if c == nil || !c.active.Load() {
		return
	}
	skeleton := normalizeSQLSkeleton(query)
	c.mu.Lock()
	defer c.mu.Unlock()
	if stmt := c.statements[skeleton]; stmt != nil {
		stmt.Rows++
	}
}

func normalizeSQLSkeleton(raw string) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	return strings.ToLower(strings.Join(fields, " "))
}

// ExplainQueryPlans executes EXPLAIN QUERY PLAN for every captured DQL or DML statement.
// Transaction-control and PRAGMA statements remain in the distinct capture but cannot be
// explained as query plans.
func ExplainQueryPlans(r *Reader, snapshot QueryPressureSnapshot) ([]QueryPressurePlan, error) {
	var plans []QueryPressurePlan
	for _, stmt := range snapshot.Statements {
		q := strings.TrimSpace(stmt.SQL)
		upper := strings.ToUpper(q)
		explainable := false
		for _, prefix := range []string{"SELECT ", "WITH ", "INSERT ", "UPDATE ", "DELETE ", "REPLACE "} {
			explainable = explainable || strings.HasPrefix(upper, prefix)
		}
		if !explainable {
			continue
		}
		rows, err := r.Query(`EXPLAIN QUERY PLAN `+q, stmt.Args...)
		if err != nil {
			return nil, fmt.Errorf("explain %s: %w", q, err)
		}
		for rows.Next() {
			var plan QueryPressurePlan
			plan.SQL = normalizeSQLSkeleton(q)
			if err := rows.Scan(&plan.ID, &plan.Parent, &plan.Used, &plan.Detail); err != nil {
				rows.Close()
				return nil, err
			}
			plans = append(plans, plan)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return plans, nil
}

func (p QueryPressurePlan) FullScan() bool {
	return strings.HasPrefix(strings.ToUpper(strings.TrimSpace(p.Detail)), "SCAN ")
}

// NormalizeSQL is exported for N+1 tests that want to compare statement shapes made
// outside the active capture.
func NormalizeSQL(raw string) string { return normalizeSQLSkeleton(raw) }
