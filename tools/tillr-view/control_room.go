package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/hostedci"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr-view/internal/anomalies"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/telemetry"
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
	QueueFront        queueFrontSummary                  `json:"queue_front"`
	LandedVelocity    map[string]landedVelocitySeries    `json:"landed_velocity"`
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

type queueFrontMilestoneRow struct {
	Milestone string `json:"milestone"`
	Count     int    `json:"count"`
	Queued    int    `json:"queued"`
	Running   int    `json:"running"`
	Blocked   int    `json:"blocked"`
}

type queueFrontSummary struct {
	Limit        int                      `json:"limit"`
	TopN         int                      `json:"top_n"`
	TotalInQueue int                      `json:"total_in_queue"`
	ByMilestone  []queueFrontMilestoneRow `json:"by_milestone"`
}

type landedVelocityMilestoneRow struct {
	Milestone   string `json:"milestone"`
	Count       int    `json:"count"`
	Features    int    `json:"features"`
	Fixes       int    `json:"fixes"`
	Docs        int    `json:"docs"`
	Maintenance int    `json:"maintenance"`
}

type landedVelocitySeries struct {
	Window      string                       `json:"window"`
	TotalLanded int                          `json:"total_landed"`
	Partial     bool                         `json:"partial"`
	SampleSize  int                          `json:"sample_size"`
	ByMilestone []landedVelocityMilestoneRow `json:"by_milestone"`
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

func (s *server) controlRoomRead(r *store.Reader, req *http.Request) (any, *apiFailure) {
	now := s.clock().UTC()
	rawNow := ""
	if req != nil {
		if rawNow = req.URL.Query().Get("now"); rawNow != "" {
			parsed, err := time.Parse(time.RFC3339, rawNow)
			if err != nil {
				return nil, failure(codeBadQuery, "now %q is not an RFC 3339 timestamp: %v", rawNow, err)
			}
			now = parsed.UTC()
		}
	}
	key := "live"
	if rawNow != "" {
		key = "now=" + rawNow
	}
	return s.controlRoomShare.get(req.Context(), r, key, func() string {
		return controlRoomExtraStamp(r, s.vantage)
	}, func() shareBuild {
		var vantageSource vantage.QuestionSource
		if s.vantage != nil {
			vantageSource = s.vantage.source(req.Context())
		}
		data, err := buildControlRoomStore(context.WithoutCancel(req.Context()), r, s.root, s.vantageBase, vantageSource, now)
		if err != nil {
			return shareBuild{failure: unreadable(err)}
		}
		return shareBuild{value: data}
	})
}

func (s *server) controlRoomPost(raw any, req *http.Request) (any, *apiFailure) {
	data := raw.(controlRoomData)
	enriched := enrichHostedCI(context.WithoutCancel(req.Context()), s.root, data.HostedCI)
	if enriched == nil {
		enriched = []hostedci.Target{}
	}
	data.HostedCI = enriched
	return data, nil
}

func controlRoomExtraStamp(r *store.Reader, vc *vantageCache) string {
	var b strings.Builder
	fmt.Fprintf(&b, "v=%d", vc.versionNum())
	var liveCount, maxSeq int64
	if err := watch.ReadSidecarOrStore(context.Background(), r.StorePath(), r, func(q watch.StateQuerier) error {
		return q.QueryRow(`SELECT COUNT(*), COALESCE(MAX(last_observed_seq), 0) FROM alert_episodes WHERE state != 'resolved' AND COALESCE(NULLIF(settlement_state, ''), 'uninvestigated') != 'settled'`).Scan(&liveCount, &maxSeq)
	}); err == nil {
		fmt.Fprintf(&b, "|a=%d:%d", liveCount, maxSeq)
	}
	return b.String()
}

func buildControlRoom(ctx context.Context, r *store.Reader, root, vantageBase string, vantageSource vantage.QuestionSource, now time.Time) (controlRoomData, error) {
	data, err := buildControlRoomStore(ctx, r, root, vantageBase, vantageSource, now)
	if err != nil {
		return controlRoomData{}, err
	}
	enriched := enrichHostedCI(ctx, root, data.HostedCI)
	if enriched == nil {
		enriched = []hostedci.Target{}
	}
	data.HostedCI = enriched
	return data, nil
}

func buildControlRoomStore(ctx context.Context, r *store.Reader, root, vantageBase string, vantageSource vantage.QuestionSource, now time.Time) (controlRoomData, error) {
	now = now.UTC()
	nowMS := now.UnixMilli()

	var terminalItemIDs []string
	terminalRows, terminalErr := r.Query(`SELECT item_id FROM items WHERE state IN ('landed', 'closed', 'resolved-elsewhere') ORDER BY event_seq DESC LIMIT ?`, archiveMaxLimit)
	if terminalErr == nil {
		for terminalRows.Next() {
			var id string
			if scanErr := terminalRows.Scan(&id); scanErr != nil {
				terminalRows.Close()
				return controlRoomData{}, scanErr
			}
			terminalItemIDs = append(terminalItemIDs, id)
		}
		if err := terminalRows.Err(); err != nil {
			terminalRows.Close()
			return controlRoomData{}, err
		}
		terminalRows.Close()
	} else if !isMissingTable(terminalErr) && !isMissingColumn(terminalErr) {
		return controlRoomData{}, terminalErr
	}
	items, err := readActiveItems(r, terminalItemIDs)
	if err != nil && !isMissingTable(err) {
		return controlRoomData{}, err
	}
	itemIDs := make([]string, len(items))
	for i := range items {
		itemIDs[i] = items[i].ItemID
	}
	hasCategoryCol := false
	if len(items) > 0 {
		hasCategoryCol, err = hasItemsColumn(r, "category")
		if err != nil {
			return controlRoomData{}, err
		}
	}
	inferredCategory := !hasCategoryCol
	if hasCategoryCol {
		for _, it := range items {
			if it.Category == "" {
				inferredCategory = true
				break
			}
		}
	}
	edges, err := readEdgesForItems(r, itemIDs)
	if err != nil && !isMissingTable(err) {
		return controlRoomData{}, err
	}
	runs, err := readRecentRuns(r, archiveMaxLimit)
	if err != nil && !isMissingTable(err) {
		return controlRoomData{}, err
	}
	liveRuns, err := readLiveRuns(r)
	if err != nil && !isMissingTable(err) {
		return controlRoomData{}, err
	}
	seenRuns := make(map[string]bool, len(runs))
	for _, run := range runs {
		seenRuns[run.RunID] = true
	}
	for _, run := range liveRuns {
		if !seenRuns[run.RunID] {
			runs = append(runs, run)
		}
	}
	dispatches, err := readDispatchesForItems(r, itemIDs)
	if err != nil && !isMissingTable(err) {
		return controlRoomData{}, err
	}
	landingPage, err := readLandingHistoryPage(r, archiveQuery{limit: archiveMaxLimit})
	if err != nil && !isMissingTable(err) {
		return controlRoomData{}, err
	}
	landings := landingPage.Rows
	ticks, err := readRecentDrainTicks(r, archiveMaxLimit)
	if err != nil && !isMissingTable(err) {
		return controlRoomData{}, err
	}
	candidates, err := readCandidatesForItems(r, itemIDs)
	if err != nil && !isMissingTable(err) {
		return controlRoomData{}, err
	}
	attempts := []storeAttempt{}
	for _, candidate := range candidates {
		rows, readErr := readAttempts(r, candidate.CandidateID)
		if readErr != nil && !isMissingTable(readErr) {
			return controlRoomData{}, readErr
		}
		attempts = append(attempts, rows...)
	}
	usageRuns := runs
	alertsData, err := readControlRoomAlertsData(r, items, runs, now)
	if err != nil && !isMissingTable(err) {
		return controlRoomData{}, err
	}
	hostedCI, err := readHostedCIStore(ctx, r)
	if err != nil {
		return controlRoomData{}, err
	}
	if hostedCI == nil {
		hostedCI = []hostedci.Target{}
	}

	earliestEventMS, hasEvents, hasAnyEvents, err := readEarliestEventTS(r)
	if err != nil && !isMissingTable(err) {
		return controlRoomData{}, err
	}

	trunk, err := projectControlRoomTrunkSQL(r, now, landings, items, runs)
	if err != nil {
		return controlRoomData{}, err
	}
	capView, err := projectControlRoomCapacitySQL(r, hasAnyEvents, runs)
	if err != nil {
		return controlRoomData{}, err
	}
	alerts := projectControlRoomAlerts(alertsData, nowMS)
	activeWork := projectControlRoomActiveWork(items, runs)
	oqRunway := projectControlRoomOQRunway(root, vantageBase, vantageSource, items, edges, dispatches)
	timelines, err := readItemTimelinesSQL(r, items)
	if err != nil && !isMissingTable(err) {
		return controlRoomData{}, err
	}
	throughput := projectControlRoomThroughput(nowMS, earliestEventMS, hasEvents, inferredCategory, landings, timelines)
	queueTrends := projectControlRoomQueueTrends(nowMS, earliestEventMS, hasEvents, landings, timelines)
	milestoneBurndown := projectControlRoomMilestoneBurndown(nowMS, earliestEventMS, hasEvents, items, landings, timelines)
	parallelHeatmap := projectControlRoomParallelHeatmap(nowMS, earliestEventMS, hasEvents, items, runs)
	queueFront := projectControlRoomQueueFront(items, runs)
	landedVelocity := projectControlRoomLandedVelocity(nowMS, earliestEventMS, hasEvents, items, landings)
	efficiency, err := projectControlRoomEfficiencySQL(r, nowMS, earliestEventMS, hasEvents, items, runs, usageRuns, landings, ticks)
	if err != nil {
		return controlRoomData{}, err
	}
	detectedAnomalies := projectControlRoomAnomalies(now, items, runs, dispatches, candidates, attempts)

	emptyStore := len(items) == 0 && len(runs) == 0 && !hasAnyEvents && len(landings) == 0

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
		QueueFront:        queueFront,
		LandedVelocity:    landedVelocity,
		Efficiency:        efficiency,
		HostedCI:          hostedCI,
		Anomalies:         detectedAnomalies,
	}, nil
}

// readControlRoomAlertsData loads only live unsettled alert episodes for the control room
// directly from SQL, avoiding scanning and enriching thousands of historical/settled episodes.
func readControlRoomAlertsData(r *store.Reader, items []storeItem, runs []storeRun, now time.Time) (alertsData, error) {
	var out alertsData
	err := watch.ReadSidecarOrStore(context.Background(), r.StorePath(), r, func(q watch.StateQuerier) error {
		var err error
		out, err = readControlRoomAlertsDataFrom(q, items, runs, now)
		return err
	})
	return out, err
}

func readControlRoomAlertsDataFrom(r watch.StateQuerier, items []storeItem, runs []storeRun, now time.Time) (alertsData, error) {
	var hasTable bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='alert_episodes')`).Scan(&hasTable); err != nil {
		return alertsData{}, err
	}
	if !hasTable {
		return alertsData{
			Absent:         true,
			Episodes:       []alertEpisodeView{},
			ActiveSilences: []alertSilenceView{},
		}, nil
	}
	cols := map[string]bool{}
	colRows, err := r.Query(`SELECT name FROM pragma_table_info('alert_episodes')`)
	if err != nil {
		return alertsData{}, err
	}
	for colRows.Next() {
		var name string
		if err := colRows.Scan(&name); err != nil {
			colRows.Close()
			return alertsData{}, err
		}
		cols[name] = true
	}
	if err := colRows.Err(); err != nil {
		colRows.Close()
		return alertsData{}, err
	}
	colRows.Close()

	colOrEmpty := func(name string) string {
		if cols[name] {
			return "COALESCE(" + name + ", '')"
		}
		return "''"
	}
	settlementExpr := "'uninvestigated'"
	whereSettlement := ""
	if cols["settlement_state"] {
		settlementExpr = "COALESCE(NULLIF(settlement_state, ''), 'uninvestigated')"
		whereSettlement = " AND COALESCE(NULLIF(settlement_state, ''), 'uninvestigated') != 'settled'"
	}

	query := `SELECT alert_id, rule_id, subject_key, state, ` + settlementExpr + `, severity, opened_at, ` +
		colOrEmpty("investigation_cause") + `, ` +
		colOrEmpty("triage_state") + `, ` +
		colOrEmpty("active_triage_run_id") + `, ` +
		colOrEmpty("tracking_item_id") + `, ` +
		colOrEmpty("triage_finding") + `
		FROM alert_episodes
		WHERE state != 'resolved'` + whereSettlement + `
		ORDER BY opened_at DESC, alert_id ASC`

	rows, err := r.Query(query)
	if err != nil {
		return alertsData{}, err
	}
	defer rows.Close()

	var episodes []alertEpisodeView
	alertIDs := []string{}
	for rows.Next() {
		var ep alertEpisodeView
		var triageState, activeTriageRunID, trackingItemID, triageFinding string
		if err := rows.Scan(
			&ep.AlertID, &ep.RuleID, &ep.SubjectKey, &ep.State, &ep.SettlementState,
			&ep.Severity, &ep.OpenedAt, &ep.InvestigationCause,
			&triageState, &activeTriageRunID, &trackingItemID, &triageFinding,
		); err != nil {
			return alertsData{}, err
		}
		ep.TrackingItemID = trackingItemID
		if triageState != "" || activeTriageRunID != "" || triageFinding != "" {
			if triageState == "" {
				triageState = "untriaged"
			}
			ep.Triage = &alertTriageView{
				State:       triageState,
				ActiveRunID: activeTriageRunID,
				ItemID:      trackingItemID,
				Finding:     triageFinding,
			}
		}
		episodes = append(episodes, ep)
		alertIDs = append(alertIDs, ep.AlertID)
	}
	if err := rows.Err(); err != nil {
		return alertsData{}, err
	}
	if len(episodes) == 0 {
		return alertsData{Absent: false, Episodes: []alertEpisodeView{}}, nil
	}

	// Enrich linked items from the items/runs slices already loaded by buildControlRoom.
	itemByID := make(map[string]storeItem, len(items))
	for _, it := range items {
		itemByID[it.ItemID] = it
	}
	runningItem := make(map[string]bool)
	for _, run := range runs {
		if run.State == "running" && run.ItemID != "" {
			runningItem[run.ItemID] = true
		}
	}

	linksByAlert := map[string][]alertItemLinkView{}
	var hasLinks bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='alert_item_links')`).Scan(&hasLinks); err == nil && hasLinks {
		args := make([]any, len(alertIDs))
		for i, id := range alertIDs {
			args[i] = id
		}
		lrows, lerr := r.Query(`SELECT alert_id, item_id, COALESCE(relation, '') FROM alert_item_links WHERE alert_id IN (`+sqlPlaceholders(len(alertIDs))+`) ORDER BY linked_at ASC, rowid ASC`, args...)
		if lerr == nil {
			for lrows.Next() {
				var aid, iid, rel string
				if lrows.Scan(&aid, &iid, &rel) == nil {
					it := itemByID[iid]
					st := it.State
					if runningItem[iid] && !itemmeta.IsFinished(st) {
						st = "running"
					}
					linksByAlert[aid] = append(linksByAlert[aid], alertItemLinkView{
						AlertID:   aid,
						ItemID:    iid,
						ItemTitle: it.Title,
						ItemState: st,
						Relation:  rel,
					})
				}
			}
			lrows.Close()
		}
	}
	for i := range episodes {
		episodes[i].LinkedItems = linksByAlert[episodes[i].AlertID]
	}
	return alertsData{
		Absent:   false,
		Episodes: episodes,
	}, nil
}

func readEarliestEventTS(r *store.Reader) (earliestMS int64, hasTS bool, hasAny bool, err error) {
	var exists int
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events)`).Scan(&exists); err != nil {
		return 0, false, false, err
	}
	if exists == 0 {
		return 0, false, false, nil
	}
	var ts sql.NullInt64
	if err := r.QueryRow(`SELECT ts FROM events WHERE ts > 0 ORDER BY seq ASC LIMIT 1`).Scan(&ts); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, true, nil
		}
		return 0, false, true, err
	}
	if ts.Valid && ts.Int64 > 0 {
		return ts.Int64, true, true, nil
	}
	return 0, false, true, nil
}

func projectControlRoomTrunkSQL(r *store.Reader, now time.Time, landings []landingRow, items []storeItem, runs []storeRun) (controlRoomTrunk, error) {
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

	var faultPayload string
	if err := r.QueryRow(`SELECT seq, payload FROM events WHERE kind = 'drain.heavy-fault' ORDER BY seq DESC LIMIT 1`).Scan(&lastFaultSeq, &faultPayload); err == nil {
		var p struct {
			RedSHA        string   `json:"red_sha"`
			FailingChecks []string `json:"failing_checks"`
			FixerItem     string   `json:"fixer_item"`
			FixerID       string   `json:"fixer_id"`
		}
		if json.Unmarshal([]byte(faultPayload), &p) == nil {
			lastRedSHA = p.RedSHA
			lastChecks = p.FailingChecks
			if p.FixerItem != "" {
				lastFixerID = p.FixerItem
			} else if p.FixerID != "" {
				lastFixerID = p.FixerID
			}
		}
	} else if !errors.Is(err, sql.ErrNoRows) && !isMissingTable(err) {
		return out, err
	}

	if err := r.QueryRow(`SELECT seq FROM events WHERE kind = 'drain.heavy-fault-cleared' ORDER BY seq DESC LIMIT 1`).Scan(&lastClearedSeq); err != nil && !errors.Is(err, sql.ErrNoRows) && !isMissingTable(err) {
		return out, err
	}

	// The heavy-proof summary answers in O(1) when it is current. A store it is missing from
	// or stale on is read the legacy way, read-only, over the newest 200 progress events.
	summary, usable, err := readHeavyProofSummary(r)
	if err != nil {
		return out, err
	}
	if usable {
		hasHeavyProof = summary.headSeq > 0
		if summary.fixerID != "" {
			lastFixerID = summary.fixerID
		}
		durationsMS = summary.durationsMS
		inFlight = summary.inFlight
		currentSHA = summary.inFlightSHA
		currentStartMS = summary.inFlightStartMS
		lastEndedSHA = summary.lastEndedSHA
	}
	var rows *sql.Rows
	if !usable {
		rows, err = r.Query(`SELECT ts, tip_sha, phase, fixer_id FROM (
		SELECT seq, ts,
			COALESCE(json_extract(payload, '$.tip_sha'), '') AS tip_sha,
			COALESCE(json_extract(payload, '$.phase'), '') AS phase,
			COALESCE(json_extract(payload, '$.fixer_id'), '') AS fixer_id
		FROM events WHERE kind = 'drain.heavy-progress' AND json_valid(payload)
		ORDER BY seq DESC LIMIT 200) ORDER BY seq ASC`)
	}
	if err != nil && !isMissingTable(err) {
		return out, err
	}
	if rows != nil {
		defer rows.Close()
		for rows.Next() {
			var tsMS int64
			var tipSHA, phase, fixerID string
			if err := rows.Scan(&tsMS, &tipSHA, &phase, &fixerID); err != nil {
				return out, err
			}
			hasHeavyProof = true
			if fixerID != "" {
				lastFixerID = fixerID
			}
			switch phase {
			case "started":
				if tipSHA != "" && tsMS > 0 {
					starts[tipSHA] = tsMS
					currentSHA = tipSHA
					currentStartMS = tsMS
					inFlight = true
				}
			case "progress":
				if tipSHA != "" {
					if _, ok := starts[tipSHA]; !ok && tsMS > 0 {
						starts[tipSHA] = tsMS
					}
					currentSHA = tipSHA
					currentStartMS = starts[tipSHA]
					inFlight = true
				}
			case "ended":
				inFlight = false
				if tipSHA != "" {
					lastEndedSHA = tipSHA
					if startMS, ok := starts[tipSHA]; ok && tsMS >= startMS {
						durationsMS = append(durationsMS, tsMS-startMS)
						delete(starts, tipSHA)
					}
				}
			}
		}
		if err := rows.Err(); err != nil {
			return out, err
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
		return out, nil
	}
	if lastClearedSeq > 0 || hasHeavyProof || len(landings) > 0 {
		out.State = "green"
	}
	return out, nil
}

func projectControlRoomCapacitySQL(r *store.Reader, hasAnyEvents bool, runs []storeRun) (controlRoomCapacity, error) {
	out := controlRoomCapacity{
		IdleReasons: map[string]int{},
	}
	var tsMS int64
	var rawPayload string
	until := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	samples, err := telemetry.ReadTelemetryWindow(context.Background(), filepath.Join(filepath.Dir(r.StorePath()), "telemetry.db"), time.UnixMilli(0), until, "drain.capacity")
	if err != nil {
		return out, err
	}
	if len(samples) > 0 {
		latest := samples[len(samples)-1]
		tsMS, rawPayload = latest.TSMillis, latest.Payload
	} else {
		err = r.QueryRow(`SELECT ts, payload FROM events WHERE kind = 'drain.capacity' ORDER BY seq DESC LIMIT 1`).Scan(&tsMS, &rawPayload)
	}
	if errors.Is(err, sql.ErrNoRows) || isMissingTable(err) {
		active := 0
		for _, run := range runs {
			if run.State == "running" {
				active++
			}
		}
		out.ActiveOrdinary = active
		out.Partial = active > 0 || len(runs) > 0 || hasAnyEvents
		return out, nil
	}
	if err != nil {
		return out, err
	}
	var p struct {
		LaneCap        int            `json:"lane_cap"`
		ActiveOrdinary int            `json:"active_ordinary"`
		ActiveExpress  int            `json:"active_express"`
		IdleReasons    map[string]int `json:"idle_reasons"`
	}
	if err := json.Unmarshal([]byte(rawPayload), &p); err != nil {
		out.Partial = true
		return out, nil
	}
	out.Available = true
	out.LaneCap = p.LaneCap
	out.ActiveOrdinary = p.ActiveOrdinary
	out.ActiveExpress = p.ActiveExpress
	if p.IdleReasons != nil {
		out.IdleReasons = p.IdleReasons
	}
	if tsMS > 0 {
		out.RecordedAtMS = &tsMS
	}
	return out, nil
}

func projectControlRoomAlerts(data alertsData, nowMS int64) controlRoomAlerts {
	out := controlRoomAlerts{
		Absent: data.Absent,
		Rows:   []controlRoomAlertRow{},
	}
	for _, ep := range data.Episodes {
		if ep.State == "resolved" || ep.Historical || ep.SettlementState == "settled" {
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
			if (it.State == "in-queue" || it.State == "ready") && !hasOpenDep && !heldByOther {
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
