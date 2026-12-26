package whyview

import (
	"database/sql"
	"errors"
	"sort"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/desk"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

type WhyCachedSummary struct {
	Capacity      WhyCapacity              `json:"capacity"`
	LoopLive      *bool                    `json:"loop_live"`
	Alarms        []alarms.Alarm           `json:"alarms"`
	Cutoff        *WhyCutoffSummary        `json:"cutoff"`
	Disposition   *WhyDispositionSummary   `json:"disposition"`
	Buckets       map[holdrules.Bucket]int `json:"buckets"`
	HoldsByReason []WhyHoldReason          `json:"holds_by_reason"`
	Running       []WhyRunningItem         `json:"running"`
}

type WhyCapacity struct {
	Ordinary WhyPoolCapacity `json:"ordinary"`
	Express  WhyPoolCapacity `json:"express"`
}

type WhyPoolCapacity = readiness.CapacityPool

type WhyCutoffSummary struct {
	Name         string `json:"name"`
	PastCutoff   int    `json:"past_cutoff"`
	AdmittedOnly bool   `json:"admitted_only"`
}

type WhyDispositionSummary struct {
	InputSeq    int64  `json:"input_seq"`
	AgeMS       *int64 `json:"age_ms"`
	Complete    bool   `json:"complete"`
	CacheStatus string `json:"cache_status"`
	Covered     int    `json:"covered"`
	Total       int    `json:"total"`
}

type WhyHoldReason struct {
	Reason   string           `json:"reason"`
	Bucket   holdrules.Bucket `json:"bucket"`
	Count    int              `json:"count"`
	Examples []string         `json:"examples"`
}

type WhyRunningItem struct {
	ItemID    string `json:"item_id"`
	Seat      string `json:"seat"`
	ElapsedMS *int64 `json:"elapsed_ms"`
}

// ReadWhyCachedSummary observes live state and the persisted plan without computing a new plan.
func ReadWhyCachedSummary(r *store.Reader, path string, now, presenceAt time.Time, expressDefault *int, all bool) (WhyCachedSummary, error) {
	out := WhyCachedSummary{HoldsByReason: []WhyHoldReason{}, Running: []WhyRunningItem{}}
	if err := out.readCapacity(r, path, now, presenceAt, expressDefault); err != nil {
		return out, storelog.ReadFailure(err)
	}
	active, err := alarms.Read(r, now, nil)
	if err != nil {
		return out, storelog.ReadFailure(err)
	}
	out.Alarms = append([]alarms.Alarm{}, active...)
	var state heavy.CutoffState
	if err := heavy.ReadCutoffFromReader(r, &state); err != nil {
		return out, storelog.ReadFailure(err)
	}
	if state.Cutoff != nil {
		out.Cutoff = &WhyCutoffSummary{Name: state.Cutoff.Target, AdmittedOnly: !all}
	}
	plan, err := readiness.ReadQueueDispositionSnapshot(r)
	if err != nil {
		return out, storelog.ReadFailure(err)
	}
	out.Buckets = readiness.QueueBuckets()
	if plan != nil {
		cacheStatus, ageMS, err := readiness.DispositionCacheStatus(r, now)
		if err != nil {
			return out, storelog.ReadFailure(err)
		}
		out.Disposition = &WhyDispositionSummary{InputSeq: plan.InputSeq, AgeMS: ageMS, Complete: plan.Complete, CacheStatus: cacheStatus}
	}
	if plan != nil || out.Cutoff != nil {
		if err := out.readQueue(r, state.Cutoff, plan); err != nil {
			return out, storelog.ReadFailure(err)
		}
	}
	return out, nil
}

func (out *WhyCachedSummary) readCapacity(r *store.Reader, path string, now, presenceAt time.Time, expressDefault *int) error {
	lanes, live, err := LiveLoopLanes(r, path, presenceAt)
	if err == nil {
		out.LoopLive = &live
	} else if !errors.Is(err, ErrLoopPresenceUnknown) {
		return err
	}
	ordinary := 2 // The loop's built-in limit when no target or live lane set exists.
	if live {
		ordinary = 0
		for _, lane := range lanes {
			if !drainmodel.IsExpressLane(lane) && !desk.DocumentDesk(lane) {
				ordinary++
			}
		}
	} else if err := r.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, runtimeconfig.OrdinaryLanes).Scan(&ordinary); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	out.Capacity.Ordinary.Limit = ordinary
	override, found, err := runtimeconfig.ReadExpressOverrideFromReader(r)
	if err != nil {
		return err
	}
	out.Capacity.Express.Limit, _ = runtimeconfig.ResolveExpressLimit(ordinary, 0, override, found)
	if !found {
		express := 0
		for _, lane := range lanes {
			if drainmodel.IsExpressLane(lane) {
				express++
			}
		}
		if express > 0 {
			out.Capacity.Express.Limit = express
		} else if expressDefault != nil {
			out.Capacity.Express.Limit = *expressDefault
		}
	}

	// A staged run reserves capacity but isn't running yet. A lease without a live
	// run also reserves its lane; matching by lane avoids counting both at handoff.
	rows, err := r.Query(`WITH active AS MATERIALIZED (
		SELECT run_id, item_id, lane_id, seat, state, started_at FROM runs
		WHERE state IN ('staged','running','stopping')
	)
	SELECT COALESCE(a.item_id, ''), COALESCE(a.lane_id, ''), COALESCE(NULLIF(a.seat, ''), i.seat, ''),
		a.state, a.started_at, COALESCE(i.express, 0)
	FROM active a LEFT JOIN items i ON i.item_id = a.item_id
	UNION ALL
	SELECT COALESCE(prior.item_id, ''), l.lane_id, COALESCE(NULLIF(prior.seat, ''), i.seat, ''),
		CASE WHEN l.retention_state = 'examining' THEN 'examining' ELSE l.state END, 0, COALESCE(i.express, 0)
	FROM lanes l LEFT JOIN runs prior ON prior.run_id = l.run_id
	LEFT JOIN items i ON i.item_id = COALESCE(prior.item_id, l.lane_id)
	WHERE l.state = 'leased' AND (l.leased_until IS NULL OR l.leased_until > ?)
		AND NOT EXISTS (SELECT 1 FROM active a WHERE a.run_id = l.run_id OR a.lane_id = l.lane_id)
	ORDER BY 1, 2`, presenceAt.UnixMilli())
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, lane, seat, state string
		var started int64
		var express bool
		if err := rows.Scan(&id, &lane, &seat, &state, &started, &express); err != nil {
			return err
		}
		if seat != item.SeatMechanic && !desk.DocumentDesk(lane) && lane != drainmodel.CodeAuditLane {
			pool := &out.Capacity.Ordinary
			if express || drainmodel.IsExpressLane(lane) {
				pool = &out.Capacity.Express
			}
			switch state {
			case "running", "stopping":
				pool.Workers++
			case "examining":
				pool.Examining++
			default:
				pool.Reserved++
			}
		}
		if id != "" && (state == "running" || state == "stopping") {
			out.Running = append(out.Running, WhyRunningItem{ItemID: id, Seat: seat, ElapsedMS: whyElapsedMS(now, started)})
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	out.Capacity.Ordinary = readiness.ProjectCapacity(out.Capacity.Ordinary.Workers, out.Capacity.Ordinary.Examining, out.Capacity.Ordinary.Reserved, out.Capacity.Ordinary.Limit)
	out.Capacity.Express = readiness.ProjectCapacity(out.Capacity.Express.Workers, out.Capacity.Express.Examining, out.Capacity.Express.Reserved, out.Capacity.Express.Limit)
	return nil
}

func (out *WhyCachedSummary) readQueue(r *store.Reader, cutoff *heavy.MilestoneCutoff, plan *readiness.QueueDisposition) error {
	items, err := readWhySummaryItems(r)
	if err != nil {
		return err
	}
	var admitted map[string]bool
	if cutoff != nil && cutoff.Kind == "milestone" {
		admitted, err = planner.MilestoneAdmittedSet(r, cutoff)
		if err != nil {
			return err
		}
	}
	holds := map[string]*WhyHoldReason{}
	cutoffTotal, cutoffAdmitted := 0, 0
	for _, queued := range items {
		pastCutoff := planner.MilestoneCutoffHoldWithMembership(cutoff, planner.ItemRow{
			ItemID: queued.ItemID, Rank: queued.Rank, RoadmapMilestone: queued.RoadmapMilestone, Express: queued.Express,
			IntakeSource: queued.IntakeSource, RepairKind: queued.RepairKind,
		}, admitted[queued.ItemID]) != ""
		if out.Cutoff != nil {
			cutoffTotal++
			if !pastCutoff {
				cutoffAdmitted++
			}
		}
		if plan == nil {
			continue
		}
		out.Disposition.Total++
		entry, ok := plan.Items[queued.ItemID]
		if !ok || (!entry.Runnable && entry.Hold.Reason == "") {
			if queued.State == "blocked" {
				if pastCutoff && out.Cutoff.AdmittedOnly {
					continue
				}
				out.Disposition.Covered++
				reason := "state-blocked"
				h := holds[reason]
				if h == nil {
					h = &WhyHoldReason{Reason: reason, Bucket: holdrules.BucketWaiting}
					holds[reason] = h
				}
				readiness.AddQueueBucket(out.Buckets, h.Bucket, 1)
				h.Count++
				if len(h.Examples) < 3 {
					h.Examples = append(h.Examples, queued.ItemID)
				}
			}
			continue
		}
		out.Disposition.Covered++
		// An item can start after the cached plan and still be in-queue.
		if queued.Active || (pastCutoff && out.Cutoff.AdmittedOnly) {
			continue
		}
		if entry.Runnable {
			readiness.AddQueueBucket(out.Buckets, holdrules.BucketReady, 1)
			continue
		}
		reason := entry.Hold.Reason
		h := holds[reason]
		if h == nil {
			// This is the bucket for a cached planner decision, not a fresh check
			// of the question or condition that caused the planner to hold the item.
			h = &WhyHoldReason{Reason: reason, Bucket: holdrules.For(reason).Bucket}
			holds[reason] = h
		}
		readiness.AddQueueBucket(out.Buckets, h.Bucket, 1)
		h.Count++
		if len(h.Examples) < 3 {
			h.Examples = append(h.Examples, queued.ItemID)
		}
	}
	if out.Cutoff != nil {
		out.Cutoff.PastCutoff = readiness.PastCutoffCount(cutoffTotal, cutoffAdmitted)
	}
	for _, h := range holds {
		out.HoldsByReason = append(out.HoldsByReason, *h)
	}
	sort.Slice(out.HoldsByReason, func(i, j int) bool {
		a, b := out.HoldsByReason[i], out.HoldsByReason[j]
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		return a.Reason < b.Reason
	})
	return nil
}

type whySummaryItem struct {
	ItemID, Rank, RoadmapMilestone, State string
	IntakeSource, RepairKind              string
	Express, Active                       bool
}

func readWhySummaryItems(r *store.Reader) ([]whySummaryItem, error) {
	rows, err := r.Query(`WITH active_items AS MATERIALIZED (
		SELECT DISTINCT item_id FROM runs WHERE state IN ('staged','running','stopping') AND item_id IS NOT NULL
	)
	SELECT i.item_id, COALESCE(i.rank, ''), COALESCE(i.roadmap_milestone, ''), i.state, COALESCE(i.express, 0), COALESCE(i.intake_source, ''), COALESCE(i.repair_kind, ''), a.item_id IS NOT NULL
	FROM items i LEFT JOIN active_items a ON a.item_id = i.item_id
	WHERE i.state IN ('in-queue','blocked') ORDER BY i.item_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []whySummaryItem
	for rows.Next() {
		var item whySummaryItem
		if err := rows.Scan(&item.ItemID, &item.Rank, &item.RoadmapMilestone, &item.State, &item.Express, &item.IntakeSource, &item.RepairKind, &item.Active); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func whyElapsedMS(now time.Time, atMS int64) *int64 {
	if atMS == 0 {
		return nil
	}
	elapsed := max(0, now.Sub(time.UnixMilli(atMS)).Milliseconds())
	return &elapsed
}
