package lanepool

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/preserved"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// EndedWorkPrefix names commits holding uncommitted work left in a lane when its
	// item ended for good (closed, resolved-elsewhere, landed, or another finished state).
	// Unlike refs/tillr/preserved/, SweepRefs never deletes these refs automatically.
	EndedWorkPrefix = "refs/tillr/ended/"
	// EndedWorkSavedKind records uncommitted work saved from an ended item's lane before
	// restoring the lane's worktree.
	EndedWorkSavedKind = "drain.ended-work-saved"
	// EndedWorktreeCollectedKind records deletion of an ended item's worktree and/or
	// scratch (or an ended run's scratch under a pool lane).
	EndedWorktreeCollectedKind = "drain.ended-worktree-collected"
	// EndedWorktreeCollectFailedKind records a directory that could not be deleted during
	// ended-item collection and was left in place to retry on a later pass.
	EndedWorktreeCollectFailedKind = "drain.ended-worktree-collect-failed"
)

func init() {
	for _, kind := range []string{EndedWorkSavedKind, EndedWorktreeCollectedKind, EndedWorktreeCollectFailedKind} {
		if err := event.Register(kind, drainmodel.Utility); err != nil {
			panic(err)
		}
	}
}

// EndedWorktreeCollected is drain.ended-worktree-collected's payload.
type EndedWorktreeCollected struct {
	ItemID    string   `json:"item_id"`
	ItemState string   `json:"item_state"`
	LaneID    string   `json:"lane_id"`
	Deleted   []string `json:"deleted"`
}

// EndedWorktreeCollectFailed is drain.ended-worktree-collect-failed's payload.
type EndedWorktreeCollectFailed struct {
	ItemID    string `json:"item_id"`
	ItemState string `json:"item_state"`
	LaneID    string `json:"lane_id"`
	Directory string `json:"directory"`
	Reason    string `json:"reason"`
}

type EndedWorkSaved = preserved.EndedWorkSaved

// AcquireStageLockFunc acquires a worktree stage lock without importing Layer-3 stagelaunch.
type AcquireStageLockFunc func(worktree string) (unlock func(), acquired bool, err error)

var EndedLaneQueryHook func(query string, args []any)

func QueryEndedLaneRows(r *store.Reader, query string, args ...any) (*sql.Rows, error) {
	if EndedLaneQueryHook != nil {
		EndedLaneQueryHook(query, args)
	}
	return r.Query(query, args...)
}

func QueryEndedLaneRow(r *store.Reader, query string, args ...any) *sql.Row {
	if EndedLaneQueryHook != nil {
		EndedLaneQueryHook(query, args)
	}
	return r.QueryRow(query, args...)
}

type EndedLaneOwner struct {
	RunID      string
	ItemID     string
	Seq        int64
	FromRuns   bool
	FinishedAt int64
	StartedAt  int64
}

func (c EndedLaneOwner) NewerOrEqual(prev EndedLaneOwner) bool {
	if c.Seq != prev.Seq {
		return c.Seq > prev.Seq
	}
	if c.FromRuns != prev.FromRuns {
		return c.fromRunsValue() > prev.fromRunsValue()
	}
	if !c.FromRuns {
		return true
	}
	if c.FinishedAt != prev.FinishedAt {
		return c.FinishedAt > prev.FinishedAt
	}
	if c.StartedAt != prev.StartedAt {
		return c.StartedAt > prev.StartedAt
	}
	return c.RunID >= prev.RunID
}

func (c EndedLaneOwner) fromRunsValue() int {
	if c.FromRuns {
		return 1
	}
	return 0
}

type ReclaimedCleanLane struct {
	RunID string
	Epoch int
}

type EndedLaneHistory struct {
	StorePath     string
	LastSeq       int64
	EventOwners   map[string]EndedLaneOwner
	CleanLanes    map[string]ReclaimedCleanLane
	LastOvershoot string // canonical JSON of the last recorded drain.worktree-budget-overshoot payload
}

type EndedLaneEventPayload struct {
	ParentRunID string `json:"parent_run_id"`
	Decision    struct {
		ItemID string `json:"item_id"`
		LaneID string `json:"lane_id"`
	} `json:"decision"`
}

type EndedLaneCandidate struct {
	Lane       string
	RunID      string
	ItemID     string
	ItemState  string
	TrunkAfter string
}

type PoolScratchEntry struct {
	Lane  string
	Sub   string
	RunID string
}

type PoolScratchCandidate struct {
	Lane       string
	Sub        string
	RunID      string
	ItemID     string
	ItemState  string
	TrunkAfter string
}

// RemoveEndedDirHook is a test seam for simulating a directory that cannot be removed.
var RemoveEndedDirHook func(path string) error

func RemoveEndedDir(path string) error {
	if RemoveEndedDirHook != nil {
		return RemoveEndedDirHook(path)
	}
	if err := os.RemoveAll(path); !errors.Is(err, os.ErrPermission) {
		return err
	}
	// tillr-run stages shims/bin at 0555. Only directories need write
	// permission to unlink their contents; leave files and symlinks alone.
	if err := filepath.WalkDir(path, func(name string, entry os.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return err
		}
		return os.Chmod(name, 0o700)
	}); err != nil {
		return err
	}
	return os.RemoveAll(path)
}

// RemoveEndedDirContext removes an ended directory in a cancellation-aware
// postorder walk. os.RemoveAll does not observe the loop context and can keep
// consuming CPU on a large scratch tree after SIGTERM.
func RemoveEndedDirContext(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if RemoveEndedDirHook != nil {
		err := RemoveEndedDirHook(path)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return err
	}

	var entries []string
	err := filepath.WalkDir(path, func(name string, entry os.DirEntry, walkErr error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		if entry.IsDir() {
			// tillr-run stages shims/bin at 0555. Directories need owner write
			// permission so their entries can be unlinked.
			if err := os.Chmod(name, 0o700); err != nil {
				return err
			}
		}
		entries = append(entries, name)
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for i := len(entries) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.Remove(entries[i]); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (h RepoHost) WriteEndedWorkRef(ctx context.Context, target string, p EndedWorkSaved, args ...string) error {
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", target}, args...)...)
	cmd.Stdin = bytes.NewReader(body)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	sha, err := cmd.Output()
	if err != nil {
		return drainmodel.Externalf("writing %s (%d files, %d staged files): git commit-tree in %s: %v: %s", p.Ref, len(p.Files), len(p.IndexFiles), target, err, strings.TrimSpace(stderr.String()))
	}
	_, err = h.git(ctx, target, "update-ref", p.Ref, strings.TrimSpace(string(sha)), "")
	return err
}

func (h RepoHost) MeasureEndedWorkKept(ctx context.Context, target string, snapshot WorkSnapshot, includeIndex bool) (int64, int64, error) {
	seenPaths := map[string]struct{}{}
	workBlobs := map[string]string{}
	var blobRefs []string

	collectTree := func(tree string, isIndex bool) error {
		out, err := h.git(ctx, target, "--no-optional-locks", "diff", "--raw", "--full-index", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", snapshot.Head, tree)
		if err != nil {
			return err
		}
		for out != "" {
			meta, rest, ok := strings.Cut(out, "\x00")
			if !ok {
				return fmt.Errorf("ended work size: incomplete raw diff metadata")
			}
			path, rest, ok := strings.Cut(rest, "\x00")
			if !ok {
				return fmt.Errorf("ended work size: incomplete raw diff path")
			}
			out = rest
			fields := strings.Fields(strings.TrimPrefix(meta, ":"))
			if len(fields) < 5 {
				return fmt.Errorf("ended work size: malformed raw diff entry %q", meta)
			}
			dstMode, dstSHA := fields[1], fields[3]
			seenPaths[path] = struct{}{}
			if dstMode == "000000" || dstMode == "160000" || strings.Trim(dstSHA, "0") == "" {
				continue
			}
			if !isIndex {
				workBlobs[path] = dstSHA
				blobRefs = append(blobRefs, dstSHA)
			} else if workBlobs[path] != dstSHA {
				blobRefs = append(blobRefs, dstSHA)
			}
		}
		return nil
	}

	if err := collectTree(snapshot.Tree, false); err != nil {
		return 0, 0, err
	}
	if includeIndex && snapshot.IndexTree != "" && snapshot.IndexTree != snapshot.Head && snapshot.IndexTree != snapshot.Tree {
		if err := collectTree(snapshot.IndexTree, true); err != nil {
			return 0, 0, err
		}
	}

	keptFiles := int64(len(seenPaths))
	if len(blobRefs) == 0 {
		return keptFiles, 0, nil
	}

	uniqueSHAs := make([]string, 0, len(blobRefs))
	seenSHA := make(map[string]struct{}, len(blobRefs))
	for _, sha := range blobRefs {
		if _, ok := seenSHA[sha]; !ok {
			seenSHA[sha] = struct{}{}
			uniqueSHAs = append(uniqueSHAs, sha)
		}
	}

	cmd := exec.CommandContext(ctx, "git", "--no-optional-locks", "-C", target, "cat-file", "--batch-check=%(objectsize)")
	cmd.Stdin = strings.NewReader(strings.Join(uniqueSHAs, "\n") + "\n")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return 0, 0, drainmodel.Externalf("measuring ended work blobs in %s: git cat-file: %v: %s", target, err, strings.TrimSpace(stderr.String()))
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != len(uniqueSHAs) {
		return 0, 0, fmt.Errorf("measuring ended work blobs: got %d sizes for %d blobs", len(lines), len(uniqueSHAs))
	}
	sizes := make(map[string]int64, len(uniqueSHAs))
	for i, line := range lines {
		n, err := strconv.ParseInt(strings.TrimSpace(line), 10, 64)
		if err != nil || n < 0 {
			return 0, 0, fmt.Errorf("measuring ended work blob %s: invalid size %q", uniqueSHAs[i], line)
		}
		sizes[uniqueSHAs[i]] = n
	}
	var keptBytes int64
	for _, sha := range blobRefs {
		keptBytes += sizes[sha]
	}
	return keptFiles, keptBytes, nil
}

func EndedWorkRecorded(ctx context.Context, storePath, runID, ref string) (bool, error) {
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return false, err
	}
	defer s.Close()
	var exists bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ? AND json_extract(payload, '$.ref') = ?)`, EndedWorkSavedKind, runID, ref).Scan(&exists)
	})
	return exists, err
}

func LatestLandedTrunkAfter(r *store.Reader, itemID string) (string, error) {
	var hasKind int
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('landings') WHERE name = 'kind')`).Scan(&hasKind); err != nil {
		return "", err
	}
	finalFilter := ""
	if hasKind != 0 {
		finalFilter = " AND COALESCE(kind, 'final') = 'final'"
	}
	rows, err := QueryEndedLaneRows(r, `SELECT trunk_after, event_seq FROM landings WHERE item_id = ? AND result = 'landed'`+finalFilter, itemID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var bestTrunk string
	var bestSeq int64
	found := false
	for rows.Next() {
		var trunk string
		var seq int64
		if err := rows.Scan(&trunk, &seq); err != nil {
			return "", err
		}
		if !found || seq >= bestSeq {
			bestTrunk = trunk
			bestSeq = seq
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if bestTrunk != "" {
		if resolved, rErr := heavy.RewriteResolve(r, bestTrunk); rErr == nil && resolved != "" {
			bestTrunk = resolved
		}
	}
	return bestTrunk, nil
}

func ItemHasLiveOrInterruptedNode(r *store.Reader, itemID string, leasedRunIDs, activeRunIDs map[string]bool) (bool, error) {
	var itemState string
	err := QueryEndedLaneRow(r, `SELECT state FROM items WHERE item_id = ?`, itemID).Scan(&itemState)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	finished := drainmodel.IsStaticTerminalState(itemState)

	rows, err := QueryEndedLaneRows(r, `SELECT n.run_id, n.outcome, EXISTS(
		SELECT 1 FROM runs r WHERE r.run_id = n.run_id AND r.item_id = n.item_id
		AND r.state IN ('exited', 'failed-to-start', 'timed-out', 'paused', 'interrupted')
	) FROM node_runs n WHERE n.item_id = ?`, itemID)
	if err != nil {
		return false, err
	}
	for rows.Next() {
		var runID, outcome string
		var endedRun bool
		if err := rows.Scan(&runID, &outcome, &endedRun); err != nil {
			rows.Close()
			return false, err
		}
		// Keep a possibly unlaunched claim, but do not let a stale node
		// projection outlive its ended run on a closed item.
		nodeActive := (outcome == "" || outcome == "running") && !(finished && endedRun)
		if nodeActive || (!finished && outcome == "interrupted") || leasedRunIDs[runID] || activeRunIDs[runID] {
			rows.Close()
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	rows.Close()

	runRows, err := QueryEndedLaneRows(r, `SELECT run_id, state FROM runs WHERE item_id = ?`, itemID)
	if err != nil {
		return false, err
	}
	for runRows.Next() {
		var runID, state string
		if err := runRows.Scan(&runID, &state); err != nil {
			runRows.Close()
			return false, err
		}
		runActive := state != run.StateExited && state != run.StateFailedToStart && state != run.StateTimedOut
		if finished && (state == run.StateInterrupted || state == run.StatePaused) {
			runActive = false
		}
		if runActive || leasedRunIDs[runID] || activeRunIDs[runID] {
			runRows.Close()
			return true, nil
		}
	}
	if err := runRows.Err(); err != nil {
		runRows.Close()
		return false, err
	}
	runRows.Close()
	return false, nil
}

func PreserveRunScratchFiles(root, scratchRunDir, runID string, scratchFiles []string) error {
	if root == "" || runID == "" {
		return nil
	}
	dstDir := drainmodel.RunDir(root, runID)
	for _, name := range scratchFiles {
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

func PreserveLaneScratchFiles(root, subDir string, scratchFiles []string) error {
	entries, err := os.ReadDir(subDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if err := PreserveRunScratchFiles(root, filepath.Join(subDir, e.Name()), e.Name(), scratchFiles); err != nil {
			return err
		}
	}
	return nil
}

func RecordCollectionCompleted(ctx context.Context, storePath string, now time.Time, itemID, itemState, laneID string, deleted []string, reportf func(string, ...any)) {
	p := EndedWorktreeCollected{
		ItemID:    itemID,
		ItemState: itemState,
		LaneID:    laneID,
		Deleted:   deleted,
	}
	if err := storelog.AppendJudgment(ctx, storePath, EndedWorktreeCollectedKind, "item", itemID, p, now.UTC()); err != nil && reportf != nil {
		reportf("loop: recording ended-item collection for %s: %v\n", itemID, err)
	}
	if reportf != nil {
		reportf("loop: collected ended item %s (%s) on %s: deleted %s\n", itemID, itemState, laneID, strings.Join(deleted, ", "))
	}
}

func RecordCollectionFailed(ctx context.Context, storePath string, now time.Time, itemID, itemState, laneID, dir string, err error, reportf func(string, ...any)) {
	p := EndedWorktreeCollectFailed{
		ItemID:    itemID,
		ItemState: itemState,
		LaneID:    laneID,
		Directory: dir,
		Reason:    err.Error(),
	}
	if recErr := storelog.AppendJudgment(ctx, storePath, EndedWorktreeCollectFailedKind, "item", itemID, p, now.UTC()); recErr != nil && reportf != nil {
		reportf("loop: recording ended-item collection failure for %s: %v\n", itemID, recErr)
	}
	if reportf != nil {
		reportf("loop: ended item %s (%s) directory %s could not be deleted: %v\n", itemID, itemState, dir, err)
	}
}

func DeleteIdleItemLaneRow(ctx context.Context, storePath, lane string) (bool, error) {
	if storePath == "" || lane == "" || drainmodel.IsPoolLaneName(lane) {
		return false, nil
	}
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		return false, err
	}
	defer s.Close()
	var deleted bool
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var reclaimErr error
		deleted, reclaimErr = run.ReclaimIdleLane(tx, lane, time.Now().UTC())
		return reclaimErr
	})
	return deleted, err
}

func PoolLaneDirName(name string) bool {
	return strings.HasPrefix(name, "lane-") || drainmodel.IsExpressLane(name)
}

// PoolLaneSweep is what the start-time sweep did with each pool lane directory.
type PoolLaneSweep struct {
	Removed []string
	Kept    []KeptPoolLane
}

type KeptPoolLane struct {
	Lane   string
	Reason string
}

func (s PoolLaneSweep) Line() string {
	removed := "none"
	if len(s.Removed) > 0 {
		removed = strings.Join(s.Removed, ", ")
	}
	kept := "none"
	if len(s.Kept) > 0 {
		parts := make([]string, len(s.Kept))
		for i, k := range s.Kept {
			parts[i] = k.Lane + " (" + k.Reason + ")"
		}
		kept = strings.Join(parts, ", ")
	}
	return fmt.Sprintf("loop: pool lane directories: removed %s (nothing needs them under item-owned worktrees); kept %s", removed, kept)
}

// PreservedPoolLanes answers the pool lanes that unpruned preserved work names.
func PreservedPoolLanes(ctx context.Context, storePath string) map[string]string {
	out := map[string]string{}
	if storePath == "" {
		return out
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return nil
	}
	defer s.Close()
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		saved, err := preserved.ReadPreservedWork(r)
		for _, p := range saved {
			if !p.Pruned && PoolLaneDirName(p.LaneID) {
				out[p.LaneID] = p.RunID
			}
		}
		return err
	})
	if err != nil {
		return nil
	}
	return out
}

// PoolLaneRemoveHooks supplies loop/stager callbacks to RemovePoolLaneDir.
type PoolLaneRemoveHooks struct {
	AcquireStageLock AcquireStageLockFunc
	HasLaneCondition func(lane string) (reason string, ok bool)
	LaneForkTarget   func(lane string) string
	LanePath         func(lane string) string
	LaneDirPath      func(lane string) string
	IsInUseNow       func(ctx context.Context, lane string) (bool, error)
	Git              func(ctx context.Context, dir string, args ...string) (string, error)
	RevParse         func(ctx context.Context, dir, rev string) (string, error)
	TrunkRef         func() string
	NoteLaneWrite    func(lane string)
	DeleteWorktree   func(ctx context.Context, lane string) error
	ScratchFiles     []string
}

// RemovePoolLaneDir removes one pool lane directory, or answers why it stays.
func RemovePoolLaneDir(ctx context.Context, root, lane string, preserved map[string]string, hooks PoolLaneRemoveHooks) string {
	if preserved == nil {
		return "preserved work could not be read"
	}
	if runID, ok := preserved[lane]; ok {
		return "holds preserved work from " + runID
	}
	if hooks.HasLaneCondition != nil {
		if reason, conditioned := hooks.HasLaneCondition(lane); conditioned {
			return "lane condition " + reason
		}
	}
	if hooks.LaneForkTarget != nil && hooks.LaneForkTarget(lane) != "" {
		return "holds a fork checkout"
	}
	worktree := hooks.LanePath(lane)
	unlock, acquired, err := hooks.AcquireStageLock(worktree)
	if err != nil {
		return "stage lock: " + err.Error()
	}
	if !acquired {
		return "being staged"
	}
	defer unlock()
	if inUse, err := hooks.IsInUseNow(ctx, lane); err != nil {
		return "use could not be read: " + err.Error()
	} else if inUse {
		return "in use by a run or pending work"
	}
	hasWorktree := false
	if _, err := os.Stat(worktree); err == nil {
		hasWorktree = true
		status, err := hooks.Git(ctx, worktree, "status", "--porcelain", "--untracked-files=all")
		if err != nil {
			return "worktree status unreadable: " + err.Error()
		}
		if strings.TrimSpace(status) != "" {
			return "worktree holds uncommitted changes"
		}
		head, err := hooks.RevParse(ctx, worktree, "HEAD")
		if err != nil || head == "" {
			return "worktree HEAD unreadable"
		}
		if _, err := hooks.Git(ctx, root, "merge-base", "--is-ancestor", head, hooks.TrunkRef()); err != nil {
			return "HEAD " + boundary.ShortSHA(head) + " is not on the trunk"
		}
	} else if info, lerr := os.Lstat(worktree); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
		// Dangling warm-pool symlink: DeleteWorktree removes the link and releases its slot.
		hasWorktree = true
	}
	dir := hooks.LaneDirPath(lane)
	for _, sub := range []string{"scratch", "durable"} {
		subPath := filepath.Join(dir, sub)
		if _, err := os.Stat(subPath); err != nil {
			continue
		}
		if err := PreserveLaneScratchFiles(root, subPath, hooks.ScratchFiles); err != nil {
			return "saving scratch files failed: " + err.Error()
		}
	}
	if hasWorktree {
		if hooks.NoteLaneWrite != nil {
			hooks.NoteLaneWrite(lane)
		}
		if err := hooks.DeleteWorktree(ctx, lane); err != nil {
			return "removing worktree failed: " + err.Error()
		}
	}
	if err := RemoveEndedDir(dir); err != nil {
		return "removing directory failed: " + err.Error()
	}
	return ""
}
