// statusline is the fast, single-line harbor status face for shell prompts and editor
// footers (TILLR-100, TILLR-113). It opens the store read-only (PRAGMA query_only = ON via
// store.OpenRead), uses only bounded indexed queries (no full-table scans), and emits
// either a compact human statusline or structured JSON with a bounded active-lanes array.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/telemetry"
)

const defaultStatuslineMaxLanes = 12

// longGateAfterMS is how long an examining gate may hold its lane before the statusline
// names its age; matches the footer's LONG_GATE_AFTER_MS.
const longGateAfterMS = 300_000

// statuslineLane is one active lane's compact summary for `statusline --json`.
type statuslineLane struct {
	Lane      string   `json:"lane"`
	ItemID    string   `json:"item_id"`
	Title     string   `json:"title"`
	Seat      string   `json:"seat,omitempty"`
	ElapsedMS *int64   `json:"elapsed_ms,omitempty"`
	Elapsed   string   `json:"elapsed,omitempty"`
	Turns     *int     `json:"turns,omitempty"`
	CostUSD   *float64 `json:"cost_usd,omitempty"`
	Spent     string   `json:"spent,omitempty"`
	LogPath   string   `json:"log_path,omitempty"`
	State     string   `json:"state"`
	// LastActivityMS is the age in ms of the lane log's last write; nil when
	// the log is unavailable. Lets footers show whether a worker is moving.
	LastActivityMS *int64 `json:"last_activity_ms,omitempty"`
	// Step is the lane's current workflow node (build, review, gating, ...).
	Step string `json:"step,omitempty"`
	// Activity is the worker's current state from the log tail: tool, streaming,
	// thinking, or waiting. Tool and ToolTarget name its latest tool call.
	Activity      string         `json:"activity,omitempty"`
	Tool          string         `json:"tool,omitempty"`
	ToolTarget    string         `json:"tool_target,omitempty"`
	ProgressClock *progressClock `json:"progress_clock,omitempty"`
	ProgressCell  string         `json:"progress_cell,omitempty"`
}

// statuslinePayload is the structured JSON output of `tillr-view statusline --json`.
// When QueueInputSeq is present, RunnableQueued and HeldQueued add up to Queued.
type statuslinePayload struct {
	Text                string `json:"text"`
	Charter             string `json:"charter,omitempty"`
	RunningLanes        int    `json:"running_lanes"`
	TargetLanes         int    `json:"target_lanes"`
	ExpressRunningLanes int    `json:"express_running_lanes"`
	// ExaminingLanes counts lanes held by a tillr-gate examination; OccupiedLanes is
	// running plus examining. MaxExaminingAgeMS is the oldest examination's age.
	ExaminingLanes     int                   `json:"examining_lanes,omitempty"`
	OccupiedLanes      int                   `json:"occupied_lanes,omitempty"`
	MaxExaminingAgeMS  int64                 `json:"max_examining_age_ms,omitempty"`
	ExpressTargetLanes int                   `json:"express_target_lanes"`
	QueueInputSeq      *int64                `json:"queue_input_seq,omitempty"`
	Queued             int                   `json:"queued"`
	AdmittedQueued     *int                  `json:"admitted_queued,omitempty"`
	Cutoff             string                `json:"cutoff,omitempty"`
	PastCutoff         int                   `json:"past_cutoff,omitempty"`
	RunnableQueued     int                   `json:"runnable_queued"`
	HeldQueued         int                   `json:"held_queued"`
	QueueHolds         []statuslineQueueHold `json:"queue_holds,omitempty"`
	Blocked            int                   `json:"blocked"`
	Starvation         *statuslineStarvation `json:"starvation,omitempty"`
	Trunk              *statuslineTrunk      `json:"trunk,omitempty"`
	Alarms             int                   `json:"alarms"`
	LoopActive         bool                  `json:"loop_active"`
	CongestionState    string                `json:"congestion_state"`
	CacheHitPct        float64               `json:"cache_hit_pct"`
	TimeGoodputPct     float64               `json:"time_goodput_pct"`
	GateQueueWaitP50MS int64                 `json:"gate_queue_wait_p50_ms"`
	CPUBusyPct         *float64              `json:"cpu_busy_pct,omitempty"`
	IdleGapPct         *float64              `json:"idle_gap_pct,omitempty"`
	Profile            *profileSummary       `json:"profile,omitempty"`
	GatePolicy         *gatePolicySummary    `json:"gate_policy,omitempty"`
	Lanes              []statuslineLane      `json:"lanes"`

	QueueLastPlanned *statuslineLastPlannedQueue `json:"queue_last_planned,omitempty"`
}

type statuslineStarvation struct {
	LoopReady    int      `json:"loop_ready"`
	StuckHeld    int      `json:"stuck_held"`
	StuckHeldIDs []string `json:"stuck_held_ids,omitempty"`
	Cutoff       string   `json:"cutoff,omitempty"`
}

type statuslineTrunk struct {
	LastProof  *statuslineProof      `json:"last_proof,omitempty"`
	CurrentRun *statuslineProof      `json:"current_run,omitempty"`
	Fault      *statuslineHeavyFault `json:"fault,omitempty"`
}

type statuslineProof struct {
	TipSHA  string `json:"tip_sha,omitempty"`
	SinceMS int64  `json:"since_ms"`
	Outcome string `json:"outcome,omitempty"`
}

type statuslineHeavyFault struct {
	TipSHA  string `json:"tip_sha,omitempty"`
	SinceMS int64  `json:"since_ms"`
	Stale   bool   `json:"stale"`
}

// statuslineFace is the `tillr-view statusline` CLI face.
func statuslineFace(args []string, out io.Writer) int {
	fs := newFlagSet("statusline")
	storePath := fs.String("store", "", "the store to read (default: resolved from --cwd)")
	cwdFlag := fs.String("cwd", "", "directory to resolve .tillr/state.db from when --store is omitted (default: current directory)")
	maxLanes := fs.Int("max-lanes", defaultStatuslineMaxLanes, "maximum number of active lanes to include in JSON output")
	asJSON := fs.Bool("json", false, "emit structured JSON instead of the single-line text summary")
	ansi := fs.Bool("ansi", false, "color the text summary with ANSI escapes (default: plain text)")
	width := fs.Int("width", 0, "truncate the text summary to N visible columns, ending in an ellipsis (default: no limit)")
	loopDir := fs.String("loop-dir", "", "the loop's record directory (default: <store dir>/loop)")
	laneRoot := fs.String("lane-root", "", "where the lane directories live (default: <store dir>/items, or <store dir>/lanes if it exists)")
	root := fs.String("root", "", "repository whose accepted policy is in use (default: derived from --store or --cwd)")
	nowFlag := fs.String("now", "", "the observation clock, RFC 3339 (default: now)")
	if code := parseFlags(fs, args); code != record.ExitOK {
		if code == helpExit {
			return record.ExitOK
		}
		return code
	}
	if *maxLanes < 0 {
		return usagef("--max-lanes must be >= 0, got %d", *maxLanes)
	}
	widthSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "width" {
			widthSet = true
		}
	})
	if widthSet && *width < 1 {
		return usagef("--width must be >= 1, got %d", *width)
	}
	if *asJSON && (*ansi || widthSet) {
		return usagef("--ansi and --width apply to the text summary, not --json")
	}
	resolvedStore, resolvedRoot, err := resolveStatuslineStore(*storePath, *cwdFlag)
	if err != nil {
		return usagef("%v", err)
	}
	now := time.Now().UTC()
	if *nowFlag != "" {
		parsed, err := time.Parse(time.RFC3339, *nowFlag)
		if err != nil {
			return usagef("--now %q is not an RFC 3339 timestamp: %v", *nowFlag, err)
		}
		now = parsed.UTC()
	}
	if *loopDir == "" {
		*loopDir = defaultLoopDir(resolvedStore, "")
	}
	if *laneRoot == "" {
		*laneRoot = defaultLaneRoot(filepath.Dir(resolvedStore))
	}
	policyRoot := *root
	if policyRoot == "" {
		policyRoot = resolvedRoot
	}

	laneLimit := 0
	if *asJSON {
		laneLimit = *maxLanes
	}

	payload, err := readStatusline(context.Background(), resolvedStore, *loopDir, *laneRoot, policyRoot, now, laneLimit)
	if err != nil {
		return exitFor(err)
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(payload); err != nil {
			fmt.Fprintf(os.Stderr, "tillr-view: writing statusline: %v\n", err)
			return record.ExitExternal
		}
		return record.ExitOK
	}
	line := payload.Text
	if *ansi {
		line = styleStatuslineText(line)
	}
	if widthSet {
		line = fitStatuslineWidth(line, *width)
	}
	if _, err := fmt.Fprintln(out, line); err != nil {
		fmt.Fprintf(os.Stderr, "tillr-view: writing statusline: %v\n", err)
		return record.ExitExternal
	}
	return record.ExitOK
}

// resolveStatuslineStore resolves the store path and policy root from explicit --store or
// by walking up from --cwd (or os.Getwd() when --cwd is empty) to find .tillr/state.db.
func resolveStatuslineStore(storeFlag, cwdFlag string) (storePath, policyRoot string, err error) {
	if storeFlag != "" {
		if filepath.Base(filepath.Dir(storeFlag)) == ".tillr" {
			policyRoot = filepath.Dir(filepath.Dir(storeFlag))
		} else if cwdFlag != "" {
			policyRoot = cwdFlag
		}
		return storeFlag, policyRoot, nil
	}
	startDir := cwdFlag
	if startDir == "" {
		startDir, err = os.Getwd()
		if err != nil {
			return "", "", fmt.Errorf("statusline: resolving current directory: %w", err)
		}
	}
	absDir, err := filepath.Abs(startDir)
	if err != nil {
		return "", "", fmt.Errorf("statusline: resolving --cwd %q: %w", startDir, err)
	}
	info, err := os.Stat(absDir)
	if err != nil {
		return "", "", fmt.Errorf("statusline: --cwd %q: %w", startDir, err)
	}
	if !info.IsDir() {
		return "", "", fmt.Errorf("statusline: --cwd %q is not a directory", startDir)
	}
	cur := absDir
	for {
		candidate := filepath.Join(cur, ".tillr", "state.db")
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return candidate, cur, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return "", "", fmt.Errorf("statusline needs --store <path> (no .tillr/state.db found from %s)", absDir)
}

// readStatusline gathers state in one read-only store transaction and reads
// optional observations from the sibling telemetry database separately.
func readStatusline(ctx context.Context, storePath, loopDir, laneRoot, policyRoot string, now time.Time, maxLanes int) (statuslinePayload, error) {
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return statuslinePayload{}, err
	}
	defer s.Close()

	obs := &observations{loopDir: loopDir}
	stop := obs.newestLoopResult()

	var (
		out        = statuslinePayload{Lanes: []statuslineLane{}}
		loopActive bool
		stopReason string
		cutoff     *heavy.MilestoneCutoff
		noLiveWork bool
		hasThru    bool
		activeRuns []runningRun
		runStates  map[string]string
	)

	err = s.ReadTx(ctx, func(r *store.Reader) error {
		version, err := r.SchemaVersion()
		if err != nil {
			return err
		}
		if !schemaSupported(version) {
			return schemaMismatch{version: version}
		}
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		name := strings.TrimSpace(declared.Name)
		if !declared.Default && name != "" && name != "default" {
			out.Charter = name
		}

		session, active, sessionState, note, err := readLoopSessionState(r, now)
		if err != nil {
			return err
		}
		loopActive = active

		domain, verdicts, err := readRunningDomain(r, loopDir, now)
		if err != nil {
			return err
		}

		running := buildRunningPayload(now, snapshot{
			SchemaVersion: version,
			Source:        sourceStore,
		}, domain, verdicts, stop, 0, laneRoot)
		if !active {
			if sessionState == sessionStateOwnerDead && note != "" {
				stopReason = note
			} else {
				stopReason = running.Loop.StopReason
			}
		}
		if err := reconcileRunningOrphans(&running, domain, storePath); err != nil {
			return err
		}

		// The statusline target is the ordinary worker limit. Examinations and
		// separately configured roles must not inflate or exhaust that count.
		out.RunningLanes = running.Lanes.Ordinary.Leased
		// Express lanes run outside the ordinary limit: they get their own counts.
		out.ExpressRunningLanes = running.Lanes.Express.Leased
		out.ExaminingLanes = running.Lanes.Examining
		out.OccupiedLanes = running.Lanes.Occupied
		for _, ex := range running.Examining {
			if ex.ElapsedMS != nil && *ex.ElapsedMS > out.MaxExaminingAgeMS {
				out.MaxExaminingAgeMS = *ex.ElapsedMS
			}
		}
		if maxLanes > 0 && len(running.Active) > 0 {
			n := len(running.Active)
			if n > maxLanes {
				n = maxLanes
			}
			activeRuns = append([]runningRun(nil), running.Active[:n]...)
			runStates = make(map[string]string, len(domain.runs))
			for _, run := range domain.runs {
				if isLiveRunState(run.State) {
					runStates[run.RunID] = run.State
				}
			}
		}
		limit, err := readRunningAgentLimit(r, session)
		if err != nil {
			return err
		}
		if limit != nil {
			out.TargetLanes = *limit
		} else {
			out.TargetLanes = running.Lanes.Total
		}
		expressLimit, err := readRunningExpressLimit(r, session)
		if err != nil {
			return err
		}
		if expressLimit != nil {
			out.ExpressTargetLanes = *expressLimit
		} else {
			out.ExpressTargetLanes = running.Lanes.Express.Total
		}

		activeItems := make(map[string]bool, len(running.Active))
		for _, run := range running.Active {
			if run.ItemID != "" {
				activeItems[run.ItemID] = true
			}
		}
		noLiveWork = len(running.Active) == 0 && running.Lanes.Leased == 0
		var cutoffState heavy.CutoffState
		if err := heavy.ReadCutoffFromReader(r, &cutoffState); err != nil {
			return err
		}
		cutoff = cutoffState.Cutoff
		queue, admittedQueued, blocked, err := countStatuslineQueue(r, domain.items, activeItems, cutoff)
		if err != nil {
			return err
		}
		out.Queued = len(queue)
		out.AdmittedQueued = admittedQueued
		if cutoff != nil {
			out.Cutoff = cutoff.Target
			// Queue candidates already exclude items blocked by state or dependency.
			out.PastCutoff = out.Queued - *admittedQueued
		}
		out.Blocked = blocked
		if err := readStatuslineQueueHolds(r, queue, now, &out); err != nil {
			return err
		}

		activeAlarms, err := readAlarms(r, policyRoot, "", now)
		if err != nil {
			return err
		}
		out.Alarms = len(activeAlarms)

		throughput, err := readRunningThroughput(r, domain, verdicts, now)
		if err != nil {
			return err
		}
		if throughput != nil {
			hasThru = true
			out.CongestionState = throughput.CongestionState
			out.CacheHitPct = throughput.CacheHitPct
			out.TimeGoodputPct = throughput.TimeGoodputPct
			out.GateQueueWaitP50MS = throughput.GateQueueWaitP50MS
		}

		out.Trunk, err = readStatuslineTrunk(r, now)
		if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return statuslinePayload{}, err
	}

	if loopActive && noLiveWork && out.Queued+out.Blocked > 0 {
		if cutoff != nil {
			// Use the planner's counts, not the queue bucket: a queued row
			// can be mechanically held or parked behind the cutoff.
			if starvation, err := readStatuslineCutoffStarvation(ctx, storePath, cutoff.Target, now); err == nil {
				out.Starvation = starvation
			}
		} else if out.Queued == 0 {
			out.Starvation = &statuslineStarvation{StuckHeld: out.Blocked}
		}
	}

	if prof, _, err := readProfileStateForStatusline(loopDir, policyRoot); err == nil && prof != nil {
		out.Profile = prof
	}
	if gp := readGatePolicySummary(policyRoot, loopDir); gp != nil {
		out.GatePolicy = gp
	}
	if sysCPU, err := readLatestSystemCPU(ctx, storePath); err == nil && sysCPU != nil {
		busy := sysCPU.CPUBusyPct
		idle := sysCPU.IdleGapPct
		out.CPUBusyPct = &busy
		out.IdleGapPct = &idle
	}

	if len(activeRuns) > 0 {
		out.Lanes = make([]statuslineLane, 0, len(activeRuns))
		for _, run := range activeRuns {
			state := runStates[run.RunID]
			if state == "" {
				state = "running"
			}
			lane := statuslineLane{
				Lane:      run.LaneID,
				ItemID:    run.ItemID,
				Title:     run.Title,
				Seat:      run.Seat,
				ElapsedMS: run.ElapsedMS,
				LogPath:   run.LogPath,
				State:     state,
				Step:      run.Node,
			}
			if run.LogPath != "" {
				lane.ProgressClock, lane.ProgressCell = projectProgressClock(run.LogPath, now)
				if fi, err := os.Stat(run.LogPath); err == nil && fi.Size() > 0 {
					age := now.Sub(fi.ModTime()).Milliseconds()
					if age < 0 {
						age = 0
					}
					if run.ElapsedMS != nil && age > *run.ElapsedMS {
						age = *run.ElapsedMS
					}
					lane.LastActivityMS = &age
					act := readLiveActivity(run.LogPath)
					lane.Activity, lane.Tool, lane.ToolTarget = act.State, act.Tool, act.Target
				}
			}
			if run.ElapsedMS != nil {
				lane.Elapsed = formatCompactAge(time.Duration(*run.ElapsedMS) * time.Millisecond)
			}
			if run.LogPath != "" {
				spend := readLiveSpend(run.LogPath)
				lane.Turns = spend.Turns
				lane.CostUSD = spend.CostUSD
				if spend.CostUSD != nil {
					lane.Spent = fmt.Sprintf("$%.2f", *spend.CostUSD)
				}
			}
			out.Lanes = append(out.Lanes, lane)
		}
	}

	out.LoopActive = loopActive
	out.Text = formatStatuslineText(out, loopActive, stopReason, hasThru, now)
	return out, nil
}

func readProfileStateForStatusline(loopDir, policyRoot string) (*profileSummary, map[string]bool, error) {
	if prof, backends, err := readProfileStateFromLoopDir(loopDir); err != nil || prof != nil {
		return prof, backends, err
	}
	if policyRoot != "" {
		return readProfileState(policyRoot)
	}
	return nil, nil, nil
}

// countStatuslineQueue classifies open items already loaded by readRunningDomain into
// the edge-unblocked queue and a blocked count, using one indexed primary-key lookup on
// item_edges for in-queue items not currently running.
func countStatuslineQueue(r *store.Reader, items []storeItem, activeItems map[string]bool, cutoff *heavy.MilestoneCutoff) (queue []readiness.QueueItem, admittedQueued *int, blocked int, err error) {
	itemsForReadiness := make([]readiness.Item, 0, len(items))
	for _, it := range items {
		itemsForReadiness = append(itemsForReadiness, readiness.Item{ItemID: it.ItemID, State: it.State})
	}
	candidateIDs, blocked, err := readiness.QueueCandidates(r, itemsForReadiness, activeItems)
	if err != nil {
		return nil, nil, 0, err
	}
	var admittedCount int
	if cutoff != nil {
		admittedQueued = &admittedCount
	}
	itemByID := make(map[string]storeItem, len(items))
	admitted := map[string]bool{}
	if cutoff != nil {
		for _, it := range items {
			itemByID[it.ItemID] = it
		}
		if cutoff.Kind == "milestone" {
			var err error
			admitted, err = statuslineMilestoneAdmissions(r, cutoff)
			if err != nil {
				return nil, nil, 0, err
			}
		}
	}
	for _, id := range candidateIDs {
		behindCutoff := cutoff != nil && statuslineMilestoneCutoffHolds(cutoff, itemByID[id], admitted[id])
		if !behindCutoff {
			admittedCount++
		}
		queue = append(queue, readiness.QueueItem{ItemID: id, BehindCutoff: behindCutoff})
	}
	return queue, admittedQueued, blocked, nil
}

// statuslineMilestoneCutoffHolds mirrors the planner's milestoneCutoffHold admission
// predicate. Generated repairs are release-safe work and remain admitted even when a
// lexical rank would put them behind the cutoff.
func statuslineMilestoneCutoffHolds(cutoff *heavy.MilestoneCutoff, item storeItem, admitted bool) bool {
	if cutoff == nil || cutoff.Rank == "" {
		return false
	}
	if statuslineIsGeneratedRepair(item.ItemID) {
		return false
	}
	if cutoff.Kind == "milestone" {
		return !admitted
	}
	if cutoff.Kind == "item" && cutoff.ItemID != "" && item.ItemID == cutoff.ItemID {
		return false
	}
	if item.Express && (item.Rank == "" || item.Rank <= cutoff.Rank) {
		return false
	}
	return item.Rank == "" || item.Rank > cutoff.Rank
}

func statuslineMilestoneAdmissions(r *store.Reader, cutoff *heavy.MilestoneCutoff) (map[string]bool, error) {
	admitted := map[string]bool{}
	cutoffN := statuslineMilestoneNumber(cutoff.Milestone)
	rows, err := r.Query(`SELECT item_id, COALESCE(roadmap_milestone,'') FROM items`)
	if err != nil {
		return nil, err
	}
	seeds := make([]string, 0)
	for rows.Next() {
		var id, milestone string
		if err := rows.Scan(&id, &milestone); err != nil {
			rows.Close()
			return nil, err
		}
		n := statuslineMilestoneNumber(milestone)
		if (cutoffN > 0 && n > 0 && n <= cutoffN) || (cutoffN == 0 && milestone == cutoff.Milestone) {
			admitted[id] = true
			seeds = append(seeds, id)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(seeds) == 0 {
		return admitted, nil
	}
	placeholders := strings.TrimRight(strings.Repeat("?,", len(seeds)), ",")
	query := `WITH RECURSIVE reach(id) AS (SELECT item_id FROM items WHERE item_id IN (` + placeholders + `) UNION SELECT e.blocked_by FROM item_edges e JOIN reach ON e.item_id=reach.id WHERE COALESCE(NULLIF(e.kind,''),'blocked_by') != 'derived_from') SELECT id FROM reach`
	args := make([]any, len(seeds))
	for i, id := range seeds {
		args[i] = id
	}
	rows, err = r.Query(query, args...)
	if err != nil && !strings.Contains(err.Error(), "no such table: item_edges") {
		return nil, err
	}
	if err == nil {
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			admitted[id] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	splits, err := item.ReadAllSplits(r)
	if err != nil {
		return nil, err
	}
	parts := item.SplitPartIndex(splits)
	for changed := true; changed; {
		changed = false
		for childID, membership := range parts {
			if admitted[membership.ParentID] && !admitted[childID] {
				admitted[childID] = true
				changed = true
			}
		}
	}
	return admitted, nil
}

func statuslineMilestoneNumber(value string) int {
	for i := 0; i < len(value); i++ {
		if value[i] != 'M' && value[i] != 'm' {
			continue
		}
		j := i + 1
		if j < len(value) && (value[j] == 'i' || value[j] == 'I') {
			for j < len(value) && (value[j] < '0' || value[j] > '9') {
				j++
			}
		} else if j < len(value) && value[j] == ' ' {
			j++
		}
		start := j
		for j < len(value) && value[j] >= '0' && value[j] <= '9' {
			j++
		}
		if j > start {
			n, _ := strconv.Atoi(value[start:j])
			return n
		}
	}
	return 0
}

func statuslineIsGeneratedRepair(itemID string) bool {
	for _, prefix := range []string{
		"fixer-",
		"defect-",
		"flaky-",
		"slow-check-",
		"heavy-repair-",
		"sync-remote-",
		"repair-disabled-",
		"revert-main-",
		"disable-main-",
	} {
		if strings.HasPrefix(itemID, prefix) {
			return true
		}
	}
	return false
}

// readStatuslineCutoffStarvation reads the planner's latest transition. Blocker updates
// retain the first sample's timestamp, so sequence breaks ties between those updates.
func readStatuslineCutoffStarvation(ctx context.Context, storePath, cutoff string, now time.Time) (*statuslineStarvation, error) {
	db, ok, err := telemetry.OpenReadOnly(ctx, telemetryDBPath(storePath))
	if err != nil || !ok {
		return nil, err
	}
	defer db.Close()
	var kind, raw string
	err = db.QueryRowContext(ctx, `SELECT kind, payload FROM telemetry_samples
		WHERE kind IN ('drain.cutoff-stalled', 'drain.cutoff-stalled-cleared') AND ts <= ?
		ORDER BY ts DESC, seq DESC LIMIT 1`, now.UnixMilli()).Scan(&kind, &raw)
	if errors.Is(err, sql.ErrNoRows) || isMissingTable(err) {
		return nil, nil
	}
	if err != nil || kind != "drain.cutoff-stalled" {
		return nil, err
	}
	var sample struct {
		statuslineStarvation
		LoopRunning int `json:"loop_running"`
	}
	if err := json.Unmarshal([]byte(raw), &sample); err != nil {
		return nil, err
	}
	if sample.Cutoff != cutoff || sample.LoopRunning != 0 || sample.LoopReady != 0 || sample.StuckHeld <= 0 {
		return nil, nil
	}
	return &sample.statuslineStarvation, nil
}

// readStatuslineTrunk keeps proof results, run boundaries and infrastructure
// faults separate. Filter for lifecycle events before LIMIT so check progress
// cannot push a proof or a run's start out of the result.
func readStatuslineTrunk(r *store.Reader, now time.Time) (*statuslineTrunk, error) {
	const visibleProgress = ` FROM events WHERE kind = 'drain.heavy-progress' AND ts <= ? AND `
	const progress = `SELECT seq, ts, COALESCE(json_extract(payload, '$.tip_sha'), ''),
		json_extract(payload, '$.phase'), COALESCE(json_extract(payload, '$.outcome'), '')` + visibleProgress
	const phase = `CASE WHEN json_valid(payload) THEN json_extract(payload, '$.phase') END`
	const ended = phase + ` = 'ended' AND CASE WHEN json_valid(payload) THEN json_extract(payload, '$.outcome') END`
	const latest = ` ORDER BY seq DESC LIMIT 1`
	isAbsent := func(err error) bool { return errors.Is(err, sql.ErrNoRows) || isMissingTable(err) }
	readProgress := func(filter string) (int64, string, *statuslineProof, error) {
		var seq int64
		var phase string
		var proof statuslineProof
		err := r.QueryRow(progress+filter+latest, now.UnixMilli()).Scan(&seq, &proof.SinceMS, &proof.TipSHA, &phase, &proof.Outcome)
		if isAbsent(err) {
			return 0, "", nil, nil
		}
		return seq, phase, &proof, err
	}

	proofSeq, _, lastProof, err := readProgress(ended + ` IN ('red', 'green')`)
	if err != nil {
		return nil, err
	}
	if lastProof != nil && lastProof.Outcome == "red" {
		// Sequence defines the episode; its first red event supplies the displayed age.
		err := r.QueryRow(`SELECT ts`+visibleProgress+ended+` = 'red' AND seq > COALESCE((
			SELECT seq`+visibleProgress+ended+` = 'green'`+latest+`), 0)
			ORDER BY seq LIMIT 1`, now.UnixMilli(), now.UnixMilli()).Scan(&lastProof.SinceMS)
		if err != nil {
			return nil, err
		}
	}
	_, boundary, currentRun, err := readProgress(phase + ` IN ('started', 'ended')`)
	if err != nil {
		return nil, err
	}
	if boundary != "started" {
		currentRun = nil
	}

	var faultSeq int64
	var fault statuslineHeavyFault
	err = r.QueryRow(`SELECT seq, ts, COALESCE(CASE WHEN json_valid(payload) THEN json_extract(payload, '$.tip_sha') END, object_id, '')
		FROM events WHERE kind = 'drain.heavy-fault' AND ts <= ?`+latest, now.UnixMilli()).Scan(&faultSeq, &fault.SinceMS, &fault.TipSHA)
	if err != nil && !isAbsent(err) {
		return nil, err
	}
	var lastFault *statuslineHeavyFault
	if faultSeq > 0 {
		var clearedSeq int64
		err := r.QueryRow(`SELECT seq FROM events WHERE kind = 'drain.heavy-fault-cleared' AND ts <= ?`+latest, now.UnixMilli()).Scan(&clearedSeq)
		if err != nil && !isAbsent(err) {
			return nil, err
		}
		if faultSeq > clearedSeq {
			err := r.QueryRow(`SELECT ts FROM events WHERE kind = 'drain.heavy-fault' AND ts <= ? AND seq > ?
				ORDER BY seq LIMIT 1`, now.UnixMilli(), clearedSeq).Scan(&fault.SinceMS)
			if err != nil {
				return nil, err
			}
			fault.Stale = proofSeq > faultSeq
			lastFault = &fault
		}
	}
	if lastProof == nil && currentRun == nil && lastFault == nil {
		return nil, nil
	}
	return &statuslineTrunk{LastProof: lastProof, CurrentRun: currentRun, Fault: lastFault}, nil
}

func statuslineQueuedCount(p statuslinePayload) string {
	if last := p.QueueLastPlanned; last != nil {
		age := formatCompactAge(time.Duration(last.AgeMS) * time.Millisecond)
		coverage := ""
		if last.Covered < p.Queued {
			coverage = fmt.Sprintf(", %d covered", last.Covered)
		}
		return fmt.Sprintf("%d queued (last planned %s ago%s: %d ready, %d held)", p.Queued,
			age, coverage, last.Runnable, last.Held)
	}
	ready := p.RunnableQueued
	held := p.HeldQueued
	if p.QueueInputSeq == nil && p.Queued > 0 {
		return fmt.Sprintf("%d queued (readiness unavailable)", p.Queued)
	}
	if ready == 0 && held == 0 {
		return ""
	}
	if held > 0 {
		return fmt.Sprintf("%d ready (%d held)", ready, held)
	}
	return fmt.Sprintf("%d ready", ready)
}

// formatStatuslineExpress is the express-lane segment, empty when no express lane is active or
// configured. It sits beside the ordinary count and never adds to it.
func formatStatuslineExpress(running, target int) string {
	switch {
	case target > 0 && running <= target:
		return fmt.Sprintf("%d/%d express", running, target)
	case running > 0:
		return fmt.Sprintf("%d express", running)
	}
	return ""
}

func formatStatuslineText(p statuslinePayload, loopActive bool, stopReason string, hasThru bool, now time.Time) string {
	var parts []string

	// Put urgent state at the left edge: footer clipping always happens on the right.
	if p.Alarms > 0 {
		parts = append(parts, formatAlarmBadge(p.Alarms))
	}
	// No live loop owns the store: say so even when orphaned worker runs still count below.
	if !loopActive {
		parts = append(parts, loopStoppedSegment)
	}
	if !loopActive && p.RunningLanes == 0 && p.ExpressRunningLanes == 0 {
		if strings.HasPrefix(stopReason, "keeper dead") {
			parts = append(parts, stopReason)
		} else if stopReason == "paused" {
			parts = append(parts, "tillr paused")
		} else {
			parts = append(parts, "tillr stopped")
		}
	} else if p.TargetLanes > 0 {
		parts = append(parts, fmt.Sprintf("tillr %d/%d lanes", p.RunningLanes, p.TargetLanes))
	} else {
		parts = append(parts, fmt.Sprintf("tillr %d lanes", p.RunningLanes))
	}
	if seg := formatStatuslineExpress(p.ExpressRunningLanes, p.ExpressTargetLanes); seg != "" {
		parts = append(parts, seg)
	}
	if p.ExaminingLanes > 0 {
		parts = append(parts, fmt.Sprintf("%d gating", p.ExaminingLanes))
	}
	if p.MaxExaminingAgeMS >= longGateAfterMS {
		parts = append(parts, "gate age "+formatCompactAge(time.Duration(p.MaxExaminingAgeMS)*time.Millisecond))
	}
	if !loopActive && strings.HasPrefix(stopReason, "keeper dead") && !strings.HasPrefix(parts[len(parts)-1], "keeper dead") {
		parts = append(parts, stopReason)
	}
	if line := formatStatuslineCutoff(p.Cutoff, p.PastCutoff); line != "" {
		parts = append(parts, line)
	}
	if line := statuslineQueuedCount(p); line != "" {
		parts = append(parts, line)
	}
	if p.Blocked > 0 {
		parts = append(parts, fmt.Sprintf("%d blocked", p.Blocked))
	}
	if p.Starvation != nil {
		starved := fmt.Sprintf("starved: %d ready, %d held", p.Starvation.LoopReady, p.Starvation.StuckHeld)
		if len(p.Starvation.StuckHeldIDs) > 0 {
			starved += " (" + p.Starvation.StuckHeldIDs[0] + ")"
		}
		parts = append(parts, starved)
	}
	if p.Trunk != nil {
		age := func(ms int64) string { return formatCompactAge(now.Sub(time.UnixMilli(ms))) }
		if fault := p.Trunk.Fault; fault != nil && !fault.Stale {
			line := fmt.Sprintf("✗ red %s", age(fault.SinceMS))
			if proof := p.Trunk.LastProof; proof != nil {
				line += " (proof " + age(proof.SinceMS) + ")"
			}
			parts = append(parts, line)
		} else if proof := p.Trunk.LastProof; proof != nil {
			glyph := "✓"
			if proof.Outcome == "red" {
				glyph = "✗"
			}
			parts = append(parts, fmt.Sprintf("%s %s %s", glyph, proof.Outcome, age(proof.SinceMS)))
		}
		if run := p.Trunk.CurrentRun; run != nil {
			parts = append(parts, fmt.Sprintf("proof running %s", age(run.SinceMS)))
		}
	}
	if seg := formatStatuslineProfile(p.Profile); seg != "" {
		parts = append(parts, seg)
	}
	if seg := formatStatuslineSystemCPU(p.CPUBusyPct, p.IdleGapPct); seg != "" {
		parts = append(parts, seg)
	}
	_ = hasThru // Throughput remains in JSON; the human face keeps only operator-critical state.
	return strings.Join(parts, " · ")
}

func formatStatuslineSystemCPU(busyPct, idleGapPct *float64) string {
	if busyPct == nil || idleGapPct == nil {
		return ""
	}
	busy := int(math.Round(*busyPct))
	if busy < 0 {
		busy = 0
	} else if busy > 100 {
		busy = 100
	}
	return fmt.Sprintf("cpu %d%%", busy)
}

func formatStatuslineProfile(prof *profileSummary) string {
	if prof == nil {
		return ""
	}
	active := prof.activeName()
	if active == "" {
		return ""
	}
	if prof.isFallback() {
		return active + " (fallback)"
	}
	return active
}

// loopStoppedSegment is the explicit warning shown whenever no live loop owns the store.
const loopStoppedSegment = "⚠ LOOP STOPPED"

func formatAlarmBadge(n int) string {
	if n == 1 {
		return "⚠ 1 alarm"
	}
	return fmt.Sprintf("⚠ %d alarms", n)
}

func formatCompactAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// ANSI escape codes for the text summary's colored segments.
const (
	ansiReset  = "\x1b[0m"
	ansiRed    = "31"
	ansiGreen  = "32"
	ansiYellow = "33"
)

// styleStatuslineText colors the segments of a plain statusline that carry a state:
// trunk red or green, a paused loop, a fallback profile and the alarm badge. Segments are
// the " · " separated parts formatStatuslineText joins; any other segment is left plain.
func styleStatuslineText(text string) string {
	segs := strings.Split(text, " · ")
	for i, seg := range segs {
		switch {
		case seg == "red" || strings.HasPrefix(seg, "red ") || strings.HasPrefix(seg, "✗ red") || strings.HasPrefix(seg, "heavy fault "):
			segs[i] = ansiPaint(ansiRed, seg)
		case seg == "green" || strings.HasPrefix(seg, "green ") || strings.HasPrefix(seg, "✓ green"):
			segs[i] = ansiPaint(ansiGreen, seg)
		case seg == "tillr paused" || strings.HasSuffix(seg, " (fallback)") || strings.HasPrefix(seg, "starved: "):
			segs[i] = ansiPaint(ansiYellow, seg)
		case seg == loopStoppedSegment:
			segs[i] = ansiPaint(ansiRed, seg)
		case strings.HasPrefix(seg, "⚠ "):
			segs[i] = ansiPaint(ansiYellow, seg)
		}
	}
	return strings.Join(segs, " · ")
}

func ansiPaint(code, s string) string {
	return "\x1b[" + code + "m" + s + ansiReset
}

// fitStatuslineWidth returns text unchanged when its visible width fits in width columns.
// Otherwise it keeps the leading visible runes that leave room for an ellipsis, keeps every
// escape sequence it passes, and ends with an ellipsis and a reset when any escape was kept.
// Visible width counts Unicode code points, one column each; wide glyphs are not measured.
func fitStatuslineWidth(text string, width int) string {
	if visibleWidth(text) <= width {
		return text
	}
	budget := width - 1
	var b strings.Builder
	styled := false
	cols := 0
	for i := 0; i < len(text); {
		if text[i] == '\x1b' {
			end := ansiSequenceEnd(text, i)
			b.WriteString(text[i:end])
			styled = true
			i = end
			continue
		}
		if cols == budget {
			break
		}
		_, size := utf8.DecodeRuneInString(text[i:])
		b.WriteString(text[i : i+size])
		cols++
		i += size
	}
	b.WriteString("…")
	if styled {
		b.WriteString(ansiReset)
	}
	return b.String()
}

// visibleWidth is the number of columns text occupies once its escape sequences are removed.
func visibleWidth(text string) int {
	return utf8.RuneCountInString(stripANSI(text))
}

// stripANSI removes escape sequences from text, leaving its visible runes.
func stripANSI(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if text[i] == '\x1b' {
			i = ansiSequenceEnd(text, i)
			continue
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

// ansiSequenceEnd returns the index just past the escape sequence that starts at text[start].
// A CSI sequence ("ESC [" ... final byte 0x40-0x7E) ends at its final byte; any other escape
// is two bytes long. A truncated sequence ends at the end of text.
func ansiSequenceEnd(text string, start int) int {
	if start+1 >= len(text) {
		return len(text)
	}
	if text[start+1] != '[' {
		return start + 2
	}
	for i := start + 2; i < len(text); i++ {
		if text[i] >= 0x40 && text[i] <= 0x7e {
			return i + 1
		}
	}
	return len(text)
}
