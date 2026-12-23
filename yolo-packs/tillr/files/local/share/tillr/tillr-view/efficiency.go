package main

import (
	"context"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// efficiencyEnd is the run's effective end and whether its duration is recorded.
// Active runs with no finish time end at min(now, to); a terminal row with a missing or
// inverted finish has no duration.
func efficiencyEnd(r efficiencyRun, toMs, nowMs int64) (int64, bool) {
	if r.Finished > 0 && r.Finished >= r.StartedAt {
		return r.Finished, true
	}
	if isActiveState(r.State) && r.Finished == 0 {
		end := nowMs
		if toMs < end {
			end = toMs
		}
		return end, true
	}
	return 0, false
}

func isActiveState(s string) bool {
	return s == "staged" || s == "running" || s == "stopping"
}

// efficiencyLandingBlock is D-EF3's landing rate.
type efficiencyLandingBlock struct {
	DistinctLandedItems       int      `json:"distinct_landed_items"`
	LandedEvents              int      `json:"landed_events"`
	TotalLandingEvents        int      `json:"total_landing_events"`
	DistinctLandedPerHour     *float64 `json:"distinct_landed_items_per_hour"`
	LandedEventsPerHour       *float64 `json:"landed_events_per_hour"`
	TotalLandingEventsPerHour *float64 `json:"total_landing_events_per_hour"`
}

// efficiencyCycle is the window's per-item landing-cycle build view.
type efficiencyCycle struct {
	Items             int      `json:"distinct_landed_items"`
	BuildAttempts     int      `json:"landed_build_attempts"`
	ItemsWithBuild    int      `json:"landed_items_with_build"`
	ItemsWithoutBuild int      `json:"landed_items_without_build"`
	RetryMultiplier   *float64 `json:"retry_multiplier"`
	MedianBuildMs     *int64   `json:"median_landed_build_duration_ms"`
	BuildSamples      int      `json:"landed_build_duration_samples"`
}

// efficiencyUtil is the lane-utilization block.
type efficiencyUtil struct {
	TotalRunHours   float64  `json:"total_run_hours"`
	LaneUtilization *float64 `json:"lane_utilization"`
	InFlightRuns    int      `json:"in_flight_runs"`
	UnrecordedRuns  int      `json:"unrecorded_duration_runs"`
}

// efficiencyGoodput is one currency block (tokens or spend).
type efficiencyGoodput struct {
	Total            *float64 `json:"total"`
	LandedItem       *float64 `json:"landed_item"`
	NonLanded        *float64 `json:"non_landed"`
	GoodputRatio     *float64 `json:"goodput_ratio"`
	PerLanding       *float64 `json:"per_landing"`
	OverheadMultiple *float64 `json:"overhead_multiplier"`
	ReportedRuns     int      `json:"reported_runs"`
	UnreportedRuns   int      `json:"unreported_runs"`
	NotApplicable    int      `json:"not_applicable_runs"`
	LowerBound       bool     `json:"lower_bound"`
}

// efficiencyLeak is one non-landed seat:end_cause bucket.
type efficiencyLeak struct {
	Bucket      string   `json:"bucket"`
	CostUSD     *float64 `json:"cost_usd"`
	Tokens      *int64   `json:"tokens"`
	RunHours    float64  `json:"run_hours"`
	RunCount    int      `json:"run_count"`
	DistinctItm int      `json:"distinct_items"`
}

// efficiencySummary is the window-level metric set.
type efficiencySummary struct {
	Landing   efficiencyLandingBlock `json:"landing"`
	Util      efficiencyUtil         `json:"utilization"`
	Cycle     efficiencyCycle        `json:"build"`
	Tokens    efficiencyGoodput      `json:"tokens"`
	Spend     efficiencyGoodput      `json:"spend"`
	WallHours float64                `json:"wall_hours"`
	Capacity  efficiencyCapacity     `json:"capacity"`
	Partial   bool                   `json:"partial"`
}

// efficiencyReport is the engine's summary answer.
type efficiencyReport struct {
	Summary efficiencySummary     `json:"summary"`
	Leaks   []efficiencyLeak      `json:"top_non_landed_leaks"`
	LeakCnt int                   `json:"total_leak_buckets"`
	Buckets []efficiencyBucketOut `json:"buckets,omitempty"`
	FromMs  int64                 `json:"from_ms"`
	ToMs    int64                 `json:"to_ms"`
}

// computeEfficiency reads everything it needs in one ReadTx on the store and returns the
// summary. It writes nothing. nowMs anchors active runs' ends.
func computeEfficiency(s *store.Store, w efficiencyWindow, nowMs int64) (efficiencyReport, error) {
	var rep efficiencyReport
	err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		d, err := readEfficiencyData(r, w, nowMs)
		if err != nil {
			return err
		}
		rep = aggregateEfficiency(d, w, nowMs)
		return nil
	})
	return rep, err
}

// aggregateEfficiency computes the window summary and the leak table (D-EF3, D-EF4). Every
// rate divides only by a non-zero denominator; otherwise the field is nil.
func aggregateEfficiency(d efficiencyData, w efficiencyWindow, nowMs int64) efficiencyReport {
	var rep efficiencyReport
	rep.FromMs, rep.ToMs = w.FromMs, w.ToMs
	wallHours := float64(w.ToMs-w.FromMs) / 3_600_000.0
	sum := &rep.Summary
	sum.WallHours = wallHours
	sum.Capacity = d.capacity

	landedSet := map[string]bool{}
	for _, l := range d.landings {
		if l.Result == "landed" && l.Item != "" {
			landedSet[l.Item] = true
		}
	}
	for _, l := range d.landings {
		if l.Result == "landed" {
			sum.Landing.LandedEvents++
		}
		sum.Landing.TotalLandingEvents++
	}
	sum.Landing.DistinctLandedItems = len(landedSet)
	sum.Landing.DistinctLandedPerHour = perHour(float64(len(landedSet)), wallHours)
	sum.Landing.LandedEventsPerHour = perHour(float64(sum.Landing.LandedEvents), wallHours)
	sum.Landing.TotalLandingEventsPerHour = perHour(float64(sum.Landing.TotalLandingEvents), wallHours)

	// Utilization over the whole window, clamped to [from, to) (D-EF3 §3.2).
	sum.Util = utilOf(d.runs, w.FromMs, w.ToMs, nowMs)
	if d.capacity.Lanes != nil && *d.capacity.Lanes > 0 {
		v := sum.Util.TotalRunHours / (wallHours * float64(*d.capacity.Lanes))
		sum.Util.LaneUtilization = &v
	} else {
		sum.Partial = true
	}
	if sum.Util.InFlightRuns > 0 || d.capacity.Source == "unrecorded" || d.capacity.Changed {
		sum.Partial = true
	}

	// Landing-cycle build attempts and the median (D-EF3 §3.2 and §3.3).
	sum.Cycle = cycleOf(d, landedSet)

	// Goodput over the attributed window set (D-EF4).
	sum.Tokens, sum.Spend = goodputOf(d, landedSet)

	// Leaks (summary level).
	rep.Leaks, rep.LeakCnt = leaksOf(d, landedSet, w, nowMs)

	// Buckets (D-EF5): the same attribution, sliced on the UTC-aligned grid.
	rep.Buckets = bucketsOf(d, landedSet, w, nowMs)
	return rep
}

func perHour(n, hours float64) *float64 {
	if hours <= 0 {
		return nil
	}
	v := n / hours
	return &v
}

// utilOf sums run overlap clamped to [from, to) across every run (D-EF3 §3.2).
func utilOf(runs []efficiencyRun, from, to, nowMs int64) efficiencyUtil {
	var u efficiencyUtil
	var totalMs int64
	for _, run := range runs {
		e, ok := efficiencyEnd(run, to, nowMs)
		if !ok {
			if run.InWindow {
				u.UnrecordedRuns++
			}
			continue
		}
		if isActiveState(run.State) && run.Finished == 0 && e > from {
			u.InFlightRuns++
		}
		lo, hi := maxI(run.StartedAt, from), minI(e, to)
		if hi > lo {
			totalMs += hi - lo
		}
	}
	u.TotalRunHours = float64(totalMs) / 3_600_000.0
	return u
}

func maxI(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func minI(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

// cycleOf computes D-EF3's per-item landing-cycle build attempts and median. An item's
// cycle is (prev_landed_ts, last_landed_ts_in_window]; a build run belongs to it when its
// started_at falls in that range.
func cycleOf(d efficiencyData, items map[string]bool) efficiencyCycle {
	var c efficiencyCycle
	var durations []int64
	c.Items = len(items)
	for item := range items {
		lower := d.prevLand[item]
		var upper int64
		for _, l := range d.landings {
			if l.Item == item && l.Result == "landed" && l.Ts > upper {
				upper = l.Ts
			}
		}
		attempts := 0
		for _, b := range d.build[item] {
			if b.StartedAt > lower && b.StartedAt <= upper {
				attempts++
				if b.Finished > 0 && b.Finished >= b.StartedAt {
					durations = append(durations, b.Finished-b.StartedAt)
				}
			}
		}
		c.BuildAttempts += attempts
		if attempts > 0 {
			c.ItemsWithBuild++
		}
	}
	c.ItemsWithoutBuild = c.Items - c.ItemsWithBuild
	if c.Items > 0 {
		v := float64(c.BuildAttempts) / float64(c.Items)
		c.RetryMultiplier = &v
	}
	c.BuildSamples = len(durations)
	if n := len(durations); n > 0 {
		sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
		var m int64
		if n%2 == 1 {
			m = durations[n/2]
		} else {
			m = (durations[n/2-1] + durations[n/2]) / 2
		}
		c.MedianBuildMs = &m
	}
	return c
}

// goodputOf attributes window runs (started in [from, to)) to the landed set (D-EF4).
// A NULL column is "unreported" unless the run is marked not-applicable; it is never zero.
func goodputOf(d efficiencyData, landedSet map[string]bool) (efficiencyGoodput, efficiencyGoodput) {
	var tok, spend efficiencyGoodput
	var tokTotal, tokLanded int64
	var costTotal, costLanded float64
	for _, run := range d.runs {
		if !run.InWindow {
			continue
		}
		if run.Tokens != nil {
			tok.ReportedRuns++
			tokTotal += *run.Tokens
			if landedSet[run.ItemID] {
				tokLanded += *run.Tokens
			}
		} else if run.NotApp {
			tok.NotApplicable++
		} else {
			tok.UnreportedRuns++
		}
		if run.Cost != nil {
			spend.ReportedRuns++
			costTotal += *run.Cost
			if landedSet[run.ItemID] {
				costLanded += *run.Cost
			}
		} else if run.NotApp {
			spend.NotApplicable++
		} else {
			spend.UnreportedRuns++
		}
	}
	tok.LowerBound = tok.UnreportedRuns > 0
	spend.LowerBound = spend.UnreportedRuns > 0
	landed := float64(len(landedSet))
	if tok.ReportedRuns > 0 {
		t, l := float64(tokTotal), float64(tokLanded)
		tok.Total, tok.LandedItem, tok.NonLanded = &t, &l, floatp(t-l)
		tok.GoodputRatio = ratio(l, t)
		tok.OverheadMultiple = ratio(t, l)
		if landed > 0 {
			tok.PerLanding = floatp(t / landed)
		}
	}
	if spend.ReportedRuns > 0 {
		spend.Total, spend.LandedItem, spend.NonLanded = &costTotal, &costLanded, floatp(costTotal-costLanded)
		spend.GoodputRatio = ratio(costLanded, costTotal)
		spend.OverheadMultiple = ratio(costTotal, costLanded)
		if landed > 0 {
			spend.PerLanding = floatp(costTotal / landed)
		}
	}
	return tok, spend
}

// leaksOf ranks non-landed seat:end_cause buckets over attributed runs (D-EF4 §3.5).
func leaksOf(d efficiencyData, landedSet map[string]bool, w efficiencyWindow, nowMs int64) ([]efficiencyLeak, int) {
	type acc struct {
		cost    float64
		hasCost bool
		tokens  int64
		hasTok  bool
		hours   float64
		count   int
		items   map[string]bool
	}
	groups := map[string]*acc{}
	for _, run := range d.runs {
		if !run.InWindow || (run.ItemID != "" && landedSet[run.ItemID]) {
			continue
		}
		seat := strings.TrimSpace(run.Seat)
		if seat == "" {
			seat = "unknown-seat"
		}
		cause := strings.TrimSpace(run.EndCause)
		if cause == "" {
			if isActiveState(run.State) {
				cause = "in-flight"
			} else {
				cause = "unrecorded"
			}
		}
		key := seat + ":" + cause
		g := groups[key]
		if g == nil {
			g = &acc{items: map[string]bool{}}
			groups[key] = g
		}
		g.count++
		if run.Cost != nil {
			g.cost += *run.Cost
			g.hasCost = true
		}
		if run.Tokens != nil {
			g.tokens += *run.Tokens
			g.hasTok = true
		}
		if e, ok := efficiencyEnd(run, w.ToMs, nowMs); ok {
			lo, hi := maxI(run.StartedAt, w.FromMs), minI(e, w.ToMs)
			if hi > lo {
				g.hours += float64(hi-lo) / 3_600_000.0
			}
		}
		if run.ItemID != "" {
			g.items[run.ItemID] = true
		}
	}
	var leaks []efficiencyLeak
	for key, g := range groups {
		l := efficiencyLeak{Bucket: key, RunHours: g.hours, RunCount: g.count, DistinctItm: len(g.items)}
		if g.hasCost {
			c := g.cost
			l.CostUSD = &c
		}
		if g.hasTok {
			t := g.tokens
			l.Tokens = &t
		}
		leaks = append(leaks, l)
	}
	sort.Slice(leaks, func(i, j int) bool {
		a, b := leaks[i], leaks[j]
		ac, bc := -1.0, -1.0
		if a.CostUSD != nil {
			ac = *a.CostUSD
		}
		if b.CostUSD != nil {
			bc = *b.CostUSD
		}
		if ac != bc {
			return ac > bc
		}
		at, bt := int64(-1), int64(-1)
		if a.Tokens != nil {
			at = *a.Tokens
		}
		if b.Tokens != nil {
			bt = *b.Tokens
		}
		if at != bt {
			return at > bt
		}
		if a.RunHours != b.RunHours {
			return a.RunHours > b.RunHours
		}
		if a.RunCount != b.RunCount {
			return a.RunCount > b.RunCount
		}
		return a.Bucket < b.Bucket
	})
	total := len(leaks)
	if len(leaks) > w.Top {
		leaks = leaks[:w.Top]
	}
	return leaks, total
}

func ratio(num, den float64) *float64 {
	if den == 0 {
		return nil
	}
	v := num / den
	return &v
}

func floatp(v float64) *float64 { return &v }
