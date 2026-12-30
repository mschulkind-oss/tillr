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
	"runtime/debug"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr/buildstamp"
	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/telemetry"
)

const defaultStatuslineMaxLanes = 12

// buildRevision can override the statusline revision via -ldflags when Go has no VCS metadata;
// otherwise embeddedStatuslineRevision falls back to the embedded buildstamp.SupportRevision().
var buildRevision string

// statuslineRevisionProvider is replaceable in tests; production prefers embedded VCS metadata.
var statuslineRevisionProvider = embeddedStatuslineRevision

func embeddedStatuslineRevision() string {
	vcsRevision := ""
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				vcsRevision = setting.Value
				break
			}
		}
	}
	fallback := buildRevision
	if strings.TrimSpace(fallback) == "" {
		fallback = strings.TrimPrefix(buildstamp.SupportRevision(), "sha256:")
	}
	return statuslineRevision(vcsRevision, fallback)
}

func statuslineRevision(vcsRevision, fallbackRevision string) string {
	if revision := shortStatuslineRevision(vcsRevision); revision != "" {
		return revision
	}
	return shortStatuslineRevision(fallbackRevision)
}

func shortStatuslineRevision(revision string) string {
	revision = strings.TrimSpace(revision)
	if len(revision) < 7 {
		return ""
	}
	for _, r := range revision {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return ""
		}
	}
	if len(revision) > 8 {
		revision = revision[:8]
	}
	return revision
}

func statuslineTillrLabel(revision, label string) string {
	if revision != "" {
		return "tillr@" + revision + " " + label
	}
	return "tillr " + label
}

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
// Queue and capacity values share the drain's public read-model types.
type statuslinePayload struct {
	Text                string `json:"text"`
	Revision            string `json:"revision,omitempty"`
	Charter             string `json:"charter,omitempty"`
	RunningLanes        int    `json:"running_lanes"`
	TargetLanes         int    `json:"target_lanes"`
	ExpressRunningLanes int    `json:"express_running_lanes"`
	// ExaminingLanes counts lanes held by a tillr-gate examination; OccupiedLanes is
	// running plus examining. MaxExaminingAgeMS is the oldest examination's age.
	ExaminingLanes     int                    `json:"examining_lanes,omitempty"`
	OccupiedLanes      int                    `json:"occupied_lanes,omitempty"`
	OrdinaryCapacity   readiness.CapacityPool `json:"ordinary_capacity"`
	ExpressCapacity    readiness.CapacityPool `json:"express_capacity"`
	DispositionStatus  string                 `json:"disposition_status,omitempty"`
	MaxExaminingAgeMS  int64                  `json:"max_examining_age_ms,omitempty"`
	ExpressTargetLanes int                    `json:"express_target_lanes"`
	QueueInputSeq      *int64                 `json:"queue_input_seq,omitempty"`
	Queued             int                    `json:"queued"`
	AdmittedQueued     *int                   `json:"admitted_queued,omitempty"`
	Cutoff             string                 `json:"cutoff,omitempty"`
	PastCutoff         int                    `json:"past_cutoff,omitempty"`
	RunnableQueued     int                    `json:"runnable_queued"`
	HeldQueued         int                    `json:"held_queued"`
	QueueHolds         []statuslineQueueHold  `json:"queue_holds,omitempty"`
	QueueBuckets       map[string]int         `json:"queue_buckets,omitempty"`
	Blocked            int                    `json:"blocked"`
	Starvation         *statuslineStarvation  `json:"starvation,omitempty"`
	Trunk              *statuslineTrunk       `json:"trunk,omitempty"`
	Alarms             int                    `json:"alarms"`
	LoopActive         bool                   `json:"loop_active"`
	CongestionState    string                 `json:"congestion_state"`
	CacheHitPct        float64                `json:"cache_hit_pct"`
	TimeGoodputPct     float64                `json:"time_goodput_pct"`
	GateQueueWaitP50MS int64                  `json:"gate_queue_wait_p50_ms"`
	CPUBusyPct         *float64               `json:"cpu_busy_pct,omitempty"`
	IdleGapPct         *float64               `json:"idle_gap_pct,omitempty"`
	Profile            *profileSummary        `json:"profile,omitempty"`
	GatePolicy         *gatePolicySummary     `json:"gate_policy,omitempty"`
	Lanes              []statuslineLane       `json:"lanes"`

	QueueLastPlanned *statuslineLastPlannedQueue `json:"queue_last_planned,omitempty"`
}

type statuslineStarvation struct {
	LoopReady    int      `json:"loop_ready"`
	StuckHeld    int      `json:"stuck_held"`
	StuckHeldIDs []string `json:"stuck_held_ids,omitempty"`
	Cutoff       string   `json:"cutoff,omitempty"`
}

type statuslineTrunk struct {
	State      string                `json:"state"`
	RedAgeMS   *int64                `json:"red_age_ms,omitempty"`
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

const statuslineCacheTTLMS = 30_000

type statuslineCacheSnapshot struct {
	UpdatedAtMS  int64             `json:"updated_at_ms"`
	StateMtimeMS int64             `json:"state_mtime_ms"`
	WALMtimeMS   int64             `json:"wal_mtime_ms"`
	MaxLanes     int               `json:"max_lanes"`
	Payload      statuslinePayload `json:"payload"`
}

func statuslineStoreMtimesMS(storePath string) (stateMtimeMS, walMtimeMS int64) {
	if fi, err := os.Stat(storePath); err == nil {
		stateMtimeMS = fi.ModTime().UnixMilli()
	}
	if fi, err := os.Stat(storePath + "-wal"); err == nil {
		walMtimeMS = fi.ModTime().UnixMilli()
	}
	return stateMtimeMS, walMtimeMS
}

func statuslineCachePath(storePath string) string {
	return filepath.Join(filepath.Dir(storePath), "statusline.json")
}

func readCachedStatusline(storePath string, now time.Time, laneLimit int) (statuslinePayload, bool) {
	raw, err := os.ReadFile(statuslineCachePath(storePath))
	if err != nil {
		return statuslinePayload{}, false
	}
	var snap statuslineCacheSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return statuslinePayload{}, false
	}
	ageMS := now.UnixMilli() - snap.UpdatedAtMS
	if ageMS > statuslineCacheTTLMS || ageMS < -5_000 {
		return statuslinePayload{}, false
	}
	if snap.MaxLanes < laneLimit {
		return statuslinePayload{}, false
	}
	if snap.Payload.Revision != shortStatuslineRevision(statuslineRevisionProvider()) {
		return statuslinePayload{}, false
	}
	stateMtimeMS, walMtimeMS := statuslineStoreMtimesMS(storePath)
	if stateMtimeMS == 0 || snap.StateMtimeMS != stateMtimeMS || snap.WALMtimeMS != walMtimeMS {
		return statuslinePayload{}, false
	}
	if laneLimit == 0 {
		snap.Payload.Lanes = nil
	} else if len(snap.Payload.Lanes) > laneLimit {
		snap.Payload.Lanes = snap.Payload.Lanes[:laneLimit]
	}
	return snap.Payload, true
}

func writeCachedStatusline(storePath string, now time.Time, laneLimit int, payload statuslinePayload) {
	dir := filepath.Dir(storePath)
	stateMtimeMS, walMtimeMS := statuslineStoreMtimesMS(storePath)
	snap := statuslineCacheSnapshot{
		UpdatedAtMS:  now.UnixMilli(),
		StateMtimeMS: stateMtimeMS,
		WALMtimeMS:   walMtimeMS,
		MaxLanes:     laneLimit,
		Payload:      payload,
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".statusline-*.json.tmp")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		_ = os.Remove(tmpPath)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if err := os.Rename(tmpPath, statuslineCachePath(storePath)); err != nil {
		_ = os.Remove(tmpPath)
	}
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
	fresh := fs.Bool("fresh", false, "bypass the cached statusline.json snapshot and query the store directly")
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

	var payload statuslinePayload
	cached := false
	if !*fresh && *nowFlag == "" {
		payload, cached = readCachedStatusline(resolvedStore, now, laneLimit)
	}
	if !cached {
		var err error
		payload, err = readStatusline(context.Background(), resolvedStore, *loopDir, *laneRoot, policyRoot, now, laneLimit)
		if err != nil {
			return exitFor(err)
		}
		if *nowFlag == "" {
			writeCachedStatusline(resolvedStore, now, laneLimit, payload)
		}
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

// readStatuslineCapacity classifies the disjoint capacity slots using the same
// live-run and lease rules as tillr-drain why --summary.
func readStatuslineCapacity(r *store.Reader, now time.Time, ordinaryLimit, expressLimit int) (readiness.CapacityPool, readiness.CapacityPool, error) {
	rows, err := r.Query(`WITH active AS MATERIALIZED (
		SELECT run_id, item_id, lane_id, seat, state FROM runs WHERE state IN ('staged','running','stopping')
	)
	SELECT COALESCE(a.item_id, ''), COALESCE(a.lane_id, ''), COALESCE(NULLIF(a.seat, ''), i.seat, ''), a.state, COALESCE(i.express, 0)
	FROM active a LEFT JOIN items i ON i.item_id = a.item_id
	UNION ALL
	SELECT COALESCE(prior.item_id, ''), l.lane_id, COALESCE(NULLIF(prior.seat, ''), i.seat, ''),
		CASE WHEN l.retention_state = 'examining' THEN 'examining' ELSE l.state END, COALESCE(i.express, 0)
	FROM lanes l LEFT JOIN runs prior ON prior.run_id = l.run_id
	LEFT JOIN items i ON i.item_id = COALESCE(prior.item_id, l.lane_id)
	WHERE l.state = 'leased' AND (l.leased_until IS NULL OR l.leased_until > ?)
		AND NOT EXISTS (SELECT 1 FROM active a WHERE a.run_id = l.run_id OR a.lane_id = l.lane_id)
	ORDER BY 1, 2`, now.UnixMilli())
	if err != nil {
		return readiness.CapacityPool{}, readiness.CapacityPool{}, err
	}
	defer rows.Close()
	var ordinaryWorkers, ordinaryExamining, ordinaryReserved, expressWorkers, expressExamining, expressReserved int
	for rows.Next() {
		var id, lane, seat, state string
		var isExpress bool
		if err := rows.Scan(&id, &lane, &seat, &state, &isExpress); err != nil {
			return readiness.CapacityPool{}, readiness.CapacityPool{}, err
		}
		if seat == "mechanic" || strings.HasPrefix(lane, "desk-") || lane == "code-audit" {
			continue
		}
		isExpress = isExpress || strings.HasPrefix(lane, "express-")
		workers, examining, reserved := &ordinaryWorkers, &ordinaryExamining, &ordinaryReserved
		if isExpress {
			workers, examining, reserved = &expressWorkers, &expressExamining, &expressReserved
		}
		switch state {
		case "running", "stopping":
			*workers++
		case "examining":
			*examining++
		default:
			*reserved++
		}
	}
	if err := rows.Err(); err != nil {
		return readiness.CapacityPool{}, readiness.CapacityPool{}, err
	}
	return readiness.ProjectCapacity(ordinaryWorkers, ordinaryExamining, ordinaryReserved, ordinaryLimit), readiness.ProjectCapacity(expressWorkers, expressExamining, expressReserved, expressLimit), nil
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
		out.RunningLanes = 0
		out.ExpressRunningLanes = 0
		for _, run := range running.Active {
			if run.Express {
				out.ExpressRunningLanes++
			} else {
				out.RunningLanes++
			}
		}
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
		ordinary, express, err := readStatuslineCapacity(r, now, out.TargetLanes, out.ExpressTargetLanes)
		if err != nil {
			if !isMissingTable(err) && !strings.Contains(err.Error(), "no such column") {
				return err
			}
			ordinary = readiness.ProjectCapacity(out.RunningLanes, running.Lanes.Examining, max(0, running.Lanes.Ordinary.Leased-out.RunningLanes), out.TargetLanes)
			express = readiness.ProjectCapacity(out.ExpressRunningLanes, 0, max(0, running.Lanes.Express.Leased-out.ExpressRunningLanes), out.ExpressTargetLanes)
		}
		out.OrdinaryCapacity, out.ExpressCapacity = ordinary, express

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
			out.PastCutoff = readiness.PastCutoffCount(out.Queued, *admittedQueued)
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
	if policyRoot != "" {
		if _, gitErr := heavy.GitOutput(ctx, policyRoot, "rev-parse", "--git-common-dir"); gitErr == nil {
			health, healthErr := heavy.ReadTrunkHealth(ctx, policyRoot, storePath, "")
			if healthErr != nil {
				return statuslinePayload{}, healthErr
			}
			if out.Trunk == nil {
				out.Trunk = &statuslineTrunk{}
			}
			out.Trunk.State = "unproved"
			if health.Green {
				out.Trunk.State = "green"
			} else if age, observed := health.RedAge(now); observed {
				out.Trunk.State = "red"
				ms := age.Milliseconds()
				out.Trunk.RedAgeMS = &ms
			}
		}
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
	out.Revision = shortStatuslineRevision(statuslineRevisionProvider())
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
		// An item with a live run is running work even while its persisted state is still blocked.
		if activeItems[it.ItemID] {
			continue
		}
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
		// The cutoff reads each item's stored door and repair kind, which the running
		// domain's rows do not carry yet.
		if err := fillItemIntakeSources(r, items); err != nil {
			return nil, nil, 0, err
		}
		for _, it := range items {
			itemByID[it.ItemID] = it
		}
		if cutoff.Kind == "milestone" {
			var err error
			admitted, err = readiness.MilestoneAdmittedSet(r, cutoff)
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

// statuslineMilestoneCutoffHolds reports whether the status line counts the item as held
// behind the cutoff. It is the shared admission decision (cutoffadmission.Decide) on the item's
// stored facts, so the status line agrees with the planner and check-in.
func statuslineMilestoneCutoffHolds(cutoff *heavy.MilestoneCutoff, item storeItem, admitted bool) bool {
	return cutoffadmission.Decide(cutoff, cutoffadmission.Subject{
		ItemID:       item.ItemID,
		IntakeSource: item.StoredIntakeSource,
		RepairKind:   item.RepairKind,
		Express:      item.Express,
		Rank:         item.Rank,
	}, admitted).Held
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
			coverage = fmt.Sprintf(", %d classified", last.Covered)
		}
		label := "cached"
		if p.DispositionStatus == "stale" {
			label = "STALE cache"
		}
		return fmt.Sprintf("%d queued (%s %s ago%s: %d ready)", p.Queued,
			label, age, coverage, last.Runnable)
	}
	if p.QueueInputSeq == nil && p.Queued > 0 {
		return fmt.Sprintf("%d queued (readiness unavailable)", p.Queued)
	}
	if p.QueueBuckets == nil {
		if p.RunnableQueued > 0 {
			return fmt.Sprintf("%d ready", p.RunnableQueued)
		}
		return ""
	}
	order := []string{"ready", "waiting", "deferred", "needs-owner", "faulted"}
	var buckets []string
	for _, name := range order {
		if count := p.QueueBuckets[name]; count > 0 {
			buckets = append(buckets, fmt.Sprintf("%d %s", count, name))
		}
	}
	return strings.Join(buckets, ", ")
}

// formatStatuslineCapacity renders disjoint capacity classes without calling a lease a worker.
func formatStatuslineCapacity(pool readiness.CapacityPool, label string) string {
	var slots []string
	if pool.Workers > 0 || (pool.Examining == 0 && pool.Reserved == 0) {
		slots = append(slots, fmt.Sprintf("%dw", pool.Workers))
	}
	if pool.Examining > 0 {
		slots = append(slots, fmt.Sprintf("%dg", pool.Examining))
	}
	if pool.Reserved > 0 {
		slots = append(slots, fmt.Sprintf("%dr", pool.Reserved))
	}
	if pool.Limit > 0 {
		return strings.Join(slots, "+") + fmt.Sprintf("/%d %s", pool.Limit, label)
	}
	return strings.Join(slots, "+") + " " + label
}

// formatStatuslineExpress is retained for compatibility with callers that render the legacy pair.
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
			parts = append(parts, statuslineTillrLabel(p.Revision, stopReason))
		} else if stopReason == "paused" {
			parts = append(parts, statuslineTillrLabel(p.Revision, "paused"))
		} else {
			parts = append(parts, statuslineTillrLabel(p.Revision, "stopped"))
		}
	} else if p.TargetLanes > 0 {
		parts = append(parts, statuslineTillrLabel(p.Revision, fmt.Sprintf("%d/%d lanes", p.RunningLanes, p.TargetLanes)))
	} else {
		parts = append(parts, statuslineTillrLabel(p.Revision, fmt.Sprintf("%d lanes", p.RunningLanes)))
	}
	ordinaryCapacity := p.OrdinaryCapacity
	if ordinaryCapacity.Limit == 0 && ordinaryCapacity.Occupied == 0 {
		ordinaryCapacity = readiness.CapacityPool{Workers: p.RunningLanes, Limit: p.TargetLanes}
	}
	if p.OrdinaryCapacity.Limit > 0 {
		parts = append(parts, fmt.Sprintf("%d workers", ordinaryCapacity.Workers))
	}
	if ordinaryCapacity.Examining > 0 {
		parts = append(parts, fmt.Sprintf("%d gating", ordinaryCapacity.Examining))
	}
	if ordinaryCapacity.Reserved > 0 {
		parts = append(parts, fmt.Sprintf("%d reserved", ordinaryCapacity.Reserved))
	}
	if ordinaryCapacity.Examining == 0 && p.ExaminingLanes > 0 {
		parts = append(parts, fmt.Sprintf("%d gating", p.ExaminingLanes))
	}
	expressCapacity := p.ExpressCapacity
	if expressCapacity.Limit == 0 && expressCapacity.Occupied == 0 {
		expressCapacity = readiness.CapacityPool{Workers: p.ExpressRunningLanes, Limit: p.ExpressTargetLanes}
	}
	if seg := formatStatuslineExpress(expressCapacity.Workers, expressCapacity.Limit); seg != "" {
		parts = append(parts, seg)
	}
	switch p.DispositionStatus {
	case "stale":
		parts = append(parts, "STALE queue cache")
	case "current", "cached", "partial", "missing":
		parts = append(parts, "queue "+p.DispositionStatus)
	}

	if p.MaxExaminingAgeMS >= longGateAfterMS {
		parts = append(parts, "gate age "+formatCompactAge(time.Duration(p.MaxExaminingAgeMS)*time.Millisecond))
	}
	if !loopActive && strings.HasPrefix(stopReason, "keeper dead") && !strings.Contains(parts[len(parts)-1], stopReason) {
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
		starved := fmt.Sprintf("starved: %d ready, %d stuck", p.Starvation.LoopReady, p.Starvation.StuckHeld)
		if len(p.Starvation.StuckHeldIDs) > 0 {
			starved += " (" + p.Starvation.StuckHeldIDs[0] + ")"
		}
		parts = append(parts, starved)
	}
	if p.Trunk != nil {
		switch p.Trunk.State {
		case "green":
			parts = append(parts, "✓ green")
		case "red":
			if p.Trunk.RedAgeMS != nil {
				parts = append(parts, "✗ red "+formatCompactAge(time.Duration(*p.Trunk.RedAgeMS)*time.Millisecond))
			}
		case "unproved":
			parts = append(parts, "trunk unproved")
		}
		if run := p.Trunk.CurrentRun; run != nil {
			parts = append(parts, fmt.Sprintf("proof running %s", formatCompactAge(now.Sub(time.UnixMilli(run.SinceMS)))))
		}
		if p.Trunk.Fault != nil && !p.Trunk.Fault.Stale {
			parts = append(parts, "heavy fault")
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
