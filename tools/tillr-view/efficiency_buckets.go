package main

import (
	"sort"
	"time"
)

// efficiencyBucketOut is one chronological, UTC-aligned, clamped slice of the window (D-EF5).
// Every field is computed from the same window-wide read the summary uses, restricted to
// the slice, so the goodput sums across buckets equal the summary's totals.
type efficiencyBucketOut struct {
	From        string            `json:"from"`
	To          string            `json:"to"`
	WallHours   float64           `json:"wall_hours"`
	PartialEdge bool              `json:"partial_bucket"`
	Landed      int               `json:"distinct_landed_items"`
	LandedPerHr *float64          `json:"distinct_landed_items_per_hour"`
	Util        efficiencyUtil    `json:"utilization"`
	Cycle       efficiencyCycle   `json:"build"`
	Spend       efficiencyGoodput `json:"spend"`
	Tokens      efficiencyGoodput `json:"tokens"`
}

// bucketsOf computes buckets[] for the window's bucket grid. It returns nil when no bucket
// was requested.
func bucketsOf(d efficiencyData, landedSet map[string]bool, w efficiencyWindow, nowMs int64) []efficiencyBucketOut {
	if w.BucketMs <= 0 {
		return nil
	}
	out := make([]efficiencyBucketOut, 0, len(w.Buckets))
	for _, b := range w.Buckets {
		wall := float64(b.ToMs-b.FromMs) / 3_600_000.0
		bk := efficiencyBucketOut{
			From:        time.UnixMilli(b.FromMs).UTC().Format(time.RFC3339),
			To:          time.UnixMilli(b.ToMs).UTC().Format(time.RFC3339),
			WallHours:   wall,
			PartialEdge: b.Partial,
		}
		// Landing rate: distinct items with any landing inside this slice.
		landedHere := map[string]bool{}
		for _, l := range d.landings {
			if l.Result == "landed" && l.Item != "" && l.Ts >= b.FromMs && l.Ts < b.ToMs {
				landedHere[l.Item] = true
			}
		}
		bk.Landed = len(landedHere)
		bk.LandedPerHr = perHour(float64(bk.Landed), wall)

		// Lane utilization: run overlap clamped to this slice (interval split).
		bk.Util = utilOf(d.runs, b.FromMs, b.ToMs, nowMs)
		if d.capacity.Lanes != nil && *d.capacity.Lanes > 0 {
			v := bk.Util.TotalRunHours / (wall * float64(*d.capacity.Lanes))
			bk.Util.LaneUtilization = &v
		}

		bk.Cycle = bucketCycle(d, landedHere, b)

		// Goodput: the window's attributed runs that started in this slice.
		sub := efficiencyData{}
		for _, r := range d.runs {
			if r.InWindow && r.StartedAt >= b.FromMs && r.StartedAt < b.ToMs {
				sub.runs = append(sub.runs, r)
			}
		}
		bk.Tokens, bk.Spend = goodputOf(sub, landedSet)
		out = append(out, bk)
	}
	return out
}

// bucketCycle is D-EF3's build view for the items landed in one slice. An item's landing
// cycle is (previous landed ts, last landed ts in window]; within a slice the cycle is cut
// at the slice's own landings: (prior landing before the slice's first landing, last landing
// inside the slice]. Consecutive slices therefore tile the window cycle without overlap, so
// the attempts over all slices equal the summary's landed_build_attempts.
func bucketCycle(d efficiencyData, landedHere map[string]bool, b efficiencyBucketSpan) efficiencyCycle {
	var c efficiencyCycle
	var durations []int64
	c.Items = len(landedHere)
	for item := range landedHere {
		// The item's landed timestamps in the window, ascending: the slice's first and last
		// landing, and the latest landing before the slice's first one.
		var first, last int64
		seenFirst := false
		lower := d.prevLand[item]
		for _, l := range d.landings {
			if l.Item != item || l.Result != "landed" || l.Ts < b.FromMs || l.Ts >= b.ToMs {
				continue
			}
			if !seenFirst {
				first, seenFirst = l.Ts, true
			}
			last = l.Ts
		}
		if !seenFirst {
			continue
		}
		for _, l := range d.landings {
			if l.Item == item && l.Result == "landed" && l.Ts < first && l.Ts > lower {
				lower = l.Ts
			}
		}
		attempts := 0
		for _, run := range d.build[item] {
			if run.StartedAt > lower && run.StartedAt <= last {
				attempts++
				if run.Finished > 0 && run.Finished >= run.StartedAt {
					durations = append(durations, run.Finished-run.StartedAt)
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
