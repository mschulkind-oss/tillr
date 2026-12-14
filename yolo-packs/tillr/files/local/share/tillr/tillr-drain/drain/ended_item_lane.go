package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/lanelock"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-drain/internal/splitclosing"
	"github.com/mschulkind-oss/tillr-drain/internal/stagelaunch"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// preservedScratchFiles names files that a drain reader may read from a run's scratch
// directory and that are copied beside the run's log (RunDir) before scratch is deleted:
//   - graph-exit.json: workflow no-commit exit record (also written to RunDir directly)
//   - landing-offer.json: worker landing offer
//   - eval.output: evaluator / judge verdict output
//   - replies.jsonl: comment batch replies
var preservedScratchFiles = []string{
	graphExitFile,
	landingOfferFile,
	evalOutputFile,
	commentRepliesFile,
}

// terminalItemState answers the item's state and whether it has ended for good (any
// finished state in the store's definition, or removed from items).
func (l *Loop) terminalItemState(ctx context.Context, itemID string) (string, bool, error) {
	if l.cfg.Store == "" || itemID == "" {
		return "", false, nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return "", false, err
	}
	defer s.Close()
	var state string
	var ended bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		var kind string
		state, kind, err = readItemStateAndKind(r, itemID)
		if err == sql.ErrNoRows {
			state, ended = "removed", true
			return nil
		}
		if err != nil {
			return err
		}
		ended = lifecycleFor(declared.Parsed, kind).IsFinished(state)
		return nil
	})
	return state, ended, err
}

// runItemTerminalState answers the item, its state, and whether it has ended for good.
func (l *Loop) runItemTerminalState(ctx context.Context, runID string) (itemID, state string, ended bool, err error) {
	if l.cfg.Store == "" || runID == "" {
		return "", "", false, nil
	}
	itemID, err = l.preservationItem(ctx, runID)
	if err != nil {
		return "", "", false, nil
	}
	state, ended, err = l.terminalItemState(ctx, itemID)
	return itemID, state, ended, err
}

// runItemTerminal answers whether the item owning runID is already in a finished state.
func (l *Loop) runItemTerminal(ctx context.Context, runID string) (bool, error) {
	_, _, ended, err := l.runItemTerminalState(ctx, runID)
	return ended, err
}

// saveEndedItemWork snapshots uncommitted files left in lane by an ended item's run
// under refs/tillr/ended/<runID> and records drain.ended-work-saved. It never discards
// uncommitted work: if saving fails, it returns the error before any caller resets the lane.
func (l *Loop) saveEndedItemWork(ctx context.Context, lane, runID, itemID, itemState, reason string) (bool, error) {
	if l.nonLanding || runID == "" {
		return false, nil
	}
	if err := checkRunID(runID); err != nil {
		return false, err
	}
	target := l.laneTarget(lane)
	if l.laneWorktreeMissing(lane) {
		return false, nil
	}
	if _, err := os.Stat(target); os.IsNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pinTimeout)
	defer cancel()
	if err := l.clearStaleIndexLock(ctx, lane, runID); err != nil {
		return false, err
	}
	status, err := l.git(ctx, target, "--no-optional-locks", "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(status) == "" {
		return false, nil
	}
	snapshot, err := l.snapshotWork(ctx, lane, runID)
	if err != nil {
		return false, err
	}
	boundErr := snapshot.BoundError(lane, runID)
	if len(snapshot.Files) == 0 && len(snapshot.IndexFiles) == 0 {
		return false, boundErr
	}
	ref := endedWorkPrefix + runID
	refs, err := l.git(ctx, target, "for-each-ref", "--format=%(refname)", ref)
	if err != nil {
		return false, err
	}
	exists := false
	for _, name := range strings.Split(refs, "\n") {
		if name == ref {
			exists = true
		}
	}
	var p EndedWorkSaved
	if exists {
		body, err := l.git(ctx, target, "show", "-s", "--format=%B", ref)
		if err != nil {
			return false, err
		}
		if err := json.Unmarshal([]byte(body), &p); err != nil {
			return false, fmt.Errorf("reading saved ended work %s: %w", ref, err)
		}
		if p.RunID != runID || p.Ref != ref {
			return false, Externalf("saved ended work ref %s names a different run", ref)
		}
		if err := l.snapshotCovered(ctx, target, ref, snapshot.Tree, snapshot.Files); err != nil {
			return false, err
		}
		indexRef := p.IndexRef
		if indexRef == "" {
			indexRef = ref
		}
		if err := l.snapshotCovered(ctx, target, indexRef, snapshot.IndexTree, snapshot.IndexFiles); err != nil {
			return false, err
		}
		if p.KeptFiles == 0 && (len(p.Files) > 0 || len(p.IndexFiles) > 0) {
			keptFiles, keptBytes, err := l.measureEndedWorkKept(ctx, target, snapshot, p.IndexRef != "")
			if err != nil {
				return false, err
			}
			p.KeptFiles = keptFiles
			p.KeptBytes = keptBytes
		}
	} else {
		if itemState == "" {
			itemState = "closed"
		}
		hasSeparateIndex := snapshot.IndexTree != snapshot.Head && snapshot.IndexTree != snapshot.Tree
		keptFiles, keptBytes, err := l.measureEndedWorkKept(ctx, target, snapshot, hasSeparateIndex)
		if err != nil {
			return false, err
		}
		p = EndedWorkSaved{
			RunID:      runID,
			ItemID:     itemID,
			ItemState:  itemState,
			LaneID:     lane,
			Ref:        ref,
			Repository: target,
			Reason:     reason,
			KeptFiles:  keptFiles,
			KeptBytes:  keptBytes,
			Files:      snapshot.Files,
			Summary:    snapshot.Summary,
			Unmerged:   snapshot.Unmerged,

			UntrackedFiles:   snapshot.Untracked.Files,
			UntrackedBytes:   snapshot.Untracked.Bytes,
			TopUntrackedDirs: snapshot.Untracked.TopDirs,
			SkippedSpecial:   snapshot.Untracked.Skipped,
		}
		if same, ok := l.sharesRepository(ctx, target); ok && same {
			p.Repository = l.cfg.Root
		}
		args := []string{"commit-tree", snapshot.Tree, "-p", snapshot.Head}
		if hasSeparateIndex {
			staged, err := l.git(ctx, target, "commit-tree", snapshot.IndexTree, "-p", snapshot.Head, "-m", "Staged contents of ended item run "+runID)
			if err != nil {
				return false, err
			}
			args = append(args, "-p", strings.TrimSpace(staged))
			p.IndexRef = ref + "^2"
			p.IndexFiles = snapshot.IndexFiles
			p.Summary += "; staged index: " + snapshot.IndexSummary
		}
		if len(snapshot.Unmerged) > 0 {
			p.Summary += "; unmerged in the lane's index: " + strings.Join(snapshot.Unmerged, ", ") + " (kept as the working copy has them)"
		}
		if snapshot.IndexNote != "" {
			p.Summary += "; " + snapshot.IndexNote
		}
		if boundErr != nil {
			p.Summary += "; " + boundErr.Error()
		}
		if err := l.writeEndedWorkRef(ctx, target, p, args...); err != nil {
			return false, err
		}
	}
	recorded, err := l.endedWorkRecorded(ctx, runID, ref)
	if err != nil {
		return false, err
	}
	if !recorded {
		if err := appendJudgment(ctx, l.cfg.Store, endedWorkSavedKind, "run", runID, p.ForEvent(), l.cfg.Now().UTC()); err != nil {
			return false, err
		}
		l.reportf("loop: saved uncommitted work from ended item %s (%s) on %s at %s: %s\n", p.ItemID, p.ItemState, lane, p.Ref, p.Summary)
	}
	return true, boundErr
}

// endedSaveRefusal is the lane refusal for an ended item's save that failed. A save that
// kept tracked edits but left over-bound untracked files on disk names that condition, so
// triage fixes the ignore rules; any other failure keeps the uncommitted-work reason.
func endedSaveRefusal(lane, runID, itemID, itemState string, err error) *LaneRefusalError {
	if bound := lanepool.AsUntrackedBound(err); bound != nil {
		refusal := asLaneRefusal(laneRefusalf(lane, ReasonUntrackedSaveBoundExceeded,
			"add the build output to .gitignore or remove it, then clear the lane deliberately",
			"lane %s holds untracked files from ended item %s (%s) that were not saved: %s",
			lane, itemID, itemState, bound))
		refusal.LeftBy = formatLeftBy(runID, itemID)
		return refusal
	}
	refusal := asLaneRefusal(laneRefusalf(lane, ReasonLaneUncommittedWork,
		"commit or remove the files, or reset the lane deliberately",
		"lane %s holds uncommitted work from ended item %s (%s) that could not be saved: %v",
		lane, itemID, itemState, err))
	refusal.LeftBy = formatLeftBy(runID, itemID)
	return refusal
}

func (l *Loop) queryEndedLaneRows(r *store.Reader, query string, args ...any) (*sql.Rows, error) {
	if l != nil && l.cfg.EndedLaneQuery != nil {
		l.cfg.EndedLaneQuery(query, args)
	}
	return r.Query(query, args...)
}

func (l *Loop) queryEndedLaneRow(r *store.Reader, query string, args ...any) *sql.Row {
	if l != nil && l.cfg.EndedLaneQuery != nil {
		l.cfg.EndedLaneQuery(query, args)
	}
	return r.QueryRow(query, args...)
}

type endedLaneOwner struct {
	runID      string
	itemID     string
	seq        int64
	fromRuns   bool
	finishedAt int64
	startedAt  int64
}

func (c endedLaneOwner) newerOrEqual(prev endedLaneOwner) bool {
	if c.seq != prev.seq {
		return c.seq > prev.seq
	}
	if c.fromRuns != prev.fromRuns {
		return c.fromRuns
	}
	if !c.fromRuns {
		return true
	}
	if c.finishedAt != prev.finishedAt {
		return c.finishedAt > prev.finishedAt
	}
	if c.startedAt != prev.startedAt {
		return c.startedAt > prev.startedAt
	}
	return c.runID >= prev.runID
}

type reclaimedCleanLane struct {
	runID string
	epoch int
}

type endedLaneHistory struct {
	storePath     string
	lastSeq       int64
	eventOwners   map[string]endedLaneOwner
	cleanLanes    map[string]reclaimedCleanLane
	lastOvershoot string // canonical JSON of the last recorded drain.worktree-budget-overshoot payload
}

type endedLaneEventPayload struct {
	ParentRunID string `json:"parent_run_id"`
	Decision    struct {
		ItemID string `json:"item_id"`
		LaneID string `json:"lane_id"`
	} `json:"decision"`
}

type endedLaneCandidate struct {
	lane       string
	runID      string
	itemID     string
	itemState  string
	trunkAfter string
}

type poolScratchEntry struct {
	lane  string
	sub   string
	runID string
}

type poolScratchCandidate struct {
	lane       string
	sub        string
	runID      string
	itemID     string
	itemState  string
	trunkAfter string
}

func (l *Loop) removeEndedDir(path string) error {
	if l != nil && l.cfg.RemoveEndedDir != nil {
		return l.cfg.RemoveEndedDir(path)
	}
	return lanepool.RemoveEndedDir(path)
}

func isPrunableEndedArtifact(name string) bool {
	return (strings.HasPrefix(name, "run-") && strings.HasSuffix(name, ".log")) ||
		strings.HasSuffix(name, ".report.md") ||
		name == BriefFile
}

func isTerminalItemState(def definition.Definition, kind, state string) bool {
	return lifecycleFor(def, kind).IsFinished(state) || state == "superseded"
}

func isStaticTerminalState(state string) bool {
	return state == StateLanded || state == "closed" || state == "resolved-elsewhere" || state == "superseded" || state == "removed"
}

func (l *Loop) hasCollectableDir(lane string) bool {
	if _, err := os.Stat(l.laneTarget(lane)); err == nil {
		return true
	}
	dir := l.laneDirPath(lane)
	for _, sub := range []string{"scratch", "durable"} {
		if _, err := os.Stat(filepath.Join(dir, sub)); err == nil {
			return true
		}
	}
	if nodeEntries, err := os.ReadDir(filepath.Join(dir, "nodes")); err == nil {
		for _, ne := range nodeEntries {
			if !ne.IsDir() || strings.HasPrefix(ne.Name(), ".") {
				continue
			}
			nodeDir := filepath.Join(dir, "nodes", ne.Name())
			for _, sub := range []string{"worktree", "scratch", "durable"} {
				if _, err := os.Stat(filepath.Join(nodeDir, sub)); err == nil {
					return true
				}
			}
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	if len(entries) == 0 {
		return true
	}
	for _, entry := range entries {
		if !entry.IsDir() && isPrunableEndedArtifact(entry.Name()) {
			return true
		}
	}
	return false
}

func (l *Loop) scanPoolScratchEntries(lane string) []poolScratchEntry {
	dir := l.laneDirPath(lane)
	var out []poolScratchEntry
	for _, sub := range []string{"scratch", "durable"} {
		entries, err := os.ReadDir(filepath.Join(dir, sub))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			out = append(out, poolScratchEntry{lane: lane, sub: sub, runID: e.Name()})
		}
	}
	return out
}

func (l *Loop) landingProven(ctx context.Context, trunkAfter string) (bool, error) {
	if trunkAfter == "" {
		return false, nil
	}
	greenOut, err := l.git(ctx, l.cfg.Root, "for-each-ref", "--format=%(objectname)", GreenRef)
	if err != nil {
		return false, err
	}
	green := strings.TrimSpace(greenOut)
	if green == "" {
		return false, nil
	}
	cmd := exec.CommandContext(ctx, "git", "-C", l.cfg.Root, "merge-base", "--is-ancestor", trunkAfter, green)
	if err := cmd.Run(); err == nil {
		return true, nil
	} else if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
		return false, nil
	} else {
		return false, err
	}
}

func preserveRunScratchFiles(root, scratchRunDir, runID string) error {
	return lanepool.PreserveRunScratchFiles(root, scratchRunDir, runID, preservedScratchFiles)
}

func preserveLaneScratchFiles(root, subDir string) error {
	return lanepool.PreserveLaneScratchFiles(root, subDir, preservedScratchFiles)
}

func (l *Loop) dirHasLiveChildProcess(dir string) bool {
	return l.liveChildProcessChecker()(dir)
}

func (l *Loop) recordCollectionCompleted(ctx context.Context, itemID, itemState, laneID string, deleted []string) {
	lanepool.RecordCollectionCompleted(ctx, l.cfg.Store, l.cfg.Now(), itemID, itemState, laneID, deleted, l.reportf)
}

func (l *Loop) recordCollectionFailed(ctx context.Context, itemID, itemState, laneID, dir string, err error) {
	lanepool.RecordCollectionFailed(ctx, l.cfg.Store, l.cfg.Now(), itemID, itemState, laneID, dir, err, l.reportf)
}

func (l *Loop) deleteIdleItemLaneRow(ctx context.Context, lane string) (bool, error) {
	return lanepool.DeleteIdleItemLaneRow(ctx, l.cfg.Store, lane)
}

func (l *Loop) warmLanePool() *lanepool.WarmPool {
	if l == nil {
		return nil
	}
	poolCfg := l.postLandingSettings().Pool
	if !poolCfg.EffectiveEnabled() {
		return nil
	}
	if stager, ok := l.cfg.Stage.(*LaneStager); ok && stager.WarmPool != nil {
		stager.WarmPool.SetMaxSlots(ordinaryLaneCount(l.lanes()), int(expressLaneCount(l.lanes())))
		return stager.WarmPool
	}
	if steps, ok := l.cfg.Steps.(*ProcessSteps); ok {
		wp := steps.WarmLanePool(poolCfg, ordinaryLaneCount(l.lanes()), int(expressLaneCount(l.lanes())))
		if stager, ok := l.cfg.Stage.(*LaneStager); ok && stager.WarmPool == nil {
			stager.WarmPool = wp
		}
		return wp
	}
	return nil
}

func (l *Loop) deleteWorktreeAtPath(ctx context.Context, worktree string) error {
	if l.cfg.RemoveEndedDir != nil {
		if err := l.cfg.RemoveEndedDir(worktree); err != nil {
			return err
		}
	}
	if info, err := os.Lstat(worktree); err == nil && info.Mode()&os.ModeSymlink != 0 {
		target, _ := filepath.EvalSymlinks(worktree)
		if target == "" {
			if raw, rerr := os.Readlink(worktree); rerr == nil && raw != "" {
				if !filepath.IsAbs(raw) {
					raw = filepath.Join(filepath.Dir(worktree), raw)
				}
				target = filepath.Clean(raw)
			}
		}
		if err := os.Remove(worktree); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("removing warm lane symlink %s: %w", worktree, err)
		}
		if wp := l.warmLanePool(); wp != nil && target != "" && wp.Owns(target) {
			wp.Release(ctx, target)
		}
		return nil
	}
	return withWorktreeRegistryLock(ctx, l.cfg.Root, func() error {
		// Git neither removes nor prunes a locked registration, so deleting the directory
		// of one would leave the branch claimed by a path that no longer exists. An
		// abandoned "initializing" lock is released first; any other lock leaves the
		// directory and its registration alone.
		if err := releaseAbandonedRegistration(ctx, l.cfg.Root, worktree); err != nil {
			return err
		}
		if _, err := l.git(ctx, l.cfg.Root, "worktree", "remove", "--force", worktree); err != nil {
			if rmErr := os.RemoveAll(worktree); rmErr != nil {
				return fmt.Errorf("git worktree remove: %v; remove dir: %w", err, rmErr)
			}
		}
		if _, err := l.git(ctx, l.cfg.Root, "worktree", "prune"); err != nil {
			return err
		}
		return nil
	})
}

func (l *Loop) deleteEndedItemWorktree(ctx context.Context, c endedLaneCandidate) error {
	end := l.beginLaneStaging(c.lane)
	defer end()
	if err := l.restoreForkDelivery(ctx, c.lane, c.runID); err != nil {
		return fmt.Errorf("restoring fork checkout before collection: %w", err)
	}
	return l.deleteWorktreeAtPath(ctx, l.laneTarget(c.lane))
}

// collectItemNodeDirs removes per-node worktrees and scratch/durable subdirectories
// under <laneDir>/nodes/<nodeKey>/, leaving any direct files under nodes/ untouched.
func (l *Loop) collectItemNodeDirs(ctx context.Context, laneID, itemID, itemState string) ([]string, bool) {
	nodesDir := filepath.Join(l.laneDirPath(laneID), "nodes")
	nodeEntries, err := os.ReadDir(nodesDir)
	if err != nil {
		if !os.IsNotExist(err) {
			l.recordCollectionFailed(ctx, itemID, itemState, laneID, nodesDir, err)
			return nil, false
		}
		return nil, true
	}
	var deleted []string
	for _, ne := range nodeEntries {
		if !ne.IsDir() || strings.HasPrefix(ne.Name(), ".") {
			continue
		}
		nodeDir := filepath.Join(nodesDir, ne.Name())
		if l.dirHasLiveChildProcess(nodeDir) {
			continue
		}
		nodeWT := filepath.Join(nodeDir, "worktree")
		if _, statErr := os.Stat(nodeWT); statErr == nil {
			if err := l.deleteWorktreeAtPath(ctx, nodeWT); err != nil {
				l.recordCollectionFailed(ctx, itemID, itemState, laneID, nodeWT, err)
				return deleted, false
			}
			deleted = append(deleted, "nodes/"+ne.Name()+"/worktree")
		}
		for _, sub := range []string{"scratch", "durable"} {
			subPath := filepath.Join(nodeDir, sub)
			if _, statErr := os.Stat(subPath); os.IsNotExist(statErr) {
				continue
			} else if statErr != nil {
				l.recordCollectionFailed(ctx, itemID, itemState, laneID, subPath, statErr)
				return deleted, false
			}
			if err := preserveLaneScratchFiles(l.cfg.Root, subPath); err != nil {
				l.recordCollectionFailed(ctx, itemID, itemState, laneID, subPath, err)
				return deleted, false
			}
			if err := l.removeEndedDir(subPath); err != nil {
				l.recordCollectionFailed(ctx, itemID, itemState, laneID, subPath, err)
				return deleted, false
			}
			deleted = append(deleted, "nodes/"+ne.Name()+"/"+sub)
		}
		if rem, rErr := os.ReadDir(nodeDir); rErr == nil && len(rem) == 0 {
			_ = os.Remove(nodeDir)
		}
	}
	if rem, rErr := os.ReadDir(nodesDir); rErr == nil && len(rem) == 0 {
		_ = os.Remove(nodesDir)
	}
	return deleted, true
}

func (l *Loop) recordCleanEndedLane(lane, runID string, epochBefore int, restored bool) {
	l.mu.Lock()
	staging := l.stagingLanes[lane] > 0
	epochNow := l.laneChanges[lane]
	l.mu.Unlock()
	if staging || (!restored && epochNow != epochBefore) {
		return
	}
	if l.endedLanes.cleanLanes == nil {
		l.endedLanes.cleanLanes = map[string]reclaimedCleanLane{}
	}
	l.endedLanes.cleanLanes[lane] = reclaimedCleanLane{runID: runID, epoch: epochNow}
}

// Policy (OQ-EW3, Option A): within the [preservation] bounds, save then reclaim, with the
// standing drain-ended-work-saved alert; over a bound or on a failed save, hold the checkout
// in place with a lane refusal and delete or reset nothing.
//
// reclaimEndedItemLanes saves uncommitted work left in idle lanes whose most recent run
// belonged to an item that has ended for good (closed, resolved-elsewhere, landed, or
// removed), records drain.ended-work-saved, and restores each pool lane's worktree so the
// next item can stage onto it without hitting lane-holds-uncommitted-work.
//
// For an item directory whose item has ended (closed, removed, resolved elsewhere, or
// landed and contained in refs/tillr/green), it deletes the worktree (via Git and pruned
// under withWorktreeRegistryLock), deletes scratch and any older durable directory, and
// deletes the item's idle row in lanes. For a pool lane, it deletes the scratch of any
// ended run whose item has ended without touching the pool lane's worktree.
func (l *Loop) reclaimEndedItemLanes(ctx context.Context) error {
	if l.nonLanding || l.cfg.Store == "" || l.cfg.LaneRoot == "" {
		return nil
	}
	entries, err := os.ReadDir(l.cfg.LaneRoot)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var onDisk []string
	var poolScratchOnDisk []poolScratchEntry
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		lane := entry.Name()
		if l.hasLaneCondition(lane, ReasonLaneChildren) {
			continue
		}
		if drainmodel.IsPoolLaneName(lane) {
			if _, err := os.Stat(l.laneTarget(lane)); err == nil {
				onDisk = append(onDisk, lane)
			}
			poolScratchOnDisk = append(poolScratchOnDisk, l.scanPoolScratchEntries(lane)...)
		} else if l.hasCollectableDir(lane) {
			onDisk = append(onDisk, lane)
		}
	}
	if len(onDisk) == 0 && len(poolScratchOnDisk) == 0 {
		return nil
	}
	sort.Strings(onDisk)
	sort.Slice(poolScratchOnDisk, func(i, j int) bool {
		if poolScratchOnDisk[i].lane != poolScratchOnDisk[j].lane {
			return poolScratchOnDisk[i].lane < poolScratchOnDisk[j].lane
		}
		if poolScratchOnDisk[i].sub != poolScratchOnDisk[j].sub {
			return poolScratchOnDisk[i].sub < poolScratchOnDisk[j].sub
		}
		return poolScratchOnDisk[i].runID < poolScratchOnDisk[j].runID
	})

	l.endedLaneMu.Lock()
	defer l.endedLaneMu.Unlock()

	epochsBefore := make(map[string]int, len(onDisk))
	activeRunIDs := map[string]bool{}
	l.mu.Lock()
	filtered := onDisk[:0]
	for _, lane := range onDisk {
		if l.stagingLanes[lane] > 0 {
			continue
		}
		epochsBefore[lane] = l.laneChanges[lane]
		filtered = append(filtered, lane)
	}
	onDisk = filtered
	filteredScratch := poolScratchOnDisk[:0]
	for _, ps := range poolScratchOnDisk {
		if l.stagingLanes[ps.lane] > 0 {
			continue
		}
		filteredScratch = append(filteredScratch, ps)
	}
	poolScratchOnDisk = filteredScratch
	for id := range l.active {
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
	// A split-closing run's lane names no item, so the item lookup below would read it
	// as removed; a closing run this process is running or settling keeps its lane.
	closingLanes := map[string]bool{}
	for id := range l.splitClosing.active {
		activeRunIDs[id] = true
		closingLanes[splitclosing.LaneID(id)] = true
	}
	for id := range l.splitClosing.results {
		activeRunIDs[id] = true
		closingLanes[splitclosing.LaneID(id)] = true
	}
	l.mu.Unlock()
	if len(onDisk) == 0 && len(poolScratchOnDisk) == 0 {
		return nil
	}

	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var candidates []endedLaneCandidate
	var poolScratchCandidates []poolScratchCandidate
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		busy := map[string]bool{}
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
			busy[lane] = true
			if runID != "" {
				leasedRunIDs[runID] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		// A split-closing run the store records as started and not yet settled keeps
		// its lane too (after a restart, before the loop reads the run's result).
		running, err := splitclosing.RunningLanes(r)
		if err != nil {
			return err
		}
		for lane := range running {
			closingLanes[lane] = true
		}
		for lane := range closingLanes {
			busy[lane] = true
		}

		idleLanes := make([]string, 0, len(onDisk))
		for _, lane := range onDisk {
			if !busy[lane] {
				idleLanes = append(idleLanes, lane)
			}
		}
		if len(idleLanes) == 0 && len(poolScratchOnDisk) == 0 {
			return nil
		}

		var declared definition.Record
		declaredLoaded := false
		loadDeclared := func() error {
			if declaredLoaded {
				return nil
			}
			d, err := definition.ForReader(r)
			if err != nil {
				return err
			}
			declared = d
			declaredLoaded = true
			return nil
		}

		states := map[string]string{}
		kinds := map[string]string{}
		existsByItem := map[string]bool{}
		trunkAfterByItem := map[string]string{}
		hasKindCol, kindColErr := hasItemsKindColumn(r)
		if kindColErr != nil {
			return kindColErr
		}
		lookupItem := func(itemID string) (state, kind string, exists bool, err error) {
			if st, seen := states[itemID]; seen {
				return st, kinds[itemID], existsByItem[itemID], nil
			}
			if hasKindCol {
				err = l.queryEndedLaneRow(r, `SELECT state, COALESCE(kind, '') FROM items WHERE item_id = ?`, itemID).Scan(&state, &kind)
			} else {
				err = l.queryEndedLaneRow(r, `SELECT state FROM items WHERE item_id = ?`, itemID).Scan(&state)
			}
			if err == sql.ErrNoRows {
				exists = false
			} else if err != nil {
				return "", "", false, err
			} else {
				exists = true
			}
			states[itemID], kinds[itemID], existsByItem[itemID] = state, kind, exists
			return state, kind, exists, nil
		}
		lookupTrunkAfter := func(itemID string) (string, error) {
			if ta, ok := trunkAfterByItem[itemID]; ok {
				return ta, nil
			}
			ta, err := latestLandedTrunkAfter(r, itemID)
			if err != nil {
				return "", err
			}
			trunkAfterByItem[itemID] = ta
			return ta, nil
		}

		var endedIdle []endedLaneCandidate
		if len(idleLanes) > 0 {
			head, err := r.EventHeadSeq()
			if err != nil {
				return err
			}
			since := l.endedLanes.lastSeq
			var nextEventOwners map[string]endedLaneOwner
			if l.endedLanes.storePath != l.cfg.Store || head < since || l.endedLanes.eventOwners == nil {
				since = 0
				nextEventOwners = map[string]endedLaneOwner{}
				l.endedLanes.cleanLanes = nil
			} else {
				nextEventOwners = maps.Clone(l.endedLanes.eventOwners)
			}
			if head > since {
				for _, kind := range []string{dispatchStartedKind, nodeAdvancedKind} {
					rows, err = l.queryEndedLaneRows(r, `SELECT seq, object_id, payload FROM events WHERE kind = ? AND seq > ? AND object_type = 'run'`, kind, since)
					if err != nil {
						return err
					}
					for rows.Next() {
						var seq int64
						var runID string
						var raw []byte
						if err := rows.Scan(&seq, &runID, &raw); err != nil {
							rows.Close()
							return err
						}
						var p endedLaneEventPayload
						if err := json.Unmarshal(raw, &p); err != nil {
							continue
						}
						lane, itemID := p.Decision.LaneID, p.Decision.ItemID
						if lane == "" || itemID == "" {
							continue
						}
						if kind == nodeAdvancedKind && p.ParentRunID != "" {
							runID = p.ParentRunID
						}
						cand := endedLaneOwner{runID: runID, itemID: itemID, seq: seq}
						if prev, ok := nextEventOwners[lane]; !ok || cand.newerOrEqual(prev) {
							nextEventOwners[lane] = cand
						}
					}
					if err := rows.Err(); err != nil {
						rows.Close()
						return err
					}
					rows.Close()
				}
			}

			owners := make(map[string]endedLaneOwner, len(idleLanes))
			for _, lane := range idleLanes {
				if owner, ok := nextEventOwners[lane]; ok {
					owners[lane] = owner
				}
				rows, err = l.queryEndedLaneRows(r, `SELECT run_id, COALESCE(item_id, ''), lane_id, event_seq, finished_at, started_at FROM runs WHERE lane_id = ?`, lane)
				if err != nil {
					return err
				}
				for rows.Next() {
					var runID, itemID, rowLane string
					var seq, finishedAt, startedAt int64
					if err := rows.Scan(&runID, &itemID, &rowLane, &seq, &finishedAt, &startedAt); err != nil {
						rows.Close()
						return err
					}
					if rowLane == "" || itemID == "" || runID == "" {
						continue
					}
					cand := endedLaneOwner{
						runID:      runID,
						itemID:     itemID,
						seq:        seq,
						fromRuns:   true,
						finishedAt: finishedAt,
						startedAt:  startedAt,
					}
					if prev, ok := owners[rowLane]; !ok || cand.newerOrEqual(prev) {
						owners[rowLane] = cand
					}
				}
				if err := rows.Err(); err != nil {
					rows.Close()
					return err
				}
				rows.Close()
			}

			l.endedLanes.storePath = l.cfg.Store
			l.endedLanes.lastSeq = head
			l.endedLanes.eventOwners = nextEventOwners

			unchecked := make([]string, 0, len(idleLanes))
			for _, lane := range idleLanes {
				owner, ok := owners[lane]
				if !ok {
					if drainmodel.IsPoolLaneName(lane) {
						continue
					}
					owner = endedLaneOwner{itemID: lane}
					owners[lane] = owner
				}
				if clean, ok := l.endedLanes.cleanLanes[lane]; ok && clean.runID == owner.runID && clean.epoch == epochsBefore[lane] {
					continue
				}
				unchecked = append(unchecked, lane)
			}
			if len(unchecked) > 0 {
				if err := loadDeclared(); err != nil {
					return err
				}
				for _, lane := range unchecked {
					owner := owners[lane]
					state, kind, exists, err := lookupItem(owner.itemID)
					if err != nil {
						return err
					}
					if exists && !isTerminalItemState(declared.Parsed, kind, state) {
						continue
					}
					if !exists {
						state = "removed"
					}
					var trunkAfter string
					if state == StateLanded {
						trunkAfter, err = lookupTrunkAfter(owner.itemID)
						if err != nil {
							return err
						}
					}
					endedIdle = append(endedIdle, endedLaneCandidate{
						lane:       lane,
						runID:      owner.runID,
						itemID:     owner.itemID,
						itemState:  state,
						trunkAfter: trunkAfter,
					})
				}
			}
		}

		var poolScratchEnded []poolScratchCandidate
		for _, ps := range poolScratchOnDisk {
			if leasedRunIDs[ps.runID] || activeRunIDs[ps.runID] {
				continue
			}
			var itemID, runState string
			err := l.queryEndedLaneRow(r, `SELECT COALESCE(item_id, ''), state FROM runs WHERE run_id = ?`, ps.runID).Scan(&itemID, &runState)
			if err == sql.ErrNoRows {
				continue
			}
			if err != nil {
				return err
			}
			if itemID == "" || runState == run.StateRunning {
				continue
			}
			if err := loadDeclared(); err != nil {
				return err
			}
			state, kind, exists, err := lookupItem(itemID)
			if err != nil {
				return err
			}
			if exists && !isTerminalItemState(declared.Parsed, kind, state) {
				continue
			}
			if !exists {
				state = "removed"
			}
			var trunkAfter string
			if state == StateLanded {
				trunkAfter, err = lookupTrunkAfter(itemID)
				if err != nil {
					return err
				}
			}
			poolScratchEnded = append(poolScratchEnded, poolScratchCandidate{
				lane:       ps.lane,
				sub:        ps.sub,
				runID:      ps.runID,
				itemID:     itemID,
				itemState:  state,
				trunkAfter: trunkAfter,
			})
		}

		if len(endedIdle) == 0 && len(poolScratchEnded) == 0 {
			return nil
		}

		busyItems := map[string]bool{}
		works, err := readPending(r)
		if err != nil {
			return err
		}
		for _, w := range works {
			if !w.Done && !w.LaneReleased && w.Decision.LaneID != "" {
				busy[w.Decision.LaneID] = true
			}
			if !w.Done && w.Decision.ItemID != "" {
				busyItems[w.Decision.ItemID] = true
			}
		}

		roRows, err := l.queryEndedLaneRows(r, `SELECT item_id FROM read_only_runs WHERE settled = 0`)
		if err != nil {
			return err
		}
		for roRows.Next() {
			var id string
			if err := roRows.Scan(&id); err != nil {
				roRows.Close()
				return err
			}
			busyItems[id] = true
		}
		if err := roRows.Err(); err != nil {
			roRows.Close()
			return err
		}
		roRows.Close()

		qpRows, err := l.queryEndedLaneRows(r, `SELECT item_id FROM quota_pauses`)
		if err != nil {
			return err
		}
		for qpRows.Next() {
			var id string
			if err := qpRows.Scan(&id); err != nil {
				qpRows.Close()
				return err
			}
			state, kind, exists, err := lookupItem(id)
			if err != nil {
				qpRows.Close()
				return err
			}
			if !exists || (declaredLoaded && isTerminalItemState(declared.Parsed, kind, state)) || isStaticTerminalState(state) {
				continue
			}
			busyItems[id] = true
		}
		if err := qpRows.Err(); err != nil {
			qpRows.Close()
			return err
		}
		qpRows.Close()

		checkedItemBusy := map[string]bool{}
		isItemBusy := func(itemID string) (bool, error) {
			if busyItems[itemID] {
				return true, nil
			}
			if checkedItemBusy[itemID] {
				return false, nil
			}
			checkedItemBusy[itemID] = true
			live, err := itemHasLiveOrInterruptedNode(r, itemID, leasedRunIDs, activeRunIDs)
			if err != nil {
				return false, err
			}
			if live {
				busyItems[itemID] = true
			}
			return live, nil
		}

		for _, c := range endedIdle {
			if busy[c.lane] {
				continue
			}
			if !drainmodel.IsPoolLaneName(c.lane) {
				live, err := isItemBusy(c.itemID)
				if err != nil {
					return err
				}
				if live {
					continue
				}
			}
			candidates = append(candidates, c)
		}
		for _, ps := range poolScratchEnded {
			live, err := isItemBusy(ps.itemID)
			if err != nil {
				return err
			}
			if live {
				continue
			}
			poolScratchCandidates = append(poolScratchCandidates, ps)
		}
		return nil
	})
	s.Close()
	if err != nil {
		return err
	}
	for _, c := range candidates {
		if l.hasLaneCondition(c.lane, ReasonLaneChildren) {
			continue
		}
		if !drainmodel.IsPoolLaneName(c.lane) {
			l.collectEndedItemDir(ctx, c, epochsBefore[c.lane])
			continue
		}
		target := l.laneTarget(c.lane)
		if _, err := os.Stat(target); err != nil {
			continue
		}
		saved, err := l.saveEndedItemWork(ctx, c.lane, c.runID, c.itemID, c.itemState, "item ended ("+c.itemState+")")
		if err != nil {
			refusal := endedSaveRefusal(c.lane, c.runID, c.itemID, c.itemState, err)
			if rotErr := l.takeLaneOutOfRotation(ctx, refusal); rotErr != nil {
				l.reportf("loop: lane %s holds uncommitted work from ended item %s (%s) that could not be saved: %v\n", c.lane, c.itemID, c.itemState, err)
			}
			continue
		}
		if saved {
			if head, err := l.revParse(ctx, target, "HEAD"); err == nil && head != "" {
				if err := l.pinLane(ctx, c.lane, c.itemID, c.runID, head); err != nil {
					l.reportf("loop: lane %s head could not be pinned before restore: %v\n", c.lane, err)
					continue
				}
			}
			if !l.restoreReclaimedLane(ctx, c) {
				continue
			}
			if l.hasLaneCondition(c.lane, ReasonLaneUncommittedWork) {
				_ = l.restoreLane(ctx, c.lane)
			}
		} else if l.hasLaneCondition(c.lane, ReasonLaneUncommittedWork) && l.laneWorktreeClean(ctx, c.lane) {
			_ = l.restoreLane(ctx, c.lane)
		}
		l.recordCleanEndedLane(c.lane, c.runID, epochsBefore[c.lane], saved)
	}
	for _, ps := range poolScratchCandidates {
		l.collectPoolRunScratch(ctx, ps)
	}
	return nil
}

// Independent GC can unlink the stage lock with the whole lane directory.
// Hold the stable collection stripe until cleanup releases the stage lock.
func (l *Loop) tryLockItemCollection(lane string) (func(), bool, error) {
	unlockCollect, acquired, err := lanelock.TryCollect(l.cfg.LaneRoot, lane)
	if err != nil || !acquired {
		return nil, false, err
	}
	unlockStage, acquired, err := stagelaunch.AcquireStageLock(l.lanePath(lane))
	if err != nil || !acquired {
		unlockCollect()
		return nil, false, err
	}
	return func() {
		unlockStage()
		unlockCollect()
	}, true, nil
}

func (l *Loop) collectEndedItemDir(ctx context.Context, c endedLaneCandidate, epochBefore int) {
	if c.itemState == StateLanded {
		proven, err := l.landingProven(ctx, c.trunkAfter)
		if err != nil {
			l.reportf("loop: checking proof status for landed item %s: %v\n", c.itemID, err)
			return
		}
		if !proven {
			// Landed items not yet contained in refs/tillr/green keep their directory.
			return
		}
	}
	itemDir := l.laneDirPath(c.lane)
	unlock, acquired, lockErr := l.tryLockItemCollection(c.lane)
	if lockErr != nil || !acquired {
		return
	}
	defer unlock()
	if inUse, err := l.isItemLaneInUseNow(ctx, c.lane, c.itemID); err != nil || inUse {
		return
	}
	if l.dirHasLiveChildProcess(itemDir) {
		return
	}
	var deleted []string
	target := l.laneTarget(c.lane)
	if _, statErr := os.Stat(target); statErr == nil {
		saved, err := l.saveEndedItemWork(ctx, c.lane, c.runID, c.itemID, c.itemState, "item ended ("+c.itemState+")")
		if err != nil {
			refusal := endedSaveRefusal(c.lane, c.runID, c.itemID, c.itemState, err)
			if rotErr := l.takeLaneOutOfRotation(ctx, refusal); rotErr != nil {
				l.reportf("loop: lane %s holds uncommitted work from ended item %s (%s) that could not be saved: %v\n", c.lane, c.itemID, c.itemState, err)
			}
			return
		}
		if head, err := l.revParse(ctx, target, "HEAD"); err == nil && head != "" {
			repo := l.lanePinRepository(c.lane)
			if err := writeItemPin(ctx, l.git, repo, c.itemID, head); err != nil {
				l.reportf("loop: item %s branch head could not be pinned before collection: %v\n", c.itemID, err)
				return
			}
			if saved && c.runID != "" {
				if err := l.pinLane(ctx, c.lane, c.itemID, c.runID, head); err != nil {
					l.reportf("loop: lane %s head could not be pinned before collection: %v\n", c.lane, err)
					return
				}
			}
		}
		if err := l.deleteEndedItemWorktree(ctx, c); err != nil {
			l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.lane, target, err)
			return
		}
		deleted = append(deleted, "worktree")
		if l.hasLaneCondition(c.lane, ReasonLaneUncommittedWork) {
			_ = l.restoreLane(ctx, c.lane)
		}
	}
	for _, sub := range []string{"scratch", "durable"} {
		subPath := filepath.Join(itemDir, sub)
		if _, err := os.Stat(subPath); os.IsNotExist(err) {
			continue
		} else if err != nil {
			l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.lane, subPath, err)
			return
		}
		if err := preserveLaneScratchFiles(l.cfg.Root, subPath); err != nil {
			l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.lane, subPath, err)
			return
		}
		if err := l.removeEndedDir(subPath); err != nil {
			l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.lane, subPath, err)
			return
		}
		deleted = append(deleted, sub)
	}
	nodeDeleted, ok := l.collectItemNodeDirs(ctx, c.lane, c.itemID, c.itemState)
	if !ok {
		return
	}
	deleted = append(deleted, nodeDeleted...)
	entries, err := os.ReadDir(itemDir)
	if err != nil && !os.IsNotExist(err) {
		l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.lane, itemDir, err)
		return
	}
	if err == nil {
		var removedLog, removedReport, removedBrief bool
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			if !isPrunableEndedArtifact(name) {
				continue
			}
			artifactPath := filepath.Join(itemDir, name)
			if rmErr := os.Remove(artifactPath); rmErr != nil && !os.IsNotExist(rmErr) {
				l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.lane, artifactPath, rmErr)
				return
			}
			switch {
			case strings.HasPrefix(name, "run-") && strings.HasSuffix(name, ".log"):
				removedLog = true
			case strings.HasSuffix(name, ".report.md"):
				removedReport = true
			case name == BriefFile:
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
	removedRow, err := l.deleteIdleItemLaneRow(ctx, c.lane)
	if err != nil {
		l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.lane, itemDir, fmt.Errorf("deleting idle lane row: %w", err))
		return
	}
	if removedRow {
		deleted = append(deleted, "lane-row")
	}
	remaining, err := os.ReadDir(itemDir)
	if err != nil && !os.IsNotExist(err) {
		l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.lane, itemDir, err)
		return
	}
	if err == nil && onlyStageLockRemains(remaining) {
		stageLockPath := l.lanePath(c.lane) + ".stage.lock"
		if rmErr := os.Remove(stageLockPath); rmErr != nil && !os.IsNotExist(rmErr) {
			l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.lane, stageLockPath, rmErr)
			return
		}
		if rmErr := os.Remove(itemDir); rmErr != nil && !os.IsNotExist(rmErr) {
			l.recordCollectionFailed(ctx, c.itemID, c.itemState, c.lane, itemDir, rmErr)
			return
		}
		deleted = append(deleted, "lane-dir")
	}
	if len(deleted) > 0 {
		l.recordCollectionCompleted(ctx, c.itemID, c.itemState, c.lane, deleted)
	}
	l.recordCleanEndedLane(c.lane, c.runID, epochBefore, true)
}

func (l *Loop) collectPoolRunScratch(ctx context.Context, ps poolScratchCandidate) {
	if l.hasLaneCondition(ps.lane, ReasonLaneChildren) {
		return
	}
	if ps.itemState == StateLanded {
		proven, err := l.landingProven(ctx, ps.trunkAfter)
		if err != nil {
			l.reportf("loop: checking proof status for landed item %s: %v\n", ps.itemID, err)
			return
		}
		if !proven {
			return
		}
	}
	runScratchPath := filepath.Join(l.laneDirPath(ps.lane), ps.sub, ps.runID)
	if _, err := os.Stat(runScratchPath); os.IsNotExist(err) {
		return
	}
	if l.dirHasLiveChildProcess(runScratchPath) {
		return
	}
	if err := preserveRunScratchFiles(l.cfg.Root, runScratchPath, ps.runID); err != nil {
		l.recordCollectionFailed(ctx, ps.itemID, ps.itemState, ps.lane, runScratchPath, err)
		return
	}
	if err := l.removeEndedDir(runScratchPath); err != nil {
		l.recordCollectionFailed(ctx, ps.itemID, ps.itemState, ps.lane, runScratchPath, err)
		return
	}
	l.recordCollectionCompleted(ctx, ps.itemID, ps.itemState, ps.lane, []string{ps.sub + "/" + ps.runID})
}

func (l *Loop) restoreReclaimedLane(ctx context.Context, c endedLaneCandidate) bool {
	// Like staging, restoration is a loop-owned checkout write. Invalidate sibling
	// snapshots even if it only partly completes. Clean lanes never enter this bracket.
	end := l.beginLaneStaging(c.lane)
	defer end()
	if err := l.restoreForkDelivery(ctx, c.lane, c.runID); err != nil {
		l.reportf("loop: lane %s fork checkout could not be restored after saving ended item %s: %v\n", c.lane, c.itemID, err)
		return false
	}
	if err := l.resetLane(ctx, c.lane); err != nil {
		l.reportf("loop: lane %s could not be restored after saving ended item %s: %v\n", c.lane, c.itemID, err)
		return false
	}
	return true
}

// poolLaneDirName reports whether a lane-root entry is an ordinary or express pool lane
// directory (lane-<n>, express-<n>). Desks (desk-*) still stage under item-owned
// worktrees, so they are not pool directories here.
// sweepPoolLaneDirs removes the pool lane directories (lane-<n>, express-<n>) left
// under the lane root from before item-owned worktrees, once, when the loop starts.
// Under item-owned worktrees every run takes its item's own directory, so a pool lane
// directory is kept only when something still needs it: a run, staging or pending work
// on it, a lane condition, preserved work recorded against it, a fork checkout, or
// unlanded work in its worktree (uncommitted changes, or a HEAD the trunk does not
// contain). The start report names each directory removed and each kept, with why.
func (l *Loop) sweepPoolLaneDirs(ctx context.Context) poolLaneSweep {
	var out poolLaneSweep
	if !l.cfg.ItemWorktrees || l.nonLanding || l.cfg.LaneRoot == "" {
		return out
	}
	entries, err := os.ReadDir(l.cfg.LaneRoot)
	if err != nil {
		if !os.IsNotExist(err) {
			l.reportf("loop: pool lane directories: unreadable lane root: %v\n", err)
		}
		return out
	}
	var lanes []string
	for _, e := range entries {
		if e.IsDir() && poolLaneDirName(e.Name()) {
			lanes = append(lanes, e.Name())
		}
	}
	if len(lanes) == 0 {
		return out
	}
	sort.Strings(lanes)
	preserved := l.preservedPoolLanes(ctx)
	for _, lane := range lanes {
		if reason := l.removePoolLaneDir(ctx, lane, preserved); reason != "" {
			out.Kept = append(out.Kept, keptPoolLane{Lane: lane, Reason: reason})
		} else {
			out.Removed = append(out.Removed, lane)
		}
	}
	l.reportf("%s\n", out.Line())
	return out
}

func (l *Loop) preservedPoolLanes(ctx context.Context) map[string]string {
	return lanepool.PreservedPoolLanes(ctx, l.cfg.Store)
}

func (l *Loop) removePoolLaneDir(ctx context.Context, lane string, preserved map[string]string) string {
	return lanepool.RemovePoolLaneDir(ctx, l.cfg.Root, lane, preserved, lanepool.PoolLaneRemoveHooks{
		AcquireStageLock: acquireStageLockForLanepool(),
		HasLaneCondition: func(lane string) (string, bool) {
			l.laneMu.Lock()
			c, ok := l.laneConditions[lane]
			l.laneMu.Unlock()
			if !ok {
				return "", false
			}
			return c.reason, true
		},
		LaneForkTarget: l.laneForkTarget,
		LanePath:       l.lanePath,
		LaneDirPath:    l.laneDirPath,
		IsInUseNow: func(ctx context.Context, lane string) (bool, error) {
			return l.isItemLaneInUseNow(ctx, lane, "")
		},
		Git:           l.git,
		RevParse:      l.revParse,
		TrunkRef:      l.trunkRef,
		NoteLaneWrite: l.noteLaneWrite,
		DeleteWorktree: func(ctx context.Context, lane string) error {
			return l.deleteEndedItemWorktree(ctx, endedLaneCandidate{lane: lane})
		},
		ScratchFiles: preservedScratchFiles,
	})
}

func resolveWarmSymlinkTarget(worktree string) string {
	if target, err := filepath.EvalSymlinks(worktree); err == nil && target != "" {
		return filepath.Clean(target)
	}
	raw, err := os.Readlink(worktree)
	if err != nil || raw == "" {
		return ""
	}
	if !filepath.IsAbs(raw) {
		raw = filepath.Join(filepath.Dir(worktree), raw)
	}
	return filepath.Clean(raw)
}

// releaseWarmLaneSlot releases lane's Tier-2 warm-pool symlink back to WarmPool
// after a run/examination/landing/reap finishes and the lane is idle. It pins
// HEAD via writeItemPin before unlinking so future continuations or retries can
// restore onto a fresh warm slot, and it never unlinks an unpreserved dirty
// worktree or a preserve-held lane. Non-WarmPool worktrees are untouched.
func (l *Loop) releaseWarmLaneSlot(ctx context.Context, lane, itemID, excludeRunID string) {
	wp := l.warmLanePool()
	if wp == nil || lane == "" || l.cfg.LaneRoot == "" {
		return
	}
	worktree := l.laneTarget(lane)
	info, err := os.Lstat(worktree)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return
	}
	target := resolveWarmSymlinkTarget(worktree)
	if target == "" || !wp.Owns(target) {
		return
	}
	if itemID == "" && !drainmodel.IsPoolLaneName(lane) {
		itemID = lane
	}

	unlockStage, acquired, lockErr := stagelaunch.AcquireStageLock(l.lanePath(lane))
	if lockErr != nil || !acquired {
		return
	}
	defer unlockStage()

	// Re-check the symlink under the stage lock in case a concurrent stage or
	// release replaced or removed it.
	info, err = os.Lstat(worktree)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return
	}
	target = resolveWarmSymlinkTarget(worktree)
	if target == "" || !wp.Owns(target) {
		return
	}

	busy, err := l.isWarmLaneSlotBusy(ctx, lane, itemID, excludeRunID)
	if err != nil || busy {
		return
	}

	// Dangling symlink: target directory is already gone; unlink and release.
	if _, statErr := os.Stat(worktree); os.IsNotExist(statErr) {
		if rmErr := os.Remove(worktree); rmErr == nil || os.IsNotExist(rmErr) {
			wp.Release(ctx, target)
		}
		return
	} else if statErr != nil {
		return
	}

	if l.cfg.Root != "" {
		status, stErr := l.git(ctx, worktree, "--no-optional-locks", "status", "--porcelain", "--untracked-files=normal")
		if stErr != nil {
			return
		}
		if strings.TrimSpace(status) != "" {
			covered, covErr := l.lanepoolHost().PreservedLaneDirtyCovered(ctx, lane, worktree)
			if covErr != nil || !covered {
				return
			}
		}
		if itemID != "" && !drainmodel.IsPoolLaneName(lane) {
			head, headErr := l.revParse(ctx, worktree, "HEAD")
			if headErr != nil || head == "" {
				return
			}
			if pinErr := writeItemPin(ctx, l.git, l.lanePinRepository(lane), itemID, head); pinErr != nil {
				return
			}
		}
	}

	if rmErr := os.Remove(worktree); rmErr != nil && !os.IsNotExist(rmErr) {
		return
	}
	wp.Release(ctx, target)
}

func (l *Loop) isWarmLaneSlotBusy(ctx context.Context, laneID, itemID, excludeRunID string) (bool, error) {
	if l.hasLaneCondition(laneID, ReasonLaneChildren) || l.dirHasLiveChildProcess(l.laneDirPath(laneID)) {
		return true, nil
	}
	activeRunIDs := map[string]bool{}
	l.mu.Lock()
	inUse := l.stagingLanes[laneID] > 0
	if !inUse && itemID != "" {
		if activeRun := l.activeItems[itemID]; activeRun != "" && activeRun != excludeRunID {
			inUse = true
		}
		if !inUse && l.stageLaunch.HasItem(itemID) {
			inUse = true
		}
		if !inUse && l.examiningItems[itemID] > 0 {
			if excludeRunID == "" || !l.examiningRuns[excludeRunID] || l.examiningItems[itemID] > 1 {
				inUse = true
			}
		}
		if !inUse && l.gateLand.Gate.Items[itemID] > 0 {
			if excludeRunID == "" || !l.gateLand.Gate.Runs[excludeRunID] || l.gateLand.Gate.Items[itemID] > 1 {
				inUse = true
			}
		}
		if !inUse && l.gateLand.Land.Items[itemID] > 0 {
			if excludeRunID == "" || !l.gateLand.Land.Runs[excludeRunID] || l.gateLand.Land.Items[itemID] > 1 {
				inUse = true
			}
		}
	}
	if !inUse {
		for id := range l.splitClosing.active {
			if splitclosing.LaneID(id) == laneID {
				inUse = true
				break
			}
		}
	}
	if !inUse {
		for id := range l.splitClosing.results {
			if splitclosing.LaneID(id) == laneID {
				inUse = true
				break
			}
		}
	}
	if !inUse {
		for id := range l.active {
			if id != excludeRunID {
				activeRunIDs[id] = true
			}
		}
		for id := range l.activeBrackets {
			if id != excludeRunID {
				activeRunIDs[id] = true
			}
		}
		for id := range l.stageLaunch.Stage.Runs {
			if id != excludeRunID {
				activeRunIDs[id] = true
			}
		}
		for id := range l.stageLaunch.Launch.Runs {
			if id != excludeRunID {
				activeRunIDs[id] = true
			}
		}
		for id := range l.examiningRuns {
			if id != excludeRunID {
				activeRunIDs[id] = true
			}
		}
		for id := range l.gateLand.Gate.Runs {
			if id != excludeRunID {
				activeRunIDs[id] = true
			}
		}
		for id := range l.gateLand.Land.Runs {
			if id != excludeRunID {
				activeRunIDs[id] = true
			}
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

		works, _, err := readPendingHistory(r)
		if err != nil {
			return err
		}
		for _, w := range works {
			if !w.Done && ((itemID != "" && w.Decision.ItemID == itemID) || (!w.LaneReleased && w.Decision.LaneID == laneID)) {
				inUse = true
				return nil
			}
		}

		faults, fErr := ReadItemFaults(r)
		if fErr != nil {
			return fErr
		}
		for fItemID, f := range faults {
			if !lanepool.IsPreserveHoldReason(f.Reason) {
				continue
			}
			if (itemID != "" && fItemID == itemID) || (laneID != "" && (f.LaneID == laneID || fItemID == laneID)) {
				inUse = true
				return nil
			}
		}
		if itemID == "" {
			return nil
		}

		var count int
		if err := l.queryEndedLaneRow(r, `SELECT COUNT(*) FROM read_only_runs WHERE settled = 0 AND item_id = ?`, itemID).Scan(&count); err != nil {
			return err
		}
		if count > 0 {
			inUse = true
			return nil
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

// reconcileWarmLaneSlots performs a lightweight sweep over WarmPool slots
// currently held by this process, reclaiming any orphaned locks and releasing
// any held slot whose owning lane is no longer active.
func (l *Loop) reconcileWarmLaneSlots(ctx context.Context) {
	wp := l.warmLanePool()
	if wp == nil {
		return
	}
	wp.ReclaimOrphaned()
	if wp.HeldCount() == 0 {
		return
	}
	heldRefs := wp.HeldSlotReferrers()
	if len(heldRefs) == 0 {
		return
	}

	inMemActive := map[string]bool{}
	l.mu.Lock()
	for lane, n := range l.stagingLanes {
		if n > 0 {
			inMemActive[lane] = true
		}
	}
	for itemID, runID := range l.activeItems {
		if runID != "" {
			inMemActive[itemID] = true
		}
	}
	for itemID, n := range l.stageLaunch.Stage.Items {
		if n > 0 {
			inMemActive[itemID] = true
		}
	}
	for itemID, n := range l.stageLaunch.Launch.Items {
		if n > 0 {
			inMemActive[itemID] = true
		}
	}
	for itemID, n := range l.examiningItems {
		if n > 0 {
			inMemActive[itemID] = true
		}
	}
	for itemID, n := range l.gateLand.Gate.Items {
		if n > 0 {
			inMemActive[itemID] = true
		}
	}
	for itemID, n := range l.gateLand.Land.Items {
		if n > 0 {
			inMemActive[itemID] = true
		}
	}
	for id := range l.splitClosing.active {
		inMemActive[splitclosing.LaneID(id)] = true
	}
	for id := range l.splitClosing.results {
		inMemActive[splitclosing.LaneID(id)] = true
	}
	l.mu.Unlock()

	seenLanes := map[string]bool{}
	for _, links := range heldRefs {
		for _, linkPath := range links {
			if filepath.Base(linkPath) != WorktreeDir {
				continue
			}
			laneDir := filepath.Dir(linkPath)
			parent := filepath.Dir(laneDir)
			lane := filepath.Base(laneDir)
			if lane == "" || strings.HasPrefix(lane, ".") || seenLanes[lane] {
				continue
			}
			if l.cfg.LaneRoot != "" && !samePath(parent, l.cfg.LaneRoot) {
				continue
			}
			seenLanes[lane] = true
			if inMemActive[lane] {
				continue
			}
			l.releaseWarmLaneSlot(ctx, lane, "", "")
		}
	}
	wp.ReclaimOrphaned()
}
