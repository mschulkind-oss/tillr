package dirgc

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mschulkind-oss/tillr/subprocenv"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/lanelock"
	"github.com/mschulkind-oss/tillr-drain/internal/scratchclean"
	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// DefaultRetainAge is the default retention window for expired terminal
	// lane directories and terminal .tillr/loop/run-* directories.
	DefaultRetainAge = 7 * 24 * time.Hour
	// DefaultMaxLoopRuns is the default upper bound on retained terminal
	// .tillr/loop/run-* directories.
	DefaultMaxLoopRuns = 200
	// DefaultMaxLoopBytes is the default total byte cap on retained terminal
	// .tillr/loop/run-* directories (512 MiB).
	DefaultMaxLoopBytes int64 = 512 << 20
	// DefaultPeriodicInterval bounds retries of incomplete periodic retention
	// passes and sets the sweep cadence while there is in-flight work.
	DefaultPeriodicInterval = time.Hour
	// DefaultPeriodicMaxItems bounds how many directories a single periodic
	// background GC pass will unlink so large backlogs drain incrementally.
	DefaultPeriodicMaxItems = 200

	gitStatusTimeout = 15 * time.Second
)

// Options configures one retention/GC pass over a repository's .tillr/ tree.
type Options struct {
	Root                               string
	Store                              string
	LaneRoot                           string
	LoopDir                            string
	RetainAge                          time.Duration
	RetainAgeSet                       bool
	MaxLoopRuns                        int
	MaxLoopRunsSet                     bool
	MaxLoopBytes                       int64
	MaxLoopBytesSet                    bool
	MaxLaneScratchRuns                 int
	MaxLaneScratchRunsSet              bool
	MaxScratchBytes                    int64
	MaxScratchBytesSet                 bool
	CacheDirs                          []CacheDirBudget
	CacheHome                          string
	IncludeDefaultCacheDirs            bool
	ShardScanRoots                     []string
	IncludeDefaultShardRoots           bool
	ShardMaxAge                        time.Duration
	ShardMaxAgeSet                     bool
	ShardMaxBytes                      int64
	ShardMaxBytesSet                   bool
	MaxItemsPerPass                    int
	WorktreeDiskBudgetBytes            int64
	WorktreePreservePaths              []string
	TrunkRef                           string
	RollScanRoots                      []string
	IncludeDefaultRollRoots            bool
	RollMaxAge                         time.Duration
	RollMaxAgeSet                      bool
	RollMaxBytes                       int64
	RollMaxBytesSet                    bool
	DurableWorktreeRoots               []string
	IncludeDefaultDurableWorktreeRoots bool
	DurableWorktreeMaxAge              time.Duration
	DurableWorktreeMaxAgeSet           bool
	DurableWorktreeMaxCount            int
	DurableWorktreeMaxCountSet         bool
	DurableWorktreeMaxBytes            int64
	DurableWorktreeMaxBytesSet         bool
	DryRun                             bool
	Now                                time.Time
	ActiveLanes                        map[string]bool
	ActiveRuns                         map[string]bool
	HasLiveProcess                     func(path string) bool
	GitEnv                             []string
	AsyncRemove                        func(trashRoot, batchDir string)
	// The drain owns worktree collection for known items in its configured LaneRoot.
	SkipKnownItemWorktrees bool
	decodeProofEvent       func(map[string]bool, []byte) error
}

// Entry records one inspected directory that was pruned (or would be pruned in
// dry-run mode) or skipped.
type Entry struct {
	Kind    string    `json:"kind"`
	Name    string    `json:"name"`
	Path    string    `json:"path"`
	Reason  string    `json:"reason"`
	Bytes   int64     `json:"bytes,omitempty"`
	ModTime time.Time `json:"mod_time,omitempty"`
}

// Report summarizes one retention/GC pass.
type Report struct {
	NextExpiry             time.Time `json:"-"`
	DryRun                 bool      `json:"dry_run"`
	RetainAge              string    `json:"retain_age"`
	MaxLoopRuns            int       `json:"max_loop_runs"`
	MaxLoopBytes           int64     `json:"max_loop_bytes,omitempty"`
	CutoffAt               time.Time `json:"cutoff_at"`
	PrunedLanes            []Entry   `json:"pruned_lanes,omitempty"`
	PrunedWorktrees        []Entry   `json:"pruned_worktrees,omitempty"`
	PrunedArtifacts        []Entry   `json:"pruned_artifacts,omitempty"`
	PrunedScratch          []Entry   `json:"pruned_scratch,omitempty"`
	PrunedLoopRuns         []Entry   `json:"pruned_loop_runs,omitempty"`
	PrunedCache            []Entry   `json:"pruned_cache,omitempty"`
	PrunedShards           []Entry   `json:"pruned_shards,omitempty"`
	PrunedRollDirs         []Entry   `json:"pruned_roll_dirs,omitempty"`
	PrunedDurableWorktrees []Entry   `json:"pruned_durable_worktrees,omitempty"`
	PrunedDetachedSlots    []Entry   `json:"pruned_detached_slots,omitempty"`
	Skipped                []Entry   `json:"skipped,omitempty"`
	KeptLoopRuns           int       `json:"kept_loop_runs"`
	KeptLoopBytes          int64     `json:"kept_loop_bytes,omitempty"`
	DeferredCount          int       `json:"deferred_count,omitempty"`
	FreedBytes             int64     `json:"freed_bytes"`
	Errors                 []string  `json:"errors,omitempty"`
}

func noteNextExpiry(next *time.Time, candidate time.Time) {
	if !candidate.IsZero() && (next.IsZero() || candidate.Before(*next)) {
		*next = candidate
	}
}

// ParseDuration parses a Go duration string (e.g. "168h", "30m", "0") or a
// day-suffixed duration (e.g. "7d", "14d", "0d").
func ParseDuration(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("duration is empty")
	}
	if strings.HasSuffix(s, "d") {
		numStr := strings.TrimSuffix(s, "d")
		days, err := strconv.Atoi(numStr)
		if err != nil || days < 0 {
			return 0, fmt.Errorf("invalid day duration %q", raw)
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, err
	}
	if d < 0 {
		return 0, fmt.Errorf("duration must be >= 0, got %q", raw)
	}
	return d, nil
}

type budgetWorktreeCandidate struct {
	laneRoot string
	name     string
	path     string
	modTime  time.Time
	reason   string
	bytes    int64
}

type storeSnapshot struct {
	activeItems        map[string]bool
	queuedItems        map[string]bool
	terminalItems      map[string]string
	heldItems          map[string]bool
	budgetReclaimItems map[string]bool
	activeLanes        map[string]bool
	activeRuns         map[string]bool
	runItem            map[string]string
	mutableProofPaths  protectedPathIndex
	proofEvents        *proofEventAccumulator
}

// PendingCheckoutReader returns item lanes whose pending work still needs its checkout.
// It reads the same snapshot as the lease checks, including the locked recheck.
type PendingCheckoutReader func(*store.Reader, []string) (map[string]bool, error)

// Run executes one bounded retention/GC pass for stale terminal lane
// directories and expired terminal .tillr/loop/run-* directories.
func Run(ctx context.Context, pending PendingCheckoutReader, opts Options) (Report, error) {
	if pending == nil {
		return Report{}, errors.New("dirgc: pending checkout reader is required")
	}
	if strings.TrimSpace(opts.Root) == "" {
		return Report{}, errors.New("dirgc: root repository path is required")
	}
	root, err := filepath.Abs(opts.Root)
	if err != nil {
		return Report{}, fmt.Errorf("dirgc: resolving root: %w", err)
	}
	storePath := opts.Store
	if storePath == "" {
		storePath = filepath.Join(root, ".tillr", "state.db")
	}

	retainAge := opts.RetainAge
	if !opts.RetainAgeSet && retainAge <= 0 {
		retainAge = DefaultRetainAge
	}
	if retainAge < 0 {
		return Report{}, fmt.Errorf("dirgc: retain age must be >= 0, got %s", retainAge)
	}

	maxLoopRuns := opts.MaxLoopRuns
	if !opts.MaxLoopRunsSet && maxLoopRuns <= 0 {
		maxLoopRuns = DefaultMaxLoopRuns
	}
	if maxLoopRuns < 0 {
		return Report{}, fmt.Errorf("dirgc: max loop runs must be >= 0, got %d", maxLoopRuns)
	}

	maxLoopBytes := opts.MaxLoopBytes
	if !opts.MaxLoopBytesSet && maxLoopBytes <= 0 {
		maxLoopBytes = DefaultMaxLoopBytes
	}
	if maxLoopBytes < 0 {
		return Report{}, fmt.Errorf("dirgc: max loop bytes must be >= 0, got %d", maxLoopBytes)
	}

	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	cutoff := now.Add(-retainAge)

	opts.Store = storePath
	opts.Now = now
	proofEvents := proofEventAccumulator{decode: opts.decodeProofEvent}
	snap, err := proofEvents.readStoreSnapshot(ctx, pending, storePath, opts.ActiveLanes, opts.ActiveRuns, "")
	if err != nil {
		return Report{}, err
	}

	rep := Report{
		DryRun:       opts.DryRun,
		RetainAge:    retainAge.String(),
		MaxLoopRuns:  maxLoopRuns,
		MaxLoopBytes: maxLoopBytes,
		CutoffAt:     cutoff,
	}

	prunedTotal := 0
	withinBudget := func() bool {
		return opts.MaxItemsPerPass <= 0 || prunedTotal < opts.MaxItemsPerPass
	}

	// 1. Prune stale terminal lane directories and reclaim clean idle/terminal
	// per-item worktrees under .tillr/lanes, .tillr/items, and any explicit LaneRoot.
	laneRoots := CollectLaneRoots(root, opts.LaneRoot)
	if !opts.DryRun {
		for _, laneRoot := range laneRoots {
			if opts.AsyncRemove != nil {
				opts.AsyncRemove(laneRoot, "")
			} else if err := scratchclean.SweepRemovingDir(ctx, laneRoot, nil); err != nil {
				rep.Errors = append(rep.Errors, err.Error())
			}
		}
	}
	measureLaneRoots := func() (map[string]map[string]worktreebudget.ItemUsage, int64, error) {
		usageByRoot := make(map[string]map[string]worktreebudget.ItemUsage, len(laneRoots))
		var total int64
		for _, laneRoot := range laneRoots {
			measured, err := worktreebudget.MeasureLaneRoot(laneRoot, snap.activeLanes, opts.WorktreePreservePaths...)
			if err != nil {
				return nil, 0, err
			}
			usageByRoot[laneRoot] = measured.Items
			total += measured.TotalBytes
		}
		return usageByRoot, total, nil
	}
	var usageByRoot map[string]map[string]worktreebudget.ItemUsage
	var laneBytes int64
	if opts.WorktreeDiskBudgetBytes > 0 {
		usageByRoot, laneBytes, err = measureLaneRoots()
		if err != nil {
			return rep, err
		}
	}
	overWorktreeBudget := opts.WorktreeDiskBudgetBytes > 0 && laneBytes > opts.WorktreeDiskBudgetBytes
	var budgetCandidates []budgetWorktreeCandidate
	configuredLaneRoot, _ := filepath.Abs(opts.LaneRoot)
	optionsForRoot := func(laneRoot string) Options {
		laneOpts := opts
		laneOpts.SkipKnownItemWorktrees = opts.SkipKnownItemWorktrees && laneRoot == configuredLaneRoot
		return laneOpts
	}
	for _, laneRoot := range laneRoots {
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		_, err := gcLaneRoot(ctx, pending, root, laneRoot, cutoff, snap, optionsForRoot(laneRoot), overWorktreeBudget, usageByRoot[laneRoot], &budgetCandidates, &rep, &prunedTotal, withinBudget)
		if proofEvents.err != nil {
			return rep, proofEvents.err
		}
		if err != nil {
			rep.Errors = append(rep.Errors, err.Error())
		}
	}
	if overWorktreeBudget && opts.WorktreeDiskBudgetBytes > 0 {
		_, laneBytes, err = measureLaneRoots()
		if err != nil {
			return rep, err
		}
		sort.Slice(budgetCandidates, func(i, j int) bool {
			iTerminal, jTerminal := budgetCandidates[i].reason == "terminal-worktree", budgetCandidates[j].reason == "terminal-worktree"
			if iTerminal != jTerminal {
				return iTerminal
			}
			if budgetCandidates[i].bytes != budgetCandidates[j].bytes {
				return budgetCandidates[i].bytes > budgetCandidates[j].bytes
			}
			if !budgetCandidates[i].modTime.Equal(budgetCandidates[j].modTime) {
				return budgetCandidates[i].modTime.Before(budgetCandidates[j].modTime)
			}
			if budgetCandidates[i].laneRoot != budgetCandidates[j].laneRoot {
				return budgetCandidates[i].laneRoot < budgetCandidates[j].laneRoot
			}
			return budgetCandidates[i].name < budgetCandidates[j].name
		})
		nextCandidate := 0
		for pass := 0; pass < 2 && laneBytes > opts.WorktreeDiskBudgetBytes; pass++ {
			for nextCandidate < len(budgetCandidates) && laneBytes > opts.WorktreeDiskBudgetBytes {
				candidate := budgetCandidates[nextCandidate]
				nextCandidate++
				if !withinBudget() {
					rep.DeferredCount++
					continue
				}
				removed, err := pruneGCEntry(ctx, pending, &proofEvents, root, candidate.laneRoot, optionsForRoot(candidate.laneRoot), Entry{
					Kind: "worktree", Name: candidate.name, Path: candidate.path,
					Reason: candidate.reason, Bytes: candidate.bytes, ModTime: candidate.modTime,
				}, true, &rep, &prunedTotal)
				if proofEvents.err != nil {
					return rep, proofEvents.err
				}
				if err != nil {
					rep.Errors = append(rep.Errors, err.Error())
					continue
				}
				if removed {
					laneBytes -= candidate.bytes
					if laneBytes < 0 {
						laneBytes = 0
					}
				}
			}
			if nextCandidate == len(budgetCandidates) {
				break
			}
			_, laneBytes, err = measureLaneRoots()
			if err != nil {
				return rep, err
			}
		}
	}
	gcIdlePoolSlotBranches(ctx, root, laneRoots, opts, &rep)
	gcIdlePoolSlotBuildCaches(ctx, laneRoots, retainAge, cutoff, overWorktreeBudget, opts, &rep, &prunedTotal, withinBudget)

	// 2. Sweep stale/completed per-lane scratch/ directories across .tillr/lanes,
	// .tillr/items, and any explicit LaneRoot under bounded count and byte caps.
	if ctx.Err() != nil {
		return rep, ctx.Err()
	}
	scratchOpts := ScratchSweepOptions{
		Root:              root,
		LaneRoot:          opts.LaneRoot,
		ActiveRuns:        snap.activeRuns,
		ProtectedLanes:    snap.activeItems,
		HasLiveProcess:    opts.HasLiveProcess,
		RetainAge:         retainAge,
		MaxRunsPerLane:    opts.MaxLaneScratchRuns,
		MaxRunsPerLaneSet: opts.MaxLaneScratchRunsSet,
		MaxTotalBytes:     opts.MaxScratchBytes,
		MaxTotalBytesSet:  opts.MaxScratchBytesSet,
		DryRun:            opts.DryRun,
		Now:               now,
	}
	budgetExhausted := opts.MaxItemsPerPass > 0 && prunedTotal >= opts.MaxItemsPerPass
	if opts.MaxItemsPerPass > 0 && !budgetExhausted {
		scratchOpts.MaxItemsPerPass = opts.MaxItemsPerPass - prunedTotal
	}
	if budgetExhausted {
		scratchOpts.DryRun = true
	}
	scratchRep, err := sweepLaneScratch(ctx, scratchOpts, snap.artifactPathProtected)
	if err != nil {
		rep.Errors = append(rep.Errors, err.Error())
	} else if budgetExhausted {
		rep.DeferredCount += len(scratchRep.Pruned) + scratchRep.DeferredCount
	} else {
		for _, e := range scratchRep.Pruned {
			prunedTotal++
			rep.PrunedScratch = append(rep.PrunedScratch, Entry{
				Kind:    "lane-scratch",
				Name:    e.Lane + "/" + e.RunID,
				Path:    e.Path,
				Reason:  e.Reason,
				Bytes:   e.Bytes,
				ModTime: e.ModTime,
			})
		}
		rep.FreedBytes += scratchRep.FreedBytes
		rep.DeferredCount += scratchRep.DeferredCount
		noteNextExpiry(&rep.NextExpiry, scratchRep.nextExpiry)
		rep.Errors = append(rep.Errors, scratchRep.Errors...)
	}

	// 3. Prune expired or over-budget terminal .tillr/loop/run-* directories.
	if ctx.Err() != nil {
		return rep, ctx.Err()
	}
	if err := gcLoopRuns(ctx, root, cutoff, maxLoopRuns, maxLoopBytes, snap, opts, &rep, &prunedTotal, withinBudget); err != nil {
		rep.Errors = append(rep.Errors, err.Error())
	}

	// 4. Prune expired or over-budget entries in configured cache directories
	// (such as cache/tillr/bin, cache/tillr/repo-gate, and <laneRoot>/.caches).
	cacheDirs := append([]CacheDirBudget(nil), opts.CacheDirs...)
	for _, laneRoot := range laneRoots {
		laneCacheDir := filepath.Join(laneRoot, ".caches")
		if info, statErr := os.Lstat(laneCacheDir); statErr == nil && info.Mode()&os.ModeSymlink == 0 && info.IsDir() {
			cacheDirs = append(cacheDirs, CacheDirBudget{
				Name:        "lane-caches",
				Dir:         laneCacheDir,
				MaxAge:      retainAge,
				MaxAgeSet:   true,
				MaxBytes:    DefaultCacheMaxBytes,
				MaxBytesSet: true,
			})
		}
	}
	if len(cacheDirs) > 0 || strings.TrimSpace(opts.CacheHome) != "" || opts.IncludeDefaultCacheDirs {
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		cacheOpts := CacheSweepOptions{
			Dirs:            cacheDirs,
			CacheHome:       opts.CacheHome,
			IncludeDefaults: opts.IncludeDefaultCacheDirs,
			DryRun:          opts.DryRun,
			Now:             now,
			HasLiveProcess:  opts.HasLiveProcess,
		}
		cacheBudgetExhausted := opts.MaxItemsPerPass > 0 && prunedTotal >= opts.MaxItemsPerPass
		if opts.MaxItemsPerPass > 0 && !cacheBudgetExhausted {
			cacheOpts.MaxItemsPerPass = opts.MaxItemsPerPass - prunedTotal
		}
		if cacheBudgetExhausted {
			cacheOpts.DryRun = true
		}
		cacheRep, err := SweepCacheDirs(ctx, cacheOpts)
		if err != nil {
			rep.Errors = append(rep.Errors, err.Error())
		} else if cacheBudgetExhausted {
			rep.DeferredCount += len(cacheRep.Pruned) + cacheRep.DeferredCount
		} else {
			prunedTotal += len(cacheRep.Pruned)
			rep.PrunedCache = append(rep.PrunedCache, cacheRep.Pruned...)
			rep.Skipped = append(rep.Skipped, cacheRep.Skipped...)
			rep.FreedBytes += cacheRep.FreedBytes
			rep.DeferredCount += cacheRep.DeferredCount
			rep.Errors = append(rep.Errors, cacheRep.Errors...)
		}
	}

	// 5. Prune stale sibling-cache and go-shards temporary directories under
	// <root>/.tillr/tmp and any configured shard scan roots.
	if ctx.Err() != nil {
		return rep, ctx.Err()
	}
	shardRoots := make([]string, 0, len(opts.ShardScanRoots)+3)
	shardRoots = append(shardRoots, filepath.Join(root, ".tillr", "tmp"))
	shardRoots = append(shardRoots, opts.ShardScanRoots...)
	if opts.IncludeDefaultShardRoots {
		shardRoots = append(shardRoots, DefaultShardScanRoots(root)...)
	}
	shardOpts := ShardSweepOptions{
		Roots:          shardRoots,
		MaxAge:         opts.ShardMaxAge,
		MaxAgeSet:      opts.ShardMaxAgeSet,
		MaxBytes:       opts.ShardMaxBytes,
		MaxBytesSet:    opts.ShardMaxBytesSet,
		DryRun:         opts.DryRun,
		Now:            now,
		HasLiveProcess: opts.HasLiveProcess,
	}
	shardBudgetExhausted := opts.MaxItemsPerPass > 0 && prunedTotal >= opts.MaxItemsPerPass
	if opts.MaxItemsPerPass > 0 && !shardBudgetExhausted {
		shardOpts.MaxItemsPerPass = opts.MaxItemsPerPass - prunedTotal
	}
	if shardBudgetExhausted {
		shardOpts.DryRun = true
	}
	shardRep, err := SweepStaleShardDirs(ctx, shardOpts)
	if err != nil {
		rep.Errors = append(rep.Errors, err.Error())
	} else if shardBudgetExhausted {
		rep.DeferredCount += len(shardRep.Pruned) + shardRep.DeferredCount
	} else {
		prunedTotal += len(shardRep.Pruned)
		rep.PrunedShards = append(rep.PrunedShards, shardRep.Pruned...)
		rep.Skipped = append(rep.Skipped, shardRep.Skipped...)
		rep.FreedBytes += shardRep.FreedBytes
		rep.DeferredCount += shardRep.DeferredCount
		rep.Errors = append(rep.Errors, shardRep.Errors...)
	}

	// 6. Bounded retention for orphaned roll/build staging directories and
	// stale clean durable linked worktrees (D-TSP6, D-TSP7).
	rollRoots := append([]string{}, opts.RollScanRoots...)
	if opts.IncludeDefaultRollRoots {
		rollRoots = append(rollRoots, DefaultRollScanRoots()...)
	}
	durableRoots := append([]string{}, opts.DurableWorktreeRoots...)
	if opts.IncludeDefaultDurableWorktreeRoots {
		durableRoots = append(durableRoots, DefaultDurableWorktreeRoots(root)...)
	}
	if len(rollRoots) > 0 {
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		rollOpts := RollSweepOptions{
			Roots:          rollRoots,
			MaxAge:         opts.RollMaxAge,
			MaxAgeSet:      opts.RollMaxAgeSet,
			MaxBytes:       opts.RollMaxBytes,
			MaxBytesSet:    opts.RollMaxBytesSet,
			DryRun:         opts.DryRun,
			Now:            now,
			HasLiveProcess: opts.HasLiveProcess,
		}
		rollBudgetExhausted := opts.MaxItemsPerPass > 0 && prunedTotal >= opts.MaxItemsPerPass
		if opts.MaxItemsPerPass > 0 && !rollBudgetExhausted {
			rollOpts.MaxItemsPerPass = opts.MaxItemsPerPass - prunedTotal
		}
		if rollBudgetExhausted {
			rollOpts.DryRun = true
		}
		rollRep, err := SweepStaleRollDirs(ctx, rollOpts)
		if err != nil {
			rep.Errors = append(rep.Errors, err.Error())
		} else if rollBudgetExhausted {
			rep.DeferredCount += len(rollRep.Pruned) + rollRep.DeferredCount
		} else {
			prunedTotal += len(rollRep.Pruned)
			rep.PrunedRollDirs = append(rep.PrunedRollDirs, rollRep.Pruned...)
			rep.Skipped = append(rep.Skipped, rollRep.Skipped...)
			rep.FreedBytes += rollRep.FreedBytes
			rep.DeferredCount += rollRep.DeferredCount
			noteNextExpiry(&rep.NextExpiry, rollRep.nextExpiry)
			rep.Errors = append(rep.Errors, rollRep.Errors...)
		}
	}
	if len(durableRoots) > 0 {
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		activePaths := durableActivePaths(laneRoots, snap.activeLanes)
		wtOpts := DurableWorktreeSweepOptions{
			RepoRoot:       root,
			Roots:          durableRoots,
			ActivePaths:    activePaths,
			MaxAge:         opts.DurableWorktreeMaxAge,
			MaxAgeSet:      opts.DurableWorktreeMaxAgeSet,
			MaxCount:       opts.DurableWorktreeMaxCount,
			MaxCountSet:    opts.DurableWorktreeMaxCountSet,
			MaxBytes:       opts.DurableWorktreeMaxBytes,
			MaxBytesSet:    opts.DurableWorktreeMaxBytesSet,
			DryRun:         opts.DryRun,
			Now:            now,
			HasLiveProcess: opts.HasLiveProcess,
			GitEnv:         opts.GitEnv,
			AsyncRemove:    opts.AsyncRemove,
		}
		wtBudgetExhausted := opts.MaxItemsPerPass > 0 && prunedTotal >= opts.MaxItemsPerPass
		if opts.MaxItemsPerPass > 0 && !wtBudgetExhausted {
			wtOpts.MaxItemsPerPass = opts.MaxItemsPerPass - prunedTotal
		}
		if wtBudgetExhausted {
			wtOpts.DryRun = true
		}
		wtRep, err := SweepStaleDurableWorktrees(ctx, wtOpts)
		if err != nil {
			rep.Errors = append(rep.Errors, err.Error())
		} else if wtBudgetExhausted {
			rep.DeferredCount += len(wtRep.Pruned) + wtRep.DeferredCount
		} else {
			prunedTotal += len(wtRep.Pruned)
			rep.PrunedDurableWorktrees = append(rep.PrunedDurableWorktrees, wtRep.Pruned...)
			rep.Skipped = append(rep.Skipped, wtRep.Skipped...)
			rep.FreedBytes += wtRep.FreedBytes
			rep.DeferredCount += wtRep.DeferredCount
			noteNextExpiry(&rep.NextExpiry, wtRep.nextExpiry)
			rep.Errors = append(rep.Errors, wtRep.Errors...)
		}
	}

	// Unconditional: reap stale .git/worktrees admin entries after lane and
	// durable-worktree collection (D-TSP5 step 2).
	if !opts.DryRun {
		_ = runGit(ctx, root, opts.GitEnv, "worktree", "prune")
	}

	return rep, nil
}

func (events *proofEventAccumulator) readStoreSnapshot(ctx context.Context, pending PendingCheckoutReader, storePath string, extraActiveLanes, extraActiveRuns map[string]bool, lane string) (*storeSnapshot, error) {
	if events.err != nil {
		return nil, events.err
	}
	snap := &storeSnapshot{
		activeItems:        map[string]bool{},
		queuedItems:        map[string]bool{},
		terminalItems:      map[string]string{},
		heldItems:          map[string]bool{},
		budgetReclaimItems: map[string]bool{},
		activeLanes:        map[string]bool{},
		activeRuns:         map[string]bool{},
		runItem:            map[string]string{},
		proofEvents:        events,
	}
	for k, v := range extraActiveLanes {
		if v {
			snap.activeLanes[k] = true
		}
	}
	for k, v := range extraActiveRuns {
		if v {
			snap.activeRuns[k] = true
		}
	}

	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return nil, fmt.Errorf("dirgc: opening store %s: %w", storePath, err)
	}
	defer s.Close()

	mutableRefs := map[string]bool{}
	var delta map[string]bool
	var watermark int64
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		// Reuse the same ownership rules at deletion, reading only this lane.
		rowsForLane := func(query, filter string) (*sql.Rows, error) {
			if lane == "" {
				return r.Query(query)
			}
			return r.Query(query+filter, lane)
		}
		var def definition.Definition
		var hasDef bool
		if declared, err := definition.ForReader(r); err == nil {
			def = declared.Parsed
			hasDef = true
		}

		// Items
		if hasTable(r, "items") {
			kindCol, waitCol := "''", "''"
			if hasColumn(r, "items", "kind") {
				kindCol = "COALESCE(kind, '')"
			}
			if hasColumn(r, "items", "waiting_on") {
				waitCol = "COALESCE(waiting_on, '')"
			}
			query := `SELECT item_id, state, ` + kindCol + `, ` + waitCol + ` FROM items`
			rows, err := rowsForLane(query, ` WHERE item_id = ?`)
			if err != nil {
				return fmt.Errorf("dirgc: querying items: %w", err)
			}
			for rows.Next() {
				var itemID, state, kind, waitingOn string
				if err := rows.Scan(&itemID, &state, &kind, &waitingOn); err != nil {
					rows.Close()
					return err
				}
				if isItemTerminal(def, hasDef, kind, state) {
					snap.terminalItems[itemID] = state
				} else {
					snap.activeItems[itemID] = true
					snap.queuedItems[itemID] = state == drainmodel.StateInQueue
					var wait struct {
						Waiter string `json:"waiter"`
					}
					_ = json.Unmarshal([]byte(waitingOn), &wait)
					if state == "blocked" || wait.Waiter == "owner" || strings.HasPrefix(wait.Waiter, "item:") {
						snap.budgetReclaimItems[itemID] = true
					}
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}

		if hasTable(r, "events") && hasColumn(r, "events", "payload") {
			rows, err := r.Query(`SELECT e.object_id, e.payload FROM events e
 WHERE e.kind = 'drain.decision' AND e.object_type = 'item'
 AND e.seq = (SELECT MAX(latest.seq) FROM events latest WHERE latest.kind = e.kind AND latest.object_type = e.object_type AND latest.object_id = e.object_id)`)
			if err != nil {
				return fmt.Errorf("dirgc: querying latest decisions: %w", err)
			}
			for rows.Next() {
				var itemID string
				var raw []byte
				if err := rows.Scan(&itemID, &raw); err != nil {
					rows.Close()
					return err
				}
				var decision struct {
					Action string `json:"action"`
					Reason string `json:"reason"`
				}
				if json.Unmarshal(raw, &decision) == nil && decision.Action == "hold" {
					if isPreserveHoldReason(decision.Reason) && snap.activeItems[itemID] {
						snap.heldItems[itemID] = true
					} else if decision.Reason == "intake-source-paused" || strings.HasPrefix(decision.Reason, "intake-source-paused: ") {
						snap.budgetReclaimItems[itemID] = true
					}
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}

		// A reader or gate can release its lease before the next step uses the
		// checkout. Only open items can still own that handoff.
		if len(snap.activeItems) != 0 {
			ids := make([]string, 0, len(snap.activeItems))
			for id := range snap.activeItems {
				ids = append(ids, id)
			}
			lanes, err := pending(r, ids)
			if err != nil {
				return fmt.Errorf("dirgc: reading pending checkouts: %w", err)
			}
			for id := range lanes {
				snap.activeLanes[id] = true
			}
		}

		// Lanes. A retained lease is not live when its recorded run has already ended.
		laneLeases := map[string]string{}
		lanesWithoutRuns := map[string]bool{}
		if hasTable(r, "lanes") {
			hasRetention := hasColumn(r, "lanes", "retention_state")
			query := `SELECT lane_id, state, 'free', COALESCE(run_id, '') FROM lanes`
			if hasRetention {
				query = `SELECT lane_id, state, COALESCE(retention_state, 'free'), COALESCE(run_id, '') FROM lanes`
			}
			rows, err := rowsForLane(query, ` WHERE lane_id = ?`)
			if err != nil {
				return fmt.Errorf("dirgc: querying lanes: %w", err)
			}
			for rows.Next() {
				var laneID, state, retention, runID string
				if err := rows.Scan(&laneID, &state, &retention, &runID); err != nil {
					rows.Close()
					return err
				}
				if state != "idle" || (retention != "" && retention != "free") || runID != "" {
					if runID == "" {
						lanesWithoutRuns[laneID] = true
					} else {
						laneLeases[laneID] = runID
					}
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}

		endedRunsOfTerminalItems := map[string]bool{}
		seenRuns := map[string]bool{}
		// Runs
		if hasTable(r, "runs") {
			selectRuns := `SELECT run_id, COALESCE(item_id, ''), COALESCE(lane_id, ''), state, COALESCE(finished_at, ''), '[]' FROM runs`
			if hasColumn(r, "runs", "artifact_refs") {
				selectRuns = `SELECT run_id, COALESCE(item_id, ''), COALESCE(lane_id, ''), state, COALESCE(finished_at, ''), COALESCE(artifact_refs, '[]') FROM runs`
			}
			rows, err := rowsForLane(selectRuns, ` WHERE lane_id = ?1 OR item_id = ?1`)
			if err != nil {
				return fmt.Errorf("dirgc: querying runs: %w", err)
			}
			for rows.Next() {
				var runID, itemID, laneID, state, finishedAt, artifactRefs string
				if err := rows.Scan(&runID, &itemID, &laneID, &state, &finishedAt, &artifactRefs); err != nil {
					rows.Close()
					return err
				}
				seenRuns[runID] = true
				if itemID != "" {
					snap.runItem[runID] = itemID
				}
				if err := addProofArtifactRefs(mutableRefs, artifactRefs); err != nil {
					rows.Close()
					return fmt.Errorf("dirgc: decoding artifact refs for %s: %w", runID, err)
				}
				// A terminal item will not resume a historical paused or interrupted run.
				if !isRunTerminal(state, finishedAt) && !(snap.terminalItems[itemID] != "" && (state == "paused" || state == "interrupted")) {
					snap.activeRuns[runID] = true
					if laneID != "" {
						snap.activeLanes[laneID] = true
					}
					if itemID != "" {
						snap.activeItems[itemID] = true
					}
				} else if snap.terminalItems[itemID] != "" {
					endedRunsOfTerminalItems[runID] = true
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}
		for laneID := range lanesWithoutRuns {
			snap.activeLanes[laneID] = true
		}
		for laneID, runID := range laneLeases {
			if !seenRuns[runID] || snap.activeRuns[runID] {
				snap.activeLanes[laneID] = true
				snap.activeRuns[runID] = true
			}
		}

		// Preserve holds protect unlanded worktrees. Ordinary holds are idle and
		// become budget-reclaimable, matching the drain overshoot collector.
		if hasTable(r, "holds") {
			query := `SELECT DISTINCT item_id, '' FROM holds WHERE state = 'active'`
			filter := ` AND item_id = ?`
			if hasColumn(r, "holds", "cause") {
				query = `SELECT item_id, COALESCE(cause, '') FROM holds WHERE state = 'active'`
			}
			rows, err := rowsForLane(query, filter)
			if err != nil {
				return fmt.Errorf("dirgc: querying holds: %w", err)
			}
			for rows.Next() {
				var itemID, cause string
				if err := rows.Scan(&itemID, &cause); err != nil {
					rows.Close()
					return err
				}
				if itemID == "" || !snap.activeItems[itemID] {
					continue
				}
				snap.heldItems[itemID] = true
				if !isPreserveHoldReason(cause) {
					snap.budgetReclaimItems[itemID] = true
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}

		unsettledItems := map[string]bool{}

		// Live or interrupted node runs protect non-terminal lanes and runs.
		if hasTable(r, "node_runs") {
			rows, err := rowsForLane(`SELECT COALESCE(item_id, ''), COALESCE(run_id, ''), COALESCE(outcome, '') FROM node_runs`, ` WHERE item_id = ?`)
			if err != nil {
				return fmt.Errorf("dirgc: querying node_runs: %w", err)
			}
			for rows.Next() {
				var itemID, runID, outcome string
				if err := rows.Scan(&itemID, &runID, &outcome); err != nil {
					rows.Close()
					return err
				}
				if itemID != "" && runID != "" && snap.runItem[runID] == "" {
					snap.runItem[runID] = itemID
				}
				_, itemTerminal := snap.terminalItems[itemID]
				// A stale node projection does not outlive its ended run on a
				// closed item. With no run row it may still be an unlaunched claim.
				nodeActive := (outcome == "" || outcome == "running") && !endedRunsOfTerminalItems[runID]
				if nodeActive || (!itemTerminal && outcome == "interrupted") {
					if itemID != "" {
						snap.activeLanes[itemID] = true
						unsettledItems[itemID] = true
					}
					if runID != "" {
						snap.activeRuns[runID] = true
					}
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}

		// Unsettled read-only runs protect their item lane and run.
		if hasTable(r, "read_only_runs") {
			rows, err := rowsForLane(`SELECT COALESCE(item_id, ''), COALESCE(run_id, '') FROM read_only_runs WHERE settled = 0`, ` AND item_id = ?`)
			if err != nil {
				return fmt.Errorf("dirgc: querying read_only_runs: %w", err)
			}
			for rows.Next() {
				var itemID, runID string
				if err := rows.Scan(&itemID, &runID); err != nil {
					rows.Close()
					return err
				}
				if itemID != "" {
					snap.activeLanes[itemID] = true
					unsettledItems[itemID] = true
				}
				if runID != "" {
					snap.activeRuns[runID] = true
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}

		// Reused producer runs protect their run directories/artifacts until all
		// downstream consumers settle.
		if hasTable(r, "node_reused") && hasTable(r, "node_runs") {
			rows, err := rowsForLane(
				`SELECT DISTINCT COALESCE(x.item_id, ''), COALESCE(n.run_id, '')
				 FROM node_reused x
				 JOIN node_runs n ON n.item_id = x.item_id AND n.attempt = x.source_attempt AND n.node_id = x.node_id`,
				` WHERE x.item_id = ?`,
			)
			if err != nil {
				return fmt.Errorf("dirgc: querying node_reused: %w", err)
			}
			for rows.Next() {
				var itemID, runID string
				if err := rows.Scan(&itemID, &runID); err != nil {
					rows.Close()
					return err
				}
				if itemID == "" || runID == "" {
					continue
				}
				if _, terminal := snap.terminalItems[itemID]; !terminal || snap.activeItems[itemID] || unsettledItems[itemID] {
					snap.activeRuns[runID] = true
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}
		var err error
		delta, watermark, err = events.readDelta(r)
		if err != nil {
			// A later phase (such as the scratch sweep) must not delete paths
			// whose event-backed protection could not be determined.
			events.err = err
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	events.paths.addAll(delta)
	events.watermark = watermark
	snap.mutableProofPaths.addAll(mutableRefs)
	return snap, nil
}

func hasTable(r *store.Reader, name string) bool {
	var found string
	err := r.QueryRow(`SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&found)
	return err == nil && found == name
}

func hasColumn(r *store.Reader, table, column string) bool {
	rows, err := r.Query(fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false
		}
		if name == column {
			return true
		}
	}
	return false
}

func isItemTerminal(def definition.Definition, hasDef bool, kind, state string) bool {
	if hasDef {
		if lc, ok := def.LifecycleFor(kind); ok {
			if lc.IsFinished(state) {
				return true
			}
		} else if def.IsFinished(state) {
			return true
		}
	}
	if drainmodel.IsStaticTerminalState(state) {
		return true
	}
	switch state {
	case "done", "canceled", "cancelled":
		return true
	default:
		return false
	}
}

func isPreserveHoldReason(reason string) bool {
	return reason == drainmodel.ReasonPreserveFailed || reason == drainmodel.ReasonPreserveIncomplete
}

func isRunTerminal(state, finishedAt string) bool {
	switch state {
	case "running", "paused", "interrupted":
		return false
	case "exited", "failed-to-start", "timed-out":
		return true
	default:
		f := strings.TrimSpace(finishedAt)
		return f != "" && f != "0"
	}
}

func gcLaneRoot(
	ctx context.Context,
	pending PendingCheckoutReader,
	root, laneRoot string,
	cutoff time.Time,
	snap *storeSnapshot,
	opts Options,
	overWorktreeBudget bool,
	laneUsage map[string]worktreebudget.ItemUsage,
	budgetCandidates *[]budgetWorktreeCandidate,
	rep *Report,
	prunedTotal *int,
	withinBudget func() bool,
) (bool, error) {
	info, err := os.Lstat(laneRoot)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("stat %s: %w", laneRoot, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false, nil
	}

	entries, err := os.ReadDir(laneRoot)
	if err != nil {
		return false, fmt.Errorf("reading %s: %w", laneRoot, err)
	}

	type laneCandidate struct {
		name    string
		path    string
		modTime time.Time
		reason  string
		hasWT   bool
	}
	type worktreeCandidate struct {
		name    string
		wtPath  string
		modTime time.Time
		reason  string
	}
	var candidates []laneCandidate
	var wtCandidates []worktreeCandidate

	for _, ent := range entries {
		name := ent.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		fullPath := filepath.Join(laneRoot, name)
		if ent.Type()&os.ModeSymlink != 0 {
			rep.Skipped = append(rep.Skipped, Entry{Kind: "lane", Name: name, Path: fullPath, Reason: "symlink"})
			continue
		}
		if !ent.IsDir() {
			continue
		}
		budgetDesk := overWorktreeBudget && strings.HasPrefix(name, "desk-")
		if drainmodel.IsPoolLaneName(name) && !budgetDesk {
			rep.Skipped = append(rep.Skipped, Entry{Kind: "lane", Name: name, Path: fullPath, Reason: "pool-lane"})
			continue
		}
		if snap.activeLanes[name] || (opts.SkipKnownItemWorktrees && snap.activeItems[name]) {
			rep.Skipped = append(rep.Skipped, Entry{Kind: "lane", Name: name, Path: fullPath, Reason: "active-lane"})
			continue
		}

		if opts.HasLiveProcess != nil && opts.HasLiveProcess(fullPath) {
			rep.Skipped = append(rep.Skipped, Entry{Kind: "lane", Name: name, Path: fullPath, Reason: "live-process"})
			continue
		}

		modTime := dirLatestModTime(fullPath)
		wtPath := filepath.Join(fullPath, "worktree")
		if opts.SkipKnownItemWorktrees && snap.terminalItems[name] != "" {
			if err := pruneTerminalItemArtifacts(ctx, pending, laneRoot, name, cutoff, snap, opts, rep, prunedTotal, withinBudget); err != nil {
				return false, err
			}
			continue
		}

		budgetReclaim := overWorktreeBudget && (snap.budgetReclaimItems[name] || budgetDesk)
		if snap.activeItems[name] || budgetReclaim {
			rep.Skipped = append(rep.Skipped, Entry{Kind: "lane", Name: name, Path: fullPath, Reason: "active-item"})
			if overWorktreeBudget && snap.queuedItems[name] && !budgetReclaim {
				continue
			}
			// Paused, blocked, and desk worktrees bypass non-liveness holds only while
			// the configured disk budget is exceeded.
			if wtInfo, err := os.Lstat(wtPath); err == nil && wtInfo.Mode()&os.ModeSymlink == 0 && wtInfo.IsDir() {
				if snap.heldItems[name] && !budgetReclaim {
					rep.Skipped = append(rep.Skipped, Entry{Kind: "worktree", Name: name, Path: wtPath, Reason: "active-hold", ModTime: modTime})
					continue
				}
				dirty, statusErr := isWorktreeDirty(ctx, wtPath, opts.GitEnv)
				if statusErr != nil {
					rep.Skipped = append(rep.Skipped, Entry{Kind: "worktree", Name: name, Path: wtPath, Reason: "git-status-error", ModTime: modTime})
					continue
				}
				if dirty {
					rep.Skipped = append(rep.Skipped, Entry{Kind: "worktree", Name: name, Path: wtPath, Reason: "dirty-worktree", ModTime: modTime})
					continue
				}
				unlanded, ancestryErr := hasUnlandedCommits(ctx, fullPath, wtPath, opts.TrunkRef, opts.GitEnv)
				if ancestryErr != nil {
					rep.Skipped = append(rep.Skipped, Entry{Kind: "worktree", Name: name, Path: wtPath, Reason: "ancestry-check-error", ModTime: modTime})
					continue
				}
				if unlanded {
					pinned, pinErr := hasPinnedWorktreeHead(ctx, wtPath, opts.GitEnv)
					if pinErr != nil {
						rep.Skipped = append(rep.Skipped, Entry{Kind: "worktree", Name: name, Path: wtPath, Reason: "ancestry-check-error", ModTime: modTime})
						continue
					}
					if !pinned {
						rep.Skipped = append(rep.Skipped, Entry{Kind: "worktree", Name: name, Path: wtPath, Reason: "unlanded-commits", ModTime: modTime})
						continue
					}
				}
				reason := "clean-idle-worktree"
				if overWorktreeBudget {
					reason = "disk-budget-idle-worktree"
				}
				candidate := worktreeCandidate{
					name:    name,
					wtPath:  wtPath,
					modTime: modTime,
					reason:  reason,
				}
				if overWorktreeBudget {
					*budgetCandidates = append(*budgetCandidates, budgetWorktreeCandidate{
						laneRoot: laneRoot, name: name, path: wtPath,
						modTime: modTime, reason: reason, bytes: laneUsage[name].WorktreeBytes,
					})
				} else {
					wtCandidates = append(wtCandidates, candidate)
				}
			}
			continue
		}

		if modTime.After(cutoff) {
			noteNextExpiry(&rep.NextExpiry, opts.Now.Add(modTime.Sub(cutoff)))
			rep.Skipped = append(rep.Skipped, Entry{Kind: "lane", Name: name, Path: fullPath, Reason: "within-retention", ModTime: modTime})
			// Even while the terminal lane directory stays within retention, reclaim its
			// clean worktree checkout immediately so worktrees do not accumulate.
			if wtInfo, err := os.Lstat(wtPath); err == nil && wtInfo.Mode()&os.ModeSymlink == 0 && wtInfo.IsDir() {
				if snap.artifactPathProtected(wtPath) {
					rep.Skipped = append(rep.Skipped, Entry{Kind: "worktree", Name: name, Path: wtPath, Reason: "proof-referenced", ModTime: modTime})
					continue
				}
				dirty, statusErr := isWorktreeDirty(ctx, wtPath, opts.GitEnv)
				if statusErr == nil && !dirty {
					candidate := worktreeCandidate{
						name:    name,
						wtPath:  wtPath,
						modTime: modTime,
						reason:  "terminal-worktree",
					}
					if overWorktreeBudget {
						*budgetCandidates = append(*budgetCandidates, budgetWorktreeCandidate{
							laneRoot: laneRoot, name: name, path: wtPath,
							modTime: modTime, reason: candidate.reason, bytes: laneUsage[name].WorktreeBytes,
						})
					} else {
						wtCandidates = append(wtCandidates, candidate)
					}
				}
			}
			continue
		}

		if snap.artifactPathProtected(fullPath) {
			rep.Skipped = append(rep.Skipped, Entry{Kind: "lane", Name: name, Path: fullPath, Reason: "proof-referenced", Bytes: dirBytes(fullPath), ModTime: modTime})
			if wtInfo, err := os.Lstat(wtPath); err == nil && wtInfo.Mode()&os.ModeSymlink == 0 && wtInfo.IsDir() {
				if snap.artifactPathProtected(wtPath) {
					rep.Skipped = append(rep.Skipped, Entry{Kind: "worktree", Name: name, Path: wtPath, Reason: "proof-referenced", ModTime: modTime})
				} else {
					dirty, statusErr := isWorktreeDirty(ctx, wtPath, opts.GitEnv)
					if statusErr != nil {
						rep.Skipped = append(rep.Skipped, Entry{Kind: "worktree", Name: name, Path: wtPath, Reason: "git-status-error", ModTime: modTime})
					} else if dirty {
						rep.Skipped = append(rep.Skipped, Entry{Kind: "worktree", Name: name, Path: wtPath, Reason: "dirty-worktree", ModTime: modTime})
					} else {
						candidate := worktreeCandidate{
							name:    name,
							wtPath:  wtPath,
							modTime: modTime,
							reason:  "terminal-worktree",
						}
						if overWorktreeBudget {
							*budgetCandidates = append(*budgetCandidates, budgetWorktreeCandidate{
								laneRoot: laneRoot, name: name, path: wtPath,
								modTime: modTime, reason: candidate.reason, bytes: laneUsage[name].WorktreeBytes,
							})
						} else {
							wtCandidates = append(wtCandidates, candidate)
						}
					}
				}
			}
			continue
		}

		hasWT := false
		if wtInfo, err := os.Lstat(wtPath); err == nil {
			if wtInfo.Mode()&os.ModeSymlink != 0 {
				rep.Skipped = append(rep.Skipped, Entry{Kind: "lane", Name: name, Path: fullPath, Reason: "symlink", ModTime: modTime})
				continue
			}
			if wtInfo.IsDir() {
				hasWT = true
				dirty, statusErr := isWorktreeDirty(ctx, wtPath, opts.GitEnv)
				if statusErr != nil {
					rep.Skipped = append(rep.Skipped, Entry{Kind: "lane", Name: name, Path: fullPath, Reason: "git-status-error", ModTime: modTime})
					continue
				}
				if dirty {
					rep.Skipped = append(rep.Skipped, Entry{Kind: "lane", Name: name, Path: fullPath, Reason: "dirty-worktree", ModTime: modTime})
					continue
				}
			}
		}

		reason := "expired-orphan-lane"
		if _, ok := snap.terminalItems[name]; ok {
			reason = "expired-terminal-lane"
		}
		candidates = append(candidates, laneCandidate{
			name:    name,
			path:    fullPath,
			modTime: modTime,
			reason:  reason,
			hasWT:   hasWT,
		})
	}

	// Oldest first so bounded passes reclaim the stalest lanes first.
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].modTime.Equal(candidates[j].modTime) {
			return candidates[i].modTime.Before(candidates[j].modTime)
		}
		return candidates[i].name < candidates[j].name
	})

	removedAnyWT := false
	prune := func(entry Entry, hasWT bool) error {
		if !withinBudget() {
			rep.DeferredCount++
			return nil
		}
		removed, err := pruneGCEntry(ctx, pending, snap.proofEvents, root, laneRoot, opts, entry, hasWT, rep, prunedTotal)
		if err != nil {
			if snap.proofEvents.err != nil {
				return err
			}
			rep.Errors = append(rep.Errors, err.Error())
			return nil
		}
		if removed && hasWT {
			removedAnyWT = true
		}
		return nil
	}
	for _, c := range candidates {
		if ctx.Err() != nil {
			return removedAnyWT, ctx.Err()
		}
		if err := prune(Entry{Kind: "lane", Name: c.name, Path: c.path, Reason: c.reason, ModTime: c.modTime}, c.hasWT); err != nil {
			return removedAnyWT, err
		}
	}

	// Reclaim clean idle and terminal worktrees oldest-first while preserving
	// the parent lane directory.
	sort.Slice(wtCandidates, func(i, j int) bool {
		iTerminal, jTerminal := wtCandidates[i].reason == "terminal-worktree", wtCandidates[j].reason == "terminal-worktree"
		if iTerminal != jTerminal {
			return iTerminal
		}
		if !wtCandidates[i].modTime.Equal(wtCandidates[j].modTime) {
			return wtCandidates[i].modTime.Before(wtCandidates[j].modTime)
		}
		return wtCandidates[i].name < wtCandidates[j].name
	})
	for _, c := range wtCandidates {
		if ctx.Err() != nil {
			return removedAnyWT, ctx.Err()
		}
		if err := prune(Entry{Kind: "worktree", Name: c.name, Path: c.wtPath, Reason: c.reason, ModTime: c.modTime}, true); err != nil {
			return removedAnyWT, err
		}
	}
	return removedAnyWT, nil
}

func pruneGCEntry(
	ctx context.Context,
	pending PendingCheckoutReader,
	proofEvents *proofEventAccumulator,
	root, laneRoot string,
	opts Options,
	entry Entry,
	hasWT bool,
	rep *Report,
	prunedTotal *int,
) (bool, error) {
	if entry.Bytes == 0 {
		entry.Bytes = dirBytes(entry.Path)
	}
	var batch string
	if !opts.DryRun {
		unlock, acquired, err := lanelock.TryCollect(laneRoot, entry.Name)
		if err != nil {
			return false, fmt.Errorf("locking %s for collection: %w", entry.Path, err)
		}
		if !acquired {
			entry.Reason = "lane-busy"
			rep.Skipped = append(rep.Skipped, entry)
			return false, nil
		}
		dir := filepath.Join(laneRoot, entry.Name)
		fail := func(err error) (bool, error) {
			unlock()
			return false, err
		}
		reason, err := proofEvents.recheckLane(ctx, pending, opts, dir, entry, hasWT)
		if err != nil {
			return fail(fmt.Errorf("rechecking %s: %w", entry.Path, err))
		}
		worktree := filepath.Join(dir, "worktree")
		if reason == "" && hasWT {
			locked, lockErr := worktreeAdminLocked(worktree)
			if lockErr != nil {
				return fail(fmt.Errorf("checking worktree lock %s: %w", worktree, lockErr))
			}
			if locked {
				reason = "locked-worktree"
			}
		}
		if reason != "" {
			entry.Reason = reason
			rep.Skipped = append(rep.Skipped, entry)
			unlock()
			return false, nil
		}
		branch := ""
		if hasWT {
			branch = worktreeBranch(ctx, worktree, opts.GitEnv)
		}
		target := entry.Path
		batch, err = scratchclean.StageRemoval(laneRoot, target)
		if errors.Is(err, syscall.EXDEV) {
			if hasWT {
				err = removeWorktreeAndBranch(ctx, root, worktree, opts.GitEnv)
			}
			if err == nil && entry.Kind == "lane" {
				err = scratchclean.RemoveAllForce(target)
			}
			batch = ""
		} else if err == nil && batch != "" && strings.HasPrefix(branch, "refs/heads/tillr/") {
			_ = runGit(ctx, root, opts.GitEnv, "update-ref", "-d", branch)
		}
		if err != nil {
			return fail(fmt.Errorf("removing %s %s: %w", entry.Kind, entry.Path, err))
		}
		unlock()
		if batch != "" {
			if opts.AsyncRemove != nil {
				opts.AsyncRemove(laneRoot, batch)
			} else if err := scratchclean.RemoveAllForce(batch); err != nil {
				return false, err
			}
		}
	}
	*prunedTotal++
	rep.FreedBytes += entry.Bytes
	if entry.Kind == "lane" {
		rep.PrunedLanes = append(rep.PrunedLanes, entry)
	} else {
		rep.PrunedWorktrees = append(rep.PrunedWorktrees, entry)
	}
	return true, nil
}

// recheckLane runs with the collection lock held through removal. A claim
// either committed before this read or will wait for a later dispatch pass.
func (events *proofEventAccumulator) recheckLane(ctx context.Context, pending PendingCheckoutReader, opts Options, dir string, entry Entry, hasWT bool) (string, error) {
	fresh, err := events.readStoreSnapshot(ctx, pending, opts.Store, nil, nil, entry.Name)
	if err != nil {
		return "", err
	}
	if fresh.activeLanes[entry.Name] || (opts.SkipKnownItemWorktrees && fresh.activeItems[entry.Name]) {
		return "active-lane", nil
	}
	if fresh.artifactPathProtected(entry.Path) {
		return "proof-referenced", nil
	}
	budgetReclaim := entry.Reason == "disk-budget-idle-worktree" && (fresh.budgetReclaimItems[entry.Name] || strings.HasPrefix(entry.Name, "desk-"))
	if fresh.heldItems[entry.Name] && !budgetReclaim {
		return "active-hold", nil
	}
	if fresh.activeItems[entry.Name] && entry.Reason != "clean-idle-worktree" && !(entry.Reason == "disk-budget-idle-worktree" && !fresh.queuedItems[entry.Name]) && !budgetReclaim {
		return "active-item", nil
	}
	if opts.HasLiveProcess != nil && opts.HasLiveProcess(dir) {
		return "live-process", nil
	}
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) || (err == nil && !info.IsDir()) {
		return "lane-changed", nil
	}
	if err != nil {
		return "", err
	}
	wt := filepath.Join(dir, "worktree")
	info, err = os.Lstat(wt)
	if os.IsNotExist(err) && !hasWT {
		return "", nil
	}
	if os.IsNotExist(err) || (err == nil && (!hasWT || !info.IsDir())) {
		return "worktree-changed", nil
	}
	if err != nil {
		return "", err
	}
	dirty, err := isWorktreeDirty(ctx, wt, opts.GitEnv)
	if err != nil {
		return "git-status-error", nil
	}
	if dirty {
		return "dirty-worktree", nil
	}
	unlanded, err := hasUnlandedCommits(ctx, dir, wt, opts.TrunkRef, opts.GitEnv)
	if err != nil {
		return "ancestry-check-error", nil
	}
	if unlanded {
		pinned, pinErr := hasPinnedWorktreeHead(ctx, wt, opts.GitEnv)
		if pinErr != nil {
			return "ancestry-check-error", nil
		}
		if !pinned {
			return "unlanded-commits", nil
		}
	}
	return "", nil
}

func linkedPoolSlotTargets(laneRoots []string) map[string]bool {
	linkedTargets := map[string]bool{}
	for _, laneRoot := range laneRoots {
		entries, err := os.ReadDir(laneRoot)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if strings.HasPrefix(ent.Name(), ".") {
				continue
			}
			wtLink := filepath.Join(laneRoot, ent.Name(), "worktree")
			info, err := os.Lstat(wtLink)
			if err != nil || info.Mode()&os.ModeSymlink == 0 {
				continue
			}
			if target, err := filepath.EvalSymlinks(wtLink); err == nil {
				linkedTargets[filepath.Clean(target)] = true
			}
		}
	}
	return linkedTargets
}

// gcIdlePoolSlotBranches detaches clean, unlinked .pool-lanes/slot-* worktrees
// and deletes their refs/heads/tillr/* branches without removing the slot dirs.
func gcIdlePoolSlotBranches(ctx context.Context, root string, laneRoots []string, opts Options, rep *Report) {
	linkedTargets := linkedPoolSlotTargets(laneRoots)

	for _, laneRoot := range laneRoots {
		poolDir := filepath.Join(laneRoot, ".pool-lanes")
		entries, err := os.ReadDir(poolDir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if ctx.Err() != nil {
				return
			}
			if !strings.HasPrefix(ent.Name(), "slot-") {
				continue
			}
			slotPath := filepath.Join(poolDir, ent.Name())
			info, err := os.Lstat(slotPath)
			if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				continue
			}
			resolved := slotPath
			if real, err := filepath.EvalSymlinks(slotPath); err == nil {
				resolved = filepath.Clean(real)
			}
			if linkedTargets[resolved] {
				continue
			}
			dirty, statusErr := isWorktreeDirty(ctx, slotPath, opts.GitEnv)
			if statusErr != nil || dirty {
				continue
			}
			branch := worktreeBranch(ctx, slotPath, opts.GitEnv)
			if !strings.HasPrefix(branch, "refs/heads/tillr/") {
				continue
			}
			if !opts.DryRun {
				if err := runGit(ctx, slotPath, opts.GitEnv, "checkout", "--detach", "--force", "HEAD"); err != nil {
					rep.Errors = append(rep.Errors, fmt.Sprintf("detaching pool slot %s: %v", slotPath, err))
					continue
				}
				_ = runGit(ctx, root, opts.GitEnv, "update-ref", "-d", branch)
			}
			rep.PrunedWorktrees = append(rep.PrunedWorktrees, Entry{
				Kind:    "pool-slot-branch",
				Name:    ent.Name(),
				Path:    slotPath,
				Reason:  "idle-pool-slot-branch",
				ModTime: info.ModTime(),
			})
		}
	}
}

// gcIdlePoolSlotBuildCaches prunes expired or over-budget untracked build cache
// directories (target, node_modules, .venv) inside idle, unlinked .pool-lanes/slot-*
// worktrees without removing the git worktrees themselves.
func gcIdlePoolSlotBuildCaches(
	ctx context.Context,
	laneRoots []string,
	retainAge time.Duration,
	cutoff time.Time,
	overWorktreeBudget bool,
	opts Options,
	rep *Report,
	prunedTotal *int,
	withinBudget func() bool,
) {
	linkedTargets := linkedPoolSlotTargets(laneRoots)
	for _, laneRoot := range laneRoots {
		poolDir := filepath.Join(laneRoot, ".pool-lanes")
		entries, err := os.ReadDir(poolDir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if ctx.Err() != nil {
				return
			}
			if !strings.HasPrefix(ent.Name(), "slot-") {
				continue
			}
			slotPath := filepath.Join(poolDir, ent.Name())
			info, err := os.Lstat(slotPath)
			if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				continue
			}
			resolved := slotPath
			if real, err := filepath.EvalSymlinks(slotPath); err == nil {
				resolved = filepath.Clean(real)
			}
			if linkedTargets[resolved] {
				continue
			}
			if opts.HasLiveProcess != nil && opts.HasLiveProcess(slotPath) {
				continue
			}
			for _, sub := range []string{"target", "node_modules", ".venv"} {
				cacheDir := filepath.Join(slotPath, sub)
				subInfo, err := os.Lstat(cacheDir)
				if err != nil || subInfo.Mode()&os.ModeSymlink != 0 || !subInfo.IsDir() {
					continue
				}
				if !overWorktreeBudget && !subInfo.ModTime().Before(cutoff) {
					noteNextExpiry(&rep.NextExpiry, subInfo.ModTime().Add(retainAge))
					continue
				}
				if err := runGit(ctx, slotPath, opts.GitEnv, "ls-files", "--error-unmatch", sub); err == nil {
					continue
				}
				if !withinBudget() {
					rep.DeferredCount++
					continue
				}
				bytes := dirBytes(cacheDir)
				if !opts.DryRun {
					if err := os.RemoveAll(cacheDir); err != nil {
						rep.Errors = append(rep.Errors, fmt.Sprintf("removing pool slot cache %s: %v", cacheDir, err))
						continue
					}
				}
				*prunedTotal++
				rep.FreedBytes += bytes
				rep.PrunedCache = append(rep.PrunedCache, Entry{
					Kind:    "pool-slot-cache",
					Name:    ent.Name() + "/" + sub,
					Path:    cacheDir,
					Reason:  "idle-pool-slot-cache",
					Bytes:   bytes,
					ModTime: subInfo.ModTime(),
				})
			}
		}
	}
}

func gcLoopRuns(
	ctx context.Context,
	root string,
	cutoff time.Time,
	maxLoopRuns int,
	maxLoopBytes int64,
	snap *storeSnapshot,
	opts Options,
	rep *Report,
	prunedTotal *int,
	withinBudget func() bool,
) error {
	loopDir := strings.TrimSpace(opts.LoopDir)
	if loopDir == "" {
		loopDir = drainmodel.LoopDir(root)
	}
	info, err := os.Lstat(loopDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat %s: %w", loopDir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil
	}

	entries, err := os.ReadDir(loopDir)
	if err != nil {
		return fmt.Errorf("reading %s: %w", loopDir, err)
	}

	type runCandidate struct {
		runID   string
		path    string
		modTime time.Time
		bytes   int64
	}
	var terminalRuns []runCandidate

	for _, ent := range entries {
		name := ent.Name()
		if !strings.HasPrefix(name, "run-") {
			continue
		}
		fullPath := filepath.Join(loopDir, name)
		if ent.Type()&os.ModeSymlink != 0 {
			rep.Skipped = append(rep.Skipped, Entry{Kind: "loop-run", Name: name, Path: fullPath, Reason: "symlink"})
			continue
		}
		if !ent.IsDir() {
			continue
		}
		if snap.activeRuns[name] {
			rep.Skipped = append(rep.Skipped, Entry{Kind: "loop-run", Name: name, Path: fullPath, Reason: "active-run"})
			continue
		}
		if itemID := snap.runItem[name]; itemID != "" && snap.activeItems[itemID] {
			rep.Skipped = append(rep.Skipped, Entry{Kind: "loop-run", Name: name, Path: fullPath, Reason: "active-item-run"})
			continue
		}
		var modTime time.Time
		if fi, err := ent.Info(); err == nil {
			modTime = fi.ModTime().UTC()
		}
		terminalRuns = append(terminalRuns, runCandidate{
			runID:   name,
			path:    fullPath,
			modTime: modTime,
			bytes:   dirBytes(fullPath),
		})
	}

	// Sort newest-first to determine which runs stay within MaxLoopRuns.
	sort.Slice(terminalRuns, func(i, j int) bool {
		if !terminalRuns[i].modTime.Equal(terminalRuns[j].modTime) {
			return terminalRuns[i].modTime.After(terminalRuns[j].modTime)
		}
		return terminalRuns[i].runID > terminalRuns[j].runID
	})

	type expiredRun struct {
		runCandidate
		reason string
	}
	var expired []expiredRun
	var kept []runCandidate
	for i, c := range terminalRuns {
		expiredByAge := !c.modTime.After(cutoff)
		if !expiredByAge {
			noteNextExpiry(&rep.NextExpiry, opts.Now.Add(c.modTime.Sub(cutoff)))
		}
		expiredByCount := maxLoopRuns > 0 && i >= maxLoopRuns
		if !expiredByAge && !expiredByCount {
			kept = append(kept, c)
			continue
		}
		reason := "expired-age"
		if !expiredByAge && expiredByCount {
			reason = "exceeds-max-count"
		}
		expired = append(expired, expiredRun{runCandidate: c, reason: reason})
	}

	// Enforce total byte cap on kept terminal loop run directories, evicting
	// oldest runs first.
	var totalKeptBytes int64
	for _, c := range kept {
		totalKeptBytes += c.bytes
	}
	if maxLoopBytes > 0 && totalKeptBytes > maxLoopBytes {
		sort.Slice(kept, func(i, j int) bool {
			if !kept[i].modTime.Equal(kept[j].modTime) {
				return kept[i].modTime.Before(kept[j].modTime)
			}
			return kept[i].runID < kept[j].runID
		})
		evictIdx := 0
		for evictIdx < len(kept) && totalKeptBytes > maxLoopBytes {
			c := kept[evictIdx]
			totalKeptBytes -= c.bytes
			expired = append(expired, expiredRun{runCandidate: c, reason: "exceeds-byte-cap"})
			evictIdx++
		}
		kept = kept[evictIdx:]
	}
	rep.KeptLoopRuns = len(kept)
	rep.KeptLoopBytes = totalKeptBytes

	// Prune oldest expired runs first so bounded passes reclaim the oldest history first.
	sort.Slice(expired, func(i, j int) bool {
		if !expired[i].modTime.Equal(expired[j].modTime) {
			return expired[i].modTime.Before(expired[j].modTime)
		}
		return expired[i].runID < expired[j].runID
	})
	for _, c := range expired {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !withinBudget() {
			rep.DeferredCount++
			continue
		}
		if !opts.DryRun {
			if err := os.RemoveAll(c.path); err != nil {
				rep.Errors = append(rep.Errors, fmt.Sprintf("removing loop run %s: %v", c.path, err))
				continue
			}
		}
		*prunedTotal++
		rep.FreedBytes += c.bytes
		rep.PrunedLoopRuns = append(rep.PrunedLoopRuns, Entry{
			Kind:    "loop-run",
			Name:    c.runID,
			Path:    c.path,
			Reason:  c.reason,
			Bytes:   c.bytes,
			ModTime: c.modTime,
		})
	}
	return nil
}

func dirLatestModTime(dir string) time.Time {
	var latest time.Time
	if fi, err := os.Lstat(dir); err == nil {
		latest = fi.ModTime().UTC()
	}
	if wt, err := os.Lstat(filepath.Join(dir, "worktree")); err == nil {
		if mt := wt.ModTime().UTC(); mt.After(latest) {
			latest = mt
		}
	}
	return latest
}

// gitSpec is the Git profile for a dirgc child: gitEnv when given, otherwise this
// process's environment, with the ambient repository overrides stripped either way.
func gitSpec(gitEnv []string) subprocenv.SubprocessEnvSpec {
	if len(gitEnv) == 0 {
		return subprocenv.Git(nil, "")
	}
	return subprocenv.Git(gitEnv, "")
}

func hasUnlandedCommits(ctx context.Context, laneDir, wtPath, trunkRef string, gitEnv []string) (bool, error) {
	if strings.TrimSpace(trunkRef) == "" {
		trunkRef = "main"
	}
	if !strings.HasPrefix(trunkRef, "refs/") {
		trunkRef = "refs/heads/" + trunkRef
	}
	contained, err := gitIsAncestor(ctx, wtPath, "HEAD", trunkRef, gitEnv)
	if err != nil {
		return true, err
	}
	if contained {
		return false, nil
	}
	for _, name := range []string{"item_base_sha", "base_sha"} {
		raw, readErr := os.ReadFile(filepath.Join(laneDir, name))
		base := strings.TrimSpace(string(raw))
		if readErr == nil && base != "" {
			contained, err = gitIsAncestor(ctx, wtPath, "HEAD", base, gitEnv)
			if err != nil {
				return true, err
			}
			if contained {
				return false, nil
			}
		} else if readErr != nil && !os.IsNotExist(readErr) {
			return true, readErr
		}
	}
	return true, nil
}

func hasPinnedWorktreeHead(ctx context.Context, wtPath string, gitEnv []string) (bool, error) {
	gctx, cancel := context.WithTimeout(ctx, gitStatusTimeout)
	defer cancel()
	cmd := exec.CommandContext(gctx, "git", "-C", wtPath, "rev-parse", "HEAD")
	gitSpec(gitEnv).Apply(cmd)
	head, err := cmd.Output()
	if err != nil {
		return false, err
	}
	cmd = exec.CommandContext(gctx, "git", "-C", wtPath, "for-each-ref", "--format=%(objectname)", "--points-at", strings.TrimSpace(string(head)), "refs/tillr/runs")
	gitSpec(gitEnv).Apply(cmd)
	refs, err := cmd.Output()
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(refs)) != "", nil
}

func gitIsAncestor(ctx context.Context, dir, older, newer string, gitEnv []string) (bool, error) {
	gctx, cancel := context.WithTimeout(ctx, gitStatusTimeout)
	defer cancel()
	cmd := exec.CommandContext(gctx, "git", "-C", dir, "merge-base", "--is-ancestor", older, newer)
	gitSpec(gitEnv).Apply(cmd)
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

func worktreeAdminLocked(worktree string) (bool, error) {
	raw, err := os.ReadFile(filepath.Join(worktree, ".git"))
	if err != nil {
		return false, err
	}
	line := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(line, "gitdir:") {
		return false, fmt.Errorf("invalid worktree gitdir file")
	}
	gitdir := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(worktree, gitdir)
	}
	_, err = os.Lstat(filepath.Join(gitdir, "locked"))
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}

func isWorktreeDirty(ctx context.Context, wtPath string, gitEnv []string) (bool, error) {
	gctx, cancel := context.WithTimeout(ctx, gitStatusTimeout)
	defer cancel()
	cmd := exec.CommandContext(gctx, "git", "-C", wtPath, "--no-optional-locks", "status", "--porcelain", "--untracked-files=normal")
	gitSpec(gitEnv).Apply(cmd)
	out, err := cmd.Output()
	if err != nil {
		return true, err
	}
	return strings.TrimSpace(string(out)) != "", nil
}

func removeWorktreeAndBranch(ctx context.Context, root, wtPath string, gitEnv []string) error {
	branch := worktreeBranch(ctx, wtPath, gitEnv)
	err := runGit(ctx, root, gitEnv, "worktree", "remove", "--force", wtPath)
	if err == nil && strings.HasPrefix(branch, "refs/heads/tillr/") {
		_ = runGit(ctx, root, gitEnv, "update-ref", "-d", branch)
	}
	return err
}

func worktreeBranch(ctx context.Context, wtPath string, gitEnv []string) string {
	gctx, cancel := context.WithTimeout(ctx, gitStatusTimeout)
	defer cancel()
	cmd := exec.CommandContext(gctx, "git", "-C", wtPath, "symbolic-ref", "-q", "HEAD")
	gitSpec(gitEnv).Apply(cmd)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func runGit(ctx context.Context, dir string, gitEnv []string, args ...string) error {
	gctx, cancel := context.WithTimeout(ctx, gitStatusTimeout)
	defer cancel()
	fullArgs := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(gctx, "git", fullArgs...)
	gitSpec(gitEnv).Apply(cmd)
	return cmd.Run()
}

func dirBytes(root string) int64 {
	total, _ := dirBytesCtx(context.Background(), root)
	return total
}

// dirBytesCtx sums regular file sizes under root like dirBytes, but stops as
// soon as ctx is canceled and returns the cancellation error instead of a
// partial total.
func dirBytesCtx(ctx context.Context, root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if err != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			total += fi.Size()
		}
		return nil
	})
	return total, err
}
