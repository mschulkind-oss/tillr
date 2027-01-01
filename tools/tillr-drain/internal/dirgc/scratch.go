package dirgc

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
)

const (
	// DefaultMaxLaneScratchRuns bounds how many completed per-run scratch
	// directories are retained per lane directory.
	DefaultMaxLaneScratchRuns = 2
	// DefaultMaxScratchBytes caps total retained completed lane scratch bytes
	// across all scanned lane roots (2 GiB) so lane scratch cannot grow
	// unboundedly to 50+ GiB.
	DefaultMaxScratchBytes int64 = 2 << 30
	// DefaultMaxLaneScratchBytes caps the completed scratch bytes retained in
	// one lane (512 MiB) so a single lane cannot consume the global budget.
	DefaultMaxLaneScratchBytes int64 = 512 << 20
)

// DefaultPreservedScratchFiles lists drain-reader files copied beside the run
// log (RunDir) before a completed scratch directory is removed.
var DefaultPreservedScratchFiles = []string{
	"graph-exit.json",
	"landing-offer.json",
	"eval.output",
	"replies.jsonl",
}

// ScratchSweepOptions configures one bounded sweep over per-lane scratch/ and
// durable/ directories across .tillr/lanes/, .tillr/items/, and any explicit
// LaneRoot.
type ScratchSweepOptions struct {
	Root              string
	LaneRoot          string
	ActiveRuns        map[string]bool
	ProtectedLanes    map[string]bool
	ProtectedPaths    map[string]bool
	RetainAge         time.Duration
	MaxRunsPerLane    int
	MaxRunsPerLaneSet bool
	MaxTotalBytes     int64
	MaxTotalBytesSet  bool
	// MaxBytesPerLane caps retained completed scratch bytes per lane directory,
	// evicting the oldest first. Zero uses DefaultMaxLaneScratchBytes unless
	// MaxBytesPerLaneSet, in which case zero disables the cap.
	MaxBytesPerLane    int64
	MaxBytesPerLaneSet bool
	// Lanes, when non-empty, restricts the sweep to lane directories with
	// these names.
	Lanes           map[string]bool
	MaxItemsPerPass int
	DryRun          bool
	Now             time.Time
	PreservedFiles  []string
	HasLiveProcess  func(path string) bool
	RemoveDir       func(path string) error
	// RemoveDirContext is preferred over RemoveDir when set. It lets the sweep
	// interrupt a long directory removal after the loop context is canceled.
	RemoveDirContext func(ctx context.Context, path string) error
}

// ScratchSweepEntry records one inspected per-run scratch directory that was
// pruned (or would be pruned in dry-run mode) or skipped.
type ScratchSweepEntry struct {
	Lane    string    `json:"lane"`
	RunID   string    `json:"run_id"`
	Path    string    `json:"path"`
	Reason  string    `json:"reason"`
	Bytes   int64     `json:"bytes,omitempty"`
	ModTime time.Time `json:"mod_time,omitempty"`
}

// ScratchSweepReport summarizes one per-lane scratch sweep pass.
type ScratchSweepReport struct {
	nextExpiry    time.Time
	Pruned        []ScratchSweepEntry `json:"pruned,omitempty"`
	Skipped       []ScratchSweepEntry `json:"skipped,omitempty"`
	KeptCount     int                 `json:"kept_count"`
	KeptBytes     int64               `json:"kept_bytes"`
	DeferredCount int                 `json:"deferred_count,omitempty"`
	FreedBytes    int64               `json:"freed_bytes"`
	Errors        []string            `json:"errors,omitempty"`
}

// CollectLaneRoots returns the deduplicated set of lane root directories for a
// repository: <root>/.tillr/lanes, <root>/.tillr/items, and any explicit extra
// lane root.
func CollectLaneRoots(root, extra string) []string {
	var candidates []string
	if strings.TrimSpace(root) != "" {
		candidates = append(candidates,
			filepath.Join(root, ".tillr", "lanes"),
			filepath.Join(root, ".tillr", "items"),
		)
	}
	if strings.TrimSpace(extra) != "" {
		if abs, err := filepath.Abs(extra); err == nil {
			candidates = append(candidates, abs)
		} else {
			candidates = append(candidates, extra)
		}
	}
	seen := make(map[string]bool, len(candidates))
	out := make([]string, 0, len(candidates))
	for _, c := range candidates {
		clean := filepath.Clean(c)
		if seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	return out
}

type scratchCandidate struct {
	laneKey string
	lane    string
	runID   string
	path    string
	modTime time.Time
	bytes   int64
}

// SweepLaneScratch sweeps stale/completed per-run scratch/ and durable/
// subdirectories across .tillr/lanes/, .tillr/items/, and any explicit
// LaneRoot while protecting active runs and live child processes, preserving
// drain-reader files in RunDir, and enforcing per-lane count and total byte
// retention caps.
func SweepLaneScratch(ctx context.Context, opts ScratchSweepOptions) (ScratchSweepReport, error) {
	var protected protectedPathIndex
	protected.addAll(opts.ProtectedPaths)
	return sweepLaneScratch(ctx, opts, protected.contains)
}

func sweepLaneScratch(ctx context.Context, opts ScratchSweepOptions, pathProtected func(string) bool) (ScratchSweepReport, error) {
	var rep ScratchSweepReport
	laneRoots := CollectLaneRoots(opts.Root, opts.LaneRoot)
	if len(laneRoots) == 0 {
		return rep, nil
	}

	maxRunsPerLane := opts.MaxRunsPerLane
	if !opts.MaxRunsPerLaneSet && maxRunsPerLane <= 0 {
		maxRunsPerLane = DefaultMaxLaneScratchRuns
	}
	if maxRunsPerLane < 0 {
		return rep, fmt.Errorf("dirgc: max lane scratch runs must be >= 0, got %d", maxRunsPerLane)
	}

	maxTotalBytes := opts.MaxTotalBytes
	if !opts.MaxTotalBytesSet && maxTotalBytes <= 0 {
		maxTotalBytes = DefaultMaxScratchBytes
	}
	if maxTotalBytes < 0 {
		return rep, fmt.Errorf("dirgc: max scratch bytes must be >= 0, got %d", maxTotalBytes)
	}

	maxBytesPerLane := opts.MaxBytesPerLane
	if !opts.MaxBytesPerLaneSet && maxBytesPerLane <= 0 {
		maxBytesPerLane = DefaultMaxLaneScratchBytes
	}
	if maxBytesPerLane < 0 {
		return rep, fmt.Errorf("dirgc: max lane scratch bytes must be >= 0, got %d", maxBytesPerLane)
	}

	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	var cutoff time.Time
	if opts.RetainAge > 0 {
		cutoff = now.Add(-opts.RetainAge)
	}

	preservedFiles := opts.PreservedFiles
	if preservedFiles == nil {
		preservedFiles = DefaultPreservedScratchFiles
	}
	removeDir := opts.RemoveDir
	if removeDir == nil {
		removeDir = os.RemoveAll
	}

	byLane := map[string][]scratchCandidate{}
	for _, laneRoot := range laneRoots {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		info, err := os.Lstat(laneRoot)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			rep.Errors = append(rep.Errors, fmt.Sprintf("stat %s: %v", laneRoot, err))
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			continue
		}
		laneEntries, err := os.ReadDir(laneRoot)
		if err != nil {
			rep.Errors = append(rep.Errors, fmt.Sprintf("reading %s: %v", laneRoot, err))
			continue
		}
		for _, le := range laneEntries {
			if err := ctx.Err(); err != nil {
				return rep, err
			}
			laneName := le.Name()
			if strings.HasPrefix(laneName, ".") || le.Type()&os.ModeSymlink != 0 || !le.IsDir() {
				continue
			}
			if len(opts.Lanes) > 0 && !opts.Lanes[laneName] {
				continue
			}
			if opts.ProtectedLanes[laneName] {
				rep.Skipped = append(rep.Skipped, ScratchSweepEntry{Lane: laneName, Path: filepath.Join(laneRoot, laneName), Reason: "active-item"})
				continue
			}
			laneDir := filepath.Join(laneRoot, laneName)
			if err := scanLaneScratchSubdirs(ctx, laneDir, laneName, opts, pathProtected, &rep, byLane); err != nil {
				return rep, err
			}
		}
	}

	type markedCandidate struct {
		scratchCandidate
		reason string
	}
	var toPrune []markedCandidate
	var kept []scratchCandidate

	// 1. Apply age expiry and per-lane completed run count cap.
	for _, items := range byLane {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		sort.Slice(items, func(i, j int) bool {
			if !items[i].modTime.Equal(items[j].modTime) {
				return items[i].modTime.After(items[j].modTime)
			}
			return items[i].runID > items[j].runID
		})
		keptInLane := 0
		var laneBytes int64
		for _, c := range items {
			if err := ctx.Err(); err != nil {
				return rep, err
			}
			if !cutoff.IsZero() && !c.modTime.After(cutoff) {
				toPrune = append(toPrune, markedCandidate{scratchCandidate: c, reason: "expired-age"})
				continue
			}
			if !cutoff.IsZero() {
				noteNextExpiry(&rep.nextExpiry, now.Add(c.modTime.Sub(cutoff)))
			}
			if maxRunsPerLane > 0 && keptInLane >= maxRunsPerLane {
				toPrune = append(toPrune, markedCandidate{scratchCandidate: c, reason: "exceeds-lane-cap"})
				continue
			}
			if maxBytesPerLane > 0 && keptInLane > 0 && laneBytes+c.bytes > maxBytesPerLane {
				toPrune = append(toPrune, markedCandidate{scratchCandidate: c, reason: "exceeds-lane-byte-cap"})
				continue
			}
			keptInLane++
			laneBytes += c.bytes
			kept = append(kept, c)
		}
	}

	// 2. Enforce total byte cap across all kept completed scratch directories,
	// evicting oldest entries first.
	var totalKeptBytes int64
	for _, c := range kept {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		totalKeptBytes += c.bytes
	}
	if maxTotalBytes > 0 && totalKeptBytes > maxTotalBytes {
		sort.Slice(kept, func(i, j int) bool {
			if !kept[i].modTime.Equal(kept[j].modTime) {
				return kept[i].modTime.Before(kept[j].modTime)
			}
			return kept[i].path < kept[j].path
		})
		evictIdx := 0
		for evictIdx < len(kept) && totalKeptBytes > maxTotalBytes {
			if err := ctx.Err(); err != nil {
				return rep, err
			}
			c := kept[evictIdx]
			totalKeptBytes -= c.bytes
			toPrune = append(toPrune, markedCandidate{scratchCandidate: c, reason: "exceeds-byte-cap"})
			evictIdx++
		}
		kept = kept[evictIdx:]
	}

	rep.KeptCount = len(kept)
	rep.KeptBytes = totalKeptBytes

	// 3. Prune oldest first so bounded passes reclaim the stalest scratch first.
	sort.Slice(toPrune, func(i, j int) bool {
		if !toPrune[i].modTime.Equal(toPrune[j].modTime) {
			return toPrune[i].modTime.Before(toPrune[j].modTime)
		}
		return toPrune[i].path < toPrune[j].path
	})

	pruned := 0
	for _, c := range toPrune {
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		if opts.MaxItemsPerPass > 0 && pruned >= opts.MaxItemsPerPass {
			rep.DeferredCount++
			continue
		}
		if !opts.DryRun {
			if opts.Root != "" && len(preservedFiles) > 0 {
				if err := preserveRunScratchFiles(ctx, opts.Root, c.path, c.runID, preservedFiles); err != nil {
					if ctxErr := ctx.Err(); ctxErr != nil {
						return rep, ctxErr
					}
					rep.Errors = append(rep.Errors, fmt.Sprintf("preserving scratch files %s: %v", c.path, err))
					continue
				}
			}
			var removeErr error
			if opts.RemoveDirContext != nil {
				removeErr = opts.RemoveDirContext(ctx, c.path)
			} else {
				removeErr = removeDir(c.path)
			}
			if err := ctx.Err(); err != nil {
				return rep, err
			}
			if removeErr != nil {
				rep.Errors = append(rep.Errors, fmt.Sprintf("removing scratch %s: %v", c.path, removeErr))
				continue
			}
		}
		pruned++
		rep.FreedBytes += c.bytes
		rep.Pruned = append(rep.Pruned, ScratchSweepEntry{
			Lane:    c.lane,
			RunID:   c.runID,
			Path:    c.path,
			Reason:  c.reason,
			Bytes:   c.bytes,
			ModTime: c.modTime,
		})
	}

	return rep, nil
}

// scanLaneScratchSubdirs collects candidates under one lane directory. It checks
// ctx before every base and run entry, and again after the live-process probe
// and inside the size walk, so a canceled loop stops the scan without walking
// the remaining scratch trees. It returns the cancellation error when stopped.
func scanLaneScratchSubdirs(ctx context.Context, laneDir, laneName string, opts ScratchSweepOptions, pathProtected func(string) bool, rep *ScratchSweepReport, byLane map[string][]scratchCandidate) error {
	var bases []string
	for _, sub := range []string{"scratch", "durable"} {
		bases = append(bases, filepath.Join(laneDir, sub))
	}
	if nodeEntries, err := os.ReadDir(filepath.Join(laneDir, "nodes")); err == nil {
		for _, ne := range nodeEntries {
			if strings.HasPrefix(ne.Name(), ".") || ne.Type()&os.ModeSymlink != 0 || !ne.IsDir() {
				continue
			}
			for _, sub := range []string{"scratch", "durable"} {
				bases = append(bases, filepath.Join(laneDir, "nodes", ne.Name(), sub))
			}
		}
	}

	for _, base := range bases {
		if err := ctx.Err(); err != nil {
			return err
		}
		binfo, err := os.Lstat(base)
		if err != nil || binfo.Mode()&os.ModeSymlink != 0 || !binfo.IsDir() {
			continue
		}
		entries, err := os.ReadDir(base)
		if err != nil {
			rep.Errors = append(rep.Errors, fmt.Sprintf("reading %s: %v", base, err))
			continue
		}
		for _, ent := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			runID := ent.Name()
			if strings.HasPrefix(runID, ".") {
				continue
			}
			fullPath := filepath.Join(base, runID)
			if ent.Type()&os.ModeSymlink != 0 {
				rep.Skipped = append(rep.Skipped, ScratchSweepEntry{Lane: laneName, RunID: runID, Path: fullPath, Reason: "symlink"})
				continue
			}
			if !ent.IsDir() {
				continue
			}
			if opts.ActiveRuns[runID] {
				rep.Skipped = append(rep.Skipped, ScratchSweepEntry{Lane: laneName, RunID: runID, Path: fullPath, Reason: "active-run"})
				continue
			}
			if pathProtected(fullPath) {
				rep.Skipped = append(rep.Skipped, ScratchSweepEntry{Lane: laneName, RunID: runID, Path: fullPath, Reason: "proof-referenced"})
				continue
			}
			live := opts.HasLiveProcess != nil && opts.HasLiveProcess(fullPath)
			// The probe may cancel the loop on any result, so check here before
			// either skipping this run or collecting it.
			if err := ctx.Err(); err != nil {
				return err
			}
			if live {
				rep.Skipped = append(rep.Skipped, ScratchSweepEntry{Lane: laneName, RunID: runID, Path: fullPath, Reason: "live-process"})
				continue
			}
			var modTime time.Time
			if fi, err := ent.Info(); err == nil {
				modTime = fi.ModTime().UTC()
			}
			size, err := dirBytesCtx(ctx, fullPath)
			if err != nil {
				return err
			}
			byLane[laneDir] = append(byLane[laneDir], scratchCandidate{
				laneKey: laneDir,
				lane:    laneName,
				runID:   runID,
				path:    fullPath,
				modTime: modTime,
				bytes:   size,
			})
		}
	}
	return nil
}

func preserveRunScratchFiles(ctx context.Context, root, scratchRunDir, runID string, scratchFiles []string) error {
	if root == "" || runID == "" {
		return nil
	}
	dstDir := drainmodel.RunDir(root, runID)
	for _, name := range scratchFiles {
		if err := ctx.Err(); err != nil {
			return err
		}
		src := filepath.Join(scratchRunDir, name)
		info, err := os.Stat(src)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if info.IsDir() {
			continue
		}
		dst := filepath.Join(dstDir, name)
		if _, err := os.Stat(dst); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return err
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(dstDir, 0o755); err != nil {
			return err
		}
		pending := dst + ".pending"
		if err := os.WriteFile(pending, data, 0o644); err != nil {
			return err
		}
		if err := os.Rename(pending, dst); err != nil {
			return err
		}
	}
	return nil
}
