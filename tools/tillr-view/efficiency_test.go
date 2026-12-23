package main

import (
	"context"
	"database/sql"
	"strconv"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// effAt is the fixture instant f hours after the base, in Unix milliseconds.
func effAt(f float64) int64 { return effBaseMs() + int64(f*float64(effHour)) }

// effRunRow writes one run row with nullable usage: a nil tokens or cost is a NULL column.
func effRunRow(t *testing.T, db *sql.DB, id, item, seat, state string, cause any, started, finished int64, tokens, cost any) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO runs (run_id, item_id, lane_id, backend, state, seat, end_cause, started_at, finished_at, usage_tokens, usage_cost_usd)
		VALUES (?, ?, 'lane-1', 'pi', ?, ?, ?, ?, ?, ?, ?)`, id, item, state, seat, cause, started, finished, tokens, cost)
	if err != nil {
		t.Fatal(err)
	}
}

// effEvent writes one events row with the given kind, object and JSON payload.
func effEvent(t *testing.T, db *sql.DB, ts int64, kind, objType, objID, payload string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, ?, ?, ?, ?)`, ts, kind, objType, objID, payload)
	if err != nil {
		t.Fatal(err)
	}
}

// effLandingResult writes one land.landing event with an explicit result.
func effLandingResult(t *testing.T, db *sql.DB, item string, ts int64, result string) {
	t.Helper()
	effEvent(t, db, ts, "land.landing", "item", item, `{"result":"`+result+`"}`)
}

// effCapacity records a drain.capacity sample with the given lane cap.
func effCapacity(t *testing.T, db *sql.DB, ts int64, lanes int) {
	t.Helper()
	effEvent(t, db, ts, "drain.capacity", "drain", "", `{"lane_cap":`+strconv.Itoa(lanes)+`}`)
}

// effMainFixture is the summary fixture over the [10h, 20h) window, observed at 20h.
//
//	r1  A build  exited done   11h-12h  100 tok $1.0   (A lands 12h)
//	r2  B design exited done   13h-14h   50 tok $0.5   (B lands 15h)
//	r3  B build  exited done 14.5h-14.75h 30 tok $0.3
//	rC  C design exited done 15.5h-15.75h 20 tok $0.2  (C lands 16h, design-only)
//	rD  D build  failed failed   16h-17h  NULL usage   (D squash-conflict 17h, not landed)
//	rE  E build  running  -      18h-live NULL usage   (in flight)
//	rF  F build  exited done  10.5h-10.75h NULL usage, run.finish not-applicable
//	rG  G design exited done    9h-11h     5 tok $0.05  (straddles the window start)
//
// Run-hours in the window: 1 + 1 + 0.25 + 0.25 + 1 + 2 + 0.25 + 1 (G clamped) = 6.75.
func effMainFixture(t *testing.T) (string, *sql.DB) {
	t.Helper()
	path, db := effFixture(t)
	effCapacity(t, db, effAt(9), 2)
	effRunRow(t, db, "r1", "A", "build", "exited", "done", effAt(11), effAt(12), 100, 1.0)
	effRunRow(t, db, "r2", "B", "design", "exited", "done", effAt(13), effAt(14), 50, 0.5)
	effRunRow(t, db, "r3", "B", "build", "exited", "done", effAt(14.5), effAt(14.75), 30, 0.3)
	effRunRow(t, db, "rC", "C", "design", "exited", "done", effAt(15.5), effAt(15.75), 20, 0.2)
	effRunRow(t, db, "rD", "D", "build", "failed", "failed", effAt(16), effAt(17), nil, nil)
	effRunRow(t, db, "rE", "E", "build", "running", nil, effAt(18), 0, nil, nil)
	effRunRow(t, db, "rF", "F", "build", "exited", "done", effAt(10.5), effAt(10.75), nil, nil)
	effEvent(t, db, effAt(10.75), "run.finish", "run", "rF", `{"spend_status":"not-applicable"}`)
	effRunRow(t, db, "rG", "G", "design", "exited", "done", effAt(9), effAt(11), 5, 0.05)
	effLandingResult(t, db, "A", effAt(12), "landed")
	effLandingResult(t, db, "B", effAt(15), "landed")
	effLandingResult(t, db, "C", effAt(16), "landed")
	effLandingResult(t, db, "D", effAt(17), "squash-conflict")
	return path, db
}

// effCompute opens the store read-only and returns the summary for w observed at nowMs.
func effCompute(t *testing.T, path string, w efficiencyWindow, nowMs int64) efficiencyReport {
	t.Helper()
	s, err := store.OpenRead(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	rep, err := computeEfficiency(s, w, nowMs)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestComputeEfficiencyLandingRate(t *testing.T) {
	path, _ := effMainFixture(t)
	sum := effCompute(t, path, effWindow(t), effAt(20)).Summary
	l := sum.Landing
	if l.DistinctLandedItems != 3 || l.LandedEvents != 3 || l.TotalLandingEvents != 4 {
		t.Fatalf("landing = %+v, want 3 distinct, 3 landed events, 4 total (squash-conflict counted in total)", l)
	}
	if l.DistinctLandedPerHour == nil || !near(*l.DistinctLandedPerHour, 0.3) {
		t.Fatalf("items/h = %v, want 0.3", l.DistinctLandedPerHour)
	}
	if l.LandedEventsPerHour == nil || !near(*l.LandedEventsPerHour, 0.3) {
		t.Fatalf("landed events/h = %v, want 0.3", l.LandedEventsPerHour)
	}
	if l.TotalLandingEventsPerHour == nil || !near(*l.TotalLandingEventsPerHour, 0.4) {
		t.Fatalf("total landing events/h = %v, want 0.4", l.TotalLandingEventsPerHour)
	}
}

func TestComputeEfficiencyUtilizationClampedToWindow(t *testing.T) {
	path, _ := effMainFixture(t)
	sum := effCompute(t, path, effWindow(t), effAt(20)).Summary
	// G straddles the start: only [10h, 11h) of it counts. Total 6.75 run-hours.
	if !near(sum.Util.TotalRunHours, 6.75) {
		t.Fatalf("run hours = %v, want 6.75", sum.Util.TotalRunHours)
	}
	if sum.Capacity.Lanes == nil || *sum.Capacity.Lanes != 2 || sum.Capacity.Source != "telemetry_capacity" {
		t.Fatalf("capacity = %+v", sum.Capacity)
	}
	if sum.Util.LaneUtilization == nil || !near(*sum.Util.LaneUtilization, 6.75/20.0) {
		t.Fatalf("utilization = %v, want 0.3375", sum.Util.LaneUtilization)
	}
	if sum.Util.InFlightRuns != 1 {
		t.Fatalf("in-flight runs = %d, want 1 (rE)", sum.Util.InFlightRuns)
	}
	if !sum.Partial {
		t.Fatal("an in-flight run must mark the summary partial")
	}
}

func TestComputeEfficiencyBuildCycleAndRetryDenominator(t *testing.T) {
	path, _ := effMainFixture(t)
	c := effCompute(t, path, effWindow(t), effAt(20)).Summary.Cycle
	// A has one build attempt, B has one (r3; design r2 is not a build), C has none.
	// Retry divides by all three landed items, not only the two with builds.
	if c.Items != 3 || c.BuildAttempts != 2 || c.ItemsWithBuild != 2 || c.ItemsWithoutBuild != 1 {
		t.Fatalf("cycle = %+v", c)
	}
	if c.RetryMultiplier == nil || !near(*c.RetryMultiplier, 2.0/3.0) {
		t.Fatalf("retry = %v, want 2/3", c.RetryMultiplier)
	}
	// Completed build durations: r1 1h and r3 0.25h; even count, so the mean of the two.
	if c.BuildSamples != 2 || c.MedianBuildMs == nil || *c.MedianBuildMs != 2_250_000 {
		t.Fatalf("median = %v over %d samples, want 2250000 over 2", c.MedianBuildMs, c.BuildSamples)
	}
}

func TestComputeEfficiencyPriorLandingWatermark(t *testing.T) {
	path, db := effFixture(t)
	effCapacity(t, db, effAt(9), 2)
	// H landed at 9h, before the window. Its build before that watermark is not in its
	// next landing cycle; the build from 9.5h to 10.5h is.
	effLandingResult(t, db, "H", effAt(9), "landed")
	effRunRow(t, db, "h1", "H", "build", "exited", "done", effAt(8), effAt(8.5), 1, 0.1)
	effRunRow(t, db, "h2", "H", "build", "exited", "done", effAt(9.5), effAt(10.5), 1, 0.1)
	effLandingResult(t, db, "H", effAt(12), "landed")
	c := effCompute(t, path, effWindow(t), effAt(20)).Summary.Cycle
	if c.BuildAttempts != 1 || c.RetryMultiplier == nil || !near(*c.RetryMultiplier, 1.0) {
		t.Fatalf("cycle = %+v, want one attempt, retry 1.0", c)
	}
	if c.MedianBuildMs == nil || *c.MedianBuildMs != effHour {
		t.Fatalf("median = %v, want 1h", c.MedianBuildMs)
	}
}

func TestComputeEfficiencyGoodputAndNullVersusNotApplicable(t *testing.T) {
	path, _ := effMainFixture(t)
	sum := effCompute(t, path, effWindow(t), effAt(20)).Summary
	// Attributed (started in window): r1, r2, r3, rC reported; rD, rE unreported; rF not applicable.
	tok := sum.Tokens
	if tok.ReportedRuns != 4 || tok.UnreportedRuns != 2 || tok.NotApplicable != 1 || !tok.LowerBound {
		t.Fatalf("token provenance = %+v", tok)
	}
	if tok.Total == nil || !near(*tok.Total, 200) || !near(*tok.LandedItem, 200) {
		t.Fatalf("tokens = %+v, want 200 total and 200 landed", tok)
	}
	if tok.GoodputRatio == nil || !near(*tok.GoodputRatio, 1.0) || tok.OverheadMultiple == nil || !near(*tok.OverheadMultiple, 1.0) {
		t.Fatalf("token goodput/overhead = %v / %v, want 1 / 1", tok.GoodputRatio, tok.OverheadMultiple)
	}
	sp := sum.Spend
	if sp.ReportedRuns != 4 || sp.UnreportedRuns != 2 || sp.NotApplicable != 1 || !sp.LowerBound {
		t.Fatalf("spend provenance = %+v", sp)
	}
	if sp.Total == nil || !near(*sp.Total, 2.0) || sp.PerLanding == nil || !near(*sp.PerLanding, 2.0/3.0) {
		t.Fatalf("spend = %+v, want $2.00 total and $0.667 per landing", sp)
	}
}

func TestComputeEfficiencyZeroIsNotNull(t *testing.T) {
	path, db := effFixture(t)
	effCapacity(t, db, effAt(9), 2)
	// X reports zero tokens and no cost: zero is a real reported value, NULL cost is unreported.
	effRunRow(t, db, "x1", "X", "build", "exited", "done", effAt(11), effAt(12), 0, nil)
	effLandingResult(t, db, "X", effAt(12), "landed")
	sum := effCompute(t, path, effWindow(t), effAt(20)).Summary
	if sum.Tokens.Total == nil || *sum.Tokens.Total != 0 {
		t.Fatalf("zero tokens total = %v, want 0", sum.Tokens.Total)
	}
	if sum.Tokens.GoodputRatio != nil || sum.Tokens.OverheadMultiple != nil {
		t.Fatal("a zero denominator must yield null goodput and overhead, not a division result")
	}
	if sum.Spend.Total != nil || sum.Spend.GoodputRatio != nil || sum.Spend.PerLanding != nil {
		t.Fatalf("spend with no reported cost must be null: %+v", sum.Spend)
	}
	if sum.Spend.UnreportedRuns != 1 || !sum.Spend.LowerBound {
		t.Fatalf("spend provenance = %+v, want one unreported run as a lower bound", sum.Spend)
	}
}

func TestComputeEfficiencyLeaks(t *testing.T) {
	path, _ := effMainFixture(t)
	w := effWindow(t)
	w.Top = 2
	rep := effCompute(t, path, w, effAt(20))
	// Non-landed attributed buckets: build:in-flight (2h), build:failed (1h), build:done (0.25h).
	// G is excluded: it started before the window.
	if rep.LeakCnt != 3 || len(rep.Leaks) != 2 {
		t.Fatalf("leaks = %d of %d, want 2 of 3", len(rep.Leaks), rep.LeakCnt)
	}
	if rep.Leaks[0].Bucket != "build:in-flight" || rep.Leaks[1].Bucket != "build:failed" {
		t.Fatalf("leak order = %q, %q", rep.Leaks[0].Bucket, rep.Leaks[1].Bucket)
	}
	if rep.Leaks[0].CostUSD != nil || rep.Leaks[0].Tokens != nil {
		t.Fatal("an unreported bucket must keep null cost and tokens, not zero")
	}
}

func TestComputeEfficiencyUnrecordedCapacityIsNotGuessed(t *testing.T) {
	path, db := effFixture(t)
	effRunRow(t, db, "u1", "U", "build", "exited", "done", effAt(11), effAt(12), 10, 0.1)
	sum := effCompute(t, path, effWindow(t), effAt(20)).Summary
	if sum.Capacity.Lanes != nil || sum.Capacity.Source != "unrecorded" {
		t.Fatalf("capacity = %+v, want unrecorded with no guessed lane count", sum.Capacity)
	}
	if sum.Util.LaneUtilization != nil || !sum.Partial {
		t.Fatalf("utilization = %v partial=%v, want null and partial", sum.Util.LaneUtilization, sum.Partial)
	}
}

func TestComputeEfficiencyZeroCapacityIsNull(t *testing.T) {
	path, db := effFixture(t)
	effCapacity(t, db, effAt(9), 0)
	effRunRow(t, db, "z1", "Z", "build", "exited", "done", effAt(11), effAt(12), 10, 0.1)
	sum := effCompute(t, path, effWindow(t), effAt(20)).Summary
	if sum.Util.LaneUtilization != nil {
		t.Fatalf("zero capacity utilization = %v, want null", *sum.Util.LaneUtilization)
	}
	if !near(sum.Util.TotalRunHours, 1) {
		t.Fatalf("run hours = %v, want 1 even with zero capacity", sum.Util.TotalRunHours)
	}
}

func TestComputeEfficiencyCapacityChangedInWindow(t *testing.T) {
	path, db := effFixture(t)
	// The resolved value is the latest sample (2 at 16h); the in-window 4 at 14h disagrees.
	effCapacity(t, db, effAt(9), 2)
	effCapacity(t, db, effAt(14), 4)
	effCapacity(t, db, effAt(16), 2)
	sum := effCompute(t, path, effWindow(t), effAt(20)).Summary
	if !sum.Capacity.Changed || !sum.Partial {
		t.Fatalf("capacity = %+v partial=%v, want changed and partial", sum.Capacity, sum.Partial)
	}
}

func TestComputeEfficiencyEmptyStore(t *testing.T) {
	path, _ := effFixture(t)
	rep := effCompute(t, path, effWindow(t), effAt(20))
	sum := rep.Summary
	if sum.Landing.DistinctLandedItems != 0 || sum.Landing.TotalLandingEvents != 0 {
		t.Fatalf("landing = %+v, want zeros", sum.Landing)
	}
	if sum.Landing.DistinctLandedPerHour == nil || *sum.Landing.DistinctLandedPerHour != 0 {
		t.Fatalf("items/h on an empty window = %v, want 0", sum.Landing.DistinctLandedPerHour)
	}
	if sum.Cycle.RetryMultiplier != nil || sum.Cycle.MedianBuildMs != nil {
		t.Fatalf("cycle = %+v, want null retry and median with no landed items", sum.Cycle)
	}
	if sum.Tokens.Total != nil || sum.Spend.Total != nil || len(rep.Leaks) != 0 {
		t.Fatal("empty store must yield null goodput and no leaks")
	}
	if sum.Util.LaneUtilization != nil || !sum.Partial {
		t.Fatal("empty store has no recorded capacity: utilization null and partial")
	}
}

func TestComputeEfficiencyLegacyStoreMatchesMigrated(t *testing.T) {
	path, db := effMainFixture(t)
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
	sum := effCompute(t, path, effWindow(t), effAt(20)).Summary
	if !near(sum.Util.TotalRunHours, 6.75) {
		t.Fatalf("legacy run hours = %v, want the migrated 6.75", sum.Util.TotalRunHours)
	}
	if sum.Tokens.Total != nil || sum.Spend.Total != nil || sum.Tokens.ReportedRuns != 0 {
		t.Fatal("legacy store without usage columns must report no spend or tokens, not zero")
	}
}
