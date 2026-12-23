package main

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// efficiencyRun is one run row the engine attributes. Tokens and cost keep NULL distinct
// from zero: a nil pointer is "not reported", never a zero.
type efficiencyRun struct {
	RunID     string
	ItemID    string
	Seat      string
	State     string
	EndCause  string
	StartedAt int64
	Finished  int64
	Tokens    *int64
	Cost      *float64
	InWindow  bool // started_at in [from, to): the attributed set (D-EF4)
	NotApp    bool // run.finish marked spend_status not-applicable (step 7)
}

type efficiencyLanding struct {
	Item   string
	Ts     int64
	Result string
}

// efficiencyCapacity is the resolved lane denominator and where it came from.
type efficiencyCapacity struct {
	Lanes   *int   `json:"configured_lane_capacity"`
	Source  string `json:"capacity_source"`
	Changed bool   `json:"capacity_changed_in_window"`
}

// efficiencyRuns is the deduplicated run set the metrics read, plus the landing events.
type efficiencyData struct {
	runs      []efficiencyRun
	landings  []efficiencyLanding // window landings, ts-ordered
	prevLand  map[string]int64    // latest landed ts strictly before from, per item
	build     map[string][]efficiencyRun
	capacity  efficiencyCapacity
	hasFinIdx bool
}

// readEfficiencyData runs the index-backed queries (D-EF2 steps 1-6).
func readEfficiencyData(r *store.Reader, w efficiencyWindow, nowMs int64) (efficiencyData, error) {
	var d efficiencyData
	d.prevLand = map[string]int64{}
	d.build = map[string][]efficiencyRun{}

	// Step 1: landing events in the window, index idx_events_kind_ts.
	rows, err := r.Query(efficiencyLandingSQL, w.FromMs, w.ToMs)
	if err != nil {
		return d, err
	}
	for rows.Next() {
		var ts int64
		var item, result *string
		if err := rows.Scan(&ts, &item, &result); err != nil {
			rows.Close()
			return d, err
		}
		id := ""
		if item != nil {
			id = *item
		}
		d.landings = append(d.landings, efficiencyLanding{Item: id, Ts: ts, Result: deref(result)})
	}
	if err := rows.Close(); err != nil {
		return d, err
	}

	// Step 2a/2b/3: runs, deduplicated by run_id.
	seat, endCause, tokens, cost := runColumns(r)
	base := efficiencyRunsSQL(seat, endCause, tokens, cost, "")
	idx, err := hasIndex(r, "runs_finished_at")
	if err != nil {
		return d, err
	}
	d.hasFinIdx = idx
	seen := map[string]bool{}
	add := func(q string, args ...any) error {
		rs, err := r.Query(q, args...)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var run efficiencyRun
			var c *float64
			var tk *int64
			if err := rs.Scan(&run.RunID, &run.ItemID, &run.Seat, &run.State, &run.EndCause, &run.StartedAt, &run.Finished, &tk, &c); err != nil {
				return err
			}
			run.Tokens = tk
			run.Cost = c
			if seen[run.RunID] {
				continue
			}
			seen[run.RunID] = true
			run.InWindow = run.StartedAt >= w.FromMs && run.StartedAt < w.ToMs
			d.runs = append(d.runs, run)
		}
		return rs.Err()
	}
	if err := add(base+efficiencyWindowStartWhere, w.FromMs, w.ToMs); err != nil {
		return d, err
	}
	if err := add(base+efficiencyStraddleWhere(idx), w.FromMs, w.FromMs); err != nil {
		return d, err
	}
	if err := add(base+efficiencyLiveWhere, w.ToMs); err != nil {
		return d, err
	}

	// Step 7: runs whose spend is not applicable (command backends), so NULL usage there is
	// not counted as unreported.
	if err := markNotApplicable(r, d.runs); err != nil {
		return d, err
	}

	// Step 4 and 5: build runs and prior landing watermarks for landed items.
	landed := landedItems(d.landings)
	if len(landed) > 0 {
		if err := readBuildRuns(r, landed, seat, endCause, tokens, cost, d.build); err != nil {
			return d, err
		}
		if err := readPriorLandings(r, landed, w.FromMs, d.prevLand); err != nil {
			return d, err
		}
	}

	// Step 6: configured capacity.
	d.capacity, err = readCapacity(r, w)
	return d, err
}

// markNotApplicable flags in-window runs with a NULL usage column that a run.finish event
// marks not-applicable, via the events primary key lookup in chunks of 500.
func markNotApplicable(r *store.Reader, runs []efficiencyRun) error {
	var ids []string
	idx := map[string][]int{}
	for i, run := range runs {
		if run.InWindow && (run.Cost == nil || run.Tokens == nil) {
			if _, ok := idx[run.RunID]; !ok {
				ids = append(ids, run.RunID)
			}
			idx[run.RunID] = append(idx[run.RunID], i)
		}
	}
	return chunkStrings(ids, func(batch []string) error {
		rs, err := r.Query(efficiencyNotApplicableSQL(len(batch)), anyArgs(batch)...)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var id string
			if err := rs.Scan(&id); err != nil {
				return err
			}
			for _, i := range idx[id] {
				runs[i].NotApp = true
			}
		}
		return rs.Err()
	})
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// runColumns projects optional legacy columns as NULL when a store predates them.
func runColumns(r *store.Reader) (seat, endCause, tokens, cost string) {
	have := map[string]bool{}
	rows, err := r.Query(`SELECT name FROM pragma_table_info('runs')`)
	if err == nil {
		for rows.Next() {
			var n string
			if rows.Scan(&n) == nil {
				have[n] = true
			}
		}
		rows.Close()
	}
	col := func(name, expr string) string {
		if have[name] {
			return expr
		}
		return "NULL"
	}
	// seat and end_cause are text the engine compares, so a NULL reads as "".
	text := func(name string) string {
		if have[name] {
			return "COALESCE(" + name + ", '')"
		}
		return "''"
	}
	return text("seat"), text("end_cause"), col("usage_tokens", "usage_tokens"), col("usage_cost_usd", "usage_cost_usd")
}

func hasIndex(r *store.Reader, name string) (bool, error) {
	var n int
	err := r.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, name).Scan(&n)
	return n > 0, err
}

func landedItems(ls []efficiencyLanding) []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range ls {
		if l.Result == "landed" && l.Item != "" && !seen[l.Item] {
			seen[l.Item] = true
			out = append(out, l.Item)
		}
	}
	sort.Strings(out)
	return out
}

// chunkStrings splits ids into batches of at most 500 for IN (...) lists.
func chunkStrings(ids []string, fn func(batch []string) error) error {
	const chunk = 500
	for start := 0; start < len(ids); start += chunk {
		end := start + chunk
		if end > len(ids) {
			end = len(ids)
		}
		if err := fn(ids[start:end]); err != nil {
			return err
		}
	}
	return nil
}

func anyArgs(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// efficiencyLandingSQL is step 1: the landings in [from, to), via idx_events_kind_ts.
const efficiencyLandingSQL = `SELECT ts, COALESCE(NULLIF(object_id, ''), json_extract(payload, '$.item_id')), json_extract(payload, '$.result') FROM events WHERE kind = 'land.landing' AND ts >= ? AND ts < ? ORDER BY ts ASC, seq ASC`

// Shared WHERE clauses and query text. The production readers and the EXPLAIN QUERY PLAN
// tests use these same values, so the plan tests cannot drift from the shipped SQL.
const (
	efficiencyWindowStartWhere  = `WHERE started_at >= ? AND started_at < ?`
	efficiencyLiveWhere         = `WHERE state IN ('staged', 'running', 'stopping') AND started_at < ?`
	efficiencyLatestCapacitySQL = `SELECT payload FROM events WHERE kind = 'drain.capacity' ORDER BY seq DESC LIMIT 1`
	efficiencyWindowCapacitySQL = `SELECT json_extract(payload, '$.lane_cap') FROM events WHERE kind = 'drain.capacity' AND ts >= ? AND ts < ?`
)

// efficiencyRunsSQL projects the run columns (already resolved to expressions by runColumns)
// from runs with the given tail, e.g. a WHERE clause.
func efficiencyRunsSQL(seat, endCause, tokens, cost, tail string) string {
	return `SELECT run_id, COALESCE(item_id, ''), ` + seat + `, state, ` + endCause + `, started_at, finished_at, ` + tokens + `, ` + cost + ` FROM runs ` + tail
}

// efficiencyNotApplicableSQL is the run.finish provenance lookup in markNotApplicable for n
// run ids, served by idx_events_object_kind_seq.
func efficiencyNotApplicableSQL(n int) string {
	return `SELECT DISTINCT object_id FROM events WHERE object_id IN (` + placeholders(n) + `) AND kind = 'run.finish' AND object_type = 'run' AND json_extract(payload, '$.spend_status') = 'not-applicable'`
}

// efficiencyStraddleWhere is step 2b: completed runs that finish after from. The unary +
// on started_at keeps SQLite on runs_finished_at when that index exists; the legacy
// fallback uses runs_started_at. Parameters: from_ms, from_ms.
func efficiencyStraddleWhere(finIdx bool) string {
	if finIdx {
		return `WHERE finished_at > 0 AND finished_at > ? AND +started_at < ?`
	}
	return `WHERE finished_at > 0 AND finished_at > ? AND started_at < ?`
}

// readBuildRuns is step 4: build-seat runs for landed items, via runs_item_started.
func readBuildRuns(r *store.Reader, items []string, seat, endCause, tokens, cost string, out map[string][]efficiencyRun) error {
	if seat == "''" {
		// A store with no seat column has no build attribution to read.
		return nil
	}
	return chunkStrings(items, func(batch []string) error {
		q := efficiencyRunsSQL(seat, endCause, tokens, cost, `WHERE item_id IN (`+placeholders(len(batch))+`) AND seat = 'build' ORDER BY item_id, started_at, run_id`)
		rs, err := r.Query(q, anyArgs(batch)...)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var run efficiencyRun
			var tk *int64
			var c *float64
			if err := rs.Scan(&run.RunID, &run.ItemID, &run.Seat, &run.State, &run.EndCause, &run.StartedAt, &run.Finished, &tk, &c); err != nil {
				return err
			}
			run.Tokens = tk
			run.Cost = c
			out[run.ItemID] = append(out[run.ItemID], run)
		}
		return rs.Err()
	})
}

// efficiencyPriorLandingSQL is step 5's query, served by idx_events_object_kind_seq. The
// ts < from bound is applied in Go so the planner keeps the object index. Only land.landing
// events count: a non-landing event with a result of landed must not move a watermark.
func efficiencyPriorLandingSQL(n int) string {
	return `SELECT object_id, ts, json_extract(payload, '$.result') FROM events WHERE object_id IN (` + placeholders(n) + `) AND kind = 'land.landing' ORDER BY object_id, seq DESC`
}

// readPriorLandings is step 5: the latest landed timestamp before from, per item, via
// idx_events_object_kind_seq.
func readPriorLandings(r *store.Reader, items []string, fromMs int64, prev map[string]int64) error {
	return chunkStrings(items, func(batch []string) error {
		q := efficiencyPriorLandingSQL(len(batch))
		rs, err := r.Query(q, anyArgs(batch)...)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var item string
			var ts int64
			var result *string
			if err := rs.Scan(&item, &ts, &result); err != nil {
				return err
			}
			if ts >= fromMs {
				continue
			}
			if deref(result) == "landed" && ts > prev[item] {
				prev[item] = ts
			}
		}
		return rs.Err()
	})
}

// readCapacity resolves the lane denominator (D-EF3 §3.2): drain_runtime_config, then the
// latest drain.capacity sample, then unrecorded (never a guessed default).
func readCapacity(r *store.Reader, w efficiencyWindow) (efficiencyCapacity, error) {
	var c efficiencyCapacity
	var exists int
	if err := r.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'drain_runtime_config'`).Scan(&exists); err != nil {
		return c, err
	}
	if exists > 0 {
		var raw string
		err := r.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key = 'ordinary_lanes'`).Scan(&raw)
		if err == nil {
			var n int
			if json.Unmarshal([]byte(raw), &n) == nil && n >= 0 {
				c.Lanes = &n
				c.Source = "runtime_config"
			}
		}
	}
	if c.Source == "" {
		var raw *string
		err := r.QueryRow(efficiencyLatestCapacitySQL).Scan(&raw)
		if err == nil && raw != nil {
			var p struct {
				LaneCap *int `json:"lane_cap"`
			}
			if json.Unmarshal([]byte(*raw), &p) == nil && p.LaneCap != nil && *p.LaneCap >= 0 {
				n := *p.LaneCap
				c.Lanes = &n
				c.Source = "telemetry_capacity"
			}
		}
	}
	if c.Source == "" {
		c.Source = "unrecorded"
	}
	// Capacity samples inside the window that disagree with the resolved value.
	rs, err := r.Query(efficiencyWindowCapacitySQL, w.FromMs, w.ToMs)
	if err != nil {
		return c, err
	}
	defer rs.Close()
	for rs.Next() {
		var lc *int
		if err := rs.Scan(&lc); err != nil {
			return c, err
		}
		if lc != nil && (c.Lanes == nil || *lc != *c.Lanes) {
			c.Changed = true
		}
	}
	return c, rs.Err()
}
