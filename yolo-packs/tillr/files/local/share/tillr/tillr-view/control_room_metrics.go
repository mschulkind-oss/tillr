package main

import (
	"context"
	"math"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr-view/internal/anomalies"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/telemetry"
)

type cachedItemTimelines struct {
	mu        sync.Mutex
	lastSeq   int64
	timelines map[string]*itemTimeline
}

var itemTimelineCache sync.Map // map[string]*cachedItemTimelines

func readerDBFile(r *store.Reader) string {
	rows, err := r.Query(`PRAGMA database_list`)
	if err != nil {
		return ""
	}
	defer rows.Close()
	for rows.Next() {
		var seq int
		var name, file string
		if rows.Scan(&seq, &name, &file) == nil && name == "main" {
			return file
		}
	}
	return ""
}

type itemTimeline struct {
	firstSeenMS int64
	hasEvents   bool
	changes     []itemStatePoint
}

type itemStatePoint struct {
	tsMS    int64
	seq     int64
	state   string
	blocked bool
}

// readItemTimelinesSQL projects item additions and state transitions directly from
// indexed item lifecycle events (item.add, item.update, and legacy item.record)
// using SQLite json_extract so large criteria arrays are never decoded in Go.
// Because the events table is append-only, results are cached incrementally per DB file.
func readItemTimelinesSQL(r *store.Reader, items []storeItem) (map[string]*itemTimeline, error) {
	dbFile := readerDBFile(r)
	var entry *cachedItemTimelines
	if dbFile != "" {
		raw, _ := itemTimelineCache.LoadOrStore(dbFile, &cachedItemTimelines{
			timelines: map[string]*itemTimeline{},
		})
		entry = raw.(*cachedItemTimelines)
		entry.mu.Lock()
		defer entry.mu.Unlock()
	}

	var sinceSeq int64
	var base map[string]*itemTimeline
	if entry != nil {
		var headSeq int64
		if err := r.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&headSeq); err != nil {
			if isMissingTable(err) {
				return ensureItemTimelineFallback(map[string]*itemTimeline{}, items), nil
			}
			return nil, err
		}
		if headSeq < entry.lastSeq {
			entry.lastSeq = 0
			entry.timelines = map[string]*itemTimeline{}
		}
		sinceSeq = entry.lastSeq
		base = entry.timelines
	} else {
		base = make(map[string]*itemTimeline, len(items))
	}

	rows, err := r.Query(`SELECT seq, ts, kind,
		COALESCE(object_id, ''),
		COALESCE(CASE WHEN json_valid(payload) THEN json_extract(payload, '$.item_id') END, ''),
		COALESCE(CASE WHEN json_valid(payload) THEN json_extract(payload, '$.state') END, ''),
		CASE WHEN json_valid(payload) AND json_type(payload, '$.blocked_by') = 'array' AND json_array_length(payload, '$.blocked_by') > 0 THEN 1 ELSE 0 END
		FROM events
		WHERE kind IN ('item.add', 'item.update', 'item.record') AND seq > ?
		ORDER BY seq ASC`, sinceSeq)
	if err != nil {
		if isMissingTable(err) {
			return ensureItemTimelineFallback(base, items), nil
		}
		return nil, err
	}
	defer rows.Close()
	maxSeq := sinceSeq
	dirty := map[string]bool{}
	for rows.Next() {
		var seq, tsMS int64
		var kind, objID, payloadItemID, state string
		var hasBlockedBy int
		if err := rows.Scan(&seq, &tsMS, &kind, &objID, &payloadItemID, &state, &hasBlockedBy); err != nil {
			return nil, err
		}
		if seq > maxSeq {
			maxSeq = seq
		}
		id := payloadItemID
		if id == "" {
			id = objID
		}
		if id == "" {
			continue
		}
		tl := base[id]
		if tl == nil {
			tl = &itemTimeline{}
			base[id] = tl
		}
		if kind == "item.add" || kind == "item.record" {
			tl.hasEvents = true
			if tsMS > 0 && (tl.firstSeenMS == 0 || tsMS < tl.firstSeenMS) {
				tl.firstSeenMS = tsMS
			}
		}
		if state == "" {
			continue
		}
		blocked := state == "blocked" || hasBlockedBy > 0
		tl.changes = append(tl.changes, itemStatePoint{
			tsMS:    tsMS,
			seq:     seq,
			state:   state,
			blocked: blocked,
		})
		dirty[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for id := range dirty {
		tl := base[id]
		if len(tl.changes) > 1 {
			sort.Slice(tl.changes, func(i, j int) bool {
				if tl.changes[i].tsMS != tl.changes[j].tsMS {
					return tl.changes[i].tsMS < tl.changes[j].tsMS
				}
				return tl.changes[i].seq < tl.changes[j].seq
			})
		}
	}
	if entry != nil {
		entry.lastSeq = maxSeq
	}
	out := make(map[string]*itemTimeline, len(base)+len(items))
	for id, tl := range base {
		out[id] = &itemTimeline{
			firstSeenMS: tl.firstSeenMS,
			hasEvents:   tl.hasEvents,
			changes:     tl.changes,
		}
	}
	return ensureItemTimelineFallback(out, items), nil
}

func ensureItemTimelineFallback(timelines map[string]*itemTimeline, items []storeItem) map[string]*itemTimeline {
	// Ensure items in the table without item lifecycle events are still accounted for at current state.
	for _, it := range items {
		tl := timelines[it.ItemID]
		if tl == nil || len(tl.changes) == 0 {
			timelines[it.ItemID] = &itemTimeline{
				hasEvents: tl != nil && tl.hasEvents,
				firstSeenMS: func() int64 {
					if tl != nil {
						return tl.firstSeenMS
					}
					return 0
				}(),
				changes: []itemStatePoint{{
					tsMS:    0,
					state:   it.State,
					blocked: it.State == "blocked",
				}},
			}
		}
	}
	return timelines
}

func queueCountsAt(timelines map[string]*itemTimeline, atMS int64) (inQueue, blocked int) {
	for _, tl := range timelines {
		n := len(tl.changes)
		if n == 0 || tl.changes[0].tsMS > atMS {
			continue
		}
		// Binary search for the last change with tsMS <= atMS.
		idx := sort.Search(n, func(i int) bool {
			return tl.changes[i].tsMS > atMS
		}) - 1
		if idx < 0 {
			continue
		}
		latest := &tl.changes[idx]
		if !itemmeta.IsFinished(latest.state) {
			inQueue++
			if latest.blocked {
				blocked++
			}
		}
	}
	return inQueue, blocked
}

func projectControlRoomThroughput(
	nowMS, earliestEventMS int64,
	hasEvents, inferredCategory bool,
	landings []landingRow,
	timelines map[string]*itemTimeline,
) []controlRoomThroughputRow {
	windows := []struct {
		label string
		dur   time.Duration
	}{
		{"1h", time.Hour},
		{"24h", 24 * time.Hour},
		{"48h", 48 * time.Hour},
		{"7d", 7 * 24 * time.Hour},
	}
	qNow, _ := queueCountsAt(timelines, nowMS)
	out := make([]controlRoomThroughputRow, 0, len(windows))
	for _, w := range windows {
		startMS := nowMS - w.dur.Milliseconds()
		row := controlRoomThroughputRow{
			Window: w.label,
		}
		for _, l := range landings {
			if l.Kind != "landing" || l.Result != "landed" || l.AtMS == nil {
				continue
			}
			if *l.AtMS < startMS || *l.AtMS > nowMS {
				continue
			}
			row.LandingsTotal++
			switch l.Category {
			case "feature":
				row.LandingsFeature++
			case "fix":
				row.LandingsFix++
			case "doc":
				row.LandingsDoc++
			case "maintenance":
				row.LandingsMaint++
			default:
				row.LandingsMaint++
			}
		}
		for _, tl := range timelines {
			if tl.hasEvents && tl.firstSeenMS >= startMS && tl.firstSeenMS <= nowMS {
				row.ItemsAdded++
			}
		}
		qStart, _ := queueCountsAt(timelines, startMS)
		row.QueueStart = qStart
		row.QueueNow = qNow
		row.NetQueueChange = qNow - qStart
		row.SampleSize = row.LandingsTotal + row.ItemsAdded

		incompleteWindow := hasEvents && earliestEventMS > startMS
		if incompleteWindow || (inferredCategory && row.LandingsTotal > 0) {
			row.Partial = true
		}
		out = append(out, row)
	}
	return out
}

func projectControlRoomQueueTrends(
	nowMS, earliestEventMS int64,
	hasEvents bool,
	landings []landingRow,
	timelines map[string]*itemTimeline,
) map[string]queueTrendSeries {
	windows := []struct {
		label string
		hours int
	}{
		{"24h", 24},
		{"48h", 48},
		{"7d", 7 * 24},
	}
	hourMS := time.Hour.Milliseconds()
	// Precompute the 168 hourly landing counts and queue snapshots once for the 7d window,
	// then slice the trailing 24h / 48h / 7d buckets so we compute 168 snapshots instead of 240.
	maxHours := 7 * 24
	baseStartMS := nowMS - int64(maxHours)*hourMS
	landedByHour := make([]int, maxHours)
	for _, l := range landings {
		if l.Kind != "landing" || l.Result != "landed" || l.AtMS == nil {
			continue
		}
		at := *l.AtMS
		if at < baseStartMS || at >= nowMS {
			continue
		}
		idx := int((at - baseStartMS) / hourMS)
		if idx >= 0 && idx < maxHours {
			landedByHour[idx]++
		}
	}
	allBuckets := make([]queueTrendBucket, maxHours)
	for i := 0; i < maxHours; i++ {
		bStart := baseStartMS + int64(i)*hourMS
		bEnd := bStart + hourMS
		inQ, blocked := queueCountsAt(timelines, bEnd)
		allBuckets[i] = queueTrendBucket{
			StartMS: bStart,
			EndMS:   bEnd,
			InQueue: inQ,
			Blocked: blocked,
			Landed:  landedByHour[i],
		}
	}
	out := make(map[string]queueTrendSeries, len(windows))
	for _, w := range windows {
		startMS := nowMS - int64(w.hours)*hourMS
		offset := maxHours - w.hours
		buckets := make([]queueTrendBucket, w.hours)
		copy(buckets, allBuckets[offset:])
		out[w.label] = queueTrendSeries{
			Window:     w.label,
			Partial:    hasEvents && earliestEventMS > startMS,
			SampleSize: len(buckets),
			Buckets:    buckets,
		}
	}
	return out
}

func normalizeMilestoneBucket(raw string) string {
	trimmed := strings.TrimSpace(raw)
	switch trimmed {
	case "", "Unmilestoned":
		return "Unmilestoned"
	case "Fixer", "Fixers":
		return "Fixers"
	case "Request", "Requests":
		return "Requests"
	default:
		return trimmed
	}
}

func buildMilestoneItemTimelines(landings []landingRow, baseTimelines map[string]*itemTimeline) map[string]*itemTimeline {
	timelines := make(map[string]*itemTimeline, len(baseTimelines))
	for id, tl := range baseTimelines {
		changes := make([]itemStatePoint, len(tl.changes))
		copy(changes, tl.changes)
		timelines[id] = &itemTimeline{
			firstSeenMS: tl.firstSeenMS,
			hasEvents:   tl.hasEvents,
			changes:     changes,
		}
	}

	// Incorporate landing timestamps so items whose landing wasn't echoed as a
	// terminal item.record event still transition from remaining to completed at landing time.
	earliestLandedMS := make(map[string]int64)
	for _, l := range landings {
		if l.Kind != "landing" || l.Result != "landed" || l.AtMS == nil || l.ItemID == "" {
			continue
		}
		if prev, ok := earliestLandedMS[l.ItemID]; !ok || *l.AtMS < prev {
			earliestLandedMS[l.ItemID] = *l.AtMS
		}
	}

	for itemID, landedAtMS := range earliestLandedMS {
		tl := timelines[itemID]
		if tl == nil {
			continue
		}
		if !tl.hasEvents {
			// No item.record history: before landing it was active/in-queue, at landing it completed.
			tl.changes = []itemStatePoint{
				{tsMS: 0, state: itemmeta.StateInQueue},
				{tsMS: landedAtMS, state: itemmeta.StateLanded},
			}
			continue
		}
		alreadyFinished := false
		for _, pt := range tl.changes {
			if itemmeta.IsFinished(pt.state) && pt.tsMS <= landedAtMS {
				alreadyFinished = true
				break
			}
		}
		if !alreadyFinished {
			tl.changes = append(tl.changes, itemStatePoint{
				tsMS:  landedAtMS,
				state: itemmeta.StateLanded,
			})
			sort.Slice(tl.changes, func(i, j int) bool {
				if tl.changes[i].tsMS != tl.changes[j].tsMS {
					return tl.changes[i].tsMS < tl.changes[j].tsMS
				}
				return tl.changes[i].seq < tl.changes[j].seq
			})
		}
	}

	return timelines
}

func milestoneCountsAt(timelines map[string]*itemTimeline, itemIDs []string, atMS int64) (remaining, completed int) {
	for _, id := range itemIDs {
		tl := timelines[id]
		if tl == nil {
			continue
		}
		var latest *itemStatePoint
		for i := range tl.changes {
			if tl.changes[i].tsMS <= atMS {
				latest = &tl.changes[i]
			} else {
				break
			}
		}
		if latest == nil {
			continue
		}
		if itemmeta.IsFinished(latest.state) {
			completed++
		} else {
			remaining++
		}
	}
	return remaining, completed
}

func projectControlRoomMilestoneBurndown(
	nowMS, earliestEventMS int64,
	hasEvents bool,
	items []storeItem,
	landings []landingRow,
	baseTimelines map[string]*itemTimeline,
) map[string]milestoneBurndownSeries {
	sortedItems := make([]storeItem, len(items))
	copy(sortedItems, items)
	sort.SliceStable(sortedItems, func(i, j int) bool {
		return rankBefore(sortedItems[i].Rank, sortedItems[i].ItemID, sortedItems[j].Rank, sortedItems[j].ItemID)
	})

	operational := map[string]bool{
		"Fixers":       true,
		"Requests":     true,
		"Unmilestoned": true,
	}
	milestoneOrder := make([]string, 0)
	seen := make(map[string]bool)
	byMilestone := make(map[string][]string)

	for _, it := range sortedItems {
		ms := normalizeMilestoneBucket(it.RoadmapMilestone)
		byMilestone[ms] = append(byMilestone[ms], it.ItemID)
		if !operational[ms] && !seen[ms] {
			seen[ms] = true
			milestoneOrder = append(milestoneOrder, ms)
		}
	}
	for _, op := range []string{"Fixers", "Requests", "Unmilestoned"} {
		if len(byMilestone[op]) > 0 {
			milestoneOrder = append(milestoneOrder, op)
		}
	}

	timelines := buildMilestoneItemTimelines(landings, baseTimelines)
	windows := []struct {
		label string
		hours int
	}{
		{"24h", 24},
		{"48h", 48},
		{"7d", 7 * 24},
	}

	out := make(map[string]milestoneBurndownSeries, len(windows))
	hourMS := time.Hour.Milliseconds()
	for _, w := range windows {
		startMS := nowMS - int64(w.hours)*hourMS
		milestones := make([]milestoneBurndownMilestone, 0, len(milestoneOrder))
		for _, ms := range milestoneOrder {
			itemIDs := byMilestone[ms]
			buckets := make([]milestoneBurndownPoint, 0, w.hours)
			for i := 0; i < w.hours; i++ {
				bStart := startMS + int64(i)*hourMS
				bEnd := bStart + hourMS
				rem, comp := milestoneCountsAt(timelines, itemIDs, bEnd)
				buckets = append(buckets, milestoneBurndownPoint{
					StartMS:   bStart,
					EndMS:     bEnd,
					Remaining: rem,
					Completed: comp,
				})
			}
			milestones = append(milestones, milestoneBurndownMilestone{
				Milestone: ms,
				Buckets:   buckets,
			})
		}
		out[w.label] = milestoneBurndownSeries{
			Window:     w.label,
			Partial:    hasEvents && earliestEventMS > startMS,
			SampleSize: w.hours,
			Milestones: milestones,
		}
	}
	return out
}

type efficiencyEventSample struct {
	tsMS  int64
	value float64
}

func projectControlRoomEfficiencySQL(
	r *store.Reader,
	nowMS, earliestEventMS int64,
	hasEvents bool,
	items []storeItem,
	runs []storeRun,
	usageRuns []storeRun,
	landings []landingRow,
	ticks []storeTick,
) ([]controlRoomEfficiencyRow, error) {
	landedItems := make(map[string]bool)
	for _, it := range items {
		if it.State == "landed" {
			landedItems[it.ItemID] = true
		}
	}
	for _, l := range landings {
		if l.Kind == "landing" && l.Result == "landed" && l.ItemID != "" {
			landedItems[l.ItemID] = true
		}
	}

	minWindowMS := nowMS - (7 * 24 * time.Hour).Milliseconds()
	var fastGateCPU []efficiencyEventSample
	var laneGateCPU []efficiencyEventSample
	var contentionTS []int64
	telemetryPath := filepath.Join(filepath.Dir(r.StorePath()), "telemetry.db")
	// Efficiency sums and percentiles come from the bounded control_room_rollups rows
	// (at most 24 hourly and 7 daily buckets per kind). Raw telemetry samples are not
	// replayed and no state.db watermark is consulted.
	rollups, err := telemetry.ReadControlRoomRollups(context.Background(), telemetryPath, time.UnixMilli(minWindowMS), time.UnixMilli(nowMS).Add(time.Millisecond))
	if err != nil {
		return nil, err
	}
	var rollupFastGate, rollupLaneGate []efficiencyEventSample
	for _, row := range rollups {
		if row.Count <= 0 {
			continue
		}
		// Hourly buckets cover the last 24 hours; a daily bucket that reaches into that
		// span would count the same samples twice, so only older daily buckets are used.
		if row.Bucket == telemetry.Bucket1d && row.BucketStartMilli+24*time.Hour.Milliseconds() > nowMS-24*time.Hour.Milliseconds() {
			continue
		}
		values := row.Values
		if len(values) == 0 {
			values = []float64{row.Sum / float64(row.Count)}
		}
		for _, value := range values {
			sample := efficiencyEventSample{tsMS: row.BucketStartMilli, value: value}
			switch row.Kind {
			case "drain.fast-gate-timing":
				rollupFastGate = append(rollupFastGate, sample)
			case "drain.lane-cpu":
				rollupLaneGate = append(rollupLaneGate, sample)
			}
		}
	}
	fastGateCPU = append(fastGateCPU, rollupFastGate...)
	laneGateCPU = append(laneGateCPU, rollupLaneGate...)

	rows, err := r.Query(`SELECT kind, ts, fast_cpu, lane_category, lane_cpu FROM (
		SELECT kind, ts,
			CASE WHEN kind = 'drain.fast-gate-timing' AND json_valid(payload) THEN json_extract(payload, '$.total_cpu_ms') END AS fast_cpu,
			CASE WHEN kind = 'drain.lane-cpu' AND json_valid(payload) THEN COALESCE(json_extract(payload, '$.category'), '') END AS lane_category,
			CASE WHEN kind = 'drain.lane-cpu' AND json_valid(payload) THEN json_extract(payload, '$.cpu_time_ms') END AS lane_cpu
		FROM events
		WHERE kind IN ('drain.fast-gate-timing', 'drain.lane-cpu', 'drain.candidate-regate', 'drain.candidate-rewrite-conflict', 'drain.join-conflict')
		  AND ts >= ? AND ts <= ?
		ORDER BY ts DESC, seq DESC LIMIT 200)`, minWindowMS, nowMS)
	if err != nil && !isMissingTable(err) {
		return nil, err
	}
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var kind string
			var tsMS int64
			var fastCPU *int64
			var laneCat *string
			var laneCPU *int64
			if err := rows.Scan(&kind, &tsMS, &fastCPU, &laneCat, &laneCPU); err != nil {
				return nil, err
			}
			switch kind {
			case "drain.fast-gate-timing":
				if len(rollupFastGate) > 0 {
					continue
				}
				if fastCPU != nil && *fastCPU >= 0 {
					fastGateCPU = append(fastGateCPU, efficiencyEventSample{tsMS: tsMS, value: float64(*fastCPU)})
				}
			case "drain.lane-cpu":
				if len(rollupLaneGate) > 0 {
					continue
				}
				if laneCat != nil && (*laneCat == "pre-gate" || *laneCat == "post-gate") && laneCPU != nil && *laneCPU >= 0 {
					laneGateCPU = append(laneGateCPU, efficiencyEventSample{tsMS: tsMS, value: float64(*laneCPU)})
				}
			case "drain.candidate-regate", "drain.candidate-rewrite-conflict", "drain.join-conflict":
				contentionTS = append(contentionTS, tsMS)
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	windows := []struct {
		label string
		dur   time.Duration
	}{
		{"24h", 24 * time.Hour},
		{"7d", 7 * 24 * time.Hour},
	}

	out := make([]controlRoomEfficiencyRow, 0, len(windows))
	for _, w := range windows {
		startMS := nowMS - w.dur.Milliseconds()
		incomplete := hasEvents && earliestEventMS > startMS

		// 1. Load-invariant gate CPU median (ms) from drain.fast-gate-timing or drain.lane-cpu
		var cpuSamples []float64
		for _, s := range fastGateCPU {
			if s.tsMS >= startMS && s.tsMS <= nowMS {
				cpuSamples = append(cpuSamples, s.value)
			}
		}
		if len(cpuSamples) == 0 {
			for _, s := range laneGateCPU {
				if s.tsMS >= startMS && s.tsMS <= nowMS {
					cpuSamples = append(cpuSamples, s.value)
				}
			}
		}
		var cpuMedian *float64
		if len(cpuSamples) > 0 {
			sort.Float64s(cpuSamples)
			n := len(cpuSamples)
			med := cpuSamples[n/2]
			if n%2 == 0 {
				med = (cpuSamples[n/2-1] + cpuSamples[n/2]) / 2
			}
			if !math.IsNaN(med) && !math.IsInf(med, 0) {
				cpuMedian = &med
			}
		}

		// 2. Over-budget rate from drain_passes
		var gatedPasses, overBudgetPasses int
		for _, t := range ticks {
			if t.StartedAtMS < startMS || t.StartedAtMS > nowMS {
				continue
			}
			if t.GateMS > 0 || t.GateBudgetMS > 0 || t.OverBudget {
				gatedPasses++
				if t.OverBudget {
					overBudgetPasses++
				}
			}
		}
		var overBudgetRate *float64
		if gatedPasses > 0 {
			rate := float64(overBudgetPasses) / float64(gatedPasses)
			overBudgetRate = &rate
		}

		// 3. Spend goodput (% of run tokens or time belonging to landed items)
		var winRuns []storeRun
		for _, ur := range usageRuns {
			if ur.StartedAtMS > 0 && ur.StartedAtMS >= startMS && ur.StartedAtMS <= nowMS {
				winRuns = append(winRuns, ur)
			}
		}
		var goodput *float64
		goodputPartial := incomplete
		if len(winRuns) > 0 {
			var totalTok, landedTok int64
			var totalDurMS, landedDurMS int64
			for _, ur := range winRuns {
				var tok int64
				if ur.UsageTokens != nil && *ur.UsageTokens > 0 {
					tok = *ur.UsageTokens
				} else if ur.EventSeq > 0 {
					if u, err := readUsage(r, ur); err == nil && u.Tokens != nil && *u.Tokens > 0 {
						tok = *u.Tokens
					}
				}
				if tok > 0 {
					totalTok += tok
					if landedItems[ur.ItemID] {
						landedTok += tok
					}
				}
				if ur.StartedAtMS > 0 && ur.FinishedAtMS >= ur.StartedAtMS {
					d := ur.FinishedAtMS - ur.StartedAtMS
					totalDurMS += d
					if landedItems[ur.ItemID] {
						landedDurMS += d
					}
				}
			}
			if totalTok > 0 {
				gp := float64(landedTok) / float64(totalTok)
				goodput = &gp
			} else if totalDurMS > 0 {
				gp := float64(landedDurMS) / float64(totalDurMS)
				goodput = &gp
				goodputPartial = true
			}
		}

		// 4. Wheel-spin rate (% of active/recent items in window with >= 3 failed/aborted runs)
		recentItems := make(map[string]bool)
		itemFails := make(map[string]int)
		for _, run := range runs {
			if run.ItemID == "" {
				continue
			}
			inWin := run.StartedAtMS > 0 && run.StartedAtMS >= startMS && run.StartedAtMS <= nowMS
			if inWin {
				recentItems[run.ItemID] = true
			}
			st := strings.ToLower(strings.TrimSpace(run.State))
			if st == "failed" || st == "aborted" {
				itemFails[run.ItemID]++
			}
		}
		var wheelSpinRate *float64
		if len(recentItems) > 0 {
			spinning := 0
			for id := range recentItems {
				if itemFails[id] >= anomalies.DefaultWheelSpinningAttempts {
					spinning++
				}
			}
			rate := float64(spinning) / float64(len(recentItems))
			wheelSpinRate = &rate
		}

		// 5. Rebase/rejudge contention
		contentionCount := 0
		contentionSample := 0
		for _, l := range landings {
			if l.AtMS == nil || *l.AtMS < startMS || *l.AtMS > nowMS {
				continue
			}
			contentionSample++
			if l.Kind == "landing" && l.Result == "squash-conflict" {
				contentionCount++
			}
		}
		for _, tsMS := range contentionTS {
			if tsMS >= startMS && tsMS <= nowMS {
				contentionCount++
				contentionSample++
			}
		}

		rowPartial := incomplete || len(cpuSamples) == 0 || gatedPasses == 0 || len(winRuns) == 0 || len(recentItems) == 0
		totalSamples := len(cpuSamples) + gatedPasses + len(winRuns) + len(recentItems) + contentionSample

		out = append(out, controlRoomEfficiencyRow{
			Window: w.label,
			GateCPUMedianMS: controlRoomMetric{
				Value:      cpuMedian,
				SampleSize: len(cpuSamples),
				Partial:    incomplete || len(cpuSamples) == 0,
			},
			OverBudgetRate: controlRoomMetric{
				Value:      overBudgetRate,
				SampleSize: gatedPasses,
				Partial:    incomplete || gatedPasses == 0,
			},
			SpendGoodput: controlRoomMetric{
				Value:      goodput,
				SampleSize: len(winRuns),
				Partial:    goodputPartial || len(winRuns) == 0,
			},
			WheelSpinRate: controlRoomMetric{
				Value:      wheelSpinRate,
				SampleSize: len(recentItems),
				Partial:    incomplete || len(recentItems) == 0,
			},
			RebaseRejudgeContention: controlRoomCountMetric{
				Count:      contentionCount,
				SampleSize: contentionSample,
				Partial:    incomplete,
			},
			SampleSize: totalSamples,
			Partial:    rowPartial,
		})
	}
	return out, nil
}

func heatmapMilestoneBucket(raw string) string {
	trimmed := strings.TrimSpace(raw)
	switch trimmed {
	case "", "Unmilestoned":
		return "Unmilestoned"
	case "Fixer", "Fixers":
		return "Fixers"
	case "Request", "Requests":
		return "Requests"
	default:
		return trimmed
	}
}

func isOperationalHeatmapMilestone(ms string) bool {
	return ms == "Fixers" || ms == "Requests" || ms == "Unmilestoned"
}

func operationalHeatmapOrder(ms string) int {
	switch ms {
	case "Fixers":
		return 1
	case "Requests":
		return 2
	case "Unmilestoned":
		return 3
	default:
		return 0
	}
}

type heatmapRunInterval struct {
	milestone string
	startMS   int64
	endMS     int64
}

func intervalOverlapsBucket(rStart, rEnd, bStart, bEnd int64) bool {
	if rEnd > rStart {
		return rStart < bEnd && rEnd > bStart
	}
	return rStart >= bStart && rStart < bEnd
}

func sweepPeakConcurrency(intervals [][2]int64) int {
	if len(intervals) == 0 {
		return 0
	}
	type sweepEvent struct {
		ts    int64
		delta int
	}
	events := make([]sweepEvent, 0, len(intervals)*2)
	hasPoint := false
	for _, iv := range intervals {
		if iv[1] > iv[0] {
			events = append(events,
				sweepEvent{ts: iv[0], delta: 1},
				sweepEvent{ts: iv[1], delta: -1},
			)
		} else {
			hasPoint = true
		}
	}
	sort.Slice(events, func(i, j int) bool {
		if events[i].ts != events[j].ts {
			return events[i].ts < events[j].ts
		}
		// End (-1) before Start (+1) so back-to-back runs do not stack.
		return events[i].delta < events[j].delta
	})
	cur := 0
	peak := 0
	for _, ev := range events {
		cur += ev.delta
		if cur > peak {
			peak = cur
		}
	}
	if peak == 0 && hasPoint {
		peak = 1
	}
	return peak
}

func projectControlRoomParallelHeatmap(
	nowMS, earliestEventMS int64,
	hasEvents bool,
	items []storeItem,
	runs []storeRun,
) map[string]parallelHeatmapSeries {
	itemMap := make(map[string]storeItem, len(items))
	for _, it := range items {
		itemMap[it.ItemID] = it
	}

	sortedItems := make([]storeItem, len(items))
	copy(sortedItems, items)
	sort.SliceStable(sortedItems, func(i, j int) bool {
		return rankBefore(sortedItems[i].Rank, sortedItems[i].ItemID, sortedItems[j].Rank, sortedItems[j].ItemID)
	})
	roadmapOrder := make(map[string]int)
	for _, it := range sortedItems {
		ms := heatmapMilestoneBucket(it.RoadmapMilestone)
		if isOperationalHeatmapMilestone(ms) {
			continue
		}
		if _, exists := roadmapOrder[ms]; !exists {
			roadmapOrder[ms] = len(roadmapOrder)
		}
	}

	hasUnboundedRun := false
	intervals := make([]heatmapRunInterval, 0, len(runs))
	for _, run := range runs {
		if run.StartedAtMS <= 0 {
			hasUnboundedRun = true
			continue
		}
		rStart := run.StartedAtMS
		rEnd := run.FinishedAtMS
		if rEnd <= 0 || rEnd < rStart {
			if run.State == "running" {
				rEnd = nowMS
				if rEnd < rStart {
					rEnd = rStart
				}
			} else {
				rEnd = rStart
			}
		}
		ms := "Unmilestoned"
		if it, ok := itemMap[run.ItemID]; ok {
			ms = heatmapMilestoneBucket(it.RoadmapMilestone)
		}
		intervals = append(intervals, heatmapRunInterval{
			milestone: ms,
			startMS:   rStart,
			endMS:     rEnd,
		})
	}

	hourMS := time.Hour.Milliseconds()
	windows := []struct {
		label       string
		bucketCount int
		bucketMS    int64
	}{
		{"24h", 24, hourMS},
		{"48h", 24, 2 * hourMS},
		{"7d", 28, 6 * hourMS},
	}

	out := make(map[string]parallelHeatmapSeries, len(windows))
	for _, w := range windows {
		startMS := nowMS - int64(w.bucketCount)*w.bucketMS
		buckets := make([]parallelHeatmapBucket, w.bucketCount)
		for i := 0; i < w.bucketCount; i++ {
			bStart := startMS + int64(i)*w.bucketMS
			buckets[i] = parallelHeatmapBucket{
				StartMS: bStart,
				EndMS:   bStart + w.bucketMS,
			}
		}

		byMilestone := make(map[string][]heatmapRunInterval)
		sampleSize := 0
		for _, iv := range intervals {
			if !intervalOverlapsBucket(iv.startMS, iv.endMS, startMS, nowMS) {
				continue
			}
			byMilestone[iv.milestone] = append(byMilestone[iv.milestone], iv)
			sampleSize++
		}

		milestones := make([]string, 0, len(byMilestone))
		for ms := range byMilestone {
			milestones = append(milestones, ms)
		}
		sort.Slice(milestones, func(i, j int) bool {
			a, b := milestones[i], milestones[j]
			aOp, bOp := operationalHeatmapOrder(a), operationalHeatmapOrder(b)
			if (aOp > 0) != (bOp > 0) {
				return aOp == 0
			}
			if aOp > 0 && bOp > 0 {
				return aOp < bOp
			}
			aOrd, aHas := roadmapOrder[a]
			bOrd, bHas := roadmapOrder[b]
			if aHas && bHas && aOrd != bOrd {
				return aOrd < bOrd
			}
			if aHas != bHas {
				return aHas
			}
			return a < b
		})

		rows := make([]parallelHeatmapRow, 0, len(milestones))
		var maxIntensity float64
		var maxPeak int
		var maxRunCount int

		for _, ms := range milestones {
			msRuns := byMilestone[ms]
			cells := make([]parallelHeatmapCell, w.bucketCount)
			rowPeak := 0
			var rowLaneMS int64

			for i := 0; i < w.bucketCount; i++ {
				bStart := buckets[i].StartMS
				bEnd := buckets[i].EndMS
				var clamped [][2]int64
				var laneMS int64
				runCount := 0
				for _, iv := range msRuns {
					if !intervalOverlapsBucket(iv.startMS, iv.endMS, bStart, bEnd) {
						continue
					}
					runCount++
					cs := iv.startMS
					if cs < bStart {
						cs = bStart
					}
					ce := iv.endMS
					if ce > bEnd {
						ce = bEnd
					}
					if ce < cs {
						ce = cs
					}
					laneMS += ce - cs
					clamped = append(clamped, [2]int64{cs, ce})
				}
				peak := sweepPeakConcurrency(clamped)
				intensity := float64(laneMS) / float64(w.bucketMS)
				if math.IsNaN(intensity) || math.IsInf(intensity, 0) {
					intensity = 0
				} else {
					intensity = math.Round(intensity*10000) / 10000
				}
				if runCount > 0 {
					buckets[i].ActiveMilestones++
				}
				if peak > rowPeak {
					rowPeak = peak
				}
				rowLaneMS += laneMS
				if intensity > maxIntensity {
					maxIntensity = intensity
				}
				if peak > maxPeak {
					maxPeak = peak
				}
				if runCount > maxRunCount {
					maxRunCount = runCount
				}
				cells[i] = parallelHeatmapCell{
					RunCount:       runCount,
					PeakConcurrent: peak,
					LaneMS:         laneMS,
					Intensity:      intensity,
				}
			}

			rows = append(rows, parallelHeatmapRow{
				Milestone:      ms,
				TotalRuns:      len(msRuns),
				PeakConcurrent: rowPeak,
				TotalLaneMS:    rowLaneMS,
				Cells:          cells,
			})
		}

		concurrentBuckets := 0
		for _, b := range buckets {
			if b.ActiveMilestones > 1 {
				concurrentBuckets++
			}
		}

		out[w.label] = parallelHeatmapSeries{
			Window:            w.label,
			BucketMS:          w.bucketMS,
			Partial:           (hasEvents && earliestEventMS > startMS) || hasUnboundedRun,
			SampleSize:        sampleSize,
			ConcurrentBuckets: concurrentBuckets,
			MaxIntensity:      maxIntensity,
			MaxPeakConcurrent: maxPeak,
			MaxRunCount:       maxRunCount,
			Buckets:           buckets,
			Rows:              rows,
		}
	}
	return out
}

const queueFrontDefaultLimit = 25

func projectControlRoomQueueFront(items []storeItem, runs []storeRun) queueFrontSummary {
	inOrder := make([]storeItem, 0, len(items))
	for _, it := range items {
		if itemmeta.InOrder(it.State) {
			inOrder = append(inOrder, it)
		}
	}
	sort.SliceStable(inOrder, func(i, j int) bool {
		return rankBefore(inOrder[i].Rank, inOrder[i].ItemID, inOrder[j].Rank, inOrder[j].ItemID)
	})

	totalInQueue := len(inOrder)
	top := inOrder
	if len(top) > queueFrontDefaultLimit {
		top = top[:queueFrontDefaultLimit]
	}

	runningItems := make(map[string]bool)
	for _, run := range runs {
		if run.State == "running" && run.ItemID != "" {
			runningItems[run.ItemID] = true
		}
	}

	operational := map[string]bool{
		"Fixers":       true,
		"Requests":     true,
		"Unmilestoned": true,
	}
	roadmapOrder := make([]string, 0)
	seenRoadmap := make(map[string]bool)
	byMilestone := make(map[string]*queueFrontMilestoneRow)

	for _, it := range top {
		ms := normalizeMilestoneBucket(it.RoadmapMilestone)
		row := byMilestone[ms]
		if row == nil {
			row = &queueFrontMilestoneRow{Milestone: ms}
			byMilestone[ms] = row
			if !operational[ms] && !seenRoadmap[ms] {
				seenRoadmap[ms] = true
				roadmapOrder = append(roadmapOrder, ms)
			}
		}
		row.Count++
		if runningItems[it.ItemID] || it.State == "working" || it.State == "running" {
			row.Running++
		} else if it.State == "blocked" || it.Waiter != "" || it.OwnerOwed != nil {
			row.Blocked++
		} else {
			row.Queued++
		}
	}

	rows := make([]queueFrontMilestoneRow, 0, len(byMilestone))
	for _, ms := range roadmapOrder {
		rows = append(rows, *byMilestone[ms])
	}
	for _, op := range []string{"Fixers", "Requests", "Unmilestoned"} {
		if row := byMilestone[op]; row != nil {
			rows = append(rows, *row)
		}
	}

	return queueFrontSummary{
		Limit:        queueFrontDefaultLimit,
		TopN:         len(top),
		TotalInQueue: totalInQueue,
		ByMilestone:  rows,
	}
}

func projectControlRoomLandedVelocity(
	nowMS, earliestEventMS int64,
	hasEvents bool,
	items []storeItem,
	landings []landingRow,
) map[string]landedVelocitySeries {
	sortedItems := make([]storeItem, len(items))
	copy(sortedItems, items)
	sort.SliceStable(sortedItems, func(i, j int) bool {
		return rankBefore(sortedItems[i].Rank, sortedItems[i].ItemID, sortedItems[j].Rank, sortedItems[j].ItemID)
	})

	operational := map[string]bool{
		"Fixers":       true,
		"Requests":     true,
		"Unmilestoned": true,
	}
	roadmapOrder := make([]string, 0)
	seen := make(map[string]bool)
	for _, it := range sortedItems {
		ms := normalizeMilestoneBucket(it.RoadmapMilestone)
		if !operational[ms] && !seen[ms] {
			seen[ms] = true
			roadmapOrder = append(roadmapOrder, ms)
		}
	}

	windows := []struct {
		label string
		dur   time.Duration
	}{
		{"2h", 2 * time.Hour},
		{"6h", 6 * time.Hour},
		{"24h", 24 * time.Hour},
	}

	out := make(map[string]landedVelocitySeries, len(windows))
	for _, w := range windows {
		startMS := nowMS - w.dur.Milliseconds()
		byMilestone := make(map[string]*landedVelocityMilestoneRow)
		extraMilestones := make([]string, 0)
		seenExtra := make(map[string]bool)
		totalLanded := 0

		for _, l := range landings {
			if l.Kind != "landing" || l.Result != "landed" || l.AtMS == nil {
				continue
			}
			if *l.AtMS < startMS || *l.AtMS > nowMS {
				continue
			}
			ms := normalizeMilestoneBucket(l.RoadmapMilestone)
			row := byMilestone[ms]
			if row == nil {
				row = &landedVelocityMilestoneRow{Milestone: ms}
				byMilestone[ms] = row
				if !operational[ms] && !seen[ms] && !seenExtra[ms] {
					seenExtra[ms] = true
					extraMilestones = append(extraMilestones, ms)
				}
			}
			totalLanded++
			row.Count++
			switch l.Category {
			case "feature":
				row.Features++
			case "fix":
				row.Fixes++
			case "doc":
				row.Docs++
			case "maintenance":
				row.Maintenance++
			default:
				row.Maintenance++
			}
		}

		sort.Strings(extraMilestones)
		rows := make([]landedVelocityMilestoneRow, 0, len(byMilestone))
		for _, ms := range roadmapOrder {
			if row := byMilestone[ms]; row != nil {
				rows = append(rows, *row)
			}
		}
		for _, ms := range extraMilestones {
			if row := byMilestone[ms]; row != nil {
				rows = append(rows, *row)
			}
		}
		if len(byMilestone) > 0 {
			for _, op := range []string{"Fixers", "Requests", "Unmilestoned"} {
				if row := byMilestone[op]; row != nil {
					rows = append(rows, *row)
				}
			}
		}

		out[w.label] = landedVelocitySeries{
			Window:      w.label,
			TotalLanded: totalLanded,
			Partial:     hasEvents && earliestEventMS > startMS,
			SampleSize:  totalLanded,
			ByMilestone: rows,
		}
	}
	return out
}
