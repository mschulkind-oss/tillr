package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	"github.com/mschulkind-oss/tillr-drain/internal/detachedpool"
	"github.com/mschulkind-oss/tillr-drain/internal/dirgc"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/gateland"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-drain/internal/reclaimedusage"
	"github.com/mschulkind-oss/tillr-drain/internal/scratchclean"
	"github.com/mschulkind-oss/tillr-drain/internal/selfheal"
	"github.com/mschulkind-oss/tillr-drain/internal/splitclosing"
	"github.com/mschulkind-oss/tillr-drain/internal/stagelaunch"
	"github.com/mschulkind-oss/tillr-drain/internal/trunkgreen"
	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
	"github.com/mschulkind-oss/tillr-drain/lanestate"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/tlog"
)

const (
	gcSweepFallbackInterval            = 120 * time.Second
	worktreeCollectedKind              = "drain.worktree-collected"
	worktreeBudgetOvershootKind        = "drain.worktree-budget-overshoot"
	worktreeBudgetOvershootClearedKind = "drain.worktree-budget-overshoot-cleared"
)

// collectIdleWorktreesScanHook is an optional test hook called during the
// filesystem/process scan phase of collectIdleWorktrees, outside any ReadTx.
var collectIdleWorktreesScanHook atomic.Pointer[func()]

// collectIdleWorktreesReadHook is an optional test hook called when the
// collection's one store snapshot begins.
var collectIdleWorktreesReadHook atomic.Pointer[func()]

func (l *Loop) partialUsageForRun(laneID, runID string) (*run.Usage, error) {
	return reclaimedusage.ForRun(l.laneDirPath(laneID), runID)
}

func (l *Loop) liveChildProcessChecker() func(dir string) bool {
	return liveChildProcessCheckerWith(l.cfg.Store, func(err error) {
		l.reportf("loop: %v\n", err)
	}, l.currentLoopOwner, l.liveRunWorkers, l.processInCheckout)
}

// LiveChildProcessChecker scans Linux /proc at most once per cleanup sweep.
// An incomplete probe protects the directory and reports the first error.
func LiveChildProcessChecker(storePath string, reportError func(error)) func(dir string) bool {
	return liveChildProcessCheckerWith(storePath, reportError, currentLoopOwner, liveRunWorkers, processInCheckout)
}

// liveChildProcessCheckerWith is LiveChildProcessChecker with the probes injected.
func liveChildProcessCheckerWith(storePath string, reportError func(error), ownerOf func() (*LoopOwner, error), workersOf func(string, string, *LoopOwner) ([]*runFaceOwner, error), inCheckout func(*runFaceOwner, string) (bool, error)) func(dir string) bool {
	snapshot := sync.OnceValues(func() ([]*runFaceOwner, error) {
		here, err := ownerOf()
		if err != nil {
			return nil, fmt.Errorf("identifying process owner: %w", err)
		}
		return workersOf(storePath, "", here)
	})
	var reported sync.Once
	protect := func(err error) bool {
		reported.Do(func() {
			reportError(fmt.Errorf("skipping cleanup: cannot check live children: %w", err))
		})
		return true
	}
	return func(dir string) bool {
		if runtime.GOOS != "linux" || storePath == "" || dir == "" {
			return false
		}
		marked, err := snapshot()
		if err != nil {
			return protect(err)
		}
		for _, p := range marked {
			inside, err := inCheckout(p, dir)
			if err != nil {
				return protect(fmt.Errorf("checking pid %d in %s: %w", p.PID, dir, err))
			}
			if inside {
				return true
			}
		}
		return false
	}
}

func (l *Loop) collectNow() time.Time {
	if l != nil && l.cfg.Now != nil {
		return l.cfg.Now().UTC()
	}
	return time.Now().UTC()
}

func init() {
	for _, kind := range []string{worktreeCollectedKind, worktreeBudgetOvershootKind, worktreeBudgetOvershootClearedKind, detachedSlotRecoveryKind} {
		if err := event.Register(kind, Utility); err != nil {
			panic(err)
		}
	}
}

// WorktreeCollected is drain.worktree-collected's payload.
type WorktreeCollected struct {
	ItemID     string   `json:"item_id"`
	LaneID     string   `json:"lane_id"`
	Reason     string   `json:"reason"`
	Deleted    []string `json:"deleted"`
	FreedBytes int64    `json:"freed_bytes"`
}

// WorktreeBudgetOvershoot is drain.worktree-budget-overshoot's payload.
type WorktreeBudgetOvershoot struct {
	TotalBytes          int64                     `json:"total_bytes"`
	DiskBudgetBytes     int64                     `json:"disk_budget_bytes"`
	HoldingNewWorktrees bool                      `json:"holding_new_worktrees"`
	LargestWorktrees    []worktreebudget.DirBytes `json:"largest_worktrees,omitempty"`
	LargestScratch      []worktreebudget.DirBytes `json:"largest_scratch,omitempty"`
}

// WorktreeBudgetOvershootCleared is drain.worktree-budget-overshoot-cleared's payload.
type WorktreeBudgetOvershootCleared struct {
	TotalBytes      int64 `json:"total_bytes"`
	DiskBudgetBytes int64 `json:"disk_budget_bytes"`
}

func (l *Loop) effectiveWorktreeBounds() (countLimit int, diskBudgetBytes int64) {
	w := l.postLandingSettings().Worktrees
	agentLimit := ordinaryLaneCount(l.lanes())
	// Rule 4 (OQ-UD2): the worker limit bounds running workers only. No worktree
	// count bound exists; countLimit stays 0 (unbounded) and only the disk check
	// refuses or collects worktrees. [worktrees] max_count and --worktree-count
	// are still parsed for compatibility but no longer bound anything.
	diskBudgetBytes = w.EffectiveDiskBudgetBytes(agentLimit)
	if l.cfg.WorktreeDiskBudgetOverride > 0 {
		diskBudgetBytes = l.cfg.WorktreeDiskBudgetOverride
	}
	return countLimit, diskBudgetBytes
}

type idleWorktreeCandidate struct {
	laneID        string
	itemID        string
	itemState     string
	terminal      bool
	latestRunID   string
	poolSub       string // "scratch" or "durable" for per-run scratch under a pool lane
	waitReason    string // "wait-owner", "wait-item", "orphaned-pool-scratch", "ended-item", or ""
	lastActiveAt  int64
	endedPending  bool // unfinished pending work whose run ended: reclaimable only over the disk bound
	modTime       time.Time
	hasWorktree   bool
	bytes         int64
	scratchSubdir bool
}

// collectIdleWorktrees enforces the worktree count and disk bounds from D-VO10
// It collects ended items and named waits, then reclaims idle worktrees and
// scratch under disk pressure. Queued work without a named wait keeps its checkout,
// as do live or interrupted nodes; any remaining overshoot is reported.
func (l *Loop) collectIdleWorktrees(ctx context.Context) (snapshot worktreebudget.Snapshot, collectErr error) {
	var retry bool
	return l.collectIdleWorktreesTrackingRetry(ctx, &retry)
}

func (l *Loop) collectIdleWorktreesTrackingRetry(ctx context.Context, retry *bool) (snapshot worktreebudget.Snapshot, collectErr error) {
	started := time.Now()
	defer func() {
		tlog.Event(ctx, tlog.DrainCustody, tlog.Debug, "worktree.collect.result", tlog.Str("result", map[bool]string{true: "error", false: "ok"}[collectErr != nil]), tlog.DurMS("dur_ms", time.Since(started)), tlog.Int64("disk_budget_bytes", snapshot.DiskBudgetBytes))
	}()
	countLimit, diskBudgetBytes := l.effectiveWorktreeBounds()
	if l.nonLanding || l.cfg.LaneRoot == "" {
		return worktreebudget.Snapshot{
			CountLimit:      countLimit,
			DiskBudgetBytes: diskBudgetBytes,
			Items:           map[string]worktreebudget.ItemUsage{},
		}, nil
	}

	endWait := startPassStep(ctx, "collect_lock_wait")
	l.endedLaneMu.Lock()
	endWait()
	defer l.endedLaneMu.Unlock()
	defer startPassStep(ctx, "collect_walk")()

	inUse := map[string]bool{}
	activeRunIDs := map[string]bool{}
	activeSplitClosingLanes := map[string]bool{}
	l.mu.Lock()
	for lane, n := range l.stagingLanes {
		if n > 0 {
			inUse[lane] = true
		}
	}
	for id := range l.active {
		activeRunIDs[id] = true
	}
	for id := range l.activeBrackets {
		activeRunIDs[id] = true
	}
	for itemID, runID := range l.activeItems {
		if runID != "" {
			inUse[itemID] = true
			activeRunIDs[runID] = true
		}
	}
	for itemID, n := range l.stageLaunch.Stage.Items {
		if n > 0 {
			inUse[itemID] = true
		}
	}
	for itemID, n := range l.stageLaunch.Launch.Items {
		if n > 0 {
			inUse[itemID] = true
		}
	}
	for id := range l.stageLaunch.Stage.Runs {
		activeRunIDs[id] = true
	}
	for id := range l.stageLaunch.Launch.Runs {
		activeRunIDs[id] = true
	}
	for id := range l.examiningRuns {
		activeRunIDs[id] = true
	}
	for itemID, n := range l.examiningItems {
		if n > 0 {
			inUse[itemID] = true
		}
	}
	for id := range l.gateLand.Gate.Runs {
		activeRunIDs[id] = true
	}
	for itemID, n := range l.gateLand.Gate.Items {
		if n > 0 {
			inUse[itemID] = true
		}
	}
	for id := range l.gateLand.Land.Runs {
		activeRunIDs[id] = true
	}
	for itemID, n := range l.gateLand.Land.Items {
		if n > 0 {
			inUse[itemID] = true
		}
	}
	for runID := range l.splitClosing.active {
		activeRunIDs[runID] = true
		laneID := splitclosing.LaneID(runID)
		activeSplitClosingLanes[laneID] = true
		inUse[laneID] = true
	}
	for runID := range l.splitClosing.results {
		activeRunIDs[runID] = true
		laneID := splitclosing.LaneID(runID)
		activeSplitClosingLanes[laneID] = true
		inUse[laneID] = true
	}
	l.mu.Unlock()

	l.laneMu.Lock()
	for laneID, condition := range l.laneConditions {
		if condition.reason == ReasonLaneChildren {
			*retry = true
			inUse[laneID] = true
		}
	}
	l.laneMu.Unlock()

	var idleMeta map[string]idleWorktreeCandidate
	var poolScratchMeta []idleWorktreeCandidate
	checkLiveProcess := l.liveChildProcessChecker()
	hasLiveProcess := func(path string) bool {
		live := checkLiveProcess(path)
		*retry = *retry || live
		return live
	}

	// Scan directories and live child processes before opening the read snapshot so
	// checkpoint cycles never wait on filesystem or process walks. The store scan
	// below batches all candidate metadata into the one snapshot that follows.
	if hook := collectIdleWorktreesScanHook.Load(); hook != nil {
		(*hook)()
	}
	entries, err := lanepool.ListLaneDirs(ctx, l.cfg.Store, l.cfg.LaneRoot)
	if err != nil {
		return worktreebudget.Snapshot{}, err
	}
	var poolScratchToCheck []poolScratchEntry
	var itemLanes []string
	indexedLaneIDs := make([]string, 0, len(entries))
	itemScratchByLane := map[string][]poolScratchEntry{}
	for _, entry := range entries {
		laneID := entry.LaneID
		indexedLaneIDs = append(indexedLaneIDs, laneID)
		if drainmodel.IsPoolLaneName(laneID) {
			for _, ps := range l.scanPoolScratchEntries(laneID) {
				runScratchPath := filepath.Join(l.laneDirPath(ps.lane), ps.sub, ps.runID)
				if hasLiveProcess(runScratchPath) {
					continue
				}
				poolScratchToCheck = append(poolScratchToCheck, ps)
			}
			continue
		}
		if hasLiveProcess(l.laneDirPath(laneID)) {
			inUse[laneID] = true
		}
		var liveChecked []poolScratchEntry
		for _, ps := range l.scanItemScratchEntries(laneID) {
			runScratchPath := filepath.Join(l.laneDirPath(ps.lane), ps.sub, ps.runID)
			if hasLiveProcess(runScratchPath) {
				continue
			}
			liveChecked = append(liveChecked, ps)
		}
		if len(liveChecked) > 0 {
			itemScratchByLane[laneID] = liveChecked
		}
		itemLanes = append(itemLanes, laneID)
	}

	if l.cfg.Store != "" {
		s, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			return worktreebudget.Snapshot{}, err
		}
		idleMeta = map[string]idleWorktreeCandidate{}
		leasedRunIDs := map[string]bool{}
		busyItems := map[string]bool{}
		preservedLanes := map[string]bool{}
		var byRun map[string]*pendingWork
		var faults map[string]ItemFault
		var declaredDef definition.Definition
		err = s.ReadTx(ctx, func(r *store.Reader) error {
			if hook := collectIdleWorktreesReadHook.Load(); hook != nil {
				(*hook)()
			}
			st := &storeInUse{
				inUse:                   inUse,
				activeRunIDs:            activeRunIDs,
				activeSplitClosingLanes: activeSplitClosingLanes,
				leasedRunIDs:            leasedRunIDs,
				busyItems:               busyItems,
				preservedLanes:          preservedLanes,
			}
			if err := l.readStoreInUse(r, st, itemScratchByLane); err != nil {
				return err
			}
			byRun, faults, declaredDef = st.byRun, st.faults, st.declaredDef
			activeWorks, abandonedPendingItems := st.activeWorks, st.abandonedPendingItems
			for _, ps := range poolScratchToCheck {
				if perErr := func() error {
					collectable, orphaned, itemID, runState, lastActive, runErr := l.isEndedRunScratchCollectable(r, ps.runID, leasedRunIDs, activeRunIDs)
					if runErr != nil {
						return runErr
					}
					if !collectable {
						return nil
					}
					if orphaned {
						// Per docs/design/tillr-vocabulary.md §3.3 ("State that already exists"),
						// per-run scratch under a pool lane with no run record is collectable.
						poolScratchMeta = append(poolScratchMeta, idleWorktreeCandidate{
							laneID:      ps.lane,
							latestRunID: ps.runID,
							poolSub:     ps.sub,
							waitReason:  "orphaned-pool-scratch",
						})
						return nil
					}
					_ = runState
					if preservedLanes[itemID] {
						return nil
					}
					if itemID == "" {
						poolScratchMeta = append(poolScratchMeta, idleWorktreeCandidate{
							laneID:       ps.lane,
							latestRunID:  ps.runID,
							poolSub:      ps.sub,
							waitReason:   "orphaned-pool-scratch",
							lastActiveAt: lastActive,
						})
						return nil
					}
					var state, waitingOn, kind string
					hasKind, _ := hasItemsKindColumn(r)
					var itemErr error
					if hasKind {
						itemErr = l.queryEndedLaneRow(r, `SELECT state, COALESCE(waiting_on, ''), COALESCE(kind, '') FROM items WHERE item_id = ?`, itemID).Scan(&state, &waitingOn, &kind)
					} else {
						itemErr = l.queryEndedLaneRow(r, `SELECT state, COALESCE(waiting_on, '') FROM items WHERE item_id = ?`, itemID).Scan(&state, &waitingOn)
					}
					if itemErr == sql.ErrNoRows {
						poolScratchMeta = append(poolScratchMeta, idleWorktreeCandidate{
							laneID:       ps.lane,
							itemID:       itemID,
							itemState:    "removed",
							latestRunID:  ps.runID,
							poolSub:      ps.sub,
							waitReason:   "ended-item",
							lastActiveAt: lastActive,
						})
						return nil
					}
					if itemErr != nil {
						return itemErr
					}
					terminal := isTerminalItemState(declaredDef, kind, state)
					waitReason := ""
					if terminal {
						if state != StateLanded {
							waitReason = "ended-item"
						}
					} else {
						waitReason = l.classifyItemWaitForCollection(r, itemID, state, waitingOn, declaredDef, faults)
					}
					poolScratchMeta = append(poolScratchMeta, idleWorktreeCandidate{
						laneID:       ps.lane,
						itemID:       itemID,
						itemState:    state,
						terminal:     terminal,
						latestRunID:  ps.runID,
						poolSub:      ps.sub,
						waitReason:   waitReason,
						lastActiveAt: lastActive,
					})
					return nil
				}(); perErr != nil {
					return perErr
				}
			}

			for _, laneID := range itemLanes {
				if perErr := func() error {
					itemID := laneID
					if !inUse[laneID] && !busyItems[itemID] {
						live, err := itemHasLiveOrInterruptedNode(r, itemID, leasedRunIDs, activeRunIDs)
						if err != nil {
							return err
						}
						if live {
							inUse[laneID] = true
						}
					}
					if inUse[laneID] {
						if activeSplitClosingLanes[laneID] || preservedLanes[laneID] || preservedLanes[itemID] {
							return nil
						}
						var state string
						itemErr := l.queryEndedLaneRow(r, `SELECT state FROM items WHERE item_id = ?`, itemID).Scan(&state)
						if itemErr != nil && itemErr != sql.ErrNoRows {
							return itemErr
						}
						for _, ps := range itemScratchByLane[laneID] {
							collectable, orphaned, _, _, lastActive, runErr := l.isEndedRunScratchCollectable(r, ps.runID, leasedRunIDs, activeRunIDs)
							if runErr != nil {
								return runErr
							}
							if !collectable || orphaned {
								continue
							}
							poolScratchMeta = append(poolScratchMeta, idleWorktreeCandidate{
								laneID:       ps.lane,
								itemID:       itemID,
								itemState:    state,
								latestRunID:  ps.runID,
								poolSub:      ps.sub,
								lastActiveAt: lastActive,
							})
						}
						return nil
					}
					var state, waitingOn, kind string
					hasKind, _ := hasItemsKindColumn(r)
					if hasKind {
						err = l.queryEndedLaneRow(r, `SELECT state, COALESCE(waiting_on, ''), COALESCE(kind, '') FROM items WHERE item_id = ?`, itemID).Scan(&state, &waitingOn, &kind)
					} else {
						err = l.queryEndedLaneRow(r, `SELECT state, COALESCE(waiting_on, '') FROM items WHERE item_id = ?`, itemID).Scan(&state, &waitingOn)
					}
					if err == sql.ErrNoRows {
						for _, ps := range itemScratchByLane[laneID] {
							collectable, orphaned, scratchItemID, _, lastActive, runErr := l.isEndedRunScratchCollectable(r, ps.runID, leasedRunIDs, activeRunIDs)
							if runErr != nil {
								return runErr
							}
							if !collectable || preservedLanes[scratchItemID] {
								continue
							}
							waitReason := ""
							if orphaned {
								waitReason = "orphaned-pool-scratch"
							}
							poolScratchMeta = append(poolScratchMeta, idleWorktreeCandidate{
								laneID:       ps.lane,
								itemID:       scratchItemID,
								itemState:    "removed",
								latestRunID:  ps.runID,
								poolSub:      ps.sub,
								waitReason:   waitReason,
								lastActiveAt: lastActive,
							})
						}
						return nil
					}
					if err != nil {
						return err
					}
					terminal := isTerminalItemState(declaredDef, kind, state)

					// Determine latest run and last activity timestamp for LRU ordering.
					var latestRunID string
					var finishedAt, startedAt int64
					runErr := l.queryEndedLaneRow(r,
						`SELECT run_id, COALESCE(finished_at, 0), COALESCE(started_at, 0) FROM runs WHERE item_id = ? ORDER BY event_seq DESC, rowid DESC LIMIT 1`,
						itemID,
					).Scan(&latestRunID, &finishedAt, &startedAt)
					if runErr != nil && runErr != sql.ErrNoRows {
						return runErr
					}
					lastActive := finishedAt
					if lastActive == 0 {
						lastActive = startedAt
					}

					if !terminal &&
						l.hasPendingBetweenNodeWork(r, laneID, itemID, activeWorks, byRun, faults) {
						inUse[laneID] = true
						if preservedLanes[laneID] || preservedLanes[itemID] {
							return nil
						}
						for _, ps := range itemScratchByLane[laneID] {
							collectable, orphaned, _, _, psLastActive, psErr := l.isEndedRunScratchCollectable(r, ps.runID, leasedRunIDs, activeRunIDs)
							if psErr != nil {
								return psErr
							}
							if !collectable || orphaned {
								continue
							}
							poolScratchMeta = append(poolScratchMeta, idleWorktreeCandidate{
								laneID:       ps.lane,
								itemID:       itemID,
								itemState:    state,
								latestRunID:  ps.runID,
								poolSub:      ps.sub,
								lastActiveAt: psLastActive,
							})
						}
						return nil
					}
					waitReason := ""
					if terminal {
						if state != StateLanded {
							waitReason = "ended-item"
						}
					} else {
						waitReason = l.classifyItemWaitForCollection(r, itemID, state, waitingOn, declaredDef, faults)
					}
					// An ended run's leftover pending work reserves nothing: its lane stays
					// warm below the disk bound, but the bound may reclaim it.
					endedPending := !terminal && waitReason == "" && abandonedPendingItems[itemID]
					ready := !terminal && storeItemLaneReady(state, waitReason, endedPending)
					if ready {
						// A ready lane can be offered or returned to its producer even
						// when no run or already-computed plan owns it yet.
						inUse[laneID] = true
					} else {
						idleMeta[laneID] = idleWorktreeCandidate{
							laneID:       laneID,
							itemID:       itemID,
							itemState:    state,
							terminal:     terminal,
							latestRunID:  latestRunID,
							waitReason:   waitReason,
							endedPending: endedPending,
							lastActiveAt: lastActive,
						}
					}
					if waitReason == "" {
						for _, ps := range itemScratchByLane[laneID] {
							if ps.runID == latestRunID {
								continue
							}
							collectable, orphaned, _, _, psLastActive, psErr := l.isEndedRunScratchCollectable(r, ps.runID, leasedRunIDs, activeRunIDs)
							if psErr != nil {
								return psErr
							}
							// A rejected dispatch can leave scratch without a runs row;
							// the next claim may reuse that run ID.
							if !collectable || ((ready || endedPending) && orphaned) {
								continue
							}
							poolScratchMeta = append(poolScratchMeta, idleWorktreeCandidate{
								laneID:       ps.lane,
								itemID:       itemID,
								itemState:    state,
								terminal:     terminal,
								latestRunID:  ps.runID,
								poolSub:      ps.sub,
								lastActiveAt: psLastActive,
							})
						}
					}
					return nil
				}(); perErr != nil {
					return perErr
				}
			}
			return nil
		})
		if err != nil {
			s.Close()
			return worktreebudget.Snapshot{}, err
		}
		s.Close()
	}

	preservePaths := l.postLandingSettings().Pool.PreservePaths
	measure := func() (worktreebudget.Snapshot, bool, func(), error) {
		snap, reusedKept, keep, err := worktreebudget.MeasureForCollection(l.collectNow, l.cfg.Root, l.cfg.LaneRoot, indexedLaneIDs, inUse, diskBudgetBytes, preservePaths...)
		snap.CountLimit = countLimit
		snap.DiskBudgetBytes = diskBudgetBytes
		return snap, reusedKept, keep, err
	}
	snap, reusedKept, keep, err := measure()
	if err != nil {
		return worktreebudget.Snapshot{}, err
	}
	cachedBytes := make(map[string]int64, len(snap.Items))
	for laneID, usage := range snap.Items {
		cachedBytes[laneID] = usage.TotalBytes
	}
	if err := lanepool.UpdateLaneDirCachedBytes(ctx, l.cfg.Store, cachedBytes, l.collectNow()); err != nil {
		return worktreebudget.Snapshot{}, err
	}

	if !l.cfg.ItemWorktrees || l.cfg.Store == "" {
		if keep != nil {
			keep()
		}
		return snap, nil
	}

	if len(idleMeta) > 0 || len(poolScratchMeta) > 0 {
		var waitCands []idleWorktreeCandidate
		var lruCands []idleWorktreeCandidate
		for laneID, meta := range idleMeta {
			usage := snap.Items[laneID]
			// A kept measurement can miss new contents in an already indexed lane.
			// The current classification and collection guards still apply.
			if !reusedKept && !usage.HasWorktree && usage.ScratchBytes == 0 && !(meta.terminal && usage.TotalBytes > 0) {
				continue
			}
			meta.hasWorktree = usage.HasWorktree
			meta.bytes = usage.TotalBytes
			meta.modTime = usage.ModTime
			if meta.waitReason != "" {
				waitCands = append(waitCands, meta)
			} else {
				lruCands = append(lruCands, meta)
			}
		}
		for _, meta := range poolScratchMeta {
			runScratchPath := filepath.Join(l.laneDirPath(meta.laneID), meta.poolSub, meta.latestRunID)
			fi, err := os.Stat(runScratchPath)
			if err != nil {
				continue
			}
			meta.modTime = fi.ModTime()
			if usage, ok := snap.Items[meta.laneID]; ok {
				for _, sd := range usage.ScratchDirs {
					if sd.Path == runScratchPath {
						meta.bytes = sd.Bytes
						break
					}
				}
			}
			if meta.waitReason != "" {
				waitCands = append(waitCands, meta)
			} else {
				lruCands = append(lruCands, meta)
			}
		}

		sort.Slice(waitCands, func(i, j int) bool {
			if waitCands[i].terminal != waitCands[j].terminal {
				return waitCands[i].terminal
			}
			if waitCands[i].laneID != waitCands[j].laneID {
				return waitCands[i].laneID < waitCands[j].laneID
			}
			if waitCands[i].poolSub != waitCands[j].poolSub {
				return waitCands[i].poolSub < waitCands[j].poolSub
			}
			return waitCands[i].latestRunID < waitCands[j].latestRunID
		})
		sort.Slice(lruCands, func(i, j int) bool {
			if lruCands[i].terminal != lruCands[j].terminal {
				return lruCands[i].terminal
			}
			if lruCands[i].bytes != lruCands[j].bytes {
				return lruCands[i].bytes > lruCands[j].bytes
			}
			if lruCands[i].lastActiveAt != lruCands[j].lastActiveAt {
				return lruCands[i].lastActiveAt < lruCands[j].lastActiveAt
			}
			if !lruCands[i].modTime.Equal(lruCands[j].modTime) {
				return lruCands[i].modTime.Before(lruCands[j].modTime)
			}
			if lruCands[i].laneID != lruCands[j].laneID {
				return lruCands[i].laneID < lruCands[j].laneID
			}
			if lruCands[i].poolSub != lruCands[j].poolSub {
				return lruCands[i].poolSub < lruCands[j].poolSub
			}
			return lruCands[i].latestRunID < lruCands[j].latestRunID
		})

		remeasure := func() error {
			worktreebudget.InvalidateLaneRoot(l.cfg.LaneRoot)
			var measureErr error
			snap, _, keep, measureErr = measure()
			return measureErr
		}

		collectedLanes := map[string]bool{}
		freedByLane := map[string]int64{}
		collect := func(c idleWorktreeCandidate) bool {
			if c.poolSub != "" && collectedLanes[c.laneID] {
				return false
			}
			if !l.collectOneIdleWorktreeWithChecker(ctx, c, hasLiveProcess) {
				*retry = true
				return false
			}
			if c.hasWorktree {
				snap.OnDisk--
				snap.Idle--
			}
			freed := c.bytes
			if c.poolSub == "" {
				collectedLanes[c.laneID] = true
				freed = max(0, freed-freedByLane[c.laneID])
			} else {
				freedByLane[c.laneID] += freed
			}
			snap.TotalBytes -= freed
			return true
		}
		collectImmediate := func(cands []idleWorktreeCandidate) error {
			collected := false
			for _, c := range cands {
				collected = collect(c) || collected
			}
			if collected {
				return remeasure()
			}
			return nil
		}
		collectOverBudget := func(cands []idleWorktreeCandidate) error {
			for len(cands) > 0 && diskBudgetBytes > 0 && snap.TotalBytes > diskBudgetBytes {
				collected := false
				for len(cands) > 0 && snap.TotalBytes > diskBudgetBytes {
					c := cands[0]
					cands = cands[1:]
					c.waitReason = "lru-bound"
					collected = collect(c) || collected
				}
				if collected {
					if err := remeasure(); err != nil {
						return err
					}
				}
			}
			return nil
		}

		// Ended items go first. A landed, unproven lane stays warm below the
		// bound, but while over budget it goes before any nonterminal checkout.
		ended := 0
		for ended < len(waitCands) && waitCands[ended].terminal {
			ended++
		}
		landed := 0
		for landed < len(lruCands) && lruCands[landed].terminal {
			landed++
		}
		if err := collectImmediate(waitCands[:ended]); err != nil {
			return worktreebudget.Snapshot{}, err
		}
		if err := collectOverBudget(lruCands[:landed]); err != nil {
			return worktreebudget.Snapshot{}, err
		}
		if err := collectImmediate(waitCands[ended:]); err != nil {
			return worktreebudget.Snapshot{}, err
		}
		if err := collectOverBudget(lruCands[landed:]); err != nil {
			return worktreebudget.Snapshot{}, err
		}
	}

	if diskBudgetBytes > 0 && snap.TotalBytes > diskBudgetBytes {
		if keep != nil {
			keep()
		}
		l.reportOvershoot(ctx, snap)
	} else if l.endedLanes.lastOvershoot != "" {
		l.clearOvershoot(ctx, snap)
	}
	return snap, nil
}

func (l *Loop) classifyItemWaitForCollection(r *store.Reader, itemID, state, waitingOn string, def definition.Definition, faults map[string]ItemFault) string {
	if waitingOn != "" {
		var w struct {
			Waiter string `json:"waiter"`
		}
		if err := json.Unmarshal([]byte(waitingOn), &w); err == nil && w.Waiter != "" {
			if w.Waiter == "owner" {
				return "wait-owner"
			}
			if strings.HasPrefix(w.Waiter, "item:") {
				return "wait-item"
			}
			// Waiting on a seat (e.g. "design" or "plan") is not waiting on the
			// owner or another item; leave the worktree for the seat's run.
			return ""
		}
	}
	if state == StateBlocked || state == "parked" {
		return "wait-owner"
	}

	// Check open dependencies on another item.
	depKindCol := "''"
	if hasKind, err := hasItemsKindColumn(r); err == nil && hasKind {
		depKindCol = "COALESCE(i.kind, '')"
	}
	depRows, depErr := l.queryEndedLaneRows(r, `SELECT e.blocked_by, COALESCE(i.state, ''), `+depKindCol+` FROM item_edges e LEFT JOIN items i ON i.item_id = e.blocked_by WHERE e.item_id = ? AND COALESCE(NULLIF(e.kind, ''), 'blocked_by') != 'derived_from'`, itemID)
	if depErr == nil {
		hasOpenDep := false
		for depRows.Next() {
			var depID, depState, depKind string
			if err := depRows.Scan(&depID, &depState, &depKind); err == nil {
				if depState == "" || !lifecycleFor(def, depKind).IsFinished(depState) {
					hasOpenDep = true
				}
			}
		}
		depRows.Close()
		if hasOpenDep {
			return "wait-item"
		}
	}

	classifyHold := func(reason string) string {
		if lanepool.IsPreserveHoldReason(reason) {
			return ""
		}
		switch reason {
		case ReasonSettleFailed:
			return "wait-fault"
		case ReasonToolingDefect, ReasonForkHeld, ReasonPathHeld, ReasonAwaitsRewrite:
			return "wait-item"
		}
		rule := holdrules.For(reason)
		if rule.Class == "needs you" || rule.Class == "parked" {
			return "wait-owner"
		}
		return ""
	}
	if f, ok := faults[itemID]; ok {
		if wait := classifyHold(f.Reason); wait != "" {
			return wait
		}
	}

	// Check latest recorded drain.decision for this item.
	var payload []byte
	evErr := l.queryEndedLaneRow(r,
		`SELECT payload FROM events WHERE kind = ? AND object_type = 'item' AND object_id = ? ORDER BY seq DESC LIMIT 1`,
		DecisionKind, itemID,
	).Scan(&payload)
	if evErr == nil && len(payload) > 0 {
		var dec Decision
		if err := json.Unmarshal(payload, &dec); err == nil && dec.Action == ActionHold {
			return classifyHold(dec.Reason)
		}
	}
	return ""
}

func (l *Loop) isItemLaneInUseNow(ctx context.Context, laneID, itemID string) (bool, error) {
	return l.isItemLaneInUseNowWithChecker(ctx, laneID, itemID, l.dirHasLiveChildProcess, nil)
}

// activePendingWorkForCollection splits unfinished pending work into work that still
// reserves its lane and the items whose pending run ended without settling.
func activePendingWorkForCollection(r *store.Reader, works map[string]*pendingWork, faults map[string]ItemFault) (map[string]*pendingWork, map[string]bool, error) {
	active := make(map[string]*pendingWork, len(works))
	abandoned := make(map[string]bool)
	for id, w := range works {
		if w.Done {
			continue
		}
		runID := ""
		if w.Decision.RunRequest != nil {
			runID = w.Decision.RunRequest.RunID
		}
		faultReason := faults[w.Decision.ItemID].Reason
		isAbandoned, err := lanestate.AbandonedPendingWork(r, w.Decision.ItemID, runID, w.Candidate != nil, faultReason)
		if err != nil {
			return nil, nil, err
		}
		if isAbandoned && faultReason == "" {
			awaitingCheck, err := awaitingConflictCheckForCollection(r, w, runID)
			if err != nil {
				return nil, nil, err
			}
			isAbandoned = !awaitingCheck
		}
		if isAbandoned {
			abandoned[w.Decision.ItemID] = true
		} else {
			active[id] = w
		}
	}
	return active, abandoned, nil
}

// An awaiting conflict blocks the ordinary item, not its queued answer check.
// Keep the predecessor while the check still needs to dispatch on that lane.
func awaitingConflictCheckForCollection(r *store.Reader, w *pendingWork, runID string) (bool, error) {
	d := w.Decision
	if !w.Ready || w.LaneReleased || w.Candidate != nil || runID == "" || w.ParentRunID == "" || w.ParentRunID != d.AnswerRunID {
		return false, nil
	}
	conflicts, err := item.ReadConflictsForItems(r, []string{d.ItemID})
	if err != nil {
		return false, err
	}
	c := conflicts[d.ItemID]
	if c.Status != "awaiting" || c.WaitingOn != "design" || (c.DesignRunID != "" && c.DesignRunID != d.AnswerRunID) {
		return false, nil
	}
	waiting, _, err := item.ReadWaitingOn(r, d.ItemID)
	if err != nil || waiting == nil || c.HasIndependentWait(waiting) {
		return false, err
	}
	var notStaged bool
	err = r.QueryRow(`SELECT NOT EXISTS(SELECT 1 FROM runs WHERE run_id = ?)`, runID).Scan(&notStaged)
	return notStaged, err
}

func (l *Loop) isItemLaneInUseNowWithChecker(ctx context.Context, laneID, itemID string, hasLiveProcess func(string) bool, collecting *idleWorktreeCandidate) (bool, error) {
	if l.hasLaneCondition(laneID, ReasonLaneChildren) || hasLiveProcess(l.laneDirPath(laneID)) {
		return true, nil
	}
	activeRunIDs := map[string]bool{}
	l.mu.Lock()
	inUse := l.stagingLanes[laneID] > 0 ||
		(itemID != "" && (l.stagingLanes[itemID] > 0 || l.activeItems[itemID] != "" || l.stageLaunch.HasItem(itemID) || l.examiningItems[itemID] > 0 || l.gateLand.HasItem(itemID)))
	if !inUse {
		for id := range l.active {
			activeRunIDs[id] = true
		}
		for id := range l.activeBrackets {
			activeRunIDs[id] = true
		}
		for id := range l.stageLaunch.Stage.Runs {
			activeRunIDs[id] = true
		}
		for id := range l.stageLaunch.Launch.Runs {
			activeRunIDs[id] = true
		}
		for id := range l.examiningRuns {
			activeRunIDs[id] = true
		}
		for id := range l.gateLand.Gate.Runs {
			activeRunIDs[id] = true
		}
		for id := range l.gateLand.Land.Runs {
			activeRunIDs[id] = true
		}
	}
	l.mu.Unlock()
	if inUse || l.cfg.Store == "" {
		return inUse, nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false, err
	}
	defer s.Close()
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		leasedRunIDs := map[string]bool{}
		rows, err := l.queryEndedLaneRows(r, `SELECT lane_id, COALESCE(run_id, '') FROM lanes WHERE state = 'leased'`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var lane, runID string
			if err := rows.Scan(&lane, &runID); err != nil {
				rows.Close()
				return err
			}
			if lane == laneID {
				inUse = true
			}
			if runID != "" {
				leasedRunIDs[runID] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if inUse {
			return nil
		}
		works, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		activeWorks, _, err := activePendingWorkForCollection(r, works, faults)
		if err != nil {
			return err
		}
		for _, w := range activeWorks {
			if (itemID != "" && w.Decision.ItemID == itemID) || (!w.LaneReleased && w.Decision.LaneID == laneID) {
				inUse = true
				return nil
			}
		}
		if itemID == "" {
			return nil
		}
		var state, waitingOn, kind string
		hasKind, _ := hasItemsKindColumn(r)
		var itemErr error
		if hasKind {
			itemErr = l.queryEndedLaneRow(r, `SELECT state, COALESCE(waiting_on, ''), COALESCE(kind, '') FROM items WHERE item_id = ?`, itemID).Scan(&state, &waitingOn, &kind)
		} else {
			itemErr = l.queryEndedLaneRow(r, `SELECT state, COALESCE(waiting_on, '') FROM items WHERE item_id = ?`, itemID).Scan(&state, &waitingOn)
		}
		if itemErr != nil && !errors.Is(itemErr, sql.ErrNoRows) {
			return itemErr
		}
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		itemTerminal := errors.Is(itemErr, sql.ErrNoRows) || isTerminalItemState(declared.Parsed, kind, state)
		protected, err := protectUnfinishedAttemptRunsIn(r, l, declared.Parsed, activeWorks, byRun, activeRunIDs, map[string][]poolScratchEntry{laneID: l.scanItemScratchEntries(laneID)}, nil)
		if err != nil {
			return err
		}
		if protected[itemID] {
			inUse = true
			return nil
		}
		if !itemTerminal {
			if collecting != nil && !collecting.endedPending && (collecting.terminal || (state == StateInQueue &&
				(collecting.waitReason == "lru-bound" || l.classifyItemWaitForCollection(r, itemID, state, waitingOn, declared.Parsed, faults) == ""))) {
				inUse = true
				return nil
			}
			for fItemID, f := range faults {
				if lanepool.IsPreserveHoldReason(f.Reason) && (fItemID == itemID || f.LaneID == laneID || fItemID == laneID) {
					inUse = true
					return nil
				}
			}
			if l.hasPendingBetweenNodeWork(r, laneID, itemID, activeWorks, byRun, faults) {
				inUse = true
				return nil
			}
		}
		var count int
		if err := l.queryEndedLaneRow(r, `SELECT COUNT(*) FROM read_only_runs WHERE settled = 0 AND item_id = ?`, itemID).Scan(&count); err != nil {
			return err
		}
		if count > 0 {
			inUse = true
			return nil
		}
		if !itemTerminal {
			if err := l.queryEndedLaneRow(r, `SELECT COUNT(*) FROM quota_pauses WHERE item_id = ?`, itemID).Scan(&count); err != nil {
				return err
			}
			if count > 0 {
				inUse = true
				return nil
			}
		}
		live, err := itemHasLiveOrInterruptedNode(r, itemID, leasedRunIDs, activeRunIDs)
		if err != nil {
			return err
		}
		inUse = live
		return nil
	})
	return inUse, err
}

func (l *Loop) hasActionableTrunkGreenTarget(laneID string) bool {
	if laneID == "" || l.cfg.LaneRoot == "" {
		return false
	}
	tg, hasTG, err := trunkgreen.Read(l.laneDirPath(laneID))
	if err != nil || !hasTG {
		return false
	}
	if (tg.State != trunkgreen.StateGreenAdvanced && tg.State != trunkgreen.StateCheckRepairedOnTip) || tg.TargetSHA == "" {
		return false
	}
	itemBase := l.laneFile(laneID, ItemBaseSHAFile)
	if itemBase == "" {
		itemBase = l.laneFile(laneID, BaseSHAFile)
	}
	if itemBase == "" {
		itemBase = tg.StagedBaseSHA
	}
	return tg.TargetSHA != itemBase
}

func (l *Loop) hasPendingBetweenNodeWork(r *store.Reader, laneID, itemID string, works, byRun map[string]*pendingWork, faults map[string]ItemFault) bool {
	if l.hasActionableTrunkGreenTarget(laneID) {
		return true
	}
	if itemID == "" {
		return false
	}
	if w := works[itemID]; w != nil && w.Decision.Workflow != nil && w.Decision.NodeIndex > 0 {
		return true
	}
	if f, ok := faults[itemID]; ok && f.Reason == ReasonStageFailed {
		if strings.Contains(f.Detail, "between-node") {
			return true
		}
		if f.RunID != "" {
			if w := byRun[f.RunID]; w != nil && w.Decision.Workflow != nil && w.Decision.NodeIndex > 0 {
				return true
			}
		}
		if hasPriorCompletedNodeRun(r, itemID) {
			return true
		}
	}
	return false
}

func hasPriorCompletedNodeRun(r *store.Reader, itemID string) bool {
	hasNodes, err := tableExists(r, "node_runs")
	if err != nil || !hasNodes {
		return false
	}
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM node_runs WHERE item_id = ? AND outcome IN ('passed', 'completed', 'done'))`, itemID).Scan(&exists); err != nil {
		return false
	}
	return exists
}

func (l *Loop) collectOneIdleWorktree(ctx context.Context, c idleWorktreeCandidate) bool {
	return l.collectOneIdleWorktreeWithChecker(ctx, c, l.dirHasLiveChildProcess)
}

func (l *Loop) collectOneIdleWorktreeWithChecker(ctx context.Context, c idleWorktreeCandidate, hasLiveProcess func(string) bool) bool {
	if c.poolSub != "" {
		return l.collectOnePoolRunScratchWithChecker(ctx, c, hasLiveProcess)
	}
	itemDir := l.laneDirPath(c.laneID)
	if _, err := os.Stat(itemDir); os.IsNotExist(err) {
		return false
	}
	c.terminal = c.terminal || drainmodel.IsStaticTerminalState(c.itemState)
	if !c.terminal {
		l.endedLanes.planCollectionMu.Lock()
		defer l.endedLanes.planCollectionMu.Unlock()
		// Do not take the exclusive claim stripe for a reserved lane, even to
		// recheck it: the dispatch would decline while that read was in flight.
		l.mu.Lock()
		reserved := l.stagingLanes[c.laneID] > 0 || l.stagingLanes[c.itemID] > 0
		l.mu.Unlock()
		if reserved {
			return false
		}
	}
	unlock, acquired, lockErr := l.tryLockItemCollection(c.laneID)
	if lockErr != nil {
		l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.laneID, l.lanePath(c.laneID), lockErr)
		return false
	}
	if !acquired {
		return false
	}
	defer unlock()

	// Re-check liveness after acquiring the stage lock so a run staged or
	// started after the initial scan is never collected out from under it.
	if inUse, err := l.isItemLaneInUseNowWithChecker(ctx, c.laneID, c.itemID, hasLiveProcess, &c); err != nil || inUse {
		return false
	}
	if c.latestRunID != "" {
		if err := l.ensureRunReleased(ctx, releaseRunRequest{ItemID: c.itemID, RunID: c.latestRunID, LaneID: c.laneID}); err != nil {
			return false
		}
	}
	terminal := c.terminal
	var deleted []string
	target := l.laneTarget(c.laneID)
	if _, statErr := os.Stat(target); statErr == nil {
		saved, err := l.saveEndedItemWork(ctx, c.laneID, c.latestRunID, c.itemID, c.itemState, "idle collection ("+c.waitReason+")")
		if err != nil {
			l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.laneID, target, err)
			return false
		}
		head, err := l.revParse(ctx, target, "HEAD")
		if err != nil || head == "" {
			if !terminal {
				l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.laneID, target, fmt.Errorf("reading lane head: %v", err))
				return false
			}
		} else {
			repo := l.lanePinRepository(c.laneID)
			if err := writeItemPin(ctx, l.git, repo, c.itemID, head); err != nil {
				l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.laneID, target, fmt.Errorf("pinning item branch head: %w", err))
				return false
			}
			if saved && c.latestRunID != "" {
				if err := l.pinLane(ctx, c.laneID, c.itemID, c.latestRunID, head); err != nil {
					l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.laneID, target, fmt.Errorf("pinning lane head: %w", err))
					return false
				}
			}
		}
		l.noteLaneWrite(c.laneID)
		if err := l.deleteEndedItemWorktree(ctx, endedLaneCandidate{
			lane:      c.laneID,
			itemID:    c.itemID,
			itemState: c.itemState,
		}); err != nil {
			l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.laneID, target, err)
			return false
		}
		deleted = append(deleted, "worktree")
	}
	for _, sub := range []string{"scratch", "durable"} {
		subPath := filepath.Join(itemDir, sub)
		if _, err := os.Stat(subPath); os.IsNotExist(err) {
			continue
		} else if err != nil {
			l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.laneID, subPath, err)
			return false
		}
		if err := preserveLaneScratchFiles(l.cfg.Root, subPath); err != nil {
			l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.laneID, subPath, err)
			return false
		}
		if err := l.removeEndedDir(subPath); err != nil {
			l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.laneID, subPath, err)
			return false
		}
		deleted = append(deleted, sub)
	}
	nodeDeleted, ok := l.collectItemNodeDirs(ctx, c.laneID, c.itemID, c.itemState)
	if !ok {
		return false
	}
	deleted = append(deleted, nodeDeleted...)
	if terminal {
		if entries, err := os.ReadDir(itemDir); err == nil {
			var removedLog, removedReport, removedBrief bool
			for _, entry := range entries {
				if entry.IsDir() || !isPrunableEndedArtifact(entry.Name()) {
					continue
				}
				artifactPath := filepath.Join(itemDir, entry.Name())
				if rmErr := os.Remove(artifactPath); rmErr != nil && !os.IsNotExist(rmErr) {
					l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.laneID, artifactPath, rmErr)
					return false
				}
				switch {
				case strings.HasPrefix(entry.Name(), "run-") && strings.HasSuffix(entry.Name(), ".log"):
					removedLog = true
				case strings.HasSuffix(entry.Name(), ".report.md"):
					removedReport = true
				case entry.Name() == BriefFile:
					removedBrief = true
				}
			}
			if removedLog {
				deleted = append(deleted, "logs")
			}
			if removedReport {
				deleted = append(deleted, "reports")
			}
			if removedBrief {
				deleted = append(deleted, "brief")
			}
		}
	}
	if _, err := l.deleteIdleItemLaneRow(ctx, c.laneID); err != nil {
		l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.laneID, itemDir, fmt.Errorf("deleting idle lane row: %w", err))
		return false
	}
	if terminal {
		if rem, err := os.ReadDir(itemDir); err == nil && onlyStageLockRemains(rem) {
			_ = os.Remove(l.lanePath(c.laneID) + ".stage.lock")
			if rmErr := os.Remove(itemDir); rmErr == nil {
				deleted = append(deleted, "lane-dir")
			}
		}
	}
	if len(deleted) > 0 {
		l.recordIdleWorktreeCollected(ctx, c.itemID, c.laneID, c.waitReason, deleted, c.bytes)
	}
	return len(deleted) > 0
}

func onlyStageLockRemains(entries []os.DirEntry) bool {
	if len(entries) == 0 {
		return true
	}
	return len(entries) == 1 && !entries[0].IsDir() && entries[0].Name() == WorktreeDir+".stage.lock"
}

func (l *Loop) collectOnePoolRunScratch(ctx context.Context, c idleWorktreeCandidate) bool {
	return l.collectOnePoolRunScratchWithChecker(ctx, c, l.dirHasLiveChildProcess)
}

func (l *Loop) collectOnePoolRunScratchWithChecker(ctx context.Context, c idleWorktreeCandidate, hasLiveProcess func(string) bool) bool {
	runScratchPath := filepath.Join(l.laneDirPath(c.laneID), c.poolSub, c.latestRunID)
	if _, err := os.Stat(runScratchPath); os.IsNotExist(err) {
		return false
	} else if err != nil {
		l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.laneID, runScratchPath, err)
		return false
	}
	if hasLiveProcess(runScratchPath) {
		return false
	}
	if !drainmodel.IsPoolLaneName(c.laneID) {
		unlockStage, acquired, lockErr := stagelaunch.AcquireStageLock(l.lanePath(c.laneID))
		if lockErr != nil {
			l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.laneID, runScratchPath, lockErr)
			return false
		}
		if !acquired {
			return false
		}
		defer unlockStage()
	}
	if c.latestRunID != "" {
		if err := l.ensureRunReleased(ctx, releaseRunRequest{ItemID: c.itemID, RunID: c.latestRunID, LaneID: c.laneID}); err != nil {
			return false
		}
	}
	if err := preserveRunScratchFiles(l.cfg.Root, runScratchPath, c.latestRunID); err != nil {
		l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.laneID, runScratchPath, err)
		return false
	}
	if err := l.removeEndedDir(runScratchPath); err != nil {
		l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.laneID, runScratchPath, err)
		return false
	}
	l.recordIdleWorktreeCollected(ctx, c.itemID, c.laneID, c.waitReason, []string{filepath.ToSlash(c.poolSub) + "/" + c.latestRunID}, c.bytes)
	return true
}

func (l *Loop) scanItemScratchEntries(lane string) []poolScratchEntry {
	out := l.scanPoolScratchEntries(lane)
	dir := l.laneDirPath(lane)
	nodeEntries, err := os.ReadDir(filepath.Join(dir, "nodes"))
	if err != nil {
		return out
	}
	for _, ne := range nodeEntries {
		if !ne.IsDir() || strings.HasPrefix(ne.Name(), ".") {
			continue
		}
		for _, sub := range []string{"scratch", "durable"} {
			relSub := filepath.Join("nodes", ne.Name(), sub)
			entries, err := os.ReadDir(filepath.Join(dir, relSub))
			if err != nil {
				continue
			}
			for _, e := range entries {
				if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
					continue
				}
				out = append(out, poolScratchEntry{lane: lane, sub: relSub, runID: e.Name()})
			}
		}
	}
	return out
}

func (l *Loop) isEndedRunScratchCollectable(r *store.Reader, runID string, leasedRunIDs, activeRunIDs map[string]bool) (collectable, orphaned bool, itemID, runState string, lastActiveAt int64, err error) {
	if leasedRunIDs[runID] || activeRunIDs[runID] {
		return false, false, "", "", 0, nil
	}
	var finishedAt, startedAt int64
	runErr := l.queryEndedLaneRow(r,
		`SELECT COALESCE(item_id, ''), state, COALESCE(finished_at, 0), COALESCE(started_at, 0) FROM runs WHERE run_id = ?`,
		runID,
	).Scan(&itemID, &runState, &finishedAt, &startedAt)
	if runErr == sql.ErrNoRows {
		return true, true, "", "", 0, nil
	}
	if runErr != nil {
		return false, false, "", "", 0, runErr
	}
	if runState != run.StateExited && runState != run.StateFailedToStart && runState != run.StateTimedOut {
		if runState != run.StateInterrupted && runState != run.StatePaused {
			return false, false, "", "", 0, nil
		}
		if itemID != "" {
			var state string
			if err := l.queryEndedLaneRow(r, `SELECT state FROM items WHERE item_id = ?`, itemID).Scan(&state); err == nil {
				if !drainmodel.IsStaticTerminalState(state) {
					return false, false, "", "", 0, nil
				}
			} else if !errors.Is(err, sql.ErrNoRows) {
				return false, false, "", "", 0, err
			}
		}
	}
	var liveNodeRuns int
	if err := l.queryEndedLaneRow(r,
		`SELECT COUNT(*) FROM node_runs WHERE run_id = ? AND (outcome = '' OR outcome = 'running' OR outcome = 'interrupted')`,
		runID,
	).Scan(&liveNodeRuns); err != nil {
		return false, false, "", "", 0, err
	}
	if liveNodeRuns > 0 {
		return false, false, "", "", 0, nil
	}
	if open, err := resumeUnfinished(r, runID); err != nil {
		return false, false, "", "", 0, err
	} else if open {
		return false, false, "", "", 0, nil
	}
	lastActive := finishedAt
	if lastActive == 0 {
		lastActive = startedAt
	}
	return true, false, itemID, runState, lastActive, nil
}

func (l *Loop) recordIdleWorktreeCollected(ctx context.Context, itemID, laneID, reason string, deleted []string, freedBytes int64) {
	tlog.Event(ctx, tlog.DrainCustody, tlog.Debug, "worktree.gc.reclaim", tlog.Str("lane_id", laneID), tlog.Str("item_id", itemID), tlog.Str("reason", reason), tlog.Int64("freed_bytes", freedBytes))
	l.reportf("loop: collected idle worktree %s (%s: %s, freed %s)\n", laneID, reason, strings.Join(deleted, ", "), worktreebudget.FormatBytes(freedBytes))
	if l.cfg.Store == "" {
		return
	}
	raw, err := json.Marshal(WorktreeCollected{
		ItemID:     itemID,
		LaneID:     laneID,
		Reason:     reason,
		Deleted:    deleted,
		FreedBytes: freedBytes,
	})
	if err != nil {
		return
	}
	now := time.Now().UTC()
	if l.cfg.Now != nil {
		now = l.cfg.Now().UTC()
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return
	}
	defer s.Close()
	objType := "item"
	objID := &itemID
	if itemID == "" {
		objType = "lane"
		objID = &laneID
	}
	_ = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{
			Kind:       worktreeCollectedKind,
			ObjectType: objType,
			ObjectID:   objID,
			Payload:    raw,
			At:         now,
		})
		return err
	})
}

func formatOvershootLine(snap worktreebudget.Snapshot, holding bool) string {
	holdMsg := "not holding new worktrees (idle worktrees available); free space: idle-worktree LRU collection skips preserved/locked worktrees; run tillr drain dispose-ended or clean idle worktrees"
	if holding {
		holdMsg = "holding new worktrees at disk bound; free space: idle-worktree LRU collection runs when an in-use worktree finishes (or run tillr drain dispose-ended)"
	}
	return fmt.Sprintf("loop: worktree disk budget overshoot: %s used > %s budget; %s; largest worktrees: %s; largest scratch: %s",
		worktreebudget.FormatBytes(snap.TotalBytes),
		worktreebudget.FormatBytes(snap.DiskBudgetBytes),
		holdMsg,
		worktreebudget.FormatDirList(snap.LargestWorktrees),
		worktreebudget.FormatDirList(snap.LargestScratch),
	)
}

func (l *Loop) reportOvershoot(ctx context.Context, snap worktreebudget.Snapshot) {
	tlog.Event(ctx, tlog.DrainCustody, tlog.Debug, "worktree.gc.hold", tlog.Int64("used_bytes", snap.TotalBytes), tlog.Int64("budget_bytes", snap.DiskBudgetBytes), tlog.Bool("holding", true))
	holding := snap.DiskBoundHolding()
	raw, err := json.Marshal(WorktreeBudgetOvershoot{
		TotalBytes:          snap.TotalBytes,
		DiskBudgetBytes:     snap.DiskBudgetBytes,
		HoldingNewWorktrees: holding,
		LargestWorktrees:    snap.LargestWorktrees,
		LargestScratch:      snap.LargestScratch,
	})
	if err != nil {
		return
	}
	key := string(raw)
	now := l.collectNow()
	if key == l.endedLanes.lastOvershoot {
		return
	}
	line := formatOvershootLine(snap, holding)
	if l.cfg.Store == "" {
		l.endedLanes.lastOvershoot = key
		l.reportf("%s\n", line)
		return
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{
			Kind:       worktreeBudgetOvershootKind,
			ObjectType: "loop",
			Payload:    raw,
			At:         now,
		})
		return err
	}); err != nil {
		return
	}
	l.endedLanes.lastOvershoot = key
	l.reportf("%s\n", line)
}

func (l *Loop) clearOvershoot(ctx context.Context, snap worktreebudget.Snapshot) {
	l.endedLanes.lastOvershoot = ""
	if l.cfg.Store == "" {
		return
	}
	raw, err := json.Marshal(WorktreeBudgetOvershootCleared{
		TotalBytes:      snap.TotalBytes,
		DiskBudgetBytes: snap.DiskBudgetBytes,
	})
	if err != nil {
		return
	}
	now := time.Now().UTC()
	if l.cfg.Now != nil {
		now = l.cfg.Now().UTC()
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return
	}
	defer s.Close()
	_ = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{
			Kind:       worktreeBudgetOvershootClearedKind,
			ObjectType: "loop",
			Payload:    raw,
			At:         now,
		})
		return err
	})
}

// startGCActor runs the lease, ref, and worktree collection background actor
// outside the scheduling pass (D-SN3, Section 5.7), woken by run.exited /
// item.ended / agent.slot-freed / resync and reconciled every StorePollInterval
// (15s default).
func (l *Loop) startGCActor(ctx context.Context, result *LoopResult) func() {
	actorCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	l.actors.Ensure()
	l.mu.Lock()
	l.actors.GC.Active = true
	timer := l.actors.GC.Timer
	l.mu.Unlock()

	go func() {
		defer close(done)
		defer func() {
			l.mu.Lock()
			l.actors.GC.Active = false
			l.mu.Unlock()
		}()
		wait := l.cfg.StorePollInterval
		if wait <= 0 {
			wait = DefaultFallbackPollInterval
		}
		gateland.RunLoopWithSource(actorCtx, wait, l.coordinatorFallbackTimer(timer), func() <-chan struct{} {
			return l.actors.GCWakeChan()
		}, func(fromFallback bool) {
			if actorCtx.Err() != nil || l.isRestartReplaced() {
				return
			}
			if stopped, err := l.stopRequested(actorCtx); stopped || err != nil {
				return
			}
			beforeSnap := l.cachedWorktreeSnapshot()
			beforeSeq, beforeErr := l.readEventHeadSeq(actorCtx)
			if err := l.runGCStep(actorCtx, result); err != nil {
				l.reportActorError(actorCtx, "gc", err)
				return
			}
			changed := worktreeSnapshotUnblockedPlanner(beforeSnap, l.cachedWorktreeSnapshot())
			if !changed && beforeErr == nil {
				if evChanged, err := l.hasNonTelemetryEventAfter(actorCtx, beforeSeq); err == nil && evChanged {
					changed = true
				}
			}
			if changed {
				l.actors.GCGen.Add(1)
				l.signalPassWake()
			}
		}, func(fromFallback bool) bool {
			return !l.gcIdleFallbackUnchanged(actorCtx)
		})
	}()

	return func() {
		cancel()
		<-done
	}
}

// gcIdleFallbackUnchanged checks refs because landed worktrees become collectible
// when refs/tillr/green advances, even if no store row or planning input changes.
func (l *Loop) gcIdleFallbackUnchanged(ctx context.Context) bool {
	l.actors.GCMu.Lock()
	prev := l.actors.GCSweep
	l.actors.GCMu.Unlock()
	if !prev.Valid {
		return l.idleFallbackUnchanged(ctx, true)
	}
	mark, ok := l.gcSweepMarkBefore(ctx, prev, true)
	return ok && gcSweepUnchanged(prev, mark, true, gcSweepFallbackInterval)
}

// worktreeSnapshotUnblockedPlanner reports whether a refreshed worktree budget
// snapshot transitioned from a worktree-bound state (Idle == 0 at count or disk
// limit) to a state where new worktrees are no longer blocked.
func worktreeSnapshotUnblockedPlanner(before, after *worktreebudget.Snapshot) bool {
	if before == nil || after == nil {
		return false
	}
	wasBound := before.Idle == 0 && before.DiskBoundHolding()
	if !wasBound {
		return false
	}
	nowBound := after.Idle == 0 && after.DiskBoundHolding()
	return !nowBound
}

func (l *Loop) runGCStep(ctx context.Context, result *LoopResult) error {
	return l.runGCStepGeneration(ctx, result, nil)
}

func (l *Loop) runGCStepGeneration(ctx context.Context, result *LoopResult, generation *string) error {
	return l.runGCStepMode(ctx, result, generation, true)
}

// runGCMaintenanceStep runs GC store/lane maintenance without ended-item
// collection or item-directory walks, so startup seeding and pre-dispatch
// inline housekeeping do not block dispatch behind a collection backlog.
func (l *Loop) runGCMaintenanceStep(ctx context.Context, result *LoopResult, generation *string) error {
	return l.runGCStepMode(ctx, result, generation, false)
}

func (l *Loop) gcSweepMarkBefore(ctx context.Context, prev bgactors.GCSweepMark, collectWorktrees bool) (bgactors.GCSweepMark, bool) {
	trunk, green, ok := l.readLiveIdleRefs(ctx)
	if !ok {
		return bgactors.GCSweepMark{}, false
	}
	mark := bgactors.GCSweepMark{LaneWrites: l.actors.GCLaneWrites.Load(), Trunk: trunk, Green: green, StartedAt: l.cfg.Now(), CollectedWorktree: collectWorktrees, Valid: true}
	if dv, ok := l.currentIdleDataVersion(ctx); ok {
		mark.DataVersion = dv
		mark.HasDataVersion = true
		if prev.Valid && prev.HasDataVersion && prev.DataVersion == dv {
			mark.Seq = prev.Seq
			return mark, true
		}
	}
	seq, err := l.actorEventHead(ctx, gcSweepRelevantEvent)
	if err != nil {
		return bgactors.GCSweepMark{}, false
	}
	mark.Seq = seq
	return mark, true
}

func gcSweepUnchanged(prev, now bgactors.GCSweepMark, collectWorktrees bool, maxAge time.Duration) bool {
	if !prev.Valid || !now.Valid || prev.Trunk != now.Trunk || prev.Green != now.Green || prev.LaneWrites != now.LaneWrites || now.StartedAt.Sub(prev.StartedAt) >= maxAge {
		return false
	}
	if collectWorktrees && !prev.CollectedWorktree {
		return false
	}
	if now.HasDataVersion && prev.HasDataVersion && now.DataVersion == prev.DataVersion {
		return true
	}
	return prev.Seq == now.Seq
}

func (l *Loop) runGCStepMode(ctx context.Context, result *LoopResult, generation *string, collectWorktrees bool) error {
	l.actors.GCMu.Lock()
	defer l.actors.GCMu.Unlock()
	l.actors.GC.Runs.Add(1)

	mark, markOK := l.gcSweepMarkBefore(ctx, l.actors.GCSweep, collectWorktrees)
	if markOK && gcSweepUnchanged(l.actors.GCSweep, mark, collectWorktrees, gcSweepFallbackInterval) {
		return nil
	}

	if err := l.releaseUnlaunchedClaims(ctx); err != nil {
		return err
	}
	if err := l.releaseStaleStageFailedClaims(ctx); err != nil {
		return err
	}
	if err := l.repairStaleRunRecords(ctx); err != nil {
		return err
	}
	reapAt := l.cfg.Now().UTC()
	var localGen string
	reapGen := &localGen
	if generation != nil {
		reapGen = generation
	}
	beforeGen := *reapGen
	if reaped, err := l.reapDeadAndExpired(ctx, reapAt, reapGen); err != nil {
		return err
	} else if reaped {
		l.signalPassWake()
	}
	if generation == nil && *reapGen != "" && *reapGen != beforeGen {
		if err := l.recordReapPassTiming(ctx, *reapGen, reapAt); err != nil {
			return err
		}
		l.countGeneration(result, *reapGen)
	}
	if err := l.releaseIdleHeldCandidates(ctx); err != nil {
		return err
	}
	if l.nonLanding {
		if err := l.recheckLaneChildren(ctx); err != nil {
			return err
		}
	} else {
		if err := l.recheckLanes(ctx); err != nil {
			return err
		}
	}
	if l.cfg.Store != "" {
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return err
		}
		err = l.releaseCountedVerifyHolds(ctx, s)
		s.Close()
		if err != nil {
			return err
		}
	}
	if !l.nonLanding {
		if _, err := l.supersedeRetriedCandidates(ctx); err != nil {
			return err
		}
	}
	if err := l.retireOrderWork(ctx); err != nil {
		return err
	}
	if !l.nonLanding {
		if collectWorktrees {
			l.runGCWorktreeCollection(ctx, mark)
			l.pruneGCRefs(ctx, mark)
		}
	}
	l.recoverStaleTriageClaims(ctx)
	l.dispatchAlertTriage(ctx)
	l.dispatchOutsideWorkTriage(ctx)
	if markOK {
		l.actors.GCSweep = mark
	}
	return nil
}

// runGCWorktreeCollection keeps the age-driven directory retention pass
// independent of the item-worktree collector, which is eligibility/budget driven.
func (l *Loop) runGCWorktreeCollection(ctx context.Context, sweep bgactors.GCSweepMark) {
	lanes, runs := l.inFlightLanesAndRuns()
	var mark bgactors.GCCollectionMark
	if l.cfg.ItemWorktrees && sweep.Valid && len(lanes) == 0 && len(runs) == 0 {
		fingerprint, ok := worktreebudget.LaneRootFingerprint(l.cfg.LaneRoot, l.postLandingSettings().Pool.PreservePaths)
		_, budget := l.effectiveWorktreeBounds()
		mark = bgactors.GCCollectionMark{
			Trunk: sweep.Trunk, Green: sweep.Green, Seq: sweep.Seq,
			LaneRoot: fingerprint, LaneWrites: sweep.LaneWrites, DiskBudget: budget, Valid: ok,
		}
	}
	if !mark.Valid || mark != l.actors.GCCollection {
		if l.sweepWorktreeCollection(ctx) {
			mark.Valid = false
		}
		l.actors.GCCollection = mark
	}
	l.runPeriodicDirGCWithSweep(ctx, sweep)
}

// runWorktreeCollection reclaims ended item lanes and enforces worktree bounds
// after dispatch in inline mode.
func (l *Loop) runWorktreeCollection(ctx context.Context) {
	l.sweepWorktreeCollection(ctx)
	l.runPeriodicDirGC(ctx)
}

// sweepWorktreeCollection reports whether a later fallback must retry an
// incomplete collection, even if its durable inputs have not changed.
func (l *Loop) sweepWorktreeCollection(ctx context.Context) (retry bool) {
	if l.nonLanding {
		return false
	}
	if err := l.reclaimEndedItemLanes(ctx); err != nil {
		l.reportf("loop: ended-item lane cleanup failed: %v\n", err)
		retry = true
	}
	if l.cfg.ItemWorktrees {
		if snap, err := l.collectIdleWorktreesTrackingRetry(ctx, &retry); err == nil {
			l.actors.SetCachedWorktreeSnapshot(snap)
		} else {
			l.reportf("loop: idle worktree collection failed: %v\n", err)
			retry = true
		}
	}
	l.sweepCompletedLaneScratch(ctx)
	return retry
}

func (l *Loop) inFlightLanesAndRuns() (map[string]bool, map[string]bool) {
	activeLanes := map[string]bool{}
	activeRuns := map[string]bool{}
	l.mu.Lock()
	for lane, n := range l.stagingLanes {
		if n > 0 {
			activeLanes[lane] = true
		}
	}
	for id := range l.active {
		activeRuns[id] = true
	}
	for id := range l.activeBrackets {
		activeRuns[id] = true
	}
	for itemID, runID := range l.activeItems {
		if runID != "" {
			activeLanes[itemID] = true
			activeRuns[runID] = true
		}
	}
	for id := range l.examiningRuns {
		activeRuns[id] = true
	}
	for id := range l.gateLand.Gate.Runs {
		activeRuns[id] = true
	}
	for id := range l.gateLand.Land.Runs {
		activeRuns[id] = true
	}
	// markExamined releases the store lease before the land coordinator
	// finishes. Periodic directory GC checks lane IDs, not just run IDs.
	for itemID, n := range l.gateLand.Land.Items {
		if n > 0 {
			activeLanes[itemID] = true
		}
	}
	for itemID, n := range l.stageLaunch.Stage.Items {
		if n > 0 {
			activeLanes[itemID] = true
		}
	}
	for itemID, n := range l.stageLaunch.Launch.Items {
		if n > 0 {
			activeLanes[itemID] = true
		}
	}
	for id := range l.stageLaunch.Stage.Runs {
		activeRuns[id] = true
	}
	for id := range l.stageLaunch.Launch.Runs {
		activeRuns[id] = true
	}
	for id := range l.splitClosing.active {
		activeRuns[id] = true
		activeLanes[splitclosing.LaneID(id)] = true
	}
	for id := range l.splitClosing.results {
		activeRuns[id] = true
		activeLanes[splitclosing.LaneID(id)] = true
	}
	l.mu.Unlock()
	return activeLanes, activeRuns
}

// sweepCompletedLaneScratch sweeps stale/completed per-lane scratch/
// directories across .tillr/lanes/, .tillr/items/, and l.cfg.LaneRoot after
// attempt completions under bounded per-lane count and total byte caps.
func (l *Loop) sweepCompletedLaneScratch(ctx context.Context) {
	l.sweepLaneScratch(ctx, nil, 0)
}

// sweepLaneScratchFor sweeps only the named lanes after an attempt completes
// (maxRuns 0) or an item lands (maxRuns 1 keeps just the newest completed run).
func (l *Loop) sweepLaneScratchFor(ctx context.Context, maxRuns int, lanes ...string) {
	set := map[string]bool{}
	for _, n := range lanes {
		if n != "" {
			set[n] = true
		}
	}
	if len(set) == 0 {
		return
	}
	l.sweepLaneScratch(ctx, set, maxRuns)
}

func (l *Loop) sweepLaneScratch(ctx context.Context, lanes map[string]bool, maxRuns int) {
	if l.nonLanding || l.cfg.Root == "" || l.cfg.Store == "" {
		return
	}
	_, activeRuns := l.inFlightLanesAndRuns()
	if err := l.protectAttemptScratchRuns(ctx, activeRuns); err != nil {
		if ctx.Err() == nil {
			l.reportf("loop: reading scratch retention runs failed: %v\n", err)
		}
		return
	}
	rep, err := lanepool.SweepLaneScratchForStore(ctx, l.cfg.Store, lanepool.ScratchSweepOptions{
		Root:             l.cfg.Root,
		LaneRoot:         l.cfg.LaneRoot,
		ActiveRuns:       activeRuns,
		MaxItemsPerPass:  dirgc.DefaultPeriodicMaxItems,
		Lanes:            lanes,
		MaxRunsPerLane:   maxRuns,
		Now:              l.cfg.Now().UTC(),
		PreservedFiles:   preservedScratchFiles,
		HasLiveProcess:   l.liveChildProcessChecker(),
		RemoveDirContext: l.removeEndedDirContext,
	})
	if err != nil {
		if ctx.Err() != nil {
			// The loop is stopping: a canceled sweep is expected, not a failure.
			return
		}
		l.reportf("loop: lane scratch sweep failed: %v\n", err)
		return
	}
	if len(rep.Pruned) > 0 {
		l.reportf("loop: swept %d stale lane scratch dir(s) (freed %s)\n",
			len(rep.Pruned), worktreebudget.FormatBytes(rep.FreedBytes))
	}
}

// recoverAbandonedDetachedSlots runs one detached-slot recovery pass over this loop's
// roots, retaining every slot the loop itself still owns.
func (l *Loop) recoverAbandonedDetachedSlots(ctx context.Context, trigger string) (detachedpool.RecoveryReport, error) {
	opts := detachedpool.RecoverOptions{
		RepoRoot: l.cfg.Root, LaneRoot: l.cfg.LaneRoot, Getenv: l.getenv, GitEnv: l.cfg.ChildEnv,
	}
	ps, _ := l.cfg.Steps.(*ProcessSteps)
	if ps != nil {
		opts.Getenv = ps.childEnvValue
		if opts.RepoRoot == "" {
			opts.RepoRoot = ps.Root
		}
		if opts.LaneRoot == "" {
			opts.LaneRoot = ps.LaneRoot
		}
	}
	opts.LocalOwns = func(wt string) bool {
		if ps != nil && ps.ownsReplayWorktree(wt) {
			return true
		}
		l.heavyState.DetachedPoolMu.Lock()
		pool := l.heavyState.DetachedPool
		l.heavyState.DetachedPoolMu.Unlock()
		return pool != nil && pool.Owns(wt)
	}
	rep, err := RecoverAbandonedDetachedSlots(ctx, opts)
	recovery := DetachedSlotRecovery{Trigger: trigger, Report: rep}
	if recovery.Empty() {
		return rep, err
	}
	l.reportf("loop: %s\n", recovery.Summary())
	if l.cfg.Store != "" {
		if recordErr := recovery.Record(ctx, l.cfg.Store, opts.RepoRoot, l.collectNow()); recordErr != nil {
			l.reportf("loop: recording detached-slot recovery failed: %v\n", recordErr)
		}
	}
	return rep, err
}

// runPeriodicDirGC skips unchanged idle inputs until an age deadline, a retry,
// or a fallback for changes below the shallow filesystem fingerprint.
func (l *Loop) runPeriodicDirGC(ctx context.Context) {
	l.runPeriodicDirGCWithSweep(ctx, bgactors.GCSweepMark{})
}

func (l *Loop) runPeriodicDirGCWithSweep(ctx context.Context, sweep bgactors.GCSweepMark) {
	if l.nonLanding || l.cfg.Root == "" || l.cfg.Store == "" {
		return
	}
	l.actors.DirGCMu.Lock()
	defer l.actors.DirGCMu.Unlock()
	now := l.cfg.Now().UTC()
	prev := l.actors.DirGC
	if l.actors.ShouldRunDirGC(now, dirgc.DefaultPeriodicInterval) {
		if _, err := l.recoverAbandonedDetachedSlots(ctx, "periodic"); err != nil && ctx.Err() == nil {
			l.reportf("loop: detached-slot periodic recovery failed: %v\n", err)
		}
	}
	activeLanes, activeRuns := l.inFlightLanesAndRuns()
	for _, lane := range l.heldChildrenLanes() {
		activeLanes[lane] = true
	}
	_, diskBudgetBytes := l.effectiveWorktreeBounds()
	loopDir := drainmodel.LoopDir(l.cfg.Root)
	idle := len(activeLanes) == 0 && len(activeRuns) == 0
	mark := bgactors.DirGCMark{DiskBudget: diskBudgetBytes, LaneWrites: l.actors.GCLaneWrites.Load(),
		LastSweep: now, NextSweep: now.Add(dirgc.DefaultPeriodicInterval)}
	if idle {
		if !sweep.Valid {
			sweep, _ = l.gcSweepMarkBefore(ctx, bgactors.GCSweepMark{}, true)
		}
		fingerprint, ok := dirgc.PeriodicFingerprint(l.cfg.Root, l.cfg.LaneRoot, loopDir)
		mark.Trunk, mark.Green = sweep.Trunk, sweep.Green
		mark.Seq, mark.Fingerprint, mark.Valid = sweep.Seq, fingerprint, sweep.Valid && ok
	}
	if mark.Valid && prev.Valid && mark.Seq == prev.Seq && mark.Fingerprint == prev.Fingerprint &&
		mark.Trunk == prev.Trunk && mark.Green == prev.Green && mark.LaneWrites == prev.LaneWrites &&
		mark.DiskBudget == prev.DiskBudget && now.Before(prev.NextSweep) {
		return
	}
	if !mark.Valid && !prev.Valid && !prev.LastSweep.IsZero() && now.Before(prev.NextSweep) {
		return
	}
	l.actors.DirGC = mark
	if err := l.protectAttemptScratchRuns(ctx, activeRuns); err != nil {
		if ctx.Err() == nil {
			l.reportf("loop: reading periodic GC scratch retention runs failed: %v\n", err)
		}
		return
	}
	var asyncRemove func(string, string)
	if l.endedLanes.reaper != nil {
		asyncRemove = func(root, _ string) { l.endedLanes.reaper.Notify(root) }
	}
	rep, err := dirgc.Run(ctx, PendingCheckoutLanes, dirgc.Options{
		Root:                               l.cfg.Root,
		Store:                              l.cfg.Store,
		LaneRoot:                           l.cfg.LaneRoot,
		LoopDir:                            loopDir,
		MaxItemsPerPass:                    dirgc.DefaultPeriodicMaxItems,
		WorktreeDiskBudgetBytes:            diskBudgetBytes,
		SkipKnownItemWorktrees:             l.cfg.ItemWorktrees,
		TrunkRef:                           l.trunkRef(),
		Now:                                now,
		ActiveLanes:                        activeLanes,
		ActiveRuns:                         activeRuns,
		HasLiveProcess:                     l.liveChildProcessChecker(),
		IncludeDefaultRollRoots:            true,
		IncludeDefaultDurableWorktreeRoots: true,
		AsyncRemove:                        asyncRemove,
	})
	if err != nil {
		l.reportf("loop: periodic .tillr gc failed: %v\n", err)
		return
	}
	if mark.Valid && rep.DeferredCount == 0 && len(rep.Errors) == 0 {
		const deepChangeFallback = 24 * time.Hour
		next := now.Add(deepChangeFallback)
		if !rep.NextExpiry.IsZero() && rep.NextExpiry.Before(next) {
			next = rep.NextExpiry
		}
		l.actors.DirGC.NextSweep = next
	}
	if len(rep.PrunedLanes) > 0 || len(rep.PrunedWorktrees) > 0 || len(rep.PrunedArtifacts) > 0 || len(rep.PrunedScratch) > 0 || len(rep.PrunedLoopRuns) > 0 || len(rep.PrunedRollDirs) > 0 || len(rep.PrunedDurableWorktrees) > 0 {
		l.reportf("loop: .tillr gc pruned %d lane(s), %d worktree(s), %d terminal artifact(s), %d scratch dir(s), %d loop run(s), %d roll dir(s), %d durable worktree(s) (freed %s)\n",
			len(rep.PrunedLanes), len(rep.PrunedWorktrees), len(rep.PrunedArtifacts), len(rep.PrunedScratch), len(rep.PrunedLoopRuns), len(rep.PrunedRollDirs), len(rep.PrunedDurableWorktrees), worktreebudget.FormatBytes(rep.FreedBytes))
	}
	if len(rep.PrunedWorktrees) > 0 || len(rep.PrunedLanes) > 0 {
		if refs, sweepErr := SweepRefs(ctx, RefSweepRequest{
			Root:  l.cfg.Root,
			Store: l.cfg.Store,
			At:    now,
		}); sweepErr != nil && !errors.Is(sweepErr, context.Canceled) {
			l.reportf("loop: periodic ref sweep failed: %v\n", sweepErr)
		} else if sweepErr == nil {
			removed := 0
			for _, r := range refs {
				if r.Remove {
					removed++
				}
			}
			if removed > 0 {
				l.reportf("loop: periodic ref sweep removed %d stale ref(s)\n", removed)
			}
		}
	}
}

func (l *Loop) recordReapPassTiming(ctx context.Context, generation string, at time.Time) error {
	if generation == "" || l.cfg.Store == "" {
		return nil
	}
	timing := PassTiming{
		TickID:         generation,
		AtMS:           at.UnixMilli(),
		EndMS:          l.cfg.Now().UTC().UnixMilli(),
		GateBudgetMS:   l.gateBudget.Milliseconds(),
		DecisionCounts: map[string]int{},
	}
	if err := recordPassTiming(context.WithoutCancel(ctx), l.cfg.Store, timing); err != nil {
		return fmt.Errorf("recording pass %s: %w", generation, err)
	}
	return nil
}

// reapDeadAndExpired reaps dead loop runs and expired run leases outside the
// scheduling pass, preserving and pinning orphaned work when needed.
func (l *Loop) reapDeadAndExpired(ctx context.Context, at time.Time, generation *string) (bool, error) {
	if l.cfg.Store == "" {
		return false, nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true, l.sessionOptions...)
	if err != nil {
		return false, err
	}
	defer s.Close()

	nextGeneration := ""
	if generation != nil {
		nextGeneration = *generation
	}
	var reapedSingle []*pendingWork
	var releaseFailed map[string]bool
	var reapedOrphans []string
	var reapedStages []selfheal.WedgedStageRun[*pendingWork]
	var unlaunchedReaped []selfheal.WedgedStageRun[*pendingWork]
	reapedAny := false
	// The process-table evidence is gathered with no transaction open. The run-start
	// lock spans it and the write, so no run face starts between the scan and the reap.
	if err := withRunStartLock(ctx, l.cfg.Store, func() error {
		ev, err := l.gatherReapEvidence(ctx, s)
		if err != nil {
			return err
		}
		deadOrphans, err := l.gatherDeadOrphanedRuns(ctx, s, at, ev)
		if err != nil {
			return err
		}
		wedgedStages, err := l.gatherWedgedStageRuns(ctx, s, at, ev)
		if err != nil {
			return err
		}
		defer func() {
			for _, line := range *ev.Reclaimed {
				l.reportf("%s", line)
			}
		}()
		if err := l.releaseReapedRuns(ctx, s, at, &ev); err != nil {
			return err
		}
		releaseFailed = ev.ReleaseFailed
		partialUsage, err := l.expiredLeaseUsage(ctx, s, at)
		if err != nil {
			return err
		}
		pendingBusy := l.takeBusyWrites()
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			var before, after int64
			if err := tx.QueryRow("SELECT COALESCE(MAX(seq), 0) FROM events").Scan(&before); err != nil {
				return err
			}
			if err := l.reapDeadLoopRuns(ctx, tx, at, ev); err != nil {
				return err
			}
			reapedOrphanRows, err := l.reapDeadOrphanedRunsTx(ctx, tx, at, deadOrphans)
			if err != nil {
				return err
			}
			reapedStages, err = l.reapWedgedStageRunsTx(ctx, tx, at, wedgedStages)
			if err != nil {
				return err
			}
			released, err := reapAllowedExpiredLeases(ctx, tx, at, ev.ReleaseFailed, partialUsage)
			if err != nil {
				return err
			}
			if err := tx.QueryRow("SELECT COALESCE(MAX(seq), 0) FROM events").Scan(&after); err != nil {
				return err
			}
			reapedAny = len(released) > 0 || reapedOrphanRows > 0 || len(reapedStages) > 0 || after != before
			if reapedAny && nextGeneration == "" {
				nextGeneration, err = allocateGeneration(tx)
			}
			if err != nil {
				return err
			}
			return nil
		})
		if err != nil && len(pendingBusy) > 0 {
			l.restoreBusyWrites(pendingBusy)
		}
		if err == nil && len(pendingBusy) > 0 {
			l.appendBusyTelemetry(ctx, pendingBusy)
		}
		if err == nil && ev.ReapedSingle != nil {
			reapedSingle = *ev.ReapedSingle
		}
		if err == nil && ev.ReapedOrphans != nil {
			reapedOrphans = *ev.ReapedOrphans
		}
		if err == nil {
			for _, cand := range wedgedStages {
				if ev.Unlaunched[cand.RunID] {
					unlaunchedReaped = append(unlaunchedReaped, cand)
				}
			}
		}
		return err
	}); err != nil {
		return false, err
	}
	if generation != nil {
		*generation = nextGeneration
	}
	if err := selfheal.CloseReapedStagePipelines(l.cfg.Root, reapedStages); err != nil {
		return reapedAny, err
	}
	if err := selfheal.CloseReapedStagePipelines(l.cfg.Root, unlaunchedReaped); err != nil {
		return reapedAny, err
	}
	for _, id := range reapedOrphans {
		if releaseFailed[id] {
			continue
		}
		// A reaped graph node has no settlement of its own: the restart that follows
		// starts a fresh run, so the dead run's open graph observation is closed here.
		if err := pipelineCloseGraph(l.cfg.Root, id); err != nil {
			return reapedAny, err
		}
		if err := pipelineCloseStep(l.cfg.Root, id, "stage", "timed_out", "orphaned during step=stage"); err != nil {
			return reapedAny, err
		}
	}
	for _, work := range reapedSingle {
		d := work.Decision
		id := d.RunRequest.RunID
		if releaseFailed[id] {
			continue
		}
		if err := pipelineCloseGraph(l.cfg.Root, id); err != nil {
			return reapedAny, err
		}
		if err := pipelineCloseStep(l.cfg.Root, id, "stage", "timed_out", "orphaned during step=stage"); err != nil {
			return reapedAny, err
		}
		if err := RecordBackendOutcomes(ctx, l.cfg.Store); err != nil {
			return reapedAny, err
		}
		var rec *run.Record
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var readErr error
			rec, readErr = terminalRecord(r, id)
			return readErr
		}); err != nil {
			return reapedAny, err
		}
		if rec != nil {
			if err := l.recordSettlementSpend(ctx, nextGeneration, work.LoopID, *rec); err != nil {
				return reapedAny, err
			}
		}
		if !l.nonLanding {
			base := work.BaseSHA
			if base == "" {
				base = l.laneBase(d.LaneID)
			}
			if err := l.preserveWorkFromBase(ctx, d.LaneID, id, base, "orphaned by a loop stop"); err != nil {
				if isTransientPreservationStoreError(ctx, err) {
					return reapedAny, err
				}
				l.retainUnpreserved(ctx, d.LaneID, id, l.headOf(ctx, d.LaneID), err)
				continue
			}
			if head := l.headOf(ctx, d.LaneID); head != "" {
				if err := l.pinLane(ctx, d.LaneID, d.ItemID, id, head); err != nil {
					if holdErr := l.holdItemFault(ctx, Candidate{ItemID: d.ItemID, RunID: id, LaneID: d.LaneID}, ReasonSettleFailed, err.Error()); holdErr != nil && asItemTerminal(holdErr) == nil {
						return reapedAny, holdErr
					}
					continue
				}
			}
			if !l.laneWorktreeMissing(d.LaneID) {
				if err := l.resetLane(ctx, d.LaneID); err != nil {
					return reapedAny, err
				}
			}
		}
		if err := l.markExamined(ctx, d); err != nil {
			return reapedAny, err
		}
		if d.BlockConflict != nil {
			if rec != nil {
				if err := l.recordDesigner(ctx, d, *rec); err != nil {
					return reapedAny, err
				}
			}
			if err := l.settleUnansweredDesignRuns(ctx); err != nil {
				return reapedAny, err
			}
		}
	}
	return reapedAny, nil
}

func (l *Loop) gatherDeadOrphanedRuns(ctx context.Context, s *store.Store, at time.Time, ev reapEvidence) ([]selfheal.DeadOrphanedRun, error) {
	locator, _ := l.cfg.Steps.(runStreamLocator)
	return selfheal.GatherDeadOrphanedRuns(ctx, s, at, ev, selfheal.OrphanReapHost[*pendingWork]{
		StorePath:         l.cfg.Store,
		SessionID:         l.currentSessionID(),
		ReadPendingViews:  readPendingViews,
		IsActive:          l.isActive,
		IsTriageRunActive: l.isTriageRunActive,
		Locate:            locatorFunc(locator),
	})
}

func (l *Loop) reapDeadOrphanedRunsTx(ctx context.Context, tx *store.Tx, at time.Time, cands []selfheal.DeadOrphanedRun) (int, error) {
	return selfheal.ReapDeadOrphanedRunsTx(ctx, tx, at, cands, l.reportf)
}

func (l *Loop) gatherWedgedStageRuns(ctx context.Context, s *store.Store, at time.Time, ev reapEvidence) ([]selfheal.WedgedStageRun[*pendingWork], error) {
	return selfheal.GatherWedgedStageRuns(ctx, s, at, ev, selfheal.StageReapHost[*pendingWork]{
		Root:              l.cfg.Root,
		StorePath:         l.cfg.Store,
		StageTimeout:      l.stageTimeout(),
		ReadPendingViews:  readPendingViews,
		IsActive:          l.isActive,
		IsTriageRunActive: l.isTriageRunActive,
	})
}

func (l *Loop) reapWedgedStageRunsTx(ctx context.Context, tx *store.Tx, at time.Time, cands []selfheal.WedgedStageRun[*pendingWork]) ([]selfheal.WedgedStageRun[*pendingWork], error) {
	return selfheal.ReapWedgedStageRunsTx(ctx, tx, at, cands, func(tx *store.Tx, w *pendingWork, at time.Time) error {
		return retractClaim(tx, w.Decision, at, true)
	}, l.reportf)
}

func (l *Loop) releaseReapedRuns(ctx context.Context, s *store.Store, at time.Time, ev *reapEvidence) error {
	if known, declared := l.releaseRunDeclaredFastCheck(); known && !declared {
		return nil
	}
	var candidates []releaseRunRequest
	seen := map[string]bool{}
	alreadyFailed := map[string]bool{}
	err := s.ReadTx(ctx, func(r *store.Reader) error {
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		if declared.Parsed.Hooks == nil || !slices.Contains(declared.Parsed.Hooks.Names, "release-run") {
			return nil
		}
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		for _, f := range faults {
			if f.Reason == ReasonRunReleaseFailed && f.RunID != "" {
				alreadyFailed[f.RunID] = true
			}
		}
		add := func(itemID, runID, nodeID, laneID, endCause string) {
			if runID == "" || seen[runID] {
				return
			}
			seen[runID] = true
			candidates = append(candidates, releaseRunRequest{
				ItemID:   itemID,
				RunID:    runID,
				NodeID:   nodeID,
				LaneID:   laneID,
				EndCause: endCause,
			})
		}
		works, err := readPending(r)
		if err != nil {
			return err
		}
		for _, work := range works {
			if work.Decision.RunRequest == nil {
				continue
			}
			id := work.Decision.RunRequest.RunID
			if id == "" {
				continue
			}
			nodeID := work.Decision.RunRequest.NodeID
			if _, ok := ev.ResumeStuck[id]; ok {
				add(work.Decision.ItemID, id, nodeID, work.Decision.LaneID, "")
			}
			if _, ok := ev.OffRotation[id]; ok {
				add(work.Decision.ItemID, id, nodeID, work.Decision.LaneID, "")
			}
			if work.Done {
				if _, ok := ev.Stuck[id]; ok {
					add(work.Decision.ItemID, id, nodeID, work.Decision.LaneID, "")
				}
			}
			if work.Done && !work.Examining {
				continue
			}
			priorSession := ev.Prior[id] != "" && ev.Prior[id] == work.LoopID && !work.Ready && !work.Examining && work.Examiner == nil
			if !ev.OwnerDead(work.Owner) && !priorSession {
				continue
			}
			if ev.Live[id] || (!work.Examining && priorSession && ev.Unlaunched[id]) {
				continue
			}
			add(work.Decision.ItemID, id, nodeID, work.Decision.LaneID, "")
			for _, p := range work.Decision.Parallel {
				if p.RunRequest != nil && p.RunRequest.RunID != "" && !ev.Live[p.RunRequest.RunID] {
					add(work.Decision.ItemID, p.RunRequest.RunID, p.RunRequest.NodeID, work.Decision.LaneID, "")
				}
			}
		}
		for _, stale := range ev.StaleLeases {
			add("", stale.RunID, "", stale.LaneID, "")
		}
		for _, cand := range ev.BlockedDeadRuns {
			add(cand.ItemID, cand.RunID, cand.NodeID, cand.LaneID, "")
		}
		for _, cand := range ev.OrphanedTriageRuns {
			add(cand.ItemID, cand.RunID, "", cand.LaneID, "")
		}
		for _, cand := range ev.OrphanedReadOnlyRuns {
			add(cand.ItemID, cand.RunID, "", cand.LaneID, "")
		}
		for _, cand := range ev.DeadPIDRuns {
			add(cand.ItemID, cand.RunID, cand.NodeID, cand.LaneID, "")
		}
		rows, err := r.Query(`SELECT lane_id, COALESCE(run_id, '') FROM lanes WHERE state = 'leased' AND leased_until IS NOT NULL AND leased_until <= ?`, at.UTC().UnixMilli())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var laneID, runID string
			if err := rows.Scan(&laneID, &runID); err != nil {
				return err
			}
			add("", runID, "", laneID, "")
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	if len(alreadyFailed) == 0 && len(candidates) == 0 {
		return nil
	}
	failed := map[string]bool{}
	for id := range alreadyFailed {
		failed[id] = true
	}
	for _, c := range candidates {
		if failed[c.RunID] {
			continue
		}
		if err := l.ensureRunReleased(ctx, c); err != nil {
			failed[c.RunID] = true
		}
	}
	if len(failed) > 0 {
		ev.ReleaseFailed = failed
	}
	return nil
}

func (l *Loop) expiredLeaseUsage(ctx context.Context, s *store.Store, at time.Time) (map[string]*run.Usage, error) {
	usage := map[string]*run.Usage{}
	var candidates [][2]string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT lane_id, COALESCE(run_id, '') FROM lanes WHERE state = 'leased' AND leased_until IS NOT NULL AND leased_until <= ?`, at.UTC().UnixMilli())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var pair [2]string
			if err := rows.Scan(&pair[0], &pair[1]); err != nil {
				return err
			}
			if pair[1] != "" {
				candidates = append(candidates, pair)
			}
		}
		return rows.Err()
	}); err != nil {
		return nil, err
	}
	for _, pair := range candidates {
		found, err := l.partialUsageForRun(pair[0], pair[1])
		if err != nil {
			// A log that cannot be read must not keep an expired lane stranded.
			// It remains an unreported-spend run, while the lane reap proceeds.
			l.reportf("loop: reading partial usage for %s: %v\n", pair[1], err)
			continue
		}
		if found != nil {
			usage[pair[1]] = found
		}
	}
	return usage, nil
}

func reapAllowedExpiredLeases(ctx context.Context, tx *store.Tx, at time.Time, releaseFailed map[string]bool, partialUsage map[string]*run.Usage) ([]run.Release, error) {
	if len(releaseFailed) == 0 {
		return run.ReapExpiredLeasesWithUsage(ctx, tx, at, partialUsage)
	}
	rows, err := tx.Reader().Query(`SELECT lane_id, COALESCE(run_id, '') FROM lanes WHERE state = 'leased' AND leased_until IS NOT NULL AND leased_until <= ?`, at.UTC().UnixMilli())
	if err != nil {
		return nil, err
	}
	type expiredLane struct{ laneID, runID string }
	var expired []expiredLane
	for rows.Next() {
		var el expiredLane
		if err := rows.Scan(&el.laneID, &el.runID); err != nil {
			rows.Close()
			return nil, err
		}
		expired = append(expired, el)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	var releases []run.Release
	for _, el := range expired {
		if el.runID != "" && releaseFailed[el.runID] {
			continue
		}
		rel, err := run.ReleaseLaneInTxWithUsage(ctx, tx, el.laneID, run.ReasonLeaseExpired, at, partialUsage[el.runID])
		if err != nil {
			return nil, err
		}
		releases = append(releases, rel)
	}
	return releases, nil
}

// startStartupHousekeeping launches startup-only cleanup without holding the first
// dispatch barrier. The returned function cancels and joins the worker on shutdown.
func startStartupTask(parent context.Context, task func(context.Context)) func() {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		task(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}

func (l *Loop) startStartupHousekeeping(parent context.Context) func() {
	return startStartupTask(parent, func(ctx context.Context) {
		if _, err := l.startupWorktreeSelfCleanup(ctx); err != nil && ctx.Err() == nil {
			l.reportf("loop: startup worktree self-cleanup failed: %v\n", err)
		}
		if ctx.Err() != nil {
			return
		}
		if len(os.Args) == 0 || !strings.HasSuffix(os.Args[0], ".test") {
			if err := sweepStaleTmpDirs("/tmp"); err != nil && ctx.Err() == nil {
				l.reportf("loop: tmp sweep: %v\n", err)
			}
		}
		if ctx.Err() == nil && !l.nonLanding {
			l.reportRefSweepFailure(l.pruneRunRefs(ctx))
		}
	})
}

type startupWorktreeCleanupStats struct {
	RemovedTerminal  int
	RemovedCleanIdle int
	KeptActive       int
	KeptDirty        int
}

// startupWorktreeSelfCleanup runs during loop startup reconciliation (after
// dead-run reclamation so active/live runs are known). It sweeps
// <lane-root>/<item>/worktree (skipping dot-prefixed directories such as
// .rolling, .replay, .revert, .disable, .live, pool/desk lanes, and any
// currently active/running item):
//   - Terminal items (landed, closed, resolved-elsewhere, superseded, or absent
//     from the store): removed via `git worktree remove --force` (fallback
//     os.RemoveAll if already unregistered).
//   - Non-active idle items (in-queue, blocked, etc.): checked with
//     `git status --porcelain`; if git-clean, removed via `git worktree remove
//     --force` (preserving branch refs / commit pins in .git). Dirty worktrees
//     (or worktrees whose status cannot be checked) are left untouched so zero
//     uncommitted WIP is lost.
//   - Runs `git worktree prune` once at the end if any worktree was removed.
func (l *Loop) startupWorktreeSelfCleanup(ctx context.Context) (startupWorktreeCleanupStats, error) {
	var stats startupWorktreeCleanupStats
	if l.nonLanding || l.cfg.LaneRoot == "" || l.cfg.Root == "" || l.cfg.Store == "" {
		return stats, nil
	}

	l.endedLaneMu.Lock()
	defer l.endedLaneMu.Unlock()

	type candidate struct {
		itemID     string
		laneDir    string
		worktree   string
		hasWT      bool
		hasScratch bool
	}
	var candidates []candidate
	seenDirs := map[string]bool{}
	addCandidate := func(itemID, laneDir string) {
		cleanDir := filepath.Clean(laneDir)
		if seenDirs[cleanDir] {
			return
		}
		wt := filepath.Join(laneDir, WorktreeDir)
		hasWT := false
		if info, statErr := os.Stat(wt); statErr == nil && info.IsDir() {
			hasWT = true
		} else if linfo, lerr := os.Lstat(wt); lerr == nil && linfo.Mode()&os.ModeSymlink != 0 {
			hasWT = true
		}
		scratchPath := filepath.Join(laneDir, "scratch")
		_, scratchErr := os.Stat(scratchPath)
		hasScratch := scratchErr == nil
		if !hasWT && !hasScratch {
			return
		}
		seenDirs[cleanDir] = true
		candidates = append(candidates, candidate{
			itemID:     itemID,
			laneDir:    laneDir,
			worktree:   wt,
			hasWT:      hasWT,
			hasScratch: hasScratch,
		})
	}
	indexed, err := lanepool.ListLaneDirs(ctx, l.cfg.Store, l.cfg.LaneRoot)
	if err != nil {
		return stats, err
	}
	for _, entry := range indexed {
		if !drainmodel.IsPoolLaneName(entry.LaneID) {
			addCandidate(entry.ItemID, entry.Path)
		}
	}
	// Enumerate l.cfg.LaneRoot as well as extra roots once at startup so
	// NOT_IN_DB orphan directories are swept even after one-time backfill.
	scanRoots := append([]string{l.cfg.LaneRoot}, lanepool.CollectLaneRoots(l.cfg.Root, "")...)
	seenRoots := map[string]bool{}
	for _, laneRoot := range scanRoots {
		if laneRoot == "" {
			continue
		}
		cleanRoot := filepath.Clean(laneRoot)
		if seenRoots[cleanRoot] {
			continue
		}
		seenRoots[cleanRoot] = true
		entries, err := os.ReadDir(laneRoot)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return stats, err
		}
		for _, entry := range entries {
			if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") || drainmodel.IsPoolLaneName(entry.Name()) {
				continue
			}
			addCandidate(entry.Name(), filepath.Join(laneRoot, entry.Name()))
		}
	}
	if len(candidates) == 0 {
		return stats, nil
	}

	inUse := map[string]bool{}
	activeRunIDs := map[string]bool{}
	l.mu.Lock()
	for lane, n := range l.stagingLanes {
		if n > 0 {
			inUse[lane] = true
		}
	}
	for id := range l.active {
		activeRunIDs[id] = true
	}
	for id := range l.activeBrackets {
		activeRunIDs[id] = true
	}
	for itemID, runID := range l.activeItems {
		if runID != "" {
			inUse[itemID] = true
			activeRunIDs[runID] = true
		}
	}
	for itemID, n := range l.stageLaunch.Stage.Items {
		if n > 0 {
			inUse[itemID] = true
		}
	}
	for itemID, n := range l.stageLaunch.Launch.Items {
		if n > 0 {
			inUse[itemID] = true
		}
	}
	for id := range l.stageLaunch.Stage.Runs {
		activeRunIDs[id] = true
	}
	for id := range l.stageLaunch.Launch.Runs {
		activeRunIDs[id] = true
	}
	for id := range l.examiningRuns {
		activeRunIDs[id] = true
	}
	for itemID, n := range l.examiningItems {
		if n > 0 {
			inUse[itemID] = true
		}
	}
	for id := range l.gateLand.Gate.Runs {
		activeRunIDs[id] = true
	}
	for itemID, n := range l.gateLand.Gate.Items {
		if n > 0 {
			inUse[itemID] = true
		}
	}
	for id := range l.gateLand.Land.Runs {
		activeRunIDs[id] = true
	}
	for itemID, n := range l.gateLand.Land.Items {
		if n > 0 {
			inUse[itemID] = true
		}
	}
	l.mu.Unlock()

	hasLiveProcess := l.liveChildProcessChecker()
	for _, c := range candidates {
		if l.hasLaneCondition(c.itemID, ReasonLaneChildren) || hasLiveProcess(c.laneDir) {
			inUse[c.itemID] = true
		}
	}

	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return stats, err
	}
	terminalItems := map[string]bool{}
	heldItems := map[string]bool{}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		leasedRunIDs := map[string]bool{}
		hasRetention := false
		if prRows, prErr := r.Query(`PRAGMA table_info(lanes)`); prErr == nil {
			for prRows.Next() {
				var cid, notnull, pk int
				var name, ctype string
				var dflt sql.NullString
				if prRows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk) == nil && name == "retention_state" {
					hasRetention = true
				}
			}
			prRows.Close()
		}
		laneQuery := `SELECT lane_id, COALESCE(run_id, '') FROM lanes WHERE state != 'idle' OR COALESCE(run_id, '') != ''`
		if hasRetention {
			laneQuery = `SELECT lane_id, COALESCE(run_id, '') FROM lanes WHERE state != 'idle' OR COALESCE(retention_state, 'free') != 'free' OR COALESCE(run_id, '') != ''`
		}
		rows, err := l.queryEndedLaneRows(r, laneQuery)
		if err != nil {
			return err
		}
		for rows.Next() {
			var lane, runID string
			if err := rows.Scan(&lane, &runID); err != nil {
				rows.Close()
				return err
			}
			inUse[lane] = true
			if runID != "" {
				leasedRunIDs[runID] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		var holdsTable string
		if err := r.QueryRow(`SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'holds'`).Scan(&holdsTable); err == nil && holdsTable == "holds" {
			hRows, err := l.queryEndedLaneRows(r, `SELECT DISTINCT item_id FROM holds WHERE state = 'active'`)
			if err != nil {
				return err
			}
			for hRows.Next() {
				var itemID string
				if err := hRows.Scan(&itemID); err != nil {
					hRows.Close()
					return err
				}
				if itemID != "" {
					heldItems[itemID] = true
				}
			}
			if err := hRows.Err(); err != nil {
				hRows.Close()
				return err
			}
			hRows.Close()
		}

		works, _, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		for _, w := range works {
			if !w.Done && !w.LaneReleased && w.Decision.LaneID != "" {
				inUse[w.Decision.LaneID] = true
			}
			if !w.Done && w.Decision.ItemID != "" {
				inUse[w.Decision.ItemID] = true
			}
			if !w.Done && w.Decision.RunRequest != nil && w.Decision.RunRequest.RunID != "" {
				activeRunIDs[w.Decision.RunRequest.RunID] = true
			}
		}

		roRows, err := l.queryEndedLaneRows(r, `SELECT item_id, COALESCE(run_id, '') FROM read_only_runs WHERE settled = 0`)
		if err != nil {
			return err
		}
		for roRows.Next() {
			var id, runID string
			if err := roRows.Scan(&id, &runID); err != nil {
				roRows.Close()
				return err
			}
			inUse[id] = true
			if runID != "" {
				activeRunIDs[runID] = true
			}
		}
		if err := roRows.Err(); err != nil {
			roRows.Close()
			return err
		}
		roRows.Close()

		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		hasKind, _ := hasItemsKindColumn(r)

		for _, c := range candidates {
			if !inUse[c.itemID] {
				live, liveErr := itemHasLiveOrInterruptedNode(r, c.itemID, leasedRunIDs, activeRunIDs)
				if liveErr != nil {
					return liveErr
				}
				if live {
					inUse[c.itemID] = true
				}
			}
			var state, kind string
			var itemErr error
			if hasKind {
				itemErr = l.queryEndedLaneRow(r, `SELECT state, COALESCE(kind, '') FROM items WHERE item_id = ?`, c.itemID).Scan(&state, &kind)
			} else {
				itemErr = l.queryEndedLaneRow(r, `SELECT state FROM items WHERE item_id = ?`, c.itemID).Scan(&state)
			}
			if errors.Is(itemErr, sql.ErrNoRows) {
				terminalItems[c.itemID] = true
				continue
			}
			if itemErr != nil {
				return itemErr
			}
			if isTerminalItemState(declared.Parsed, kind, state) {
				terminalItems[c.itemID] = true
			}
		}
		return nil
	})
	s.Close()
	if err != nil {
		return stats, err
	}

	var sweepErr error
	for _, c := range candidates {
		if ctx.Err() != nil {
			break
		}
		if inUse[c.itemID] {
			stats.KeptActive++
			continue
		}
		unlockStage, acquired, lockErr := stagelaunch.AcquireStageLock(c.worktree)
		if lockErr != nil || !acquired {
			stats.KeptActive++
			continue
		}
		if terminalItems[c.itemID] {
			if c.hasWT {
				rmErr := l.removeStartupWorktree(ctx, c.worktree)
				if rmErr != nil {
					unlockStage()
					sweepErr = errors.Join(sweepErr, fmt.Errorf("remove terminal worktree %s: %w", c.itemID, rmErr))
					continue
				}
				stats.RemovedTerminal++
			}
			if c.hasScratch {
				scratchPath := filepath.Join(c.laneDir, "scratch")
				if presErr := preserveLaneScratchFiles(l.cfg.Root, scratchPath); presErr != nil {
					sweepErr = errors.Join(sweepErr, fmt.Errorf("preserve terminal scratch %s: %w", c.itemID, presErr))
				} else if rmErr := l.removeEndedDir(scratchPath); rmErr != nil {
					sweepErr = errors.Join(sweepErr, fmt.Errorf("remove terminal scratch %s: %w", c.itemID, rmErr))
				}
			}
			unlockStage()
			continue
		}
		if !c.hasWT {
			unlockStage()
			continue
		}
		status, statusErr := l.git(ctx, c.worktree, "--no-optional-locks", "status", "--porcelain")
		if statusErr != nil || strings.TrimSpace(status) != "" {
			unlockStage()
			stats.KeptDirty++
			continue
		}
		if heldItems[c.itemID] {
			unlockStage()
			stats.KeptActive++
			continue
		}
		rmErr := l.removeStartupWorktree(ctx, c.worktree)
		unlockStage()
		if rmErr != nil {
			sweepErr = errors.Join(sweepErr, fmt.Errorf("remove clean idle worktree %s: %w", c.itemID, rmErr))
			continue
		}
		stats.RemovedCleanIdle++
	}

	if stats.RemovedTerminal > 0 || stats.RemovedCleanIdle > 0 {
		if pruneErr := withWorktreeRegistryLock(ctx, l.cfg.Root, func() error {
			_, err := l.git(ctx, l.cfg.Root, "worktree", "prune")
			return err
		}); pruneErr != nil {
			sweepErr = errors.Join(sweepErr, fmt.Errorf("git worktree prune: %w", pruneErr))
		}
	}

	if l.cfg.Report != nil && (stats.RemovedTerminal > 0 || stats.RemovedCleanIdle > 0 || stats.KeptActive > 0 || stats.KeptDirty > 0) {
		l.reportf("loop: startup worktree self-cleanup: removed %d terminal, %d clean idle (kept %d active, %d dirty)\n",
			stats.RemovedTerminal, stats.RemovedCleanIdle, stats.KeptActive, stats.KeptDirty)
	}
	return stats, sweepErr
}

func (l *Loop) removeStartupWorktree(ctx context.Context, worktree string) error {
	if l.cfg.RemoveEndedDir != nil {
		if err := l.cfg.RemoveEndedDir(worktree); err != nil {
			return err
		}
	}
	if info, err := os.Lstat(worktree); err == nil && info.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(worktree); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("removing symlink %s: %w", worktree, err)
		}
		return nil
	}
	var batch string
	err := withWorktreeRegistryLock(ctx, l.cfg.Root, func() error {
		if err := releaseAbandonedRegistration(ctx, l.cfg.Root, worktree); err != nil {
			return err
		}
		var err error
		batch, err = scratchclean.StageRemoval(l.cfg.LaneRoot, worktree)
		if errors.Is(err, syscall.EXDEV) {
			if _, gitErr := l.git(ctx, l.cfg.Root, "worktree", "remove", "--force", worktree); gitErr != nil {
				if rmErr := scratchclean.RemoveAllForce(worktree); rmErr != nil {
					return fmt.Errorf("git worktree remove: %v; remove dir: %w", gitErr, rmErr)
				}
			}
			batch, err = "", nil
		}
		return err
	})
	if err != nil {
		if batch != "" {
			return errors.Join(err, l.finishStagedRemoval(l.cfg.LaneRoot, batch))
		}
		return err
	}
	return l.finishStagedRemoval(l.cfg.LaneRoot, batch)
}

// protectAttemptScratchRuns adds scratch-producing predecessors of unfinished attempts and
// runs with active obstacle holds to activeRuns. It keeps every scratch collector on the same
// protection rule, not only the idle-worktree collector that already calls
// protectUnfinishedAttemptRunsIn.
func (l *Loop) protectAttemptScratchRuns(ctx context.Context, activeRuns map[string]bool) error {
	if l.cfg.Store == "" {
		return nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.ReadTx(ctx, func(r *store.Reader) error {
		works, byRun, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		_, err = protectUnfinishedAttemptRunsIn(r, l, declared.Parsed, works, byRun, activeRuns, nil, nil)
		return err
	})
}

// unfinishedAttempt collects one non-terminal item's current unfinished attempt (D-WBE6): its
// attempt number, the run IDs that anchor it, and the lanes that may hold its scratch.
type unfinishedAttempt struct {
	attempt int
	seeds   []string
	lanes   []string
}

// protectUnfinishedAttemptRunsIn implements D-WBE6 and obstacle evidence retention. For every
// non-terminal item whose current attempt is unfinished (an unfinished pending work, a live or
// interrupted node run, an active or leased run, an unsettled drain.candidate, or an active
// obstacle hold), it adds that attempt's runs to activeRunIDs: the anchoring runs and their
// transitive parent or answer ancestors, every node run of the attempt, and lane scratch whose run
// belongs to the attempt. Ended scratch of earlier attempts is not touched. It returns the
// protected item IDs and, when inUse is non-nil, marks them in inUse.
func protectUnfinishedAttemptRunsIn(r *store.Reader, l *Loop, declared definition.Definition, works, byRun map[string]*pendingWork, activeRunIDs map[string]bool, scratch map[string][]poolScratchEntry, inUse map[string]bool) (map[string]bool, error) {
	attempts := map[string]*unfinishedAttempt{}
	note := func(itemID, runID string, attempt int) {
		if itemID == "" {
			return
		}
		a := attempts[itemID]
		if a == nil {
			a = &unfinishedAttempt{}
			attempts[itemID] = a
		}
		if attempt > a.attempt {
			a.attempt = attempt
		}
		if runID != "" {
			a.seeds = append(a.seeds, runID)
		}
	}
	for _, w := range works {
		if w.Done || w.Decision.ItemID == "" {
			continue
		}
		itemID := w.Decision.ItemID
		note(itemID, w.ParentRunID, w.Decision.Attempt)
		note(itemID, w.Decision.AnswerRunID, 0)
		if w.Decision.RunRequest != nil {
			note(itemID, w.Decision.RunRequest.RunID, 0)
		}
		if a := attempts[itemID]; a != nil && w.Decision.LaneID != "" {
			a.lanes = append(a.lanes, w.Decision.LaneID)
		}
	}

	hasNodeRuns, err := tableExists(r, "node_runs")
	if err != nil {
		return nil, err
	}
	if hasNodeRuns {
		rows, err := l.queryEndedLaneRows(r, `SELECT item_id, attempt, run_id FROM node_runs WHERE outcome IN ('', 'running', 'interrupted')`)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var itemID, runID string
			var attempt int
			if err := rows.Scan(&itemID, &attempt, &runID); err != nil {
				rows.Close()
				return nil, err
			}
			note(itemID, runID, attempt)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}

	holds, _, err := obstacles.Read(r)
	if err != nil {
		return nil, err
	}
	for itemID, hold := range holds {
		if hold.RunID != "" {
			note(itemID, hold.RunID, drainmodel.AttemptFromRunID(itemID, hold.RunID))
		}
	}

	for runID := range activeRunIDs {
		var itemID string
		if err := l.queryEndedLaneRow(r, `SELECT COALESCE(item_id, '') FROM runs WHERE run_id = ?`, runID).Scan(&itemID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return nil, err
		}
		if itemID != "" {
			note(itemID, runID, drainmodel.AttemptFromRunID(itemID, runID))
		}
	}

	// A candidate is unsettled when its ready event is not followed by a prepared, retired, or
	// carried event. Unsettled candidates keep their item's attempt protected until judged.
	readySeqs, err := gateland.ReadCandidateReadySeqs(r, candidateReadyKind)
	if err != nil {
		return nil, err
	}
	settledSeqs, err := gateland.ReadCandidateReadySeqs(r, candidatePreparedKind, candidateRetirementKind, candidateCarriedKind)
	if err != nil {
		return nil, err
	}
	for runID, readySeq := range readySeqs {
		if settled, ok := settledSeqs[runID]; ok && settled > readySeq {
			continue
		}
		var itemID string
		if err := l.queryEndedLaneRow(r, `SELECT COALESCE(item_id, '') FROM runs WHERE run_id = ?`, runID).Scan(&itemID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return nil, err
		}
		note(itemID, runID, drainmodel.AttemptFromRunID(itemID, runID))
	}

	protected := map[string]bool{}
	for itemID, a := range attempts {
		state, kind, err := readItemStateAndKind(r, itemID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if isTerminalItemState(declared, kind, state) {
			continue
		}
		attempt := a.attempt
		if attempt <= 0 {
			for _, id := range a.seeds {
				attempt = max(attempt, drainmodel.AttemptFromRunID(itemID, id))
			}
		}
		// Close over predecessor links: parent and answer runs of the same attempt.
		visit := append([]string(nil), a.seeds...)
		seen := map[string]bool{}
		for len(visit) > 0 {
			id := visit[len(visit)-1]
			visit = visit[:len(visit)-1]
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			activeRunIDs[id] = true
			if w := byRun[id]; w != nil {
				visit = append(visit, w.ParentRunID)
				if w.Decision.AnswerRunID != "" {
					visit = append(visit, w.Decision.AnswerRunID)
				}
			}
		}
		if attempt > 0 {
			if hasNodeRuns {
				nodeRows, err := l.queryEndedLaneRows(r, `SELECT run_id FROM node_runs WHERE item_id = ? AND attempt = ?`, itemID, attempt)
				if err != nil {
					return nil, err
				}
				for nodeRows.Next() {
					var runID string
					if err := nodeRows.Scan(&runID); err != nil {
						nodeRows.Close()
						return nil, err
					}
					activeRunIDs[runID] = true
				}
				if err := nodeRows.Err(); err != nil {
					nodeRows.Close()
					return nil, err
				}
				nodeRows.Close()
			}
			for _, lane := range append([]string{itemID}, a.lanes...) {
				for _, ps := range scratch[lane] {
					if drainmodel.AttemptFromRunID(itemID, ps.runID) == attempt {
						activeRunIDs[ps.runID] = true
					}
				}
			}
		}
		protected[itemID] = true
		if inUse != nil {
			inUse[itemID] = true
		}
	}
	return protected, nil
}

// storeInUse carries the store-backed in_use classification (D-WBE5) between
// readStoreInUse and its callers. The caller owns the maps and readStoreInUse adds to them;
// the remaining fields are outputs the caller reads after the call.
type storeInUse struct {
	inUse                   map[string]bool
	activeRunIDs            map[string]bool
	activeSplitClosingLanes map[string]bool
	leasedRunIDs            map[string]bool
	busyItems               map[string]bool
	preservedLanes          map[string]bool

	works                 map[string]*pendingWork
	byRun                 map[string]*pendingWork
	faults                map[string]ItemFault
	declaredDef           definition.Definition
	activeWorks           map[string]*pendingWork
	abandonedPendingItems map[string]bool
}

// readStoreInUse marks, from one store snapshot, every lane and item that the store alone says
// holds a worktree in use: leased lanes, pending work, active preserve holds on non-terminal items
// (stale holds on terminal or removed items are ignored), active split-closing lanes, unsettled
// read-only runs, non-terminal quota pauses, and the scratch of an item's unfinished attempt.
// Both collectIdleWorktrees and ReadStoreInUse (tillr-drain why) call it so they agree on in_use.
// Loop runtime state is not read here; collectIdleWorktrees layers it on top.
func (l *Loop) readStoreInUse(r *store.Reader, st *storeInUse, itemScratchByLane map[string][]poolScratchEntry) error {
	inUse, activeRunIDs, activeSplitClosingLanes := st.inUse, st.activeRunIDs, st.activeSplitClosingLanes
	leasedRunIDs, busyItems, preservedLanes := st.leasedRunIDs, st.busyItems, st.preservedLanes
	var works, byRun map[string]*pendingWork
	var faults map[string]ItemFault
	var declaredDef definition.Definition
	var err error
	rows, err := l.queryEndedLaneRows(r, `SELECT lane_id, COALESCE(run_id, '') FROM lanes WHERE state = 'leased'`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var lane, runID string
		if err := rows.Scan(&lane, &runID); err != nil {
			rows.Close()
			return err
		}
		inUse[lane] = true
		if runID != "" {
			leasedRunIDs[runID] = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	works, byRun, err = readPendingHistory(r)
	if err != nil {
		return err
	}
	declared, err := definition.ForReader(r)
	if err != nil {
		return err
	}
	declaredDef = declared.Parsed
	if faults, err = ReadItemFaults(r); err != nil {
		return err
	}
	activeWorks, abandonedPendingItems, err := activePendingWorkForCollection(r, works, faults)
	if err != nil {
		return err
	}
	for _, w := range activeWorks {
		if !w.LaneReleased && w.Decision.LaneID != "" {
			inUse[w.Decision.LaneID] = true
		}
		if w.Decision.ItemID != "" {
			busyItems[w.Decision.ItemID] = true
			inUse[w.Decision.ItemID] = true
		}
		if w.Decision.RunRequest != nil && w.Decision.RunRequest.RunID != "" {
			activeRunIDs[w.Decision.RunRequest.RunID] = true
		}
	}

	terminalItem := func(itemID string) (bool, error) {
		state, kind, err := readItemStateAndKind(r, itemID)
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		return isTerminalItemState(declaredDef, kind, state), err
	}
	for itemID, f := range faults {
		if !lanepool.IsPreserveHoldReason(f.Reason) {
			continue
		}
		if terminal, err := terminalItem(itemID); err != nil {
			return err
		} else if terminal {
			continue
		}
		busyItems[itemID] = true
		preservedLanes[itemID] = true
		inUse[itemID] = true
		if f.LaneID != "" {
			preservedLanes[f.LaneID] = true
			inUse[f.LaneID] = true
		}
	}

	decisionRows, err := l.queryEndedLaneRows(r, `SELECT e.object_id, e.payload FROM events e WHERE e.kind = ? AND e.object_type = 'item' AND e.seq = (SELECT MAX(latest.seq) FROM events latest WHERE latest.kind = e.kind AND latest.object_type = e.object_type AND latest.object_id = e.object_id)`, DecisionKind)
	if err != nil {
		return err
	}
	for decisionRows.Next() {
		var itemID string
		var payload []byte
		if err := decisionRows.Scan(&itemID, &payload); err != nil {
			decisionRows.Close()
			return err
		}
		var dec Decision
		if err := json.Unmarshal(payload, &dec); err != nil || dec.Action != ActionHold || !lanepool.IsPreserveHoldReason(dec.Reason) {
			continue
		}
		if terminal, err := terminalItem(itemID); err != nil {
			decisionRows.Close()
			return err
		} else if terminal {
			continue
		}
		preservedLanes[itemID] = true
		inUse[itemID] = true
		if dec.LaneID != "" {
			preservedLanes[dec.LaneID] = true
			inUse[dec.LaneID] = true
		}
	}
	if err := decisionRows.Err(); err != nil {
		decisionRows.Close()
		return err
	}
	decisionRows.Close()

	runningSplitLanes, err := splitclosing.RunningLanes(r)
	if err != nil {
		return err
	}
	for laneID := range runningSplitLanes {
		activeSplitClosingLanes[laneID] = true
		inUse[laneID] = true
	}

	roRows, err := l.queryEndedLaneRows(r, `SELECT item_id, COALESCE(run_id, '') FROM read_only_runs WHERE settled = 0`)
	if err != nil {
		return err
	}
	for roRows.Next() {
		var id, runID string
		if err := roRows.Scan(&id, &runID); err != nil {
			roRows.Close()
			return err
		}
		busyItems[id] = true
		inUse[id] = true
		if runID != "" {
			activeRunIDs[runID] = true
		}
	}
	if err := roRows.Err(); err != nil {
		roRows.Close()
		return err
	}
	roRows.Close()

	qpRows, err := l.queryEndedLaneRows(r, `SELECT qp.item_id, COALESCE(i.state, '') FROM quota_pauses qp LEFT JOIN items i ON i.item_id = qp.item_id`)
	if err != nil {
		return err
	}
	for qpRows.Next() {
		var id, state string
		if err := qpRows.Scan(&id, &state); err != nil {
			qpRows.Close()
			return err
		}
		if state == "" || declaredDef.IsFinished(state) || drainmodel.IsStaticTerminalState(state) {
			continue
		}
		busyItems[id] = true
		inUse[id] = true
	}
	if err := qpRows.Err(); err != nil {
		qpRows.Close()
		return err
	}
	qpRows.Close()

	if _, err := protectUnfinishedAttemptRunsIn(r, l, declaredDef, activeWorks, byRun, activeRunIDs, itemScratchByLane, inUse); err != nil {
		return err
	}
	st.works, st.byRun, st.faults, st.declaredDef = works, byRun, faults, declaredDef
	st.activeWorks, st.abandonedPendingItems = activeWorks, abandonedPendingItems
	return nil
}

// ReadStoreInUse returns the store-backed in_use classification for the lanes in laneIDs under
// laneRoot, read from the caller's snapshot r. It is the same classification collectIdleWorktrees
// starts from (readStoreInUse), plus the item-lane rule that a live or interrupted node, or pending
// between-node work on a non-terminal item, holds that lane's worktree. Loop runtime state and live
// child processes are not visible here, so a caller without a running loop gets only the store view.
func ReadStoreInUse(r *store.Reader, laneRoot string, laneIDs []string) (map[string]bool, error) {
	l := &Loop{cfg: LoopConfig{LaneRoot: laneRoot}}
	st := &storeInUse{
		inUse:                   map[string]bool{},
		activeRunIDs:            map[string]bool{},
		activeSplitClosingLanes: map[string]bool{},
		leasedRunIDs:            map[string]bool{},
		busyItems:               map[string]bool{},
		preservedLanes:          map[string]bool{},
	}
	scratch := map[string][]poolScratchEntry{}
	for _, laneID := range laneIDs {
		if !drainmodel.IsPoolLaneName(laneID) {
			scratch[laneID] = l.scanItemScratchEntries(laneID)
		}
	}
	if err := l.readStoreInUse(r, st, scratch); err != nil {
		return nil, err
	}
	for _, laneID := range laneIDs {
		if drainmodel.IsPoolLaneName(laneID) || st.inUse[laneID] {
			continue
		}
		if !st.busyItems[laneID] {
			live, err := itemHasLiveOrInterruptedNode(r, laneID, st.leasedRunIDs, st.activeRunIDs)
			if err != nil {
				return nil, err
			}
			if live {
				st.inUse[laneID] = true
				continue
			}
		}
		var state, waitingOn, kind string
		hasKind, err := hasItemsKindColumn(r)
		if err != nil {
			return nil, err
		}
		if hasKind {
			err = r.QueryRow(`SELECT state, COALESCE(waiting_on, ''), COALESCE(kind, '') FROM items WHERE item_id = ?`, laneID).Scan(&state, &waitingOn, &kind)
		} else {
			err = r.QueryRow(`SELECT state, COALESCE(waiting_on, '') FROM items WHERE item_id = ?`, laneID).Scan(&state, &waitingOn)
		}
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		terminal := isTerminalItemState(st.declaredDef, kind, state)
		if terminal {
			continue
		}
		if l.hasPendingBetweenNodeWork(r, laneID, laneID, st.activeWorks, st.byRun, st.faults) {
			st.inUse[laneID] = true
			continue
		}
		waitReason := l.classifyItemWaitForCollection(r, laneID, state, waitingOn, st.declaredDef, st.faults)
		endedPending := waitReason == "" && st.abandonedPendingItems[laneID]
		if storeItemLaneReady(state, waitReason, endedPending) {
			st.inUse[laneID] = true
		}
	}
	return st.inUse, nil
}

// storeItemLaneReady reports whether an item lane's store state makes it ready to run, so its
// worktree is in use: the item is in the queue, nothing waits on it, and its pending work did not
// end in a run. collectIdleWorktrees and ReadStoreInUse both apply this rule.
func storeItemLaneReady(state, waitReason string, endedPending bool) bool {
	return state == StateInQueue && waitReason == "" && !endedPending
}
