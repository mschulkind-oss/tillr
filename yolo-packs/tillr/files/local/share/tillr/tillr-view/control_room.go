package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/hostedci"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr-view/internal/anomalies"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
	"github.com/mschulkind-oss/tillr/watch"
)

// controlRoomData is the shared Go projection for the Human Control Room
// (Pulse, CLI faces, and operator brief), served at GET /api/v1/control-room.
type controlRoomData struct {
	GeneratedAt       string                             `json:"generated_at"`
	Empty             bool                               `json:"empty"`
	Trunk             controlRoomTrunk                   `json:"trunk"`
	Capacity          controlRoomCapacity                `json:"capacity"`
	Alerts            controlRoomAlerts                  `json:"alerts"`
	OQRunway          controlRoomOQRunway                `json:"oq_runway"`
	ActiveWork        controlRoomActiveWork              `json:"active_work"`
	Throughput        []controlRoomThroughputRow         `json:"throughput"`
	QueueTrends       map[string]queueTrendSeries        `json:"queue_trends"`
	MilestoneBurndown map[string]milestoneBurndownSeries `json:"milestone_burndown"`
	ParallelHeatmap   map[string]parallelHeatmapSeries   `json:"parallel_heatmap"`
	Efficiency        []controlRoomEfficiencyRow         `json:"efficiency"`
	HostedCI          []hostedci.Target                  `json:"hosted_ci"`
	Anomalies         []anomalies.Anomaly                `json:"anomalies"`
}

type controlRoomTrunk struct {
	State               string   `json:"state"` // "green", "red", "unknown"
	RedSHA              string   `json:"red_sha,omitempty"`
	FailingChecks       []string `json:"failing_checks"`
	HeavyProofSHA       string   `json:"heavy_proof_sha,omitempty"`
	HeavyProofElapsedMS *int64   `json:"heavy_proof_elapsed_ms,omitempty"`
	HeavyProofMedianMS  *int64   `json:"heavy_proof_median_ms,omitempty"`
	ActiveFixerItemID   string   `json:"active_fixer_item_id,omitempty"`
	ActiveFixerTitle    string   `json:"active_fixer_title,omitempty"`
	ActiveFixerRunID    string   `json:"active_fixer_run_id,omitempty"`
}

type controlRoomCapacity struct {
	Available      bool           `json:"available"`
	Partial        bool           `json:"partial"`
	LaneCap        int            `json:"lane_cap"`
	ActiveOrdinary int            `json:"active_ordinary"`
	ActiveExpress  int            `json:"active_express"`
	IdleReasons    map[string]int `json:"idle_reasons"`
	RecordedAtMS   *int64         `json:"recorded_at_ms,omitempty"`
}

type controlRoomAlertRow struct {
	AlertID         string `json:"alert_id"`
	RuleID          string `json:"rule_id"`
	Severity        string `json:"severity"`
	HandlingStatus  string `json:"handling_status"` // "Being fixed", "Fix queued", "Triaging", "Unhandled"
	Summary         string `json:"summary"`
	AgeMS           int64  `json:"age_ms"`
	LinkedItemID    string `json:"linked_item_id,omitempty"`
	LinkedItemTitle string `json:"linked_item_title,omitempty"`
	LinkedItemState string `json:"linked_item_state,omitempty"`
}

type controlRoomAlerts struct {
	Absent     bool                  `json:"absent"`
	Active     int                   `json:"active"`
	BeingFixed int                   `json:"being_fixed"`
	FixQueued  int                   `json:"fix_queued"`
	Triaging   int                   `json:"triaging"`
	Unhandled  int                   `json:"unhandled"`
	Rows       []controlRoomAlertRow `json:"rows"`
}

type controlRoomOQBlocker struct {
	ItemID      string `json:"item_id"`
	ItemTitle   string `json:"item_title"`
	DesignDoc   string `json:"design_doc,omitempty"`
	QuestionID  string `json:"question_id,omitempty"`
	Question    string `json:"question,omitempty"`
	Reason      string `json:"reason,omitempty"`
	ImpactCount int    `json:"impact_count"`
	VantagePath string `json:"vantage_path,omitempty"`
	VantageURL  string `json:"vantage_url,omitempty"`
}

type controlRoomOQRunway struct {
	BeforeFirstSkip       int                   `json:"before_first_skip"`
	CurrentMilestoneReady int                   `json:"current_milestone_ready"`
	TotalQueueReady       int                   `json:"total_queue_ready"`
	HeldOnOpenRulings     int                   `json:"held_on_open_rulings"`
	CurrentMilestone      string                `json:"current_milestone,omitempty"`
	HighestImpactBlocker  *controlRoomOQBlocker `json:"highest_impact_blocker,omitempty"`
	VantageUnavailable    bool                  `json:"vantage_unavailable"`
}

type controlRoomActiveWork struct {
	ActiveRuns  int            `json:"active_runs"`
	ByMilestone map[string]int `json:"by_milestone"`
	ByCategory  map[string]int `json:"by_category"`
}

type controlRoomThroughputRow struct {
	Window          string `json:"window"`
	LandingsTotal   int    `json:"landings_total"`
	LandingsFeature int    `json:"landings_feature"`
	LandingsFix     int    `json:"landings_fix"`
	LandingsDoc     int    `json:"landings_doc"`
	LandingsMaint   int    `json:"landings_maintenance"`
	ItemsAdded      int    `json:"items_added"`
	QueueStart      int    `json:"queue_start"`
	QueueNow        int    `json:"queue_now"`
	NetQueueChange  int    `json:"net_queue_change"`
	SampleSize      int    `json:"sample_size"`
	Partial         bool   `json:"partial"`
}

type queueTrendBucket struct {
	StartMS int64 `json:"start_ms"`
	EndMS   int64 `json:"end_ms"`
	InQueue int   `json:"in_queue"`
	Blocked int   `json:"blocked"`
	Landed  int   `json:"landed"`
}

type queueTrendSeries struct {
	Window     string             `json:"window"`
	Partial    bool               `json:"partial"`
	SampleSize int                `json:"sample_size"`
	Buckets    []queueTrendBucket `json:"buckets"`
}

type milestoneBurndownPoint struct {
	StartMS   int64 `json:"start_ms"`
	EndMS     int64 `json:"end_ms"`
	Remaining int   `json:"remaining"`
	Completed int   `json:"completed"`
}

type milestoneBurndownMilestone struct {
	Milestone string                   `json:"milestone"`
	Buckets   []milestoneBurndownPoint `json:"buckets"`
}

type milestoneBurndownSeries struct {
	Window     string                       `json:"window"`
	Partial    bool                         `json:"partial"`
	SampleSize int                          `json:"sample_size"`
	Milestones []milestoneBurndownMilestone `json:"milestones"`
}

type parallelHeatmapBucket struct {
	StartMS          int64 `json:"start_ms"`
	EndMS            int64 `json:"end_ms"`
	ActiveMilestones int   `json:"active_milestones"`
}

type parallelHeatmapCell struct {
	RunCount       int     `json:"run_count"`
	PeakConcurrent int     `json:"peak_concurrent"`
	LaneMS         int64   `json:"lane_ms"`
	Intensity      float64 `json:"intensity"`
}

type parallelHeatmapRow struct {
	Milestone      string                `json:"milestone"`
	TotalRuns      int                   `json:"total_runs"`
	PeakConcurrent int                   `json:"peak_concurrent"`
	TotalLaneMS    int64                 `json:"total_lane_ms"`
	Cells          []parallelHeatmapCell `json:"cells"`
}

type parallelHeatmapSeries struct {
	Window            string                  `json:"window"`
	BucketMS          int64                   `json:"bucket_ms"`
	Partial           bool                    `json:"partial"`
	SampleSize        int                     `json:"sample_size"`
	ConcurrentBuckets int                     `json:"concurrent_buckets"`
	MaxIntensity      float64                 `json:"max_intensity"`
	MaxPeakConcurrent int                     `json:"max_peak_concurrent"`
	MaxRunCount       int                     `json:"max_run_count"`
	Buckets           []parallelHeatmapBucket `json:"buckets"`
	Rows              []parallelHeatmapRow    `json:"rows"`
}

type controlRoomMetric struct {
	Value      *float64 `json:"value"`
	SampleSize int      `json:"sample_size"`
	Partial    bool     `json:"partial"`
}

type controlRoomCountMetric struct {
	Count      int  `json:"count"`
	SampleSize int  `json:"sample_size"`
	Partial    bool `json:"partial"`
}

type controlRoomEfficiencyRow struct {
	Window                  string                 `json:"window"`
	GateCPUMedianMS         controlRoomMetric      `json:"gate_cpu_median_ms"`
	OverBudgetRate          controlRoomMetric      `json:"over_budget_rate"`
	SpendGoodput            controlRoomMetric      `json:"spend_goodput"`
	WheelSpinRate           controlRoomMetric      `json:"wheel_spin_rate"`
	RebaseRejudgeContention controlRoomCountMetric `json:"rebase_rejudge_contention"`
	SampleSize              int                    `json:"sample_size"`
	Partial                 bool                   `json:"partial"`
}

func (s *server) controlRoomPayload(r *store.Reader, req *http.Request) (any, *apiFailure) {
	now := s.clock().UTC()
	if req != nil {
		if rawNow := req.URL.Query().Get("now"); rawNow != "" {
			parsed, err := time.Parse(time.RFC3339, rawNow)
			if err != nil {
				return nil, failure(codeBadQuery, "now %q is not an RFC 3339 timestamp: %v", rawNow, err)
			}
			now = parsed.UTC()
		}
	}
	var vantageSource vantage.QuestionSource
	if s.vantage != nil {
		vantageSource = s.vantage.source(req.Context())
	}
	data, err := buildControlRoom(context.WithoutCancel(req.Context()), r, s.root, s.vantageBase, vantageSource, now)
	if err != nil {
		return nil, unreadable(err)
	}
	return data, nil
}

func buildControlRoom(ctx context.Context, r *store.Reader, root, vantageBase string, vantageSource vantage.QuestionSource, now time.Time) (controlRoomData, error) {
	now = now.UTC()
	nowMS := now.UnixMilli()

	items, err := readItems(r)
	if err != nil && !isMissingTable(err) {
		return controlRoomData{}, err
	}
	hasCategoryCol := false
	if len(items) > 0 {
		hasCategoryCol, err = hasItemsColumn(r, "category")
		if err != nil {
			return controlRoomData{}, err
		}
	}
	inferredCategory := !hasCategoryCol
	if hasCategoryCol && len(items) > 0 {
		rows, err := r.Query(`SELECT COUNT(*) FROM items WHERE COALESCE(category, '') = ''`)
		if err != nil {
			return controlRoomData{}, err
		}
		var emptyCats int
		if rows.Next() {
			if err := rows.Scan(&emptyCats); err != nil {
				rows.Close()
				return controlRoomData{}, err
			}
		}
		rows.Close()
		if emptyCats > 0 {
			inferredCategory = true
		}
	}
	edges, err := readAllEdges(r)
	if err != nil && !isMissingTable(err) {
		return controlRoomData{}, err
	}
	runs, err := readRuns(r)
	if err != nil && !isMissingTable(err) {
		return controlRoomData{}, err
	}
	dispatches, err := readAllDispatches(r)
	if err != nil && !isMissingTable(err) {
		return controlRoomData{}, err
	}
	landings, err := readLandingHistory(r)
	if err != nil && !isMissingTable(err) {
		return controlRoomData{}, err
	}
	ticks, err := readDrainTicks(r)
	if err != nil && !isMissingTable(err) {
		return controlRoomData{}, err
	}
	candidates, err := readCandidates(r)
	if err != nil && !isMissingTable(err) {
		return controlRoomData{}, err
	}
	attempts, err := readAllAttempts(r)
	if err != nil && !isMissingTable(err) {
		return controlRoomData{}, err
	}
	usageRuns, err := readUsageRuns(r)
	if err != nil && !isMissingTable(err) {
		return controlRoomData{}, err
	}
	alertsData, err := readAlertsData(r, watch.AlertFilter{}, now)
	if err != nil && !isMissingTable(err) {
		return controlRoomData{}, err
	}
	hostedCI, err := hostedci.Read(ctx, r, root)
	if err != nil {
		return controlRoomData{}, err
	}
	if hostedCI == nil {
		hostedCI = []hostedci.Target{}
	}

	events, err := r.Events(0)
	if err != nil {
		return controlRoomData{}, err
	}

	earliestEventMS, hasEvents := earliestEventTimestampMS(events)

	trunk := projectControlRoomTrunk(now, events, landings, items, runs)
	capView := projectControlRoomCapacity(events, runs)
	alerts := projectControlRoomAlerts(alertsData, nowMS)
	activeWork := projectControlRoomActiveWork(items, runs)
	oqRunway := projectControlRoomOQRunway(root, vantageBase, vantageSource, items, edges, dispatches)
	throughput := projectControlRoomThroughput(nowMS, earliestEventMS, hasEvents, inferredCategory, items, landings, events)
	queueTrends := projectControlRoomQueueTrends(nowMS, earliestEventMS, hasEvents, items, landings, events)
	milestoneBurndown := projectControlRoomMilestoneBurndown(nowMS, earliestEventMS, hasEvents, items, landings, events)
	parallelHeatmap := projectControlRoomParallelHeatmap(nowMS, earliestEventMS, hasEvents, items, runs)
	efficiency := projectControlRoomEfficiency(r, nowMS, earliestEventMS, hasEvents, items, runs, usageRuns, landings, ticks, events)
	detectedAnomalies := projectControlRoomAnomalies(now, items, runs, dispatches, candidates, attempts)

	emptyStore := len(items) == 0 && len(runs) == 0 && len(events) == 0 && len(landings) == 0

	return controlRoomData{
		GeneratedAt:       now.Format(time.RFC3339),
		Empty:             emptyStore,
		Trunk:             trunk,
		Capacity:          capView,
		Alerts:            alerts,
		OQRunway:          oqRunway,
		ActiveWork:        activeWork,
		Throughput:        throughput,
		QueueTrends:       queueTrends,
		MilestoneBurndown: milestoneBurndown,
		ParallelHeatmap:   parallelHeatmap,
		Efficiency:        efficiency,
		HostedCI:          hostedCI,
		Anomalies:         detectedAnomalies,
	}, nil
}

func eventTSMS(ev event.Event) int64 {
	if ev.At.IsZero() {
		return 0
	}
	return ev.At.UnixMilli()
}

func projectControlRoomTrunk(now time.Time, events []event.Event, landings []landingRow, items []storeItem, runs []storeRun) controlRoomTrunk {
	out := controlRoomTrunk{
		State:         "unknown",
		FailingChecks: []string{},
	}
	var lastFaultSeq int64
	var lastClearedSeq int64
	var lastRedSHA string
	var lastChecks []string
	var lastFixerID string
	var hasHeavyProof bool
	starts := map[string]int64{}
	var durationsMS []int64
	var inFlight bool
	var currentSHA string
	var currentStartMS int64
	var lastEndedSHA string
	for _, ev := range events {
		switch ev.Kind {
		case "drain.heavy-fault":
			if ev.Seq > lastFaultSeq {
				lastFaultSeq = ev.Seq
				var p struct {
					RedSHA        string   `json:"red_sha"`
					FailingChecks []string `json:"failing_checks"`
					FixerItem     string   `json:"fixer_item"`
					FixerID       string   `json:"fixer_id"`
				}
				if json.Unmarshal([]byte(ev.Payload), &p) == nil {
					lastRedSHA = p.RedSHA
					lastChecks = p.FailingChecks
					if p.FixerItem != "" {
						lastFixerID = p.FixerItem
					} else if p.FixerID != "" {
						lastFixerID = p.FixerID
					}
				}
			}
		case "drain.heavy-fault-cleared":
			if ev.Seq > lastClearedSeq {
				lastClearedSeq = ev.Seq
			}
		case "drain.heavy-progress":
			hasHeavyProof = true
			var p struct {
				TipSHA  string `json:"tip_sha"`
				Phase   string `json:"phase"`
				FixerID string `json:"fixer_id"`
			}
			if json.Unmarshal([]byte(ev.Payload), &p) == nil {
				if p.FixerID != "" {
					lastFixerID = p.FixerID
				}
				tsMS := eventTSMS(ev)
				switch p.Phase {
				case "started":
					if p.TipSHA != "" && tsMS > 0 {
						starts[p.TipSHA] = tsMS
						currentSHA = p.TipSHA
						currentStartMS = tsMS
						inFlight = true
					}
				case "progress":
					if p.TipSHA != "" {
						if _, ok := starts[p.TipSHA]; !ok && tsMS > 0 {
							starts[p.TipSHA] = tsMS
						}
						currentSHA = p.TipSHA
						currentStartMS = starts[p.TipSHA]
						inFlight = true
					}
				case "ended":
					inFlight = false
					if p.TipSHA != "" {
						lastEndedSHA = p.TipSHA
						if startMS, ok := starts[p.TipSHA]; ok && tsMS >= startMS {
							durationsMS = append(durationsMS, tsMS-startMS)
							delete(starts, p.TipSHA)
						}
					}
				}
			}
		}
	}
	if len(durationsMS) > 0 {
		sort.Slice(durationsMS, func(i, j int) bool { return durationsMS[i] < durationsMS[j] })
		mid := len(durationsMS) / 2
		median := durationsMS[mid]
		if len(durationsMS)%2 == 0 {
			median = (durationsMS[mid-1] + durationsMS[mid]) / 2
		}
		out.HeavyProofMedianMS = &median
	}
	if inFlight && currentSHA != "" {
		out.HeavyProofSHA = currentSHA
		if currentStartMS > 0 {
			elapsed := now.UnixMilli() - currentStartMS
			if elapsed < 0 {
				elapsed = 0
			}
			out.HeavyProofElapsedMS = &elapsed
		}
	} else if lastEndedSHA != "" {
		out.HeavyProofSHA = lastEndedSHA
	}
	// Find active trunk fixer (prefer one currently running).
	runsByItem := map[string][]storeRun{}
	for _, r := range runs {
		runsByItem[r.ItemID] = append(runsByItem[r.ItemID], r)
	}
	isClosed := func(state string) bool {
		return state == itemmeta.StateLanded || state == itemmeta.StateClosed || state == itemmeta.StateResolvedElsewhere
	}
	var fallbackFixer *storeItem
	for i := range items {
		it := &items[i]
		if isClosed(it.State) {
			continue
		}
		isFixer := strings.HasPrefix(it.ItemID, "fixer-main-") || (lastFixerID != "" && it.ItemID == lastFixerID)
		if !isFixer {
			continue
		}
		var activeRunID string
		var latestRunID string
		for _, r := range runsByItem[it.ItemID] {
			latestRunID = r.RunID
			if r.State == "running" {
				activeRunID = r.RunID
				break
			}
		}
		if activeRunID != "" {
			out.ActiveFixerItemID = it.ItemID
			out.ActiveFixerTitle = it.Title
			out.ActiveFixerRunID = activeRunID
			break
		}
		if fallbackFixer == nil {
			fallbackFixer = it
			out.ActiveFixerItemID = it.ItemID
			out.ActiveFixerTitle = it.Title
			out.ActiveFixerRunID = latestRunID
		}
	}
	if lastFaultSeq > lastClearedSeq && lastFaultSeq > 0 {
		out.State = "red"
		out.RedSHA = lastRedSHA
		if len(lastChecks) > 0 {
			out.FailingChecks = lastChecks
		}
		return out
	}
	if lastClearedSeq > 0 || hasHeavyProof || len(landings) > 0 {
		out.State = "green"
	}
	return out
}

func projectControlRoomCapacity(events []event.Event, runs []storeRun) controlRoomCapacity {
	out := controlRoomCapacity{
		IdleReasons: map[string]int{},
	}
	var latest *event.Event
	for i := range events {
		if events[i].Kind == "drain.capacity" {
			latest = &events[i]
		}
	}
	if latest == nil {
		active := 0
		for _, run := range runs {
			if run.State == "running" {
				active++
			}
		}
		out.ActiveOrdinary = active
		out.Partial = active > 0 || len(runs) > 0 || len(events) > 0
		return out
	}
	var p struct {
		LaneCap        int            `json:"lane_cap"`
		ActiveOrdinary int            `json:"active_ordinary"`
		ActiveExpress  int            `json:"active_express"`
		IdleReasons    map[string]int `json:"idle_reasons"`
	}
	if err := json.Unmarshal([]byte(latest.Payload), &p); err != nil {
		out.Partial = true
		return out
	}
	out.Available = true
	out.LaneCap = p.LaneCap
	out.ActiveOrdinary = p.ActiveOrdinary
	out.ActiveExpress = p.ActiveExpress
	if p.IdleReasons != nil {
		out.IdleReasons = p.IdleReasons
	}
	if ts := eventTSMS(*latest); ts > 0 {
		out.RecordedAtMS = &ts
	}
	return out
}

func projectControlRoomAlerts(data alertsData, nowMS int64) controlRoomAlerts {
	out := controlRoomAlerts{
		Absent: data.Absent,
		Rows:   []controlRoomAlertRow{},
	}
	for _, ep := range data.Episodes {
		if ep.State == "resolved" || ep.Historical {
			continue
		}
		out.Active++
		status, itemID, itemTitle, itemState := classifyAlertHandling(ep)
		switch status {
		case "Being fixed":
			out.BeingFixed++
		case "Fix queued":
			out.FixQueued++
		case "Triaging":
			out.Triaging++
		default:
			out.Unhandled++
		}
		ageMS := max(nowMS-ep.OpenedAt, int64(0))
		out.Rows = append(out.Rows, controlRoomAlertRow{
			AlertID:         ep.AlertID,
			RuleID:          ep.RuleID,
			Severity:        ep.Severity,
			HandlingStatus:  status,
			Summary:         plainAlertSummary(ep),
			AgeMS:           ageMS,
			LinkedItemID:    itemID,
			LinkedItemTitle: itemTitle,
			LinkedItemState: itemState,
		})
	}
	return out
}

func classifyAlertHandling(ep alertEpisodeView) (status, itemID, itemTitle, itemState string) {
	for _, link := range ep.LinkedItems {
		st := strings.ToLower(strings.TrimSpace(link.ItemState))
		if st == "working" || st == "running" || st == "in_progress" || st == "claimed" || st == "dispatched" {
			return "Being fixed", link.ItemID, link.ItemTitle, link.ItemState
		}
	}
	for _, link := range ep.LinkedItems {
		st := strings.ToLower(strings.TrimSpace(link.ItemState))
		if link.ItemID != "" && !itemmeta.IsFinished(st) {
			return "Fix queued", link.ItemID, link.ItemTitle, link.ItemState
		}
	}
	if ep.Triage != nil && (ep.Triage.State == "triaging" || ep.Triage.ActiveRunID != "") {
		tid := ep.Triage.ItemID
		if tid == "" && len(ep.LinkedItems) > 0 {
			tid = ep.LinkedItems[0].ItemID
		}
		return "Triaging", tid, "", ""
	}
	return "Unhandled", "", "", ""
}

func plainAlertSummary(ep alertEpisodeView) string {
	if s := strings.TrimSpace(ep.InvestigationCause); s != "" {
		return s
	}
	if ep.Triage != nil && strings.TrimSpace(ep.Triage.Finding) != "" {
		return strings.TrimSpace(ep.Triage.Finding)
	}
	rule := strings.ReplaceAll(strings.ReplaceAll(ep.RuleID, "-", " "), "_", " ")
	rule = strings.TrimSpace(rule)
	if rule == "" {
		rule = "operational alert"
	}
	if ep.SubjectKey != "" {
		return fmt.Sprintf("%s on %s", rule, ep.SubjectKey)
	}
	return rule
}

func projectControlRoomActiveWork(items []storeItem, runs []storeRun) controlRoomActiveWork {
	out := controlRoomActiveWork{
		ByMilestone: map[string]int{},
		ByCategory:  map[string]int{},
	}
	itemMap := make(map[string]storeItem, len(items))
	for _, it := range items {
		itemMap[it.ItemID] = it
	}
	for _, run := range runs {
		if run.State != "running" {
			continue
		}
		out.ActiveRuns++
		it, ok := itemMap[run.ItemID]
		if !ok {
			out.ByMilestone["Unmilestoned"]++
			out.ByCategory["feature"]++
			continue
		}
		ms := it.RoadmapMilestone
		if ms == "" {
			ms = "Unmilestoned"
		}
		out.ByMilestone[ms]++
		cat := it.Category
		if cat == "" {
			cat = "feature"
		}
		out.ByCategory[cat]++
	}
	return out
}

func projectControlRoomOQRunway(
	root, vantageBase string,
	vantageSource vantage.QuestionSource,
	items []storeItem,
	edges map[string][]storeEdge,
	dispatches []storeDispatch,
) controlRoomOQRunway {
	out := controlRoomOQRunway{
		VantageUnavailable: vantageSource == nil,
	}

	inOrder := make([]storeItem, 0, len(items))
	finished := make(map[string]bool, len(items))
	for _, it := range items {
		if itemmeta.IsFinished(it.State) {
			finished[it.ItemID] = true
		} else if itemmeta.InOrder(it.State) {
			inOrder = append(inOrder, it)
		}
	}
	sort.SliceStable(inOrder, func(i, j int) bool {
		return rankBefore(inOrder[i].Rank, inOrder[i].ItemID, inOrder[j].Rank, inOrder[j].ItemID)
	})

	latestDispatch := make(map[string]storeDispatch, len(items))
	for _, d := range dispatches {
		latestDispatch[d.ItemID] = d
	}

	type itemEval struct {
		item          storeItem
		isReady       bool
		isHeldRuling  bool
		blockerReason string
		firstQuestion question
		vantagePath   string
	}
	evals := make([]itemEval, 0, len(inOrder))
	docImpact := make(map[string]int)

	for _, it := range inOrder {
		ev := itemEval{item: it}
		d, hasDispatch := latestDispatch[it.ItemID]
		heldByPlannerRuling := hasDispatch && isHoldAction(d.Action) && (questionHold[d.Reason] || d.Reason == "owner-only-owed")

		var ans questionAnswer
		if it.DesignDoc != "" {
			ans = readQuestions(vantageSource, it.DesignDoc)
			if ans.State == questionsUnknown {
				out.VantageUnavailable = true
			}
			ev.vantagePath = questionLinkPath(root, it.DesignDoc)
		}

		hasOpenQuestions := ans.State == questionsOK && len(ans.Questions) > 0
		isMissingDoc := ans.State == designDocMissing

		if heldByPlannerRuling || hasOpenQuestions || isMissingDoc {
			ev.isHeldRuling = true
			if hasOpenQuestions {
				ev.firstQuestion = ans.Questions[0]
				ev.blockerReason = ans.Questions[0].Text
			} else if isMissingDoc {
				ev.blockerReason = "Design document is missing"
			} else {
				phrase := holdrules.For(d.Reason).HumanPhrase
				if phrase == "" {
					phrase = d.Reason
				}
				ev.blockerReason = phrase
			}
			key := it.DesignDoc
			if key == "" {
				key = it.ItemID
			}
			docImpact[key]++
		} else {
			hasOpenDep := false
			for _, e := range edges[it.ItemID] {
				if e.Kind == "blocked_by" && !finished[e.BlockedBy] {
					hasOpenDep = true
					break
				}
			}
			heldByOther := hasDispatch && isHoldAction(d.Action)
			if it.State == "ready" && !hasOpenDep && !heldByOther {
				ev.isReady = true
			}
		}
		evals = append(evals, ev)
	}

	// Determine current milestone: first non-operational milestone in queue order,
	// or the first item's milestone if all are operational.
	for _, ev := range evals {
		ms := ev.item.RoadmapMilestone
		if ms != "" && ms != "Fixer" && ms != "Request" && ms != "Unmilestoned" {
			out.CurrentMilestone = ms
			break
		}
	}
	if out.CurrentMilestone == "" && len(evals) > 0 {
		out.CurrentMilestone = evals[0].item.RoadmapMilestone
	}

	seenFirstSkip := false
	var best *itemEval
	bestImpact := -1
	for i := range evals {
		ev := &evals[i]
		if ev.isHeldRuling {
			out.HeldOnOpenRulings++
			seenFirstSkip = true
			key := ev.item.DesignDoc
			if key == "" {
				key = ev.item.ItemID
			}
			impact := docImpact[key]
			if impact > bestImpact {
				bestImpact = impact
				best = ev
			}
		}
		if ev.isReady {
			out.TotalQueueReady++
			if !seenFirstSkip {
				out.BeforeFirstSkip++
			}
			if out.CurrentMilestone != "" && ev.item.RoadmapMilestone == out.CurrentMilestone {
				out.CurrentMilestoneReady++
			}
		}
	}

	if best != nil {
		vantageURL := ""
		if vantageBase != "" && best.vantagePath != "" {
			vantageURL = strings.TrimRight(vantageBase, "/") + "/" + strings.TrimLeft(best.vantagePath, "/")
		}
		out.HighestImpactBlocker = &controlRoomOQBlocker{
			ItemID:      best.item.ItemID,
			ItemTitle:   best.item.Title,
			DesignDoc:   best.item.DesignDoc,
			QuestionID:  best.firstQuestion.QuestionID,
			Question:    best.firstQuestion.Text,
			Reason:      best.blockerReason,
			ImpactCount: bestImpact,
			VantagePath: best.vantagePath,
			VantageURL:  vantageURL,
		}
	}

	return out
}

func isHoldAction(action string) bool {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "hold", "held", "skip", "skipped", "wait":
		return true
	default:
		return false
	}
}

func projectControlRoomAnomalies(
	now time.Time,
	items []storeItem,
	runs []storeRun,
	dispatches []storeDispatch,
	candidates []storeCandidate,
	attempts []storeAttempt,
) []anomalies.Anomaly {
	itemMap := make(map[string]storeItem, len(items))
	itemRank := make(map[string]int, len(items))
	sortedItems := make([]storeItem, len(items))
	copy(sortedItems, items)
	sort.SliceStable(sortedItems, func(i, j int) bool {
		return rankBefore(sortedItems[i].Rank, sortedItems[i].ItemID, sortedItems[j].Rank, sortedItems[j].ItemID)
	})
	for idx, it := range sortedItems {
		itemMap[it.ItemID] = it
		itemRank[it.ItemID] = idx + 1
	}

	var activeRuns []anomalies.ActiveRun
	runsByItem := make(map[string][]storeRun)
	for _, run := range runs {
		if run.ItemID != "" {
			runsByItem[run.ItemID] = append(runsByItem[run.ItemID], run)
		}
		if run.State == "running" && run.StartedAtMS > 0 {
			it := itemMap[run.ItemID]
			activeRuns = append(activeRuns, anomalies.ActiveRun{
				RunID:     run.RunID,
				ItemID:    run.ItemID,
				ItemTitle: it.Title,
				IsFixer:   strings.HasPrefix(run.ItemID, "fixer-") || strings.HasPrefix(run.RunID, "fixer-"),
				StartedAt: time.UnixMilli(run.StartedAtMS).UTC(),
			})
		}
	}

	candItem := make(map[string]string, len(candidates))
	candBase := make(map[string]string, len(candidates))
	for _, c := range candidates {
		candItem[c.CandidateID] = c.ItemID
		candBase[c.CandidateID] = c.BaseSHA
	}
	attemptsByItem := make(map[string][]anomalies.Attempt)
	for _, a := range attempts {
		itemID := candItem[a.CandidateID]
		if itemID == "" {
			continue
		}
		attemptsByItem[itemID] = append(attemptsByItem[itemID], anomalies.Attempt{
			Outcome: a.Result,
			BaseSHA: candBase[a.CandidateID],
			Reason:  a.Reason,
			IsRetry: strings.Contains(strings.ToLower(a.Result), "retry") || a.Reason != "",
		})
	}

	var itemRecords []anomalies.ItemRecord
	for _, it := range items {
		if itemmeta.IsFinished(it.State) {
			continue
		}
		failedOrAborted := 0
		var recAttempts []anomalies.Attempt
		for _, run := range runsByItem[it.ItemID] {
			st := strings.ToLower(strings.TrimSpace(run.State))
			if st == "failed" || st == "aborted" {
				failedOrAborted++
			}
			recAttempts = append(recAttempts, anomalies.Attempt{
				RunID:   run.RunID,
				Outcome: st,
			})
		}
		recAttempts = append(recAttempts, attemptsByItem[it.ItemID]...)
		itemRecords = append(itemRecords, anomalies.ItemRecord{
			ItemID:          it.ItemID,
			ItemTitle:       it.Title,
			Open:            true,
			FailedOrAborted: failedOrAborted,
			Attempts:        recAttempts,
		})
	}

	latestDispatch := make(map[string]storeDispatch)
	byPass := make(map[string][]storeDispatch)
	var passOrder []string
	for _, d := range dispatches {
		latestDispatch[d.ItemID] = d
		if d.PassID != "" {
			if _, seen := byPass[d.PassID]; !seen {
				passOrder = append(passOrder, d.PassID)
			}
			byPass[d.PassID] = append(byPass[d.PassID], d)
		}
	}

	var recordedHolds []anomalies.RecordedHold
	for _, it := range items {
		if itemmeta.IsFinished(it.State) {
			continue
		}
		if d, ok := latestDispatch[it.ItemID]; ok && isHoldAction(d.Action) && d.Reason != "" {
			recordedHolds = append(recordedHolds, anomalies.RecordedHold{
				ItemID:    it.ItemID,
				ItemTitle: it.Title,
				Reason:    d.Reason,
			})
		}
	}

	var passSnapshots []anomalies.PassSnapshot
	for _, pid := range passOrder {
		ds := byPass[pid]
		var act, rdy []anomalies.PriorityItem
		for _, d := range ds {
			it, ok := itemMap[d.ItemID]
			if !ok {
				continue
			}
			pi := anomalies.PriorityItem{
				ItemID:    d.ItemID,
				ItemTitle: it.Title,
				Priority:  itemRank[d.ItemID],
			}
			switch strings.ToLower(strings.TrimSpace(d.Action)) {
			case "dispatch", "dispatched", "run", "running":
				act = append(act, pi)
			case "ready":
				rdy = append(rdy, pi)
			}
		}
		passSnapshots = append(passSnapshots, anomalies.PassSnapshot{
			PassID:      pid,
			ActiveItems: act,
			ReadyItems:  rdy,
		})
	}

	res := anomalies.Detect(anomalies.DefaultConfig(), anomalies.Input{
		Now:           now,
		ActiveRuns:    activeRuns,
		Items:         itemRecords,
		PassSnapshots: passSnapshots,
		RecordedHolds: recordedHolds,
	})
	if res == nil {
		return []anomalies.Anomaly{}
	}
	return res
}
