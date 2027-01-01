package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/aimd"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/prepausecompact"
	"github.com/mschulkind-oss/tillr-drain/internal/reopenramp"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-drain/internal/scalepause"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const configChangedKind = runtimeconfig.ChangedKind

func init() {
	if err := event.Register(configChangedKind, Utility); err != nil {
		panic(err)
	}
}

// ScaleRequest is what `tillr-drain scale` saves. Nil leaves a setting unchanged.
type ScaleRequest struct {
	Ordinary *int
	Express  *int
	MinLanes *int
	Pause    bool
}

// ScaleResult reports what a ScaleTargets call saved and whether a loop was running.
type ScaleResult struct {
	Ordinary    *int `json:"ordinary_lanes"`
	Express     *int `json:"express_lanes"`
	MinLanes    *int `json:"min_lanes"`
	Pause       bool `json:"pause"`
	LoopPresent bool `json:"loop_present"`
	// PauseQueued is true when a running loop will pause workers above a lowered target
	// on its next pass.
	PauseQueued bool `json:"pause_queued"`
}

// Scale saves an ordinary-lane target without claiming lanes or signaling workers.
func Scale(ctx context.Context, path string, count int) error {
	_, err := ScaleTargets(ctx, path, ScaleRequest{Ordinary: &count})
	return err
}

// ScaleTargets saves the requested lane settings in drain_runtime_config. With Pause
// and a running loop it also records a pause request
// that the loop's next pass applies to workers above a lowered target.
func ScaleTargets(ctx context.Context, path string, req ScaleRequest) (ScaleResult, error) {
	res := ScaleResult{Ordinary: req.Ordinary, Express: req.Express, MinLanes: req.MinLanes, Pause: req.Pause}
	if req.Ordinary == nil && req.Express == nil && req.MinLanes == nil {
		return res, Usagef("scale needs --max-agents N, --lanes N, --express M or --min-lanes N")
	}
	for _, count := range []*int{req.Ordinary, req.Express, req.MinLanes} {
		if count != nil && *count < 0 {
			return res, Usagef("scale counts must be zero or more, got %d", *count)
		}
	}
	operator, err := user.Current()
	if err != nil {
		return res, err
	}
	at := time.Now().UTC()
	res.LoopPresent, _ = HasLiveLoop(ctx, path, at)
	if req.Ordinary != nil {
		if _, err := runtimeconfig.Set(ctx, path, runtimeconfig.OrdinaryLanes, *req.Ordinary, operator.Username, at, res.LoopPresent); err != nil {
			return res, err
		}
	}
	if req.Express != nil {
		if _, err := runtimeconfig.Set(ctx, path, runtimeconfig.ExpressLanes, *req.Express, operator.Username, at, res.LoopPresent); err != nil {
			return res, err
		}
	}
	if req.MinLanes != nil {
		if _, err := runtimeconfig.Set(ctx, path, runtimeconfig.MinLanes, *req.MinLanes, operator.Username, at, res.LoopPresent); err != nil {
			return res, err
		}
	}
	if req.Pause && res.LoopPresent {
		for pool, count := range map[string]*int{scalepause.Ordinary: req.Ordinary, scalepause.Express: req.Express} {
			if count == nil {
				continue
			}
			if err := scalepause.RequestPause(ctx, path, pool, at); err != nil {
				return res, err
			}
			res.PauseQueued = true
		}
	}
	return res, nil
}

// WaitScale blocks until a running loop has acknowledged every target in res (and applied
// any queued pause request), or until timeout. It returns false on timeout, leaving the
// stored targets in place. With no running loop there is nothing to wait for and it
// returns true: the targets apply at the next start.
func WaitScale(ctx context.Context, path string, res ScaleResult, timeout, poll time.Duration) (bool, error) {
	if res.MinLanes != nil {
		return false, Usagef("scale --wait is not supported with --min-lanes")
	}
	if !res.LoopPresent {
		return true, nil
	}
	want := map[string]int{}
	if res.Ordinary != nil {
		want[scalepause.Ordinary] = *res.Ordinary
	}
	if res.Express != nil {
		want[scalepause.Express] = *res.Express
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		acks, intents, err := scalepause.ReadAcks(ctx, path)
		if err != nil {
			return false, err
		}
		done := true
		for pool, value := range want {
			if a, ok := acks[pool]; !ok || a.Value != value || intents[pool] {
				done = false
			}
		}
		if done {
			return true, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-deadline.C:
			return false, nil
		case <-time.After(poll):
		}
	}
}

// scaleState is the loop's live-scale state: the saved express target, the target each
// pool last acknowledged, and the gate that serializes scale-pause resumes.
type scaleState struct {
	express                     atomic.Pointer[int]
	minLanes                    atomic.Pointer[int]
	mu                          sync.Mutex
	expressOverride             any
	hasExpressOverride          bool
	acked                       map[string]int
	reopenRamp                  reopenramp.Tracker
	extraRuns                   map[string]internalplanner.ActiveRun
	aimd                        *aimd.Controller
	aimdLastEval                time.Time
	aimdReadPSI                 func() aimd.PSIReadings
	hostPressureUntil           time.Time
	hostPressureStreak          int
	hostPressureActive          bool
	hostPressureLastReason      string
	prePauseCompactor           *prepausecompact.Compactor
	probeToStage, probeToLaunch probeHandoffs // guarded by Loop.mu

	// onAdHocCapWait is a test hook called each time waitAcquireAdHocCapSlot finds no open cap slot.
	onAdHocCapWait func(runID string)
}

const (
	aimdSampleInterval      = 15 * time.Second
	aimdTelemetryWindow     = 15 * time.Minute
	aimdTelemetryEventLimit = 50
	aimdPromptCacheTTLGapMS = 270_000
)

func (l *Loop) ordinaryLaneFloor(ceiling int) int {
	if saved := l.scale.minLanes.Load(); saved != nil {
		return min(*saved, ceiling)
	}
	return min(1, ceiling)
}

func (l *Loop) effectiveOrdinaryLaneLimit(baseLanes []string) int {
	ceiling := ordinaryLaneCount(baseLanes)
	if ceiling <= 0 {
		return 0
	}
	l.scale.mu.Lock()
	ctrl := l.scale.aimd
	l.scale.mu.Unlock()
	if ctrl == nil {
		return ceiling
	}
	return max(l.ordinaryLaneFloor(ceiling), min(ctrl.TargetOr(ceiling), ceiling))
}

func (l *Loop) effectiveRotationLanes() []string {
	lanes := l.rotationLanes()
	ceiling := ordinaryLaneCount(lanes)
	limit := l.effectiveOrdinaryLaneLimit(lanes)
	if limit >= ceiling {
		return lanes
	}
	out := make([]string, 0, len(lanes))
	ordinaryKept := 0
	for _, lane := range lanes {
		if strings.HasPrefix(lane, "express-") || documentDesk(lane) {
			out = append(out, lane)
			continue
		}
		if ordinaryKept < limit {
			out = append(out, lane)
			ordinaryKept++
		}
	}
	return out
}

func (l *Loop) evaluateAIMD(r *store.Reader, at time.Time) {
	l.evaluateAIMDWith(func(fn func(*store.Reader) error) error { return fn(r) }, at)
}

func (l *Loop) evaluateAIMDWith(readTx func(func(*store.Reader) error) error, at time.Time) {
	l.scale.mu.Lock()
	if l.scale.aimd == nil {
		l.scale.aimd = aimd.NewController(aimd.DefaultConfig())
	}
	if l.scale.aimdLastEval.IsZero() {
		l.scale.aimdLastEval = at
		l.scale.mu.Unlock()
		return
	}
	if at.Sub(l.scale.aimdLastEval) < aimdSampleInterval {
		l.scale.mu.Unlock()
		return
	}
	l.scale.aimdLastEval = at
	ctrl := l.scale.aimd
	readPSI := l.scale.aimdReadPSI
	l.scale.mu.Unlock()

	ceiling := ordinaryLaneCount(l.lanes())
	var psi aimd.PSIReadings
	if readPSI != nil {
		psi = readPSI()
	} else {
		psi = aimd.ReadHostPSI()
	}

	var queueWaitMS int64
	if l.gateLand.GateSem != nil {
		queueWaitMS = l.gateLand.GateSem.Stats().QueueWaitP50MS
	}
	var stretch float64
	var ttlMisses int
	cutoffMS := at.Add(-aimdTelemetryWindow).UnixMilli()
	var gotTelemetry bool
	if storePath := l.cfg.Store; storePath != "" {
		if tr, err := telemetrydb.OpenRead(context.Background(), telemetrydb.SiblingPath(storePath)); err == nil {
			samples, readErr := tr.ReadWindow(context.Background(), cutoffMS, 1<<62, FastGateTimingKind)
			_ = tr.Close()
			if readErr == nil && len(samples) > 0 {
				evWaitMS, evStretch := aimdGateSignalsFromPayloads(samplePayloads(samples))
				if evWaitMS > queueWaitMS {
					queueWaitMS = evWaitMS
				}
				stretch = evStretch
				gotTelemetry = true
			}
		}
	}
	if readTx != nil {
		_ = readTx(func(r *store.Reader) error {
			if r == nil {
				return nil
			}
			if !gotTelemetry {
				evWaitMS, evStretch := readAIMDGateSignals(r, cutoffMS)
				if evWaitMS > queueWaitMS {
					queueWaitMS = evWaitMS
				}
				stretch = evStretch
			}
			ttlMisses = readAIMDTTLMisses(r, cutoffMS)
			return nil
		})
	}

	dec := ctrl.UpdateWithFloor(at, l.ordinaryLaneFloor(ceiling), ceiling, aimd.Signals{
		PSIAvailable:         psi.Available,
		CPUPSIAvg60:          psi.CPUAvg60,
		MemPSIAvg60:          psi.MemAvg60,
		IOPSIAvg60:           psi.IOAvg60,
		WallCPUStretch:       stretch,
		GateQueueWaitP50:     time.Duration(queueWaitMS) * time.Millisecond,
		PromptCacheTTLMisses: ttlMisses,
	})
	if dec.Changed || (dec.StateChanged && (dec.State == aimd.StateCongested || dec.PrevState == aimd.StateCongested)) {
		l.reportf("loop: aimd %s -> %s (ordinary lanes %d -> %d, ceiling %d; %s)\n",
			dec.PrevState, dec.State, dec.PrevTarget, dec.Target, dec.MaxLanes, dec.Reason)
	}
}

func readAIMDGateSignals(r *store.Reader, cutoffMS int64) (queueWaitP50MS int64, stretchP50 float64) {
	if r != nil {
		tr, err := telemetrydb.OpenRead(context.Background(), telemetrydb.SiblingPath(r.StorePath()))
		if err == nil {
			samples, readErr := tr.ReadWindow(context.Background(), cutoffMS, 1<<62, FastGateTimingKind)
			_ = tr.Close()
			if readErr == nil && len(samples) > 0 {
				return aimdGateSignalsFromPayloads(samplePayloads(samples))
			}
		}
	}
	rows, err := r.Query(
		`SELECT payload FROM events WHERE kind = ? AND ts >= ? ORDER BY ts DESC LIMIT ?`,
		FastGateTimingKind, cutoffMS, aimdTelemetryEventLimit,
	)
	if err != nil {
		return 0, 0
	}
	defer rows.Close()
	var payloads [][]byte
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			break
		}
		payloads = append(payloads, []byte(raw))
	}
	return aimdGateSignalsFromPayloads(payloads)
}

func samplePayloads(samples []telemetrydb.Sample) [][]byte {
	if len(samples) > aimdTelemetryEventLimit {
		samples = samples[len(samples)-aimdTelemetryEventLimit:]
	}
	payloads := make([][]byte, 0, len(samples))
	for _, sample := range samples {
		payloads = append(payloads, sample.Payload)
	}
	return payloads
}

func aimdGateSignalsFromPayloads(payloads [][]byte) (queueWaitP50MS int64, stretchP50 float64) {
	var waits []int64
	var stretches []float64
	for _, raw := range payloads {
		var p struct {
			WallMS      *int64 `json:"wall_ms"`
			TotalCPUMS  *int64 `json:"total_cpu_ms"`
			QueueWaitMS *int64 `json:"queue_wait_ms"`
		}
		if json.Unmarshal(raw, &p) != nil {
			continue
		}
		if p.QueueWaitMS != nil && *p.QueueWaitMS >= 0 {
			waits = append(waits, *p.QueueWaitMS)
		}
		if p.WallMS != nil && p.TotalCPUMS != nil {
			if stretch, ok := aimd.WallCPUStretch(*p.WallMS, *p.TotalCPUMS); ok {
				stretches = append(stretches, stretch)
			}
		}
	}
	if len(waits) > 0 {
		slices.Sort(waits)
		queueWaitP50MS = waits[len(waits)/2]
	}
	if len(stretches) > 0 {
		slices.Sort(stretches)
		stretchP50 = stretches[len(stretches)/2]
	}
	return queueWaitP50MS, stretchP50
}

func readAIMDTTLMisses(r *store.Reader, cutoffMS int64) int {
	rows, err := r.Query(
		`SELECT payload FROM events WHERE kind = 'run.finish' AND ts >= ? ORDER BY ts DESC LIMIT ?`,
		cutoffMS, aimdTelemetryEventLimit,
	)
	if err != nil {
		return 0
	}
	defer rows.Close()
	misses := 0
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			break
		}
		var finish struct {
			Usage *struct {
				Details *struct {
					Turns []struct {
						StartedMS  *float64 `json:"started_at_ms"`
						FinishedMS *float64 `json:"finished_at_ms"`
					} `json:"turns"`
				} `json:"details"`
			} `json:"usage"`
		}
		if json.Unmarshal([]byte(raw), &finish) != nil || finish.Usage == nil || finish.Usage.Details == nil {
			continue
		}
		turns := finish.Usage.Details.Turns
		for i := 1; i < len(turns); i++ {
			prevEnd := turns[i-1].FinishedMS
			if prevEnd == nil {
				prevEnd = turns[i-1].StartedMS
			}
			curStart := turns[i].StartedMS
			if curStart == nil {
				curStart = turns[i].FinishedMS
			}
			if prevEnd != nil && curStart != nil && (*curStart-*prevEnd) > aimdPromptCacheTTLGapMS {
				misses++
			}
		}
	}
	return misses
}

// extraActiveRuns returns live agent runs tracked in-memory outside lane leases
// (such as alert triage and post-gate review readers) for occupancy snapshots.
func (l *Loop) extraActiveRuns() []internalplanner.ActiveRun {
	l.scale.mu.Lock()
	defer l.scale.mu.Unlock()
	return l.extraActiveRunsLocked()
}

func (l *Loop) extraActiveRunsLocked() []internalplanner.ActiveRun {
	if len(l.scale.extraRuns) == 0 {
		return nil
	}
	out := make([]internalplanner.ActiveRun, 0, len(l.scale.extraRuns))
	for _, r := range l.scale.extraRuns {
		out = append(out, r)
	}
	return out
}

// tryAcquireAdHocCapSlot checks backend_caps and seat_caps against the current
// occupancy snapshot and, when open, reserves runID in l.scale.extraRuns so
// concurrent dispatches (planner, applyPlanRecorded, alert triage, post-gate
// review readers) observe the slot immediately. A non-empty replacesRunID names
// an exited parent run whose backend and seat occupancy the slot takes over.
func (l *Loop) tryAcquireAdHocCapSlot(ctx context.Context, runID, laneID, itemID, backend, seat, pool, replacesRunID string) (bool, string, error) {
	baselines := internalplanner.CapBaselines(l.currentPolicy())
	l.scale.mu.Lock()
	defer l.scale.mu.Unlock()

	var adHocKeys []string
	if l.cfg.Store != "" {
		rd, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			return false, "", err
		}
		var capHold string
		readErr := rd.ReadTx(ctx, func(r *store.Reader) error {
			if pool == "triage" {
				pilot, err := runtimeconfig.ReadDispatchPilotFromReader(r)
				if err != nil {
					return err
				}
				if pilot != nil {
					capHold = ReasonIntakeSourcePaused + ": strict pilot dispatch scope"
					return nil
				}
			}
			resolved, err := runtimeconfig.ResolveCapsFromReader(r, baselines)
			if err != nil {
				return err
			}
			backendCaps, seatCaps := resolved.EnforcedBackendSeatCaps()
			workCaps := resolved.EnforcedWorkCaps()
			_, backendCapped := backendCaps[backend]
			_, seatCapped := seatCaps[seat]
			needBackend := backend != "" && backendCapped
			needSeat := seat != "" && seatCapped
			if !needBackend && !needSeat && len(workCaps) == 0 {
				return nil
			}
			works, designHistory, err := readPendingHistory(r)
			if err != nil {
				return err
			}
			items, err := readItems(r)
			if err != nil {
				return err
			}
			snap, err := collectOccupancySnapshot(r, l.cfg.Now(), works, designHistory, expressByIDFromRows(items), l.cfg.ItemWorktrees, l.extraActiveRunsLocked())
			if err != nil {
				return err
			}
			if _, exists := snap.Runs[runID]; exists {
				return nil
			}
			byBackend, bySeat := snap.ByBackend[backend], snap.BySeat[seat]
			if parent, ok := snap.Runs[replacesRunID]; ok && replacesRunID != "" {
				if parent.Backend == backend && backend != "" {
					byBackend--
				}
				if parent.Seat == seat && seat != "" {
					bySeat--
				}
			}
			if needBackend && byBackend >= backendCaps[backend] {
				capHold = fmt.Sprintf("backend cap %s (%d/%d)", backend, byBackend, backendCaps[backend])
				return nil
			}
			if needSeat && bySeat >= seatCaps[seat] {
				capHold = fmt.Sprintf("seat cap %s (%d/%d)", seat, bySeat, seatCaps[seat])
				return nil
			}
			claim, err := internalplanner.ItemWorkClaim(r, itemID, pool == "mechanic")
			if err != nil {
				return err
			}
			adHocKeys = claim.Keys
			if hold := internalplanner.WorkCapHoldFor(workCaps, snap.Runs, claim); hold.Reason != "" {
				capHold = hold.Text
			}
			return nil
		})
		_ = rd.Close()
		if readErr != nil {
			return false, "", readErr
		}
		if capHold != "" {
			return false, capHold, nil
		}
	}

	if l.scale.extraRuns == nil {
		l.scale.extraRuns = map[string]internalplanner.ActiveRun{}
	}
	l.scale.extraRuns[runID] = internalplanner.ActiveRun{
		RunID:         runID,
		LaneID:        laneID,
		ItemID:        itemID,
		Backend:       backend,
		Seat:          seat,
		Pool:          pool,
		ReplacesRunID: replacesRunID,
		WorkKeys:      adHocKeys,
	}
	return true, "", nil
}

func (l *Loop) releaseAdHocCapSlot(runID string) {
	if runID == "" {
		return
	}
	l.scale.mu.Lock()
	_, existed := l.scale.extraRuns[runID]
	delete(l.scale.extraRuns, runID)
	l.scale.mu.Unlock()
	if existed {
		l.signalPassWake()
	}
}

// waitAcquireAdHocCapSlot waits until a backend/seat cap slot opens for runID or ctx ends.
func (l *Loop) waitAcquireAdHocCapSlot(ctx context.Context, runID, laneID, itemID, backend, seat, pool, replacesRunID string) (func(), error) {
	for {
		ok, _, err := l.tryAcquireAdHocCapSlot(ctx, runID, laneID, itemID, backend, seat, pool, replacesRunID)
		if err != nil {
			return nil, err
		}
		if ok {
			return func() { l.releaseAdHocCapSlot(runID) }, nil
		}
		if l.scale.onAdHocCapWait != nil {
			l.scale.onAdHocCapWait(runID)
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

// checkAtomicBackendSeatCaps enforces backend_caps and seat_caps inside the
// atomic claim transaction for all non-command dispatches and retries (ordinary,
// express, conflict resolution, rewrite calls, comment desks, and mechanic runs).
func (l *Loop) checkAtomicBackendSeatCaps(r *store.Reader, at time.Time, works, designHistory map[string]*pendingWork, expressByID map[string]bool, d Decision) (reason, capHold, waitingOn string, err error) {
	resolved, err := runtimeconfig.ResolveCapsFromReader(r, internalplanner.CapBaselines(l.currentPolicy()))
	if err != nil {
		return "", "", "", err
	}
	backendCaps, seatCaps := resolved.EnforcedBackendSeatCaps()
	workCaps := resolved.EnforcedWorkCaps()
	if len(backendCaps) == 0 && len(seatCaps) == 0 && len(workCaps) == 0 {
		return "", "", "", nil
	}
	snap, err := collectOccupancySnapshot(r, at, works, designHistory, expressByID, l.cfg.ItemWorktrees, l.extraActiveRuns())
	if err != nil {
		return "", "", "", err
	}
	nodes := parallelNodes(d)
	neededByBackend := map[string]int{}
	neededBySeat := map[string]int{}
	var workClaims []struct {
		runKey string
		claim  internalplanner.WorkClaim
	}
	for _, node := range nodes {
		if isCommandDecision(node) {
			continue
		}
		if len(nodes) > 1 && node.RunRequest != nil {
			rec, err := terminalRecord(r, node.RunRequest.RunID)
			if err != nil {
				return "", "", "", err
			}
			if rec != nil {
				continue
			}
		}
		var runKey, backend, seat string
		if node.RunRequest != nil {
			runKey = node.RunRequest.RunID
			backend = node.RunRequest.Backend
			seat = node.RunRequest.Seat
		}
		if seat == "" {
			seat = node.Seat
		}
		if seat == "" {
			seat = d.Seat
		}
		if runKey != "" {
			if _, exists := snap.Runs[runKey]; exists {
				continue
			}
		}
		if backend != "" {
			neededByBackend[backend]++
		}
		if seat != "" {
			neededBySeat[seat]++
		}
		workClaims = append(workClaims, struct {
			runKey string
			claim  internalplanner.WorkClaim
		}{runKey, internalplanner.DecisionWorkClaim(d, d.ItemID, seat == item.SeatMechanic)})
	}
	backends := make([]string, 0, len(neededByBackend))
	for b := range neededByBackend {
		backends = append(backends, b)
	}
	sort.Strings(backends)
	for _, b := range backends {
		if cap, capped := backendCaps[b]; capped && snap.ByBackend[b]+neededByBackend[b] > cap {
			var runs []string
			for _, ar := range snap.Runs {
				if ar.Backend == b {
					runs = append(runs, ar.RunID)
				}
			}
			sort.Strings(runs)
			return drainmodel.ReasonBackendCapped, fmt.Sprintf("backend cap %s (%d/%d)", b, snap.ByBackend[b], cap), strings.Join(runs, ", "), nil
		}
	}
	seats := make([]string, 0, len(neededBySeat))
	for s := range neededBySeat {
		seats = append(seats, s)
	}
	sort.Strings(seats)
	for _, s := range seats {
		if cap, capped := seatCaps[s]; capped && snap.BySeat[s]+neededBySeat[s] > cap {
			var runs []string
			for _, ar := range snap.Runs {
				if ar.Seat == s {
					runs = append(runs, ar.RunID)
				}
			}
			sort.Strings(runs)
			return drainmodel.ReasonSeatCapped, fmt.Sprintf("seat cap %s (%d/%d)", s, snap.BySeat[s], cap), strings.Join(runs, ", "), nil
		}
	}
	// Work caps count the parallel children of this group in order, so each child sees the
	// children admitted before it.
	runs := maps.Clone(snap.Runs)
	for _, c := range workClaims {
		if hold := internalplanner.WorkCapHoldFor(workCaps, runs, c.claim); hold.Reason != "" {
			return hold.Reason, hold.Text, hold.Runs, nil
		}
		if c.runKey != "" {
			runs[c.runKey] = internalplanner.ActiveRun{RunID: c.runKey, ItemID: d.ItemID, WorkKeys: c.claim.Keys}
		}
	}
	return "", "", "", nil
}

// parallelCapRoom starts the cap count a parallel group draws from: the active runs, then the
// primary run of d if it is not already active. It returns nil when no cap is enforced.
func (l *Loop) parallelCapRoom(r *store.Reader, d Decision, works, designHistory map[string]*pendingWork, expressByID map[string]bool) (*internalplanner.CapRoom, error) {
	resolved, err := runtimeconfig.ResolveCapsFromReader(r, internalplanner.CapBaselines(l.currentPolicy()))
	if err != nil {
		return nil, err
	}
	backendCaps, seatCaps := resolved.EnforcedBackendSeatCaps()
	if len(backendCaps) == 0 && len(seatCaps) == 0 {
		return nil, nil
	}
	if works == nil {
		works, designHistory, err = readPendingHistory(r)
		if err != nil {
			return nil, err
		}
	}
	snap, err := collectOccupancySnapshot(r, l.cfg.Now().UTC(), works, designHistory, expressByID, l.cfg.ItemWorktrees, l.extraActiveRuns())
	if err != nil {
		return nil, err
	}
	room := internalplanner.NewCapRoom(snap, backendCaps, seatCaps)
	if d.RunRequest != nil {
		if _, active := snap.Runs[d.RunRequest.RunID]; !active {
			seat := d.RunRequest.Seat
			if seat == "" {
				seat = d.Seat
			}
			room.Claim(d.RunRequest.Backend, seat)
		}
	}
	return room, nil
}

func decisionProbeBackends(d Decision) []string {
	var backends []string
	for _, node := range parallelNodes(d) {
		if commandStage(node) || node.RunRequest == nil {
			continue
		}
		if b := node.RunRequest.Backend; b != "" && b != "command" {
			backends = append(backends, b)
		}
	}
	return backends
}

func (l *Loop) unfinishedDecisionProbeBackends(ctx context.Context, d Decision) []string {
	if len(d.Parallel) == 0 {
		return decisionProbeBackends(d)
	}
	var backends []string
	err := l.readStore(ctx, func(r *store.Reader) error {
		for _, node := range parallelNodes(d) {
			if commandStage(node) || node.RunRequest == nil {
				continue
			}
			rec, err := terminalRecord(r, node.RunRequest.RunID)
			if err != nil {
				return err
			}
			if rec != nil {
				continue
			}
			if b := node.RunRequest.Backend; b != "" && b != "command" {
				backends = append(backends, b)
			}
		}
		return nil
	})
	if err != nil {
		return decisionProbeBackends(d)
	}
	return backends
}

func (l *Loop) reserveDecisionProbes(d Decision) {
	finished := map[string]bool{}
	if len(d.Parallel) > 0 {
		_ = l.readStore(context.Background(), func(r *store.Reader) error {
			for _, node := range parallelNodes(d) {
				if commandStage(node) || node.RunRequest == nil {
					continue
				}
				if rec, err := terminalRecord(r, node.RunRequest.RunID); err == nil && rec != nil {
					finished[node.RunRequest.RunID] = true
				}
			}
			return nil
		})
	}
	for _, node := range parallelNodes(d) {
		if commandStage(node) || node.RunRequest == nil || finished[node.RunRequest.RunID] {
			continue
		}
		if b := node.RunRequest.Backend; b != "" && b != "command" {
			l.scale.reopenRamp.ReserveProbe(b, node.RunRequest.RunID)
		}
	}
}

func (l *Loop) cancelDecisionProbes(d Decision) {
	for _, node := range parallelNodes(d) {
		if node.RunRequest == nil {
			continue
		}
		if b := node.RunRequest.Backend; b != "" && b != "command" {
			l.scale.reopenRamp.CancelProbe(b, node.RunRequest.RunID)
		}
	}
}

// probeHandoffs bridges a wake and the receiving coordinator's run claim.
// A scan retires only the handoffs it could have seen (all under Loop.mu).
type probeHandoffs map[string]*bool

func (h *probeHandoffs) enqueue(runID string) {
	if *h == nil {
		*h = make(probeHandoffs)
	}
	(*h)[runID] = new(bool)
}

func (h probeHandoffs) scanned(snapshot probeHandoffs) {
	for id, ticket := range snapshot {
		if h[id] == ticket {
			delete(h, id)
		}
	}
}

func (l *Loop) reconcileReopenProbes(r *store.Reader, byRun map[string]*pendingWork) {
	l.scale.reopenRamp.ReconcileProbes(func(_ string, runID string) reopenramp.ProbeStatus {
		if rec, err := terminalRecord(r, runID); err == nil && rec != nil {
			if rec.State == run.StateExited && rec.ExitCode != nil && *rec.ExitCode == 0 {
				return reopenramp.ProbeSucceeded
			}
			return reopenramp.ProbeMissingOrFailed
		}
		work := byRun[runID]
		primaryID := runID
		if work != nil && work.Decision.RunRequest != nil && work.Decision.RunRequest.RunID != "" {
			primaryID = work.Decision.RunRequest.RunID
		}
		l.mu.Lock()
		liveInProc := l.active[runID] || l.activeBrackets[runID] ||
			l.active[primaryID] || l.activeBrackets[primaryID] ||
			l.stageLaunch.Stage.Runs[runID] || l.stageLaunch.Stage.Runs[primaryID] ||
			l.stageLaunch.Launch.Runs[runID] || l.stageLaunch.Launch.Runs[primaryID]
		queued := l.scale.probeToStage[primaryID] != nil || l.scale.probeToLaunch[primaryID] != nil
		l.mu.Unlock()
		if liveInProc || (queued && work != nil && !work.Orphaned && !work.Ready && !work.Done) {
			return reopenramp.ProbeInFlight
		}
		return reopenramp.ProbeMissingOrFailed
	})
}

// lanes returns the immutable set of currently offered lanes, not the set of all
// lanes with unfinished work. Pending work outside the rotation still settles.
func (l *Loop) lanes() []string {
	if live := l.liveLanes.Load(); live != nil {
		return *live
	}
	return l.cfg.Lanes
}

func ordinaryLaneCount(lanes []string) int {
	n := 0
	for _, lane := range lanes {
		if !strings.HasPrefix(lane, "express-") && !documentDesk(lane) {
			n++
		}
	}
	return n
}

func (l *Loop) targetLanesForOrdinaryCount(count int) []string {
	target := make([]string, 0, max(0, count)+len(l.cfg.Lanes))
	for i := 0; i < count; i++ {
		target = append(target, fmt.Sprintf("lane-%d", i+1))
	}
	for _, lane := range l.cfg.Lanes {
		if strings.HasPrefix(lane, "express-") {
			target = append(target, lane)
		}
	}
	return target
}

func readSavedOrdinaryLaneTarget(ctx context.Context, path string) (int, bool, error) {
	return readSavedLaneTarget(ctx, path, runtimeconfig.OrdinaryLanes)
}

func readSavedLaneTarget(ctx context.Context, path, key string) (int, bool, error) {
	s, err := store.OpenRead(ctx, path)
	if err != nil {
		return 0, false, err
	}
	defer s.Close()
	var count int
	var found bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var exists bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil || !exists {
			return err
		}
		err := r.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, key).Scan(&count)
		found = err == nil
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	return count, found, err
}

func (l *Loop) storeLiveLanes(ctx context.Context, target []string, refreshSession bool) error {
	if slices.Equal(l.lanes(), target) {
		return nil
	}
	l.laneOfferMu.Lock()
	l.liveLanes.Store(&target)
	l.laneOfferMu.Unlock()
	l.signalPassWake()
	if refreshSession {
		return l.refreshSession(ctx, l.cfg.Now().Add(PassInterval))
	}
	return nil
}

func (l *Loop) resolveStartupMinLanes(ctx context.Context, inPlaceRestart bool) error {
	if l.cfg.MinLanes == nil {
		return nil
	}
	floor := *l.cfg.MinLanes
	if floor < 0 {
		return Usagef("loop needs --min-lanes N (N >= 0)")
	}
	l.scale.minLanes.Store(&floor)
	if !l.cfg.LiveScale || inPlaceRestart {
		return nil
	}
	operator, err := user.Current()
	if err != nil {
		return err
	}
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(runtimeConfigSchema); err != nil {
			return err
		}
		var previous *int
		if err := tx.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, runtimeconfig.MinLanes).Scan(&previous); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by)
VALUES(?,?,'operator',?,?) ON CONFLICT(key) DO UPDATE SET
value_json=excluded.value_json,source=excluded.source,updated_at=excluded.updated_at,updated_by=excluded.updated_by`, runtimeconfig.MinLanes, floor, at.Format(time.RFC3339Nano), operator.Username); err != nil {
			return err
		}
		if previous != nil && *previous != floor {
			return appendEffectOn(tx, configChangedKind, "drain-config", runtimeconfig.MinLanes, map[string]any{
				"key": runtimeconfig.MinLanes, "previous": previous, "value": floor, "source": "operator", "updated_by": operator.Username, "loop_present": true,
			}, at)
		}
		return nil
	})
}

// resolveStartupLaneCount reconciles the loop's startup ordinary lane count with
// drain_runtime_config and writes one provenance line before lanes are staged.
func (l *Loop) resolveStartupLaneCount(ctx context.Context, inPlaceRestart bool) error {
	if err := l.resolveStartupMinLanes(ctx, inPlaceRestart); err != nil {
		return err
	}
	if !l.cfg.LiveScale {
		if l.cfg.ExplicitLanes != nil {
			l.reportf("loop: ordinary lanes: %d (from --lanes flag)\n", *l.cfg.ExplicitLanes)
			return nil
		}
		l.reportf("loop: ordinary lanes: %d (from config)\n", ordinaryLaneCount(l.cfg.Lanes))
		return nil
	}
	if l.cfg.ExplicitLanes != nil && !inPlaceRestart {
		count := *l.cfg.ExplicitLanes
		if count < 0 {
			return Usagef("loop needs --max-agents N (N >= 0)")
		}
		operator, err := user.Current()
		if err != nil {
			return err
		}
		s, err := store.Open(ctx, l.cfg.Store, false)
		if err != nil {
			return err
		}
		at := l.cfg.Now().UTC()
		var previous *int
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(runtimeConfigSchema); err != nil {
				return err
			}
			if err := tx.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key='ordinary_lanes'`).Scan(&previous); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by)
VALUES('ordinary_lanes',?,'operator',?,?) ON CONFLICT(key) DO UPDATE SET
value_json=excluded.value_json,source=excluded.source,updated_at=excluded.updated_at,updated_by=excluded.updated_by`, count, at.Format(time.RFC3339Nano), operator.Username); err != nil {
				return err
			}
			if previous != nil && *previous != count {
				return appendEffectOn(tx, configChangedKind, "drain-config", "ordinary_lanes", map[string]any{
					"key": "ordinary_lanes", "previous": previous, "value": count, "source": "operator", "updated_by": operator.Username, "loop_present": true,
				}, at)
			}
			return nil
		})
		s.Close()
		if err != nil {
			return err
		}
		if err := l.storeLiveLanes(ctx, l.targetLanesForOrdinaryCount(count), true); err != nil {
			return err
		}
		if previous != nil && *previous != count {
			l.reportf("loop: ordinary lanes: %d (from --lanes flag; replaced saved target %d)\n", count, *previous)
		} else {
			l.reportf("loop: ordinary lanes: %d (from --lanes flag)\n", count)
		}
		return nil
	}

	count, found, err := readSavedOrdinaryLaneTarget(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	if found {
		if count < 0 {
			return Usagef("invalid saved ordinary lane count %d", count)
		}
		if err := l.storeLiveLanes(ctx, l.targetLanesForOrdinaryCount(count), true); err != nil {
			return err
		}
		for i := range l.policyState.StartOptions {
			if l.policyState.StartOptions[i].Name == "lanes" || l.policyState.StartOptions[i].Name == "max-agents" {
				l.policyState.StartOptions[i].Value = strconv.Itoa(count)
				l.policyState.StartOptions[i].Source = "saved scale target"
				l.policyState.StartOptions[i].Detail = "drain_runtime_config"
			}
		}
		l.reportf("loop: ordinary lanes: %d (from saved target)\n", count)
		return nil
	}
	if l.cfg.ExplicitLanes != nil {
		l.reportf("loop: ordinary lanes: %d (from --lanes flag)\n", *l.cfg.ExplicitLanes)
		return nil
	}
	if l.cfg.LanesSource != "" {
		l.reportf("loop: ordinary lanes: %d (from %s)\n", ordinaryLaneCount(l.cfg.Lanes), l.cfg.LanesSource)
		return nil
	}
	l.reportf("loop: ordinary lanes: %d (from default)\n", ordinaryLaneCount(l.cfg.Lanes))
	return nil
}

// FormatStartOptionsLine formats the resolved start options and their sources
// for the loop's startup log line.
func FormatStartOptionsLine(opts []StartOption) string {
	parts := make([]string, 0, len(opts))
	for _, opt := range opts {
		src := opt.Source
		if opt.Detail != "" {
			src = fmt.Sprintf("%s %s", opt.Source, opt.Detail)
		}
		parts = append(parts, fmt.Sprintf("%s=%s (%s)", opt.Name, opt.Value, src))
	}
	return "loop: start-options: " + strings.Join(parts, ", ")
}

func (l *Loop) refreshOrdinaryLaneCount(ctx context.Context, startup bool) error {
	if !l.cfg.LiveScale {
		return nil
	}
	count, found, err := readSavedOrdinaryLaneTarget(ctx, l.cfg.Store)
	if err != nil || !found {
		return err
	}
	if count < 0 {
		return Usagef("invalid saved ordinary lane count %d", count)
	}
	current := l.lanes()
	target := l.targetLanesForOrdinaryCount(count)
	var added []string
	for _, lane := range target {
		if !strings.HasPrefix(lane, "express-") && !slices.Contains(current, lane) {
			added = append(added, lane)
		}
	}
	if slices.Equal(current, target) {
		return nil
	}
	if !startup && !l.nonLanding && !l.cfg.ItemWorktrees && len(added) > 0 {
		// Prepare only the new slots, without moving a worktree used by a run.
		if err := l.stageLaneSet(ctx, added, false); err != nil {
			return err
		}
		if err := l.registerLaneSet(ctx, added); err != nil {
			return err
		}
	}
	// Order publication against a fast-start claim from an older proposal.
	if err := l.storeLiveLanes(ctx, target, startup); err != nil {
		return err
	}
	l.reportf("loop: ordinary lane target is now %d\n", count)
	return nil
}

// SaveSeatProfile persists seat_profile in drain_runtime_config and appends a
// drain.config-changed event in one write transaction, returning the previous
// selection (if any) and whether a live loop was detected via presence.
func SaveSeatProfile(ctx context.Context, path string, sel SeatProfileSelection) (*SeatProfileSelection, bool, error) {
	if sel.IsZero() {
		return nil, false, Usagef("seat_profile selection must not be empty")
	}
	operator, err := user.Current()
	if err != nil {
		return nil, false, err
	}
	encoded, err := json.Marshal(sel)
	if err != nil {
		return nil, false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, false, err
	}
	s, err := store.Open(ctx, path, true)
	if err != nil {
		return nil, false, err
	}
	defer s.Close()
	at := time.Now().UTC()
	loopPresent, _ := HasLiveLoop(ctx, path, at)
	var previous *SeatProfileSelection
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(runtimeConfigSchema); err != nil {
			return err
		}
		var prevRaw string
		if err := tx.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key='seat_profile'`).Scan(&prevRaw); err == nil {
			if decoded, decErr := policy.DecodeSeatProfile([]byte(prevRaw)); decErr == nil {
				previous = &decoded
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by)
VALUES('seat_profile',?,'operator',?,?) ON CONFLICT(key) DO UPDATE SET
value_json=excluded.value_json,source=excluded.source,updated_at=excluded.updated_at,updated_by=excluded.updated_by`, string(encoded), at.Format(time.RFC3339Nano), operator.Username); err != nil {
			return err
		}
		var prevEvent any
		if previous != nil {
			prevEvent = previous
		}
		return appendEffectOn(tx, configChangedKind, "drain-config", "seat_profile", map[string]any{
			"key": "seat_profile", "previous": prevEvent, "value": sel, "source": "operator", "updated_by": operator.Username, "loop_present": loopPresent,
		}, at)
	}); err != nil {
		return nil, false, err
	}
	return previous, loopPresent, nil
}

// HasLiveLoop reports whether an active loop session is currently alive
// according to drain_sessions and presence.
func HasLiveLoop(ctx context.Context, storePath string, now time.Time) (bool, error) {
	if storePath == "" {
		return false, nil
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer s.Close()
	here, _ := currentLoopOwner()
	var live bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var exists bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_sessions')`).Scan(&exists); err != nil || !exists {
			return err
		}
		rows, err := r.Query(`SELECT loop_owner, next_pass_at FROM drain_sessions WHERE ended_at IS NULL AND loop_owner IS NOT NULL`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			var nextPassAt int64
			if err := rows.Scan(&raw, &nextPassAt); err != nil {
				return err
			}
			var owner LoopOwner
			if err := json.Unmarshal(raw, &owner); err != nil {
				continue
			}
			if here != nil && (owner.Domain != here.Domain || owner.UID != here.UID) {
				if now.UnixMilli() <= nextPassAt+SessionGrace.Milliseconds() {
					live = true
					return nil
				}
				continue
			}
			if !sessionOwnerGone(r, storePath, owner) {
				live = true
				return nil
			}
		}
		return rows.Err()
	})
	return live, err
}

func (l *Loop) resolveStartupSeatProfile(ctx context.Context, inPlaceRestart bool) error {
	if l.cfg.Store == "" || l.cfg.PolicySource != "option" || inPlaceRestart {
		return nil
	}
	var sel SeatProfileSelection
	switch {
	case len(l.cfg.PolicyProfiles) > 1:
		sel.Profiles = append([]string(nil), l.cfg.PolicyProfiles...)
	case l.cfg.PolicyProfile != "":
		sel.Profile = l.cfg.PolicyProfile
	case l.cfg.PolicyRef != "":
		abs, err := filepath.Abs(l.cfg.PolicyRef)
		if err != nil {
			return err
		}
		sel.Path = filepath.Clean(abs)
	default:
		return nil
	}
	operator, err := user.Current()
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(sel)
	if err != nil {
		return err
	}
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(runtimeConfigSchema); err != nil {
			return err
		}
		var previous *SeatProfileSelection
		var prevRaw string
		if err := tx.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key='seat_profile'`).Scan(&prevRaw); err == nil {
			if decoded, decErr := policy.DecodeSeatProfile([]byte(prevRaw)); decErr == nil {
				previous = &decoded
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by)
VALUES('seat_profile',?,'operator',?,?) ON CONFLICT(key) DO UPDATE SET
value_json=excluded.value_json,source=excluded.source,updated_at=excluded.updated_at,updated_by=excluded.updated_by`, string(encoded), at.Format(time.RFC3339Nano), operator.Username); err != nil {
			return err
		}
		if previous != nil && !previous.Equal(sel) {
			return appendEffectOn(tx, configChangedKind, "drain-config", "seat_profile", map[string]any{
				"key": "seat_profile", "previous": previous, "value": sel, "source": "operator", "updated_by": operator.Username, "loop_present": true,
			}, at)
		}
		return nil
	})
}

// refreshLaneCount applies the saved pool targets at a pass boundary: the ordinary lane
// set, the express limit, any queued scale-pause request, and the acknowledgements a
// waiting `scale --wait` reads.
func (l *Loop) refreshLaneCount(ctx context.Context, startup bool) (err error) {
	if !startup && l.idleState != nil && l.cfg.LiveScale {
		if dv, hasDV := l.currentIdleDataVersion(ctx); hasDV {
			l.idleWait.fpMu.Lock()
			unchanged := l.idleWait.fpHasLaneScale && l.idleWait.fpLaneScaleDV == dv
			l.idleWait.fpMu.Unlock()
			if unchanged {
				return nil
			}
			defer func() {
				if err != nil {
					return
				}
				// Cache the pre-read data_version rather than re-reading after refresh so a
				// concurrent external scale write cannot be swallowed as already applied.
				l.idleWait.fpMu.Lock()
				l.idleWait.fpLaneScaleDV = dv
				l.idleWait.fpHasLaneScale = true
				l.idleWait.fpMu.Unlock()
			}()
		}
	}
	if err := l.refreshOrdinaryLaneCount(ctx, startup); err != nil {
		return err
	}
	if !l.cfg.LiveScale {
		return nil
	}
	if err := l.refreshOrdinaryLaneFloor(ctx); err != nil {
		return err
	}
	if err := l.refreshExpressTarget(ctx); err != nil {
		return err
	}
	if !startup {
		if err := l.applyScalePauses(ctx); err != nil {
			return err
		}
	}
	return l.acknowledgeScale(ctx)
}

func (l *Loop) refreshOrdinaryLaneFloor(ctx context.Context) error {
	floor, found, err := readSavedLaneTarget(ctx, l.cfg.Store, runtimeconfig.MinLanes)
	if err != nil {
		return err
	}
	if !found {
		if l.cfg.MinLanes != nil {
			v := *l.cfg.MinLanes
			l.scale.minLanes.Store(&v)
		} else {
			l.scale.minLanes.Store(nil)
		}
		return nil
	}
	if floor < 0 {
		return Usagef("invalid saved ordinary lane floor %d", floor)
	}
	l.scale.minLanes.Store(&floor)
	return nil
}

func readSavedExpressOverride(ctx context.Context, path string) (any, bool, error) {
	s, err := store.OpenRead(ctx, path)
	if err != nil {
		return nil, false, err
	}
	defer s.Close()
	var ov any
	var found bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var rErr error
		ov, found, rErr = runtimeconfig.ReadExpressOverrideFromReader(r)
		return rErr
	})
	return ov, found, err
}

func (l *Loop) refreshExpressTarget(ctx context.Context) error {
	ov, found, err := readSavedExpressOverride(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	if !found {
		changed := l.scale.express.Swap(nil) != nil
		l.scale.mu.Lock()
		if l.scale.hasExpressOverride {
			l.scale.expressOverride = nil
			l.scale.hasExpressOverride = false
			changed = true
		}
		l.scale.mu.Unlock()
		if changed {
			l.signalPassWake()
		}
		return nil
	}
	switch v := ov.(type) {
	case float64:
		count := int(v)
		if count < 0 {
			return Usagef("invalid saved express lane count %d", count)
		}
		l.scale.mu.Lock()
		l.scale.expressOverride = nil
		l.scale.hasExpressOverride = false
		l.scale.mu.Unlock()
		if prev := l.scale.express.Load(); prev == nil || *prev != count {
			l.scale.express.Store(&count)
			l.signalPassWake()
			l.reportf("loop: express lane target is now %d\n", count)
		}
	case int:
		count := v
		if count < 0 {
			return Usagef("invalid saved express lane count %d", count)
		}
		l.scale.mu.Lock()
		l.scale.expressOverride = nil
		l.scale.hasExpressOverride = false
		l.scale.mu.Unlock()
		if prev := l.scale.express.Load(); prev == nil || *prev != count {
			l.scale.express.Store(&count)
			l.signalPassWake()
			l.reportf("loop: express lane target is now %d\n", count)
		}
	default:
		l.scale.express.Swap(nil)
		l.scale.mu.Lock()
		changed := !l.scale.hasExpressOverride || !reflect.DeepEqual(l.scale.expressOverride, ov)
		l.scale.expressOverride = ov
		l.scale.hasExpressOverride = true
		l.scale.mu.Unlock()
		if changed {
			resolved, _ := l.expressAgentLimit()
			l.signalPassWake()
			l.reportf("loop: express lane target is now %d\n", resolved)
		}
	}
	return nil
}

// scaleTarget is the live concurrency target of pool, and whether the pool is bounded.
func (l *Loop) scaleTarget(pool string) (int, bool) {
	if pool == scalepause.Express {
		return l.expressAgentLimit()
	}
	return ordinaryLaneCount(l.lanes()), true
}

// scaleTargetLocked resolves a target while scale.mu is already held.
func (l *Loop) scaleTargetLocked(pool string) (int, bool) {
	if pool == scalepause.Express {
		return l.expressAgentLimitLocked()
	}
	return ordinaryLaneCount(l.lanes()), true
}

// acknowledgeScale records each saved target this loop now enforces, so `scale --wait`
// can tell the next pass saw it. It writes only when a value changed.
func (l *Loop) acknowledgeScale(ctx context.Context) error {
	for _, pool := range scalepause.Pools {
		var saved int
		var found bool
		var err error
		if pool == scalepause.Express {
			var ov any
			ov, found, err = readSavedExpressOverride(ctx, l.cfg.Store)
			if err == nil && found {
				saved, _ = runtimeconfig.ResolveExpressLimit(ordinaryLaneCount(l.lanes()), 0, ov, true)
			}
		} else {
			saved, found, err = readSavedLaneTarget(ctx, l.cfg.Store, runtimeconfig.OrdinaryLanes)
		}
		if err != nil || !found {
			if err != nil {
				return err
			}
			continue
		}
		l.scale.mu.Lock()
		last, seen := l.scale.acked[pool]
		l.scale.mu.Unlock()
		if seen && last == saved {
			continue
		}
		if err := scalepause.Acknowledge(ctx, l.cfg.Store, pool, saved, l.cfg.Now().UTC()); err != nil {
			return err
		}
		l.scale.mu.Lock()
		if l.scale.acked == nil {
			l.scale.acked = map[string]int{}
		}
		l.scale.acked[pool] = saved
		l.scale.mu.Unlock()
	}
	return nil
}

// applyScalePauses answers a `scale --pause` request: for each requested pool it asks the
// newest running single-worker runs above the target to pause their session (bounded by
// roll.pause_timeout_seconds) and records a scale pause for each beside its quota pause,
// so the pause survives a restart. Workflow runs above the target finish gracefully.
func (l *Loop) applyScalePauses(ctx context.Context) error {
	rd, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var intents map[string]bool
	err = rd.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		intents, err = scalepause.Intents(r)
		return err
	})
	rd.Close()
	if err != nil || len(intents) == 0 {
		return err
	}
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		return err
	}
	defer s.Close()
	now := l.cfg.Now()
	timeout := l.pauseTimeoutSeconds()
	var paused []Decision
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		paused = nil
		if err := scalepause.EnsureSchema(tx); err != nil {
			return err
		}
		if err := scalepause.Prune(tx); err != nil {
			return err
		}
		works, err := readPending(tx.Reader())
		if err != nil {
			return err
		}
		single := map[string]Decision{}
		for _, w := range works {
			if !w.Done && quotaSingleRun(w.Decision) {
				single[w.Decision.RunRequest.RunID] = w.Decision
			}
		}
		for _, pool := range scalepause.Pools {
			if !intents[pool] {
				continue
			}
			if target, bounded := l.scaleTarget(pool); bounded {
				running, err := scalepause.Running(tx.Reader(), pool, now)
				if err != nil {
					return err
				}
				excess := len(running) - target
				for _, w := range running {
					if excess <= 0 {
						break
					}
					excess--
					d, ok := single[w.RunID]
					if !ok {
						continue
					}
					if err := policy.RecordQuotaPeerPause(tx, w.RunID, d.ItemID, d.LaneID, w.Backend, timeout, now); err != nil {
						return err
					}
					if backend, err := policy.QuotaPauseBackend(tx.Reader(), w.RunID); err != nil {
						return err
					} else if backend == "" {
						continue
					}
					if err := scalepause.Record(tx, w, pool, now); err != nil {
						return err
					}
					paused = append(paused, d)
				}
			}
			if err := scalepause.ClearIntent(tx, pool); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, d := range paused {
		l.reportf("loop: scale pause requested for run %s\n", d.RunRequest.RunID)
		l.maybePrePauseCompactForDecision(ctx, d, PrePauseReasonScale, PrePauseMinDuration)
	}
	return nil
}

// scaleHold reports whether a paused run must stay dormant: it holds a scale pause and its
// pool is still at or over target. When the pool has room it releases the hold, under the
// scale gate so two held runs cannot both take the one open slot, and the caller resumes
// the run in place.
func (l *Loop) scaleHold(ctx context.Context, d Decision, runID string) (bool, error) {
	rd, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false, err
	}
	var hold *scalepause.Hold
	err = rd.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		hold, err = scalepause.Lookup(r, runID)
		return err
	})
	rd.Close()
	if err != nil || hold == nil {
		return false, err
	}
	l.scale.mu.Lock()
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		l.scale.mu.Unlock()
		return false, err
	}
	held := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		target, bounded := l.scaleTargetLocked(hold.Pool)
		running, err := scalepause.Running(tx.Reader(), hold.Pool, l.cfg.Now())
		if err != nil {
			return err
		}
		if bounded && len(running) >= target {
			held = true
			return nil
		}
		return scalepause.Release(tx, runID)
	})
	s.Close()
	l.scale.mu.Unlock()
	if err != nil || !held {
		return false, err
	}
	l.maybePrePauseCompactForDecision(ctx, d, PrePauseReasonScale, PrePauseMinDuration)
	backend := ""
	if d.RunRequest != nil {
		backend = d.RunRequest.Backend
	}
	return true, l.holdQuotaRun(ctx, d, backend)
}
