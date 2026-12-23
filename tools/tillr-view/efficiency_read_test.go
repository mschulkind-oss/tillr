package main

import (
	"bytes"
	"context"
	"database/sql"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/schema/ddl"
	"github.com/mschulkind-oss/tillr/store"
)

const effHour = int64(3_600_000)

// effBaseMs is 2026-01-01T00:00Z in Unix milliseconds; fixture times are offsets from it.
func effBaseMs() int64 {
	return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
}

// effFixture opens a migrated store with the RunDDL schema and the drain-owned run
// indexes the efficiency plans rely on. It returns the path and a write handle.
func effFixture(t *testing.T) (string, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(ddl.RunDDL); err != nil {
		t.Fatalf("run DDL: %v", err)
	}
	for _, q := range []string{
		`CREATE INDEX IF NOT EXISTS runs_item_started ON runs (item_id, started_at)`,
		`CREATE INDEX IF NOT EXISTS runs_live ON runs (state, run_id, item_id, lane_id) WHERE state IN ('staged', 'running', 'stopping')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return path, db
}

// effInsertRun writes one run row. finished == 0 marks a run still in flight.
func effInsertRun(t *testing.T, db *sql.DB, id, item, seat, state string, started, finished int64) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, seat, started_at, finished_at, usage_tokens, usage_cost_usd)
		VALUES (?, ?, 'lane-1', 'pi', ?, ?, ?, ?, 10, 0.1)`, id, item, state, seat, started, finished)
	if err != nil {
		t.Fatal(err)
	}
}

// effLanding writes one land.landing event for item at ts.
func effLanding(t *testing.T, db *sql.DB, item string, ts int64) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, 'land.landing', 'item', ?, '{"result":"landed"}')`, ts, item)
	if err != nil {
		t.Fatal(err)
	}
}

// effWindow is [10h, 20h) with the fixture base as the origin.
func effWindow(t *testing.T) efficiencyWindow {
	t.Helper()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	w, err := resolveEfficiencyWindow(efficiencyWindowInput{
		Since: base.Add(10 * time.Hour).Format(time.RFC3339),
		Until: base.Add(20 * time.Hour).Format(time.RFC3339),
		Top:   5,
	}, base.Add(20*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestResolveEfficiencyWindow(t *testing.T) {
	now := time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		in   efficiencyWindowInput
		ok   bool
	}{
		{"default 24h", efficiencyWindowInput{Top: 5}, true},
		{"7d", efficiencyWindowInput{Window: "7d", Top: 5}, true},
		{"2d12h", efficiencyWindowInput{Window: "2d12h", Top: 5}, true},
		{"zero rejected", efficiencyWindowInput{Window: "0h", Top: 5}, false},
		{"malformed rejected", efficiencyWindowInput{Window: "abc", Top: 5}, false},
		{"window with since rejected", efficiencyWindowInput{Window: "1h", Since: "2026-01-01T00:00:00Z", Top: 5}, false},
		{"until without since rejected", efficiencyWindowInput{Until: "2026-01-01T00:00:00Z", Top: 5}, false},
		{"since >= until rejected", efficiencyWindowInput{Since: "2026-01-01T00:00:00Z", Until: "2026-01-01T00:00:00Z", Top: 5}, false},
		{"bad bucket rejected", efficiencyWindowInput{Window: "1h", Bucket: "2h", Top: 5}, false},
		{"top 0 rejected", efficiencyWindowInput{Window: "1h", Top: 0}, false},
		{"top 51 rejected", efficiencyWindowInput{Window: "1h", Top: 51}, false},
		{"too many buckets", efficiencyWindowInput{Window: "720d", Bucket: "1h", Top: 5}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := resolveEfficiencyWindow(c.in, now)
			if (err == nil) != c.ok {
				t.Fatalf("err = %v, want ok=%v", err, c.ok)
			}
		})
	}
}

func TestResolveEfficiencyWindowBucketsClampAndAlign(t *testing.T) {
	// [10:30Z, 13:00Z) with 1h buckets: aligned to the UTC hour and clamped at both edges.
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	w, err := resolveEfficiencyWindow(efficiencyWindowInput{
		Since:  base.Add(10*time.Hour + 30*time.Minute).Format(time.RFC3339),
		Until:  base.Add(13 * time.Hour).Format(time.RFC3339),
		Bucket: "1h", Top: 5,
	}, base.Add(20*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Buckets) != 3 {
		t.Fatalf("buckets = %d, want 3", len(w.Buckets))
	}
	first := w.Buckets[0]
	if first.FromMs != w.FromMs || first.ToMs != base.Add(11*time.Hour).UnixMilli() || !first.Partial {
		t.Fatalf("first bucket %+v not clamped to the window start", first)
	}
	last := w.Buckets[2]
	if last.ToMs != w.ToMs || last.FromMs != base.Add(12*time.Hour).UnixMilli() {
		t.Fatalf("last bucket %+v not aligned to the hour and clamped at the window end", last)
	}
}

func TestResolveEfficiencyWindowBucketCapIs720(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := base.Add(60 * 24 * time.Hour)
	// Exactly 720 hourly buckets is allowed.
	if _, err := resolveEfficiencyWindow(efficiencyWindowInput{Window: "720h", Bucket: "1h", Top: 5}, now); err != nil {
		t.Fatalf("720 buckets rejected: %v", err)
	}
	// 721 is refused.
	if _, err := resolveEfficiencyWindow(efficiencyWindowInput{Window: "721h", Bucket: "1h", Top: 5}, now); err == nil {
		t.Fatal("721 buckets accepted, want the 720 cap to refuse it")
	}
}

// effSeed writes the shared straddling fixture: a run starting 25h before the window and
// finishing inside it, a run spanning the whole window, a run finished before it, a
// window run, and an in-flight run. Times are relative to the base.
func effSeed(t *testing.T, db *sql.DB) {
	t.Helper()
	H := effHour
	B := effBaseMs()
	effInsertRun(t, db, "straddle-in", "A", "build", "exited", B-15*H, B+11*H)
	effInsertRun(t, db, "span-out", "B", "design", "exited", B+5*H, B+30*H)
	effInsertRun(t, db, "before", "C", "build", "exited", B+1*H, B+2*H)
	effInsertRun(t, db, "in-window", "D", "build", "exited", B+13*H, B+14*H)
	effInsertRun(t, db, "live", "E", "build", "running", B+19*H, 0)
	effLanding(t, db, "A", B+12*H)
}

// effRunIDs returns the run ids readEfficiencyData retrieved, keyed by id.
func effRunIDs(t *testing.T, path string, w efficiencyWindow, now int64) map[string]efficiencyRun {
	t.Helper()
	s, err := store.OpenRead(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	out := map[string]efficiencyRun{}
	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		d, err := readEfficiencyData(r, w, now)
		if err != nil {
			return err
		}
		for _, run := range d.runs {
			out[run.RunID] = run
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestReadEfficiencyDataStraddlersMigratedStore(t *testing.T) {
	path, db := effFixture(t)
	effSeed(t, db)
	w := effWindow(t)
	now := effBaseMs() + 20*effHour
	got := effRunIDs(t, path, w, now)
	for _, id := range []string{"straddle-in", "span-out", "in-window", "live"} {
		if _, ok := got[id]; !ok {
			t.Errorf("run %s missing from the overlap set", id)
		}
	}
	if _, ok := got["before"]; ok {
		t.Error("run finished before the window was retrieved")
	}
	if run := got["straddle-in"]; run.InWindow {
		t.Error("straddling run started before the window is marked InWindow")
	}
	if run := got["in-window"]; !run.InWindow {
		t.Error("in-window run is not marked InWindow")
	}
}

func TestReadEfficiencyDataStraddlersLegacyStore(t *testing.T) {
	path, db := effFixture(t)
	effSeed(t, db)
	// An unmigrated store: no runs_finished_at index, and the legacy optional run columns
	// (seat is kept for the build query; end_cause and usage columns are dropped).
	for _, q := range []string{
		`DROP INDEX IF EXISTS runs_finished_at`,
		`ALTER TABLE runs DROP COLUMN end_cause`,
		`ALTER TABLE runs DROP COLUMN usage_tokens`,
		`ALTER TABLE runs DROP COLUMN usage_cost_usd`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	w := effWindow(t)
	now := effBaseMs() + 20*effHour
	got := effRunIDs(t, path, w, now)
	for _, id := range []string{"straddle-in", "span-out", "in-window", "live"} {
		if _, ok := got[id]; !ok {
			t.Errorf("legacy store: run %s missing from the overlap set", id)
		}
	}
	if _, ok := got["before"]; ok {
		t.Error("legacy store: run finished before the window was retrieved")
	}
}

func TestReadEfficiencyDataWithoutSeatColumn(t *testing.T) {
	path, db := effFixture(t)
	effSeed(t, db)
	// A store with no seat column at all: the loader must project NULL, not fail.
	for _, q := range []string{
		`DROP INDEX IF EXISTS runs_item_started`,
		`ALTER TABLE runs DROP COLUMN seat`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	got := effRunIDs(t, path, effWindow(t), effBaseMs()+20*effHour)
	if _, ok := got["in-window"]; !ok {
		t.Error("store without seat: in-window run not retrieved")
	}
}

// explainPlan returns the EXPLAIN QUERY PLAN detail lines of one query, joined.
func explainPlan(t *testing.T, s *store.Store, query string, args ...any) string {
	t.Helper()
	var out bytes.Buffer
	err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query("EXPLAIN QUERY PLAN "+query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				return err
			}
			out.WriteString(detail + "\n")
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// effFullRunCols are the run column expressions of a store with every optional column, as
// runColumns resolves them on a migrated store.
var effFullRunCols = struct{ seat, endCause, tokens, cost string }{
	seat: "COALESCE(seat, '')", endCause: "COALESCE(end_cause, '')", tokens: "usage_tokens", cost: "usage_cost_usd",
}

// effPlanCase is one production efficiency query, its arguments and the index it must use.
type effPlanCase struct {
	name, query string
	args        []any
	want        string
}

// effPlanCases lists every query readEfficiencyData runs, built from the shared production
// text, with the index each one must be served by.
func effPlanCases() []effPlanCase {
	c := effFullRunCols
	run := func(tail string) string { return efficiencyRunsSQL(c.seat, c.endCause, c.tokens, c.cost, tail) }
	return []effPlanCase{
		{"landings", efficiencyLandingSQL, []any{int64(0), int64(1)}, "idx_events_kind_ts"},
		{"straddle finished", run(efficiencyStraddleWhere(true)), []any{int64(0), int64(0)}, "runs_finished_at"},
		{"window starts", run(efficiencyWindowStartWhere), []any{int64(0), int64(1)}, "runs_started_at"},
		{"live", run(efficiencyLiveWhere), []any{int64(1)}, "runs_live"},
		{"build", run(`WHERE item_id IN (?) AND seat = 'build' ORDER BY item_id, started_at, run_id`), []any{"A"}, "runs_item_started"},
		{"prior landings", efficiencyPriorLandingSQL(1), []any{"A"}, "idx_events_object_kind_seq"},
		{"run.finish not-applicable", efficiencyNotApplicableSQL(1), []any{"A"}, "idx_events_object_kind_seq"},
		{"latest drain.capacity", efficiencyLatestCapacitySQL, nil, "idx_events_kind_seq"},
		{"window drain.capacity", efficiencyWindowCapacitySQL, []any{int64(0), int64(1)}, "idx_events_kind_ts"},
	}
}

// effAssertPlan fails unless plan names want and has no full-table scan of runs or events.
func effAssertPlan(t *testing.T, plan, want string) {
	t.Helper()
	if !strings.Contains(plan, want) {
		t.Fatalf("plan lacks %s:\n%s", want, plan)
	}
	if strings.Contains(plan, "SCAN runs") || strings.Contains(plan, "SCAN events") {
		t.Fatalf("full scan of runs or events in plan:\n%s", plan)
	}
}

func TestEfficiencyPlansUseIndexes(t *testing.T) {
	path, _ := effFixture(t)
	s, err := store.OpenRead(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, c := range effPlanCases() {
		t.Run(c.name, func(t *testing.T) {
			effAssertPlan(t, explainPlan(t, s, c.query, c.args...), c.want)
		})
	}
}

func TestEfficiencyLegacyPlanUsesStartedAtIndex(t *testing.T) {
	path, db := effFixture(t)
	if _, err := db.Exec(`DROP INDEX IF EXISTS runs_finished_at`); err != nil {
		t.Fatal(err)
	}
	s, err := store.OpenRead(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := effFullRunCols
	query := efficiencyRunsSQL(c.seat, c.endCause, c.tokens, c.cost, efficiencyStraddleWhere(false))
	effAssertPlan(t, explainPlan(t, s, query, int64(0), int64(0)), "runs_started_at")
}
