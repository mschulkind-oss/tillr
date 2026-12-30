package drain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/effectivebase"
	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-drain/internal/pathclaims"
	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-drain/internal/trunkgreen"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/tlog"
)

const (
	trunkRepairFile    = fixer.TrunkRepairFile
	baseAdvancedKind   = "drain.base-advanced"
	remainingTestsFile = "remaining-tests.json"
)

type trunkRepairRecord = fixer.TrunkRepairRecord

// candidateRebaseConflict is an ordinary candidate whose pre-gate rebase onto a
// repaired trunk conflicted. The rebase is already aborted and the lane is back on
// the candidate's head, so downstream conflict handling never finds a mid-rebase tree.
type candidateRebaseConflict struct {
	ItemID, Tip string
	Reports     []string
	Cause       error
}

func (e *candidateRebaseConflict) Error() string {
	return fmt.Sprintf("rebasing %s onto %s before gate failed: %v", e.ItemID, shortSHA(e.Tip), e.Cause)
}

func asCandidateRebaseConflict(err error) *candidateRebaseConflict {
	var c *candidateRebaseConflict
	if errors.As(err, &c) {
		return c
	}
	return nil
}

func recordTrunkRepair(ctx context.Context, root, sha, reason string) error {
	err := wrapFixerError(fixer.RecordTrunkRepair(ctx, root, sha, reason))
	tlog.Event(ctx, tlog.DrainFixer, tlog.Debug, "trunk.repair.file", tlog.Str("sha", sha), tlog.Str("reason", reason), tlog.Str("result", map[bool]string{true: "error", false: "filed"}[err != nil]))
	return err
}

func deferredRepairPrefixes(detail string) []string {
	return fixer.DeferredRepairPrefixes(detail)
}

func recordedTrunkRepair(ctx context.Context, root, mainSHA string) (string, error) {
	sha, err := fixer.RecordedTrunkRepair(ctx, root, mainSHA)
	return sha, wrapFixerError(err)
}

type trunkRefreshLane struct {
	laneID   string
	runID    string
	itemID   string
	runState string
	seat     string
	isRO     bool
}

type trunkOverlapLandedEntry struct {
	seq          int64
	itemID       string
	trunkBefore  string
	trunkAfter   string
	changedPaths []string
}

type trunkOverlapWritingLane struct {
	laneID   string
	runID    string
	itemID   string
	laneDir  string
	worktree string
	baseSHA  string
}

func (l *Loop) readTrunkRefreshSnapshot(ctx context.Context, includeStoreRedChecks bool) ([]trunkRefreshLane, []string, []trunkOverlapLandedEntry, error) {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return nil, nil, nil, err
	}
	defer s.Close()

	var lanes []trunkRefreshLane
	var storeRedChecks []string
	var landings []trunkOverlapLandedEntry
	trunkRefNorm := normalizeTrunkBranchRef(l.trunkRef())

	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`
			SELECT l.lane_id, COALESCE(l.run_id, ''), COALESCE(r.item_id, ''), COALESCE(r.state, ''), COALESCE(r.seat, ''),
			       EXISTS(SELECT 1 FROM read_only_runs ro WHERE ro.run_id = l.run_id AND ro.settled = 0)
			FROM lanes l
			LEFT JOIN runs r ON l.run_id = r.run_id
			WHERE l.state = ?
			ORDER BY l.lane_id`, LaneStateLeased)
		if err != nil {
			return readFailure(err)
		}
		defer rows.Close()
		for rows.Next() {
			var row trunkRefreshLane
			var isRO int
			if err := rows.Scan(&row.laneID, &row.runID, &row.itemID, &row.runState, &row.seat, &isRO); err != nil {
				return readFailure(err)
			}
			row.isRO = isRO != 0
			lanes = append(lanes, row)
		}
		if err := rows.Err(); err != nil {
			return readFailure(err)
		}
		if len(lanes) == 0 {
			return nil
		}
		if includeStoreRedChecks {
			sc, err := trunkgreen.ReadStoreRedChecks(r)
			if err != nil {
				return readFailure(err)
			}
			storeRedChecks = sc
		}
		evRows, err := r.Query(`
			SELECT seq, payload
			FROM events
			WHERE kind = 'land.landing'
			  AND json_valid(payload)
			  AND json_extract(payload, '$.result') = 'landed'
			ORDER BY seq DESC
			LIMIT 50`)
		if err != nil {
			return readFailure(err)
		}
		defer evRows.Close()
		for evRows.Next() {
			var seq int64
			var raw string
			if err := evRows.Scan(&seq, &raw); err != nil {
				return readFailure(err)
			}
			var payload struct {
				ItemID       string   `json:"item_id"`
				Result       string   `json:"result"`
				BaseRef      string   `json:"base_ref"`
				TrunkBefore  string   `json:"trunk_before"`
				TrunkAfter   string   `json:"trunk_after"`
				ChangedPaths []string `json:"changed_paths"`
			}
			if json.Unmarshal([]byte(raw), &payload) != nil {
				continue
			}
			if payload.Result != "landed" || strings.TrimSpace(payload.TrunkAfter) == "" {
				continue
			}
			if payload.BaseRef != "" && normalizeTrunkBranchRef(payload.BaseRef) != trunkRefNorm {
				continue
			}
			landings = append(landings, trunkOverlapLandedEntry{
				seq:          seq,
				itemID:       strings.TrimSpace(payload.ItemID),
				trunkBefore:  strings.TrimSpace(payload.TrunkBefore),
				trunkAfter:   strings.TrimSpace(payload.TrunkAfter),
				changedPaths: trunkgreen.CanonicalizePaths(payload.ChangedPaths),
			})
		}
		if err := evRows.Err(); err != nil {
			return readFailure(err)
		}
		return nil
	})
	if err != nil {
		return nil, nil, nil, err
	}
	return lanes, storeRedChecks, landings, nil
}

func (l *Loop) refreshLanesTrunkGreen(ctx context.Context, mainSHA string) error {
	if l.nonLanding || l.cfg.Root == "" || l.cfg.LaneRoot == "" || mainSHA == "" || l.cfg.Store == "" {
		tlog.Event(ctx, tlog.DrainFixer, tlog.Debug, "trunk.repair.skip", tlog.Str("reason", "refresh-prerequisite"))
		return nil
	}
	lanes, storeRedChecks, landings, err := l.readTrunkRefreshSnapshot(ctx, true)
	if err != nil {
		return err
	}
	if len(lanes) == 0 {
		return nil
	}
	greenSHA, _ := heavyGreen(ctx, l.cfg.Root)
	now := time.Now().UTC()
	if l.cfg.Now != nil {
		now = l.cfg.Now().UTC()
	}

	type evalCandidate struct {
		row     trunkRefreshLane
		laneDir string
		baseSHA string
	}
	var candidates []evalCandidate
	var baseSHAs []string
	for _, row := range lanes {
		if row.itemID == "" || row.laneID == "" {
			continue
		}
		if IsTrunkFixer(row.itemID) || IsRemoteSyncItem(row.itemID) {
			continue
		}
		if l.laneForkTarget(row.laneID) != "" {
			continue
		}
		laneDir := l.laneDirPath(row.laneID)
		if _, err := os.Stat(filepath.Join(laneDir, TargetFile)); err == nil {
			continue
		}
		baseSHA := l.laneFile(row.laneID, ItemBaseSHAFile)
		if baseSHA == "" {
			baseSHA = l.laneFile(row.laneID, BaseSHAFile)
		}
		if baseSHA == "" {
			continue
		}
		candidates = append(candidates, evalCandidate{row: row, laneDir: laneDir, baseSHA: baseSHA})
		baseSHAs = append(baseSHAs, baseSHA)
	}

	var baseInGreenMap map[string]bool
	if greenSHA != "" && len(baseSHAs) > 0 {
		if m, err := lanepool.ContainsCommits(ctx, l.cfg.Root, baseSHAs, greenSHA); err == nil {
			baseInGreenMap = m
		}
	}

	var repairedSHA string
	var repairedLoaded bool
	for _, c := range candidates {
		in := trunkgreen.EvaluateInput{
			Root:                 l.cfg.Root,
			LaneDir:              c.laneDir,
			MainSHA:              mainSHA,
			GreenSHA:             greenSHA,
			BaseSHA:              c.baseSHA,
			StorePath:            l.cfg.Store,
			Now:                  now,
			StoreRedChecksLoaded: true,
			StoreRedChecks:       storeRedChecks,
		}
		if baseInGreenMap != nil {
			v := baseInGreenMap[c.baseSHA]
			in.BaseInGreen = &v
		}
		// Only fetch RecordedTrunkRepair once per pass, and only if this lane
		// isn't going to hit the fast path.
		needsRepairLookup := true
		if existing, hasExisting, readErr := trunkgreen.Read(c.laneDir); readErr == nil && hasExisting &&
			(existing.State == trunkgreen.StateGreenAdvanced || existing.State == trunkgreen.StateBaseProved) {
			needsRepairLookup = false
		} else if in.BaseInGreen != nil && *in.BaseInGreen && !trunkgreen.HasUnprovedMarker(c.laneDir) && !hasExisting {
			needsRepairLookup = false
		}
		if needsRepairLookup {
			if !repairedLoaded {
				if sha, err := fixer.RecordedTrunkRepair(ctx, l.cfg.Root, mainSHA); err == nil {
					repairedSHA = sha
					repairedLoaded = true
				}
			}
			if repairedLoaded {
				in.RepairedSHA = &repairedSHA
			}
		}
		if _, _, err := trunkgreen.EvaluateLane(ctx, in); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			l.reportf("loop: trunk-green evaluation for %s (%s): %v\n", c.row.laneID, c.row.itemID, err)
		}
	}
	return l.refreshLanesTrunkOverlapWithData(ctx, mainSHA, greenSHA, true, lanes, landings)
}

func isReadOnlyOverlapSeat(seat string) bool {
	switch strings.TrimSpace(seat) {
	case "scout", "review", "classify", "compliance", "triage", "test-run":
		return true
	default:
		return false
	}
}

func normalizeTrunkBranchRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.HasPrefix(ref, "refs/") {
		return ref
	}
	return "refs/heads/" + ref
}

func (l *Loop) refreshLanesTrunkOverlap(ctx context.Context, mainSHA string) error {
	if l.nonLanding || l.cfg.Root == "" || l.cfg.LaneRoot == "" || mainSHA == "" || l.cfg.Store == "" {
		return nil
	}
	lanes, _, landings, err := l.readTrunkRefreshSnapshot(ctx, false)
	if err != nil {
		return err
	}
	if len(lanes) == 0 {
		return nil
	}
	return l.refreshLanesTrunkOverlapWithData(ctx, mainSHA, "", false, lanes, landings)
}

func ancestryRangeCommits(ctx context.Context, root, baseSHA, ceilingSHA string) (map[string]bool, bool) {
	cmd := exec.CommandContext(ctx, "git", "--no-optional-locks", "-C", root, "rev-list", "--ancestry-path", baseSHA+".."+ceilingSHA)
	out, err := cmd.Output()
	if err != nil {
		ta, tt, terr := fixer.RewriteTranslate(ctx, root, baseSHA, ceilingSHA)
		if terr != nil || (ta == baseSHA && tt == ceilingSHA) {
			return nil, false
		}
		cmd = exec.CommandContext(ctx, "git", "--no-optional-locks", "-C", root, "rev-list", "--ancestry-path", ta+".."+tt)
		out, err = cmd.Output()
		if err != nil {
			return nil, false
		}
	}
	set := make(map[string]bool)
	for _, sha := range strings.Fields(string(out)) {
		set[sha] = true
	}
	return set, true
}

func (l *Loop) refreshLanesTrunkOverlapWithData(ctx context.Context, mainSHA, greenSHA string, hasGreen bool, rawLanes []trunkRefreshLane, landings []trunkOverlapLandedEntry) error {
	var lanes []trunkOverlapWritingLane
	for _, row := range rawLanes {
		if row.laneID == "" || row.itemID == "" || row.isRO || isReadOnlyOverlapSeat(row.seat) {
			continue
		}
		if row.runState != "" && row.runState != "running" {
			continue
		}
		if IsTrunkFixer(row.itemID) || IsRemoteSyncItem(row.itemID) {
			continue
		}
		if l.laneForkTarget(row.laneID) != "" {
			continue
		}
		laneDir := l.laneDirPath(row.laneID)
		if _, statErr := os.Stat(filepath.Join(laneDir, TargetFile)); statErr == nil {
			continue
		}
		worktree := l.laneTarget(row.laneID)
		if info, statErr := os.Stat(worktree); statErr != nil || !info.IsDir() {
			continue
		}
		baseSHA := l.laneFile(row.laneID, ItemBaseSHAFile)
		if baseSHA == "" {
			baseSHA = l.laneFile(row.laneID, BaseSHAFile)
		}
		if row.runID != "" {
			if rb, ok, rbErr := trunkgreen.ReadRebasedBase(run.DurableDir(laneDir, row.runID)); rbErr == nil && ok && strings.TrimSpace(rb.EffectiveBaseSHA) != "" {
				eff := strings.TrimSpace(rb.EffectiveBaseSHA)
				if l.isCommitAncestor(ctx, worktree, eff, "HEAD") {
					baseSHA = eff
				}
			}
		}
		if baseSHA == "" {
			continue
		}
		lanes = append(lanes, trunkOverlapWritingLane{
			laneID:   row.laneID,
			runID:    row.runID,
			itemID:   row.itemID,
			laneDir:  laneDir,
			worktree: worktree,
			baseSHA:  baseSHA,
		})
	}
	if len(lanes) == 0 {
		return nil
	}
	for _, lane := range lanes {
		if _, err := trunkgreen.PruneOrphanedOverlap(ctx, l.cfg.Root, lane.laneDir, mainSHA); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			l.reportf("loop: trunk-overlap prune for %s (%s): %v\n", lane.laneID, lane.itemID, err)
		}
	}
	if len(landings) == 0 {
		return nil
	}
	overlapCeiling, ok, err := l.trunkOverlapCeilingWithGreen(ctx, mainSHA, greenSHA, hasGreen)
	if err != nil {
		return err
	}
	if !ok || overlapCeiling == "" {
		return nil
	}
	slices.Reverse(landings)
	now := time.Now().UTC()
	if l.cfg.Now != nil {
		now = l.cfg.Now().UTC()
	}
	nowStr := now.UTC().Format(time.RFC3339)

	// Batch-check all landing commits against overlapCeiling in one git process
	// instead of up to 50 sequential merge-base subprocesses.
	landingSHAs := make([]string, 0, len(landings))
	for _, ld := range landings {
		landingSHAs = append(landingSHAs, ld.trunkAfter)
	}
	onTrunkMap, err := lanepool.ContainsCommits(ctx, l.cfg.Root, landingSHAs, overlapCeiling)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return nil
	}
	var onTrunkLandings []trunkOverlapLandedEntry
	for _, ld := range landings {
		if onTrunkMap[ld.trunkAfter] {
			onTrunkLandings = append(onTrunkLandings, ld)
		}
	}
	if len(onTrunkLandings) == 0 {
		return nil
	}

	// Batch-check all lane bases against overlapCeiling in one git process.
	// A lane whose base is at or not contained in overlapCeiling cannot be
	// strictly behind any landing in onTrunkLandings.
	laneBaseSHAs := make([]string, 0, len(lanes))
	for _, lane := range lanes {
		if lane.baseSHA != overlapCeiling {
			laneBaseSHAs = append(laneBaseSHAs, lane.baseSHA)
		}
	}
	var laneBaseInCeiling map[string]bool
	if len(laneBaseSHAs) > 0 {
		laneBaseInCeiling, err = lanepool.ContainsCommits(ctx, l.cfg.Root, laneBaseSHAs, overlapCeiling)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return nil
		}
	}

	ancestryByBase := make(map[string]map[string]bool, len(laneBaseSHAs))
	for _, lane := range lanes {
		if lane.baseSHA == overlapCeiling || !laneBaseInCeiling[lane.baseSHA] {
			continue
		}
		ancestrySet, cached := ancestryByBase[lane.baseSHA]
		if !cached {
			if s, ok := ancestryRangeCommits(ctx, l.cfg.Root, lane.baseSHA, overlapCeiling); ok {
				ancestrySet = s
			}
			ancestryByBase[lane.baseSHA] = ancestrySet
		}
		var touched []string
		touchedLoaded := false
		for i := range onTrunkLandings {
			ld := &onTrunkLandings[i]
			if ld.itemID != "" && ld.itemID == lane.itemID {
				continue
			}
			if lane.baseSHA == ld.trunkAfter {
				continue
			}
			var ahead bool
			if len(ancestrySet) > 0 {
				ahead = ancestrySet[ld.trunkAfter]
			} else {
				ahead, err = lanepool.ContainsCommit(ctx, l.cfg.Root, lane.baseSHA, ld.trunkAfter)
				if err != nil {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					continue
				}
			}
			if !ahead {
				continue
			}
			if !touchedLoaded {
				touchedLoaded = true
				touched, err = trunkgreen.WorktreeTouchedPaths(ctx, lane.worktree, lane.baseSHA)
				if err != nil {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					l.reportf("loop: trunk-overlap worktree scan for %s (%s): %v\n", lane.laneID, lane.itemID, err)
					break
				}
				if len(touched) == 0 {
					break
				}
			}
			if len(ld.changedPaths) == 0 {
				changed, cerr := trunkgreen.CommitChangedPaths(ctx, l.cfg.Root, ld.trunkBefore, ld.trunkAfter)
				if cerr != nil {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					continue
				}
				ld.changedPaths = changed
			}
			overlap := trunkgreen.IntersectPaths(touched, ld.changedPaths)
			if len(overlap) == 0 {
				continue
			}
			if _, _, err := trunkgreen.WriteOverlapMonotonic(ctx, l.cfg.Root, lane.laneDir, trunkgreen.OverlapStatus{
				TargetSHA:        ld.trunkAfter,
				OverlappingPaths: overlap,
				UpdatedAt:        nowStr,
			}); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				l.reportf("loop: trunk-overlap write for %s (%s): %v\n", lane.laneID, lane.itemID, err)
			}
		}
	}
	return nil
}

// trunkOverlapCeiling returns the furthest-ahead safe trunk commit that
// trunk-overlap.json may advertise or rebase onto. When refs/tillr/green exists
// on mainSHA, overlap targets are capped to refs/tillr/green so a lane never
// rebases onto a red or unproved trunk tip ahead of refs/tillr/green. When
// refs/tillr/green is absent (bootstrap), mainSHA is used.
func (l *Loop) trunkOverlapCeiling(ctx context.Context, mainSHA string) (string, bool, error) {
	return l.trunkOverlapCeilingWithGreen(ctx, mainSHA, "", false)
}

func (l *Loop) trunkOverlapCeilingWithGreen(ctx context.Context, mainSHA, greenSHA string, hasGreen bool) (string, bool, error) {
	if l.cfg.Root == "" || mainSHA == "" {
		return "", false, nil
	}
	if !hasGreen {
		var err error
		greenSHA, err = heavyGreen(ctx, l.cfg.Root)
		if err != nil {
			return "", false, err
		}
	}
	if greenSHA != "" {
		greenOnMain, err := lanepool.ContainsCommit(ctx, l.cfg.Root, greenSHA, mainSHA)
		if err != nil {
			return "", false, err
		}
		if greenOnMain {
			return greenSHA, true, nil
		}
	}
	return mainSHA, true, nil
}

type baseAdvancedEvent struct {
	ItemID           string `json:"item_id"`
	LaneID           string `json:"lane_id"`
	RunID            string `json:"run_id"`
	PreviousBaseSHA  string `json:"previous_base_sha"`
	EffectiveBaseSHA string `json:"effective_base_sha"`
	RebasedFromHead  string `json:"rebased_from_head,omitempty"`
	TrunkGreenSeq    int    `json:"trunk_green_seq,omitempty"`
	Reconciled       bool   `json:"reconciled,omitempty"`
}

func (l *Loop) isCommitAncestor(ctx context.Context, dir, ancestor, descendant string) bool {
	if strings.TrimSpace(dir) == "" || strings.TrimSpace(ancestor) == "" || strings.TrimSpace(descendant) == "" {
		return false
	}
	_, err := l.git(ctx, dir, "merge-base", "--is-ancestor", ancestor, descendant)
	return err == nil
}

// settleRebasedBase verifies <durableDir>/rebased-base.json against <lane>/trunk-green.json
// and refs/heads/main, advances BaseSHAFile and ItemBaseSHAFile, and appends a
// drain.base-advanced event when the base moved.
//
// Lookup is scoped to runID's durable directory. A stale rebased-base.json with
// unrelated staged or effective bases is removed instead of failing settlement
// with settle-failed across clear-fault.
func (l *Loop) settleRebasedBase(ctx context.Context, lane, itemID, runID, mainSHA string, at time.Time) (string, error) {
	return l.settleRebasedBaseReceipt(ctx, lane, itemID, runID, mainSHA, at, false, "")
}

// settleRebasedBaseForRecovery settles a receipt on the drain's automatic recovery path.
// A receipt whose rebased_to_head is off HEAD but whose effective base is still valid
// is an obsolete result of an earlier rebase: its base is settled, and the receipt is
// removed so the later candidate at HEAD is not blocked by it.
func (l *Loop) settleRebasedBaseForRecovery(ctx context.Context, lane, itemID, runID, workingDir, mainSHA string, at time.Time) (string, error) {
	return l.settleRebasedBaseReceipt(ctx, lane, itemID, runID, mainSHA, at, true, workingDir)
}

// errStaleItemBaseRecovered reports that settlement recovered a clean no-candidate lane
// whose item base was off HEAD (D-OD15 rule 3). The lane now sits on trunk and the run
// is retired by the caller; it is not a settlement fault.
var errStaleItemBaseRecovered = errors.New("clean lane recovered from a stale item_base_sha")

// cleanStaleItemBase reports whether lane is a clean no-candidate lane whose recorded
// item base is off HEAD (D-OD15 rule 2): a non-fork landing lane outside nodes/, with
// an empty `git status --porcelain --untracked-files=all`, HEAD ancestral to trunkTip,
// and no Git rebase, merge, cherry-pick, or revert in progress.
func (l *Loop) cleanStaleItemBase(ctx context.Context, lane, workingDir, trunkTip string) (bool, error) {
	if l.nonLanding || lane == "" || trunkTip == "" || l.laneForkTarget(lane) != "" || strings.HasPrefix(workingDir, "nodes/") {
		return false, nil
	}
	curItemBase := strings.TrimSpace(l.laneFile(lane, ItemBaseSHAFile))
	worktree := l.laneTarget(lane)
	if curItemBase == "" {
		return false, nil
	}
	if info, err := os.Stat(worktree); err != nil || !info.IsDir() {
		return false, nil
	}
	if l.isCommitAncestor(ctx, worktree, curItemBase, "HEAD") {
		return false, nil
	}
	blocker, err := l.staleItemBaseBlocker(ctx, lane, trunkTip)
	return err == nil && blocker == "", err
}

// staleItemBaseBlocker names the condition that makes a lane's worktree hold work a reset
// would lose: a dirty or untracked tree, an in-progress Git operation, or HEAD not on
// trunkTip. It returns "" for a clean lane whose HEAD is on trunk (D-OD15 rule 2).
func (l *Loop) staleItemBaseBlocker(ctx context.Context, lane, trunkTip string) (string, error) {
	worktree := l.laneTarget(lane)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	status, err := l.git(ctx, worktree, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(status) != "" {
		return "dirty or untracked files in the lane worktree", nil
	}
	op, err := l.inProgressGitOperation(ctx, worktree)
	if err != nil {
		return "", err
	}
	if op != "" {
		return "an in-progress Git operation (" + op + ")", nil
	}
	if !l.isCommitAncestor(ctx, worktree, "HEAD", trunkTip) {
		return "HEAD holds unlanded commits that are not on trunk " + shortSHA(trunkTip), nil
	}
	return "", nil
}

// inProgressGitStates names the Git state files whose presence means an operation is in progress.
var inProgressGitStates = []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply"}

// inProgressGitOperation returns the first in-progress Git state file present in worktree, or "".
func (l *Loop) inProgressGitOperation(ctx context.Context, worktree string) (string, error) {
	for _, name := range inProgressGitStates {
		gitPath, err := l.git(ctx, worktree, "rev-parse", "--git-path", name)
		if err != nil {
			return "", err
		}
		gitPath = strings.TrimSpace(gitPath)
		if !filepath.IsAbs(gitPath) {
			gitPath = filepath.Join(worktree, gitPath)
		}
		if _, statErr := os.Stat(gitPath); statErr == nil {
			return name, nil
		}
	}
	return "", nil
}

// unpreservedStaleItemBase reports the condition that blocks a stale-base lane which is not
// clean (D-OD15 rule 4): its recorded item base is off HEAD and it holds work a reset would
// lose (a dirty or untracked tree, an in-progress Git operation, or HEAD not on trunkTip).
// It returns "" when no such condition applies, so the caller keeps its existing path.
func (l *Loop) unpreservedStaleItemBase(ctx context.Context, lane, workingDir, trunkTip string) (string, error) {
	if l.nonLanding || lane == "" || trunkTip == "" || l.laneForkTarget(lane) != "" || strings.HasPrefix(workingDir, "nodes/") {
		return "", nil
	}
	if strings.TrimSpace(l.laneFile(lane, ItemBaseSHAFile)) == "" {
		return "", nil
	}
	worktree := l.laneTarget(lane)
	if info, err := os.Stat(worktree); err != nil || !info.IsDir() {
		return "", nil
	}
	if l.isCommitAncestor(ctx, worktree, strings.TrimSpace(l.laneFile(lane, ItemBaseSHAFile)), "HEAD") {
		return "", nil
	}
	return l.staleItemBaseBlocker(ctx, lane, trunkTip)
}

// staleBaseNoCandidateClassKey names the stale item_base_sha no-candidate recovery class in
// fault details and settlement logs (D-OD15). It is a detail label, not a hold reason.
const staleBaseNoCandidateClassKey = "drain-item-fault:stale-base-no-candidate"

// holdStaleItemBase preserves a non-clean stale-base lane without resetting or cleaning it
// (D-OD15 rule 4). It pins refs/tillr/runs/<runID> to HEAD (never refs/tillr/items/<itemID>),
// preserves the work against merge-base(HEAD, trunkTip), and records one ReasonStaleBase fault.
func (l *Loop) holdStaleItemBase(ctx context.Context, lane, itemID, runID, trunkTip, blocker string) error {
	out, err := routeStaleBaseSettlement(ctx, holdlifecycle.SettleStaleBaseInput{
		ItemID: itemID,
		RunID:  runID,
	})
	if err != nil {
		return err
	}
	if !out.Hold {
		return fmt.Errorf("stale item base %s/%s did not route to its preserved-work hold", itemID, runID)
	}
	worktree := l.laneTarget(lane)
	head, err := l.revParse(ctx, worktree, "HEAD")
	if err != nil {
		return err
	}
	if err := writeRunPin(ctx, l.git, l.lanePinRepository(lane), runID, head, false); err != nil {
		return retainedAfter(lane, l.retainUnpreserved(ctx, lane, runID, head, err))
	}
	retainedItem := ""
	if sha, err := l.git(ctx, l.lanePinRepository(lane), "rev-parse", "--verify", "--quiet", itemPinRef(itemID)); err == nil && strings.TrimSpace(sha) != "" && strings.TrimSpace(sha) != head {
		retainedItem = fmt.Sprintf("; retained item candidate ref: %s (pinned to %s, distinct from HEAD)", itemPinRef(itemID), shortSHA(strings.TrimSpace(sha)))
	}
	base := trunkTip
	if mb, err := l.git(ctx, worktree, "merge-base", "HEAD", trunkTip); err == nil && strings.TrimSpace(mb) != "" {
		base = strings.TrimSpace(mb)
	}
	itemBase := strings.TrimSpace(l.laneFile(lane, ItemBaseSHAFile))
	condition := fmt.Sprintf("stale item_base_sha %s is not an ancestor of HEAD %s on lane %s",
		shortSHA(itemBase), shortSHA(head), lane)
	if itemBase != "" && l.isCommitAncestor(ctx, worktree, itemBase, "HEAD") {
		// D-OD19 rule 2: the item base is on HEAD, so the bases diverged across a trunk merge.
		condition = fmt.Sprintf("item_base_sha %s and its effective base diverged across a trunk merge (HEAD %s) on lane %s",
			shortSHA(itemBase), shortSHA(head), lane)
	}
	detail := fmt.Sprintf("%s; blocking condition: %s; class: %s", condition, blocker, staleBaseNoCandidateClassKey)
	if err := l.preserveWorkFromBase(ctx, lane, runID, base, detail); err != nil {
		return retainedAfter(lane, l.retainUnpreserved(ctx, lane, runID, head, err))
	}
	preservedRefs, err := l.git(ctx, worktree, "for-each-ref", "--format=%(refname)", preservedPrefix+runID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(preservedRefs) == "" {
		preservedRefs = "none (no uncommitted work to snapshot)"
	}
	onTrunk := itemBase != "" && l.isCommitAncestor(ctx, worktree, itemBase, trunkTip)
	onHead := itemBase != "" && l.isCommitAncestor(ctx, worktree, itemBase, "HEAD")
	detail += fmt.Sprintf("; preserved refs: %s; retained candidate ref: %s (pinned to HEAD)%s; the lane was not reset or cleaned; %s",
		strings.TrimSpace(preservedRefs), pinRef(runID), retainedItem, staleBaseRecoveryAdvice(itemID, runID, itemBase, onTrunk, onHead))
	c := Candidate{ItemID: itemID, RunID: runID, LaneID: lane, HeadSHA: head}
	if err := l.holdItemFault(ctx, c, ReasonStaleBase, detail); err != nil {
		return err
	}
	return errItemFaultHeld
}

// staleBaseRecoveryAdvice is the recovery text of a stale-base hold, chosen by the item base's
// ancestry (D-OD22 rule 8, D-OD24 rule 5). restage-lane is named only for an item base off trunk,
// because restageEvidence refuses any other base. The text names no trunk tip, because trunk moves.
func staleBaseRecoveryAdvice(itemID, runID, itemBase string, onTrunk, onHead bool) string {
	switch {
	case !onTrunk:
		return fmt.Sprintf("recovery: when the lane is clean and its HEAD holds unlanded commits, run `tillr-drain restage-lane --item %s --run %s` and then run it again with the commit flags it prints; "+
			"clear-fault and retry alone raise this hold again while the lane's item base is off trunk; when the lane is dirty or in the middle of a Git operation, settle that first",
			itemID, runID)
	case onHead:
		return "recovery: the lane's item base is on trunk and on HEAD, so restage-lane does not apply; " +
			"clear-fault and retry alone raise this hold again until the blocking condition named above is gone"
	default:
		return fmt.Sprintf("recovery: the lane's item base is on trunk, so restage-lane does not apply; "+
			"settle uncommitted files or an unfinished Git operation first, then rebase the lane onto item_base_sha %s, resolve any conflict, and run clear-fault and retry; "+
			"clear-fault and retry alone raise this hold again while the lane is unchanged", itemBase)
	}
}

// settleItemBaseOnTrunkHistory decides a receipt whose item_base_sha is an ancestor of both
// HEAD and trunkTip but is not the receipt's effective base (D-OD19 rule 2). It returns done
// when it has settled the receipt or refused the run; otherwise the ordinary settlement runs.
//   - Behind the effective base: not handled here. Verification settles it forward.
//   - Ahead of the effective base: the receipt is obsolete. Remove it and keep both base files.
//   - Diverged across a trunk merge: the D-OD15 clean recovery (rule 3), or its single
//     ReasonStaleBase hold with the work preserved (rule 4). The hold names the divergence.
//
// settleItemBaseOnTrunkHistory settles an item base that is on HEAD and on trunk against
// its receipt by ancestry (D-OD19 rules 1 and 2). It returns done=false to fall through to
// the existing receipt checks when the rule does not apply.
func (l *Loop) settleItemBaseOnTrunkHistory(ctx context.Context, lane, itemID, runID, trunkTip, workingDir string, recovering bool, durableDir string) (bool, error) {
	if lane == "" || trunkTip == "" {
		return false, nil
	}
	curItemBase := strings.TrimSpace(l.laneFile(lane, ItemBaseSHAFile))
	worktree := l.laneTarget(lane)
	if curItemBase == "" {
		return false, nil
	}
	if info, err := os.Stat(worktree); err != nil || !info.IsDir() {
		return false, nil
	}
	rb, ok, err := trunkgreen.ReadRebasedBase(durableDir)
	if err != nil || !ok {
		return false, err
	}
	eff := strings.TrimSpace(rb.EffectiveBaseSHA)
	if eff == "" || eff == curItemBase {
		return false, nil
	}
	if !l.isCommitAncestor(ctx, worktree, curItemBase, "HEAD") || !l.isCommitAncestor(ctx, worktree, curItemBase, trunkTip) {
		return false, nil
	}
	// D-OD19 rule 1 applies only when the receipt's effective base is on trunk and on HEAD.
	// An orphaned or unresolvable effective base falls through to the existing stale-receipt checks.
	if !l.isCommitAncestor(ctx, worktree, eff, "HEAD") || !l.isCommitAncestor(ctx, worktree, eff, trunkTip) {
		return false, nil
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if l.isCommitAncestor(ctx, worktree, curItemBase, eff) {
		return false, nil
	}
	if l.isCommitAncestor(ctx, worktree, eff, curItemBase) {
		if err := os.Remove(filepath.Join(durableDir, trunkgreen.RebasedBaseFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return true, err
		}
		l.reportf("loop: removed obsolete %s for %s (run %s, lane %s): effective_base_sha %s is an ancestor of item_base_sha %s on trunk; both base files are unchanged\n",
			trunkgreen.RebasedBaseFile, itemID, runID, lane, shortSHA(eff), shortSHA(curItemBase))
		return true, nil
	}
	// Diverged: neither base contains the other, so the item base is on trunk through a merge.
	// The D-OD15 recovery applies only to landing lanes that are not fork lanes, outside nodes/.
	// Other diverged lanes keep the existing refusal.
	if l.nonLanding || l.laneForkTarget(lane) != "" || strings.HasPrefix(workingDir, "nodes/") {
		return false, nil
	}
	blocker, err := l.staleItemBaseBlocker(ctx, lane, trunkTip)
	if err != nil {
		return true, err
	}
	if blocker == "" {
		if !recovering {
			// The landing-offer check refuses without mutating anything; settlement recovery runs next.
			return true, laneRefusalf(lane, ReasonStaleBase,
				"settle the clean lane's item base on the current trunk and retry the run",
				"item_base_sha and effective_base_sha diverged across a trunk merge on clean lane %s with no candidate; class: %s", lane, staleBaseNoCandidateClassKey)
		}
		if err := l.recoverCleanStaleItemBase(ctx, lane, itemID, runID, trunkTip); err != nil {
			return true, err
		}
		l.reportf("loop: settled clean lane %s (run %s) from a diverged item_base_sha onto trunk %s; its earlier candidates keep their pins; class: %s\n",
			lane, runID, shortSHA(trunkTip), staleBaseNoCandidateClassKey)
		return true, errStaleItemBaseRecovered
	}
	return true, l.holdStaleItemBase(ctx, lane, itemID, runID, trunkTip, blocker)
}

// recoverCleanStaleItemBase settles a clean no-candidate lane (D-OD15 rule 3). It never
// calls pinLane with the stale trunk HEAD and never writes refs/tillr/held/... or
// refs/tillr/preserved/..., so an earlier unlanded candidate keeps its pins; it never
// lands anything. It removes the stale receipt, resets the lane to trunkTip, and moves
// BaseSHAFile and ItemBaseSHAFile in the lane (and run, when present) to trunkTip.
func (l *Loop) recoverCleanStaleItemBase(ctx context.Context, lane, itemID, runID, trunkTip string) error {
	if err := l.verifyEarlierCandidatePins(ctx, lane, itemID, runID, trunkTip); err != nil {
		head, _ := l.revParse(ctx, l.laneTarget(lane), "HEAD")
		return retainedAfter(lane, l.retainUnpreserved(ctx, lane, runID, head, err))
	}
	return l.resetStaleBaseLaneToTrunk(ctx, lane, runID, trunkTip)
}

// resetStaleBaseLaneToTrunk removes the run's stale rebased-base receipt, resets lane to
// trunkTip, and writes trunkTip to BaseSHAFile and ItemBaseSHAFile in the lane and run
// directories. It is the shared reset for D-OD15 rule 3 and the operator restage (D-OD22).
// It does not check the lane's state; callers check it first.
func (l *Loop) resetStaleBaseLaneToTrunk(ctx context.Context, lane, runID, trunkTip string) error {
	laneDir := l.laneDirPath(lane)
	durableDir := run.DurableDir(laneDir, runID)
	if err := os.Remove(filepath.Join(durableDir, trunkgreen.RebasedBaseFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := l.resetLaneTo(ctx, lane, trunkTip); err != nil {
		return err
	}
	dirs := []string{laneDir}
	if l.cfg.Root != "" {
		if info, err := os.Stat(RunDir(l.cfg.Root, runID)); err == nil && info.IsDir() {
			dirs = append(dirs, RunDir(l.cfg.Root, runID))
		}
	}
	for _, dir := range dirs {
		for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(trunkTip+"\n"), 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}

// verifyEarlierCandidatePins checks that the latest earlier unlanded candidate of itemID
// (found in the store, not runID) keeps refs/tillr/runs/<earlierRunID> and
// refs/tillr/items/<itemID>. A missing pin is restored from the candidate's surviving pin;
// an existing distinct pin is never overwritten. It never lands anything and never touches
// refs/tillr/held/... or refs/tillr/preserved/....
func (l *Loop) verifyEarlierCandidatePins(ctx context.Context, lane, itemID, runID, trunkTip string) error {
	if l.cfg.Store == "" || itemID == "" {
		return nil
	}
	repo := l.lanePinRepository(lane)
	earlier, err := l.latestEarlierUnlandedRun(ctx, itemID, runID, repo, trunkTip)
	if err != nil || earlier == "" {
		return err
	}
	commit := l.pinnedCommit(ctx, repo, pinRef(earlier))
	if commit == "" {
		commit = l.pinnedCommit(ctx, repo, itemPinRef(itemID))
	}
	if commit == "" {
		return fmt.Errorf("earlier candidate %s for item %s has no pinned commit to verify", earlier, itemID)
	}
	if l.pinnedCommit(ctx, repo, pinRef(earlier)) == "" {
		if err := writeRunPin(ctx, l.git, repo, earlier, commit, true); err != nil {
			return fmt.Errorf("restoring pin for earlier candidate %s: %w", earlier, err)
		}
	}
	if l.pinnedCommit(ctx, repo, itemPinRef(itemID)) == "" {
		if err := writeItemPin(ctx, l.git, repo, itemID, commit); err != nil {
			return fmt.Errorf("restoring item pin for earlier candidate %s: %w", earlier, err)
		}
	}
	return nil
}

// pinnedCommit returns the commit ref resolves to in repo, or "" when the ref is absent.
func (l *Loop) pinnedCommit(ctx context.Context, repo, ref string) string {
	sha, err := l.git(ctx, repo, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(sha)
}

// latestEarlierUnlandedRun returns the earlier run of itemID (not runID) that verifyEarlierCandidatePins
// should restore, or "" when there is none. It runs two passes over the earlier runs, newest first:
//  1. The newest run whose own refs/tillr/runs/<runID> pin resolves to an unlanded commit.
//  2. Only when no run owns an unlanded pin, the newest earlier run, when refs/tillr/items/<itemID>
//     resolves to an unlanded commit. That run's missing pin is then restored from the item pin.
//
// Pass 1 never borrows the item pin, so an intermediate run that has no commit of its own cannot
// receive a spurious run pin.
func (l *Loop) latestEarlierUnlandedRun(ctx context.Context, itemID, runID, repo, trunkTip string) (string, error) {
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return "", err
	}
	defer r.Close()
	var runs []string
	err = r.ReadTx(ctx, func(reader *store.Reader) error {
		rows, err := reader.Query(`SELECT run_id FROM runs WHERE item_id = ? AND run_id != ? ORDER BY rowid DESC`, itemID, runID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			runs = append(runs, id)
		}
		return rows.Err()
	})
	if err != nil {
		return "", err
	}
	for _, id := range runs {
		commit := l.pinnedCommit(ctx, repo, pinRef(id))
		if commit == "" || l.isCommitAncestor(ctx, repo, commit, trunkTip) {
			continue
		}
		return id, nil
	}
	if len(runs) == 0 {
		return "", nil
	}
	commit := l.pinnedCommit(ctx, repo, itemPinRef(itemID))
	if commit == "" || l.isCommitAncestor(ctx, repo, commit, trunkTip) {
		return "", nil
	}
	return runs[0], nil
}

// replayPastLandedSibling replays a clean lane onto its recorded item base when the lane left
// that base only because it carries a commit the trunk already has under another SHA, such as
// a design commit landed separately from the build that sits on it (TILLR-472). Git drops the
// landed duplicate and keeps the rest. The original head stays at
// refs/tillr/preserved/lane-tip-<sha>, and a rebased-base receipt records the move. Unlanded
// commits from earlier nodes are kept; the receipt's effective_node_base_sha names the replayed
// copy of the newest surviving earlier-node commit, so the current node's diff starts after it
// (D-OD24). It answers false, with the lane as it was, when the lane has no landed duplicate,
// holds a merge, already has a receipt, or does not replay cleanly. undo puts the lane back
// after a refused receipt.
func (l *Loop) replayPastLandedSibling(ctx context.Context, lane, itemID, runID, trunkTip string) (replayed bool, undo func() error, err error) {
	undo = func() error { return nil }
	worktree := l.laneTarget(lane)
	itemBase, nodeBase := l.laneFile(lane, ItemBaseSHAFile), l.laneFile(lane, BaseSHAFile)
	receipt := filepath.Join(run.DurableDir(l.laneDirPath(lane), runID), trunkgreen.RebasedBaseFile)
	if _, statErr := os.Stat(receipt); !errors.Is(statErr, os.ErrNotExist) {
		return false, undo, statErr
	}
	status, err := l.git(ctx, worktree, "status", "--porcelain", "--untracked-files=all")
	if err != nil || strings.TrimSpace(status) != "" {
		return false, undo, err
	}
	if op, err := l.inProgressGitOperation(ctx, worktree); err != nil || op != "" {
		return false, undo, err
	}
	if !l.isCommitAncestor(ctx, worktree, itemBase, trunkTip) {
		return false, undo, ctx.Err()
	}
	head, err := l.revParse(ctx, worktree, "HEAD")
	if err != nil {
		return false, undo, err
	}
	fork, err := l.git(ctx, worktree, "merge-base", itemBase, head)
	if err != nil {
		return false, undo, ctx.Err()
	}
	merges, err := l.git(ctx, worktree, "rev-list", "--merges", itemBase+".."+head)
	if err != nil || strings.TrimSpace(merges) != "" {
		return false, undo, err
	}
	// `git cherry` marks a commit whose patch is already upstream with "-", any other with "+".
	commits, err := l.git(ctx, worktree, "cherry", itemBase, head)
	if err != nil {
		return false, undo, err
	}
	landed := false
	dropped := map[string]bool{}
	for line := range strings.Lines(commits) {
		sha, onTrunk := strings.CutPrefix(strings.TrimSpace(line), "- ")
		if !onTrunk {
			continue
		}
		// Every empty commit has the same patch, so a match says nothing about this one.
		trees, err := l.git(ctx, worktree, "rev-parse", sha+"^{tree}", sha+"^^{tree}")
		if err != nil {
			return false, undo, err
		}
		if tree := strings.Fields(trees); len(tree) != 2 || tree[0] == tree[1] {
			return false, undo, nil
		}
		landed = true
		dropped[sha] = true
	}
	if !landed {
		return false, undo, nil
	}
	order, ok, err := l.survivingCommits(ctx, worktree, itemBase, head, nodeBase, dropped)
	if err != nil || !ok {
		return false, undo, err
	}
	if _, err := l.git(ctx, worktree, "update-ref", preservedPrefix+"lane-tip-"+head, head); err != nil {
		return false, undo, err
	}
	undo = func() error {
		restoreCtx := context.WithoutCancel(ctx)
		_, _ = l.git(restoreCtx, worktree, "rebase", "--abort")
		if _, err := l.git(restoreCtx, worktree, "reset", "-q", "--hard", head); err != nil {
			return Externalf("restoring lane %s to %s after its replay failed: %v", lane, shortSHA(head), err)
		}
		if err := os.Remove(receipt); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	candidate := Candidate{ItemID: itemID, LaneID: lane, RunID: runID, Worktree: worktree, BaseSHA: itemBase, HeadSHA: head}
	if err := l.withLaneIndexLock(ctx, candidate, func() error {
		_, err := l.git(ctx, worktree, "rebase", "-q", itemBase)
		if err != nil && boundary.IsIndexLockError(err) {
			_, _ = l.git(ctx, worktree, "rebase", "--abort")
		}
		return err
	}); err != nil {
		l.reportf("loop: lane %s could not be replayed onto its item base %s: %v\n", lane, shortSHA(itemBase), err)
		if undoErr := undo(); undoErr != nil {
			return false, undo, undoErr
		}
		return false, undo, ctx.Err()
	}
	moved, err := l.revParse(ctx, worktree, "HEAD")
	var nodeEff string
	if err == nil {
		var identified bool
		nodeEff, identified, err = l.replayedNodeBase(ctx, worktree, itemBase, order)
		if err == nil && !identified {
			// D-OD24 rule 3: without the replayed node base the receipt would start the current
			// node's diff at the item base, so the replay is undone and the lane is held.
			l.reportf("loop: lane %s could not identify the replayed copy of its node base %s; undoing the replay\n", lane, shortSHA(nodeBase))
			return false, undo, undo()
		}
	}
	if err == nil {
		err = writeLandingArtifact(filepath.Dir(receipt), trunkgreen.RebasedBaseFile, trunkgreen.RebasedBase{
			StagedBaseSHA: strings.TrimSpace(fork), EffectiveBaseSHA: itemBase, EffectiveNodeBaseSHA: nodeEff,
			RebasedFromHead: head, RebasedToHead: moved, Reconciled: true,
		})
	}
	if err != nil {
		if undoErr := undo(); undoErr != nil {
			return false, undo, undoErr
		}
		return false, undo, err
	}
	l.reportf("loop: replayed lane %s (run %s) onto its item base %s, dropping commits the trunk already has (head %s is now %s)\n",
		lane, runID, shortSHA(itemBase), shortSHA(head), shortSHA(moved))
	return true, undo, nil
}

// replayOrder is the lane's commits that a replay keeps, oldest first (D-OD24 rule 3). nodeIdx
// is the index in shas of the newest survivor at or before the recorded node base, or -1 when
// no earlier-node commit survives.
type replayOrder struct {
	shas     []string
	subjects []string
	nodeIdx  int
}

// survivingCommits lists the commits from itemBase to head that a replay keeps: every commit
// not in dropped (the landed duplicates). It declines (ok false) when nodeBase is set and is
// not an ancestor of head.
func (l *Loop) survivingCommits(ctx context.Context, worktree, itemBase, head, nodeBase string, dropped map[string]bool) (order replayOrder, ok bool, err error) {
	order.nodeIdx = -1
	if nodeBase != "" && !l.isCommitAncestor(ctx, worktree, nodeBase, head) {
		return order, false, ctx.Err()
	}
	all, err := l.git(ctx, worktree, "rev-list", "--reverse", "--no-merges", itemBase+".."+head)
	if err != nil {
		return order, false, err
	}
	last, reached := -1, false
	for _, sha := range strings.Fields(all) {
		if !dropped[sha] {
			subject, err := l.git(ctx, worktree, "log", "-1", "--format=%s", sha)
			if err != nil {
				return order, false, err
			}
			order.shas = append(order.shas, sha)
			order.subjects = append(order.subjects, strings.TrimSpace(subject))
			if !reached {
				last = len(order.shas) - 1
			}
		}
		if nodeBase != "" && sha == nodeBase {
			reached = true
		}
	}
	if reached {
		order.nodeIdx = last
	}
	return order, true, nil
}

// replayedNodeBase finds the replayed copy of the node base after the replay: the survivor at
// order.nodeIdx, read from the commits now on HEAD. It answers identified false when the commits
// on HEAD do not match the survivors' count and subjects, so the copy cannot be trusted.
func (l *Loop) replayedNodeBase(ctx context.Context, worktree, itemBase string, order replayOrder) (nodeEff string, identified bool, err error) {
	out, err := l.git(ctx, worktree, "rev-list", "--reverse", "--no-merges", itemBase+"..HEAD")
	if err != nil {
		return "", false, err
	}
	shas := strings.Fields(out)
	if len(shas) != len(order.shas) {
		return "", false, nil
	}
	for i, sha := range shas {
		subject, err := l.git(ctx, worktree, "log", "-1", "--format=%s", sha)
		if err != nil {
			return "", false, err
		}
		if strings.TrimSpace(subject) != order.subjects[i] {
			return "", false, nil
		}
	}
	if order.nodeIdx < 0 {
		return "", true, nil
	}
	return shas[order.nodeIdx], true, nil
}

func (l *Loop) settleRebasedBaseReceipt(ctx context.Context, lane, itemID, runID, mainSHA string, at time.Time, recovering bool, workingDir string) (string, error) {
	if lane == "" || runID == "" {
		return "", nil
	}
	trunkTip := ""
	if liveTip, err := l.revParse(ctx, l.cfg.Root, l.trunkRef()); err == nil {
		trunkTip = strings.TrimSpace(liveTip)
	}
	if trunkTip == "" {
		trunkTip = strings.TrimSpace(mainSHA)
	}
	clean, cleanErr := l.cleanStaleItemBase(ctx, lane, workingDir, trunkTip)
	if cleanErr != nil {
		return "", cleanErr
	}
	if clean {
		out, routeErr := routeStaleBaseSettlement(ctx, holdlifecycle.SettleStaleBaseInput{
			ItemID:      itemID,
			RunID:       runID,
			LaneClean:   true,
			RestartSafe: true,
		})
		if routeErr != nil {
			return "", routeErr
		}
		if !out.Restage {
			return "", fmt.Errorf("clean stale item base %s/%s did not route to restage", itemID, runID)
		}
		if !recovering {
			// The landing-offer check refuses without mutating anything; settlement recovery runs next.
			return "", laneRefusalf(lane, ReasonStaleBase,
				"settle the clean lane's item base on the current trunk and retry the run",
				"item_base_sha is not an ancestor of HEAD on clean lane %s with no candidate; class: %s", lane, staleBaseNoCandidateClassKey)
		}
		if err := l.recoverCleanStaleItemBase(ctx, lane, itemID, runID, trunkTip); err != nil {
			return "", err
		}
		l.reportf("loop: settled clean lane %s (run %s) from a stale item_base_sha onto trunk %s; its earlier candidates keep their pins; class: %s\n",
			lane, runID, shortSHA(trunkTip), staleBaseNoCandidateClassKey)
		return "", errStaleItemBaseRecovered
	}
	blocker, blockErr := l.unpreservedStaleItemBase(ctx, lane, workingDir, trunkTip)
	if blockErr != nil {
		return "", blockErr
	}
	undoReplay := func() error { return nil }
	replayed := false
	if blocker != "" {
		var err error
		if replayed, undoReplay, err = l.replayPastLandedSibling(ctx, lane, itemID, runID, trunkTip); err != nil {
			return "", err
		}
		if !replayed {
			return "", l.holdStaleItemBase(ctx, lane, itemID, runID, trunkTip, blocker)
		}
	}
	laneDir := l.laneDirPath(lane)
	worktree := l.laneTarget(lane)
	durableDir := run.DurableDir(laneDir, runID)
	if done, err := l.settleItemBaseOnTrunkHistory(ctx, lane, itemID, runID, trunkTip, workingDir, recovering, durableDir); done || err != nil {
		return "", err
	}
	runDir := ""
	if l.cfg.Root != "" {
		runDir = RunDir(l.cfg.Root, runID)
	}
	staleResult := false
	resultHead := ""
	if rb, ok, err := trunkgreen.ReadRebasedBase(durableDir); err == nil && ok {
		if _, statErr := os.Stat(worktree); statErr == nil {
			staged := strings.TrimSpace(rb.StagedBaseSHA)
			eff := strings.TrimSpace(rb.EffectiveBaseSHA)
			nodeEff := strings.TrimSpace(rb.EffectiveNodeBaseSHA)
			staleStaged := staged != "" && eff != "" &&
				!rb.MatchesStagedBase(ctx, worktree, l.laneFile(lane, BaseSHAFile), l.laneFile(lane, ItemBaseSHAFile))
			staleEff := eff != "" && !l.isCommitAncestor(ctx, worktree, eff, "HEAD")
			staleNodeEff := nodeEff != "" && !l.isCommitAncestor(ctx, worktree, nodeEff, "HEAD")
			resultHead = strings.TrimSpace(rb.RebasedToHead)
			staleResult = recovering && resultHead != "" && !l.isCommitAncestor(ctx, worktree, resultHead, "HEAD")
			// An orphaned effective base or an internally inconsistent staged/from pair
			// means this run must be retried on a fresh base, not repeatedly settled as a
			// hard fault. Keep the receipt until fresh staging clears this attempt's state.
			rebasedFrom := strings.TrimSpace(rb.RebasedFromHead)
			stagedFromMismatch := staged != "" && rebasedFrom != "" &&
				!l.isCommitAncestor(ctx, worktree, staged, rebasedFrom)
			offTrunk := eff != "" && trunkTip != "" &&
				!l.isCommitAncestor(ctx, worktree, eff, trunkTip)
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if (offTrunk && !staleEff) || stagedFromMismatch {
				if l.rebasedBaseFaultCleared(ctx, itemID, runID) {
					_ = os.Remove(filepath.Join(durableDir, trunkgreen.RebasedBaseFile))
					l.reportf("loop: pruning cleared %s for %s (run %s, lane %s)\n",
						trunkgreen.RebasedBaseFile, itemID, runID, lane)
					return "", nil
				}
				if _, routeErr := routeStaleBaseSettlement(ctx, holdlifecycle.SettleStaleBaseInput{
					ItemID:          itemID,
					RunID:           runID,
					RestageAdvanced: true,
					RestartSafe:     true,
				}); routeErr != nil {
					return "", routeErr
				}
				return "", laneRefusalf(lane, ReasonStaleBase,
					"retry the run from the current trunk; rebase-conflict handling will route any conflict",
					"%s for run %s has a stale base: effective_base_sha %s is off trunk or staged_base_sha %s is not an ancestor of rebased_from_head %s",
					trunkgreen.RebasedBaseFile, runID, eff, staged, rebasedFrom)
			}
			if staleStaged || staleEff || staleNodeEff {
				_ = os.Remove(filepath.Join(durableDir, trunkgreen.RebasedBaseFile))
				l.reportf("loop: ignoring and removing stale %s for %s (run %s, lane %s): staged_base_sha %s is not a valid ancestor of effective_base_sha %s, or the effective base is no longer on HEAD/trunk\n",
					trunkgreen.RebasedBaseFile, itemID, runID, lane, staged, eff)
				return "", nil
			}
		}
	}
	var res trunkgreen.RebasedBaseSettlement
	var err error
	if staleResult {
		res, err = trunkgreen.SettleRebasedBaseIgnoringStaleResult(ctx, worktree, laneDir, durableDir, runDir, trunkTip)
	} else {
		res, err = trunkgreen.VerifyAndSettleRebasedBase(ctx, worktree, laneDir, durableDir, runDir, trunkTip)
	}
	if err != nil {
		if replayed {
			if undoErr := undoReplay(); undoErr != nil {
				return "", undoErr
			}
			return "", l.holdStaleItemBase(ctx, lane, itemID, runID, trunkTip, blocker+"; its replay was refused: "+err.Error())
		}
		return "", err
	}
	if !res.Present {
		return "", nil
	}
	if staleResult {
		_ = os.Remove(filepath.Join(durableDir, trunkgreen.RebasedBaseFile))
		l.reportf("loop: settled effective base of stale %s for %s (run %s, lane %s): rebased_to_head %s is no longer on HEAD; the later candidate is preserved\n",
			trunkgreen.RebasedBaseFile, itemID, runID, lane, resultHead)
	}
	if res.Advanced && l.cfg.Store != "" {
		payload, err := json.Marshal(baseAdvancedEvent{
			ItemID:           itemID,
			LaneID:           lane,
			RunID:            runID,
			PreviousBaseSHA:  res.PreviousBaseSHA,
			EffectiveBaseSHA: res.EffectiveBaseSHA,
			RebasedFromHead:  res.RebasedFromHead,
			TrunkGreenSeq:    res.TrunkGreenSeq,
			Reconciled:       res.Reconciled,
		})
		if err != nil {
			return "", err
		}
		db, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return "", err
		}
		defer db.Close()
		if at.IsZero() {
			at = l.cfg.Now().UTC()
		}
		if err := db.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{
				Kind:       baseAdvancedKind,
				ObjectType: "run",
				ObjectID:   &runID,
				Payload:    payload,
				At:         at,
			})
			return err
		}); err != nil {
			return "", err
		}
	}
	return res.RebasedFromHead, nil
}

// preRebaseRepairedTrunk rebases a non-fixer candidate onto the current trunk before
// its landing gate starts when the drain has already recorded that the trunk was
// repaired at a commit strictly newer than the candidate's base. Candidates whose base
// is at or after the repair are left untouched so throughput does not depend on
// unrelated trunk movement (landing principle 3).
func (l *Loop) preRebaseRepairedTrunk(ctx context.Context, candidate Candidate) (Candidate, error) {
	if l.nonLanding || l.cfg.Root == "" || candidate.Worktree == "" || candidate.BaseSHA == "" {
		return candidate, nil
	}
	started := time.Now().UnixMilli()
	ctx, acc := withLaneCPUAccumulator(ctx)
	defer func() {
		if totalMS, ok := acc.Total(); ok {
			recordLaneCPU(context.WithoutCancel(ctx), l.cfg.Root, l.cfg.Store, LaneCPUFact{
				LaneID:       candidate.LaneID,
				RunID:        candidate.RunID,
				ItemID:       candidate.ItemID,
				Category:     CPUCategoryStagingGit,
				Step:         "rebase",
				CPUTimeMS:    totalMS,
				CPUSource:    CPUSourceProcessRusage,
				StartedAtMS:  started,
				FinishedAtMS: time.Now().UnixMilli(),
			})
		}
	}()
	if IsTrunkFixer(candidate.ItemID) || IsRemoteSyncItem(candidate.ItemID) {
		return candidate, nil
	}
	if candidate.BaseRef != "" || l.laneForkTarget(candidate.LaneID) != "" {
		return candidate, nil
	}
	mainSHA, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil || mainSHA == "" || mainSHA == candidate.BaseSHA {
		return candidate, err
	}
	repairedSHA, err := recordedTrunkRepair(ctx, l.cfg.Root, mainSHA)
	if err != nil {
		return candidate, err
	}
	mergeBase, err := effectivebase.EffectiveBase(ctx, candidate.Worktree, candidate.BaseSHA, candidate.HeadSHA, mainSHA)
	if err != nil {
		return candidate, err
	}
	var tgTarget, tgState string
	if candidate.LaneID != "" && l.cfg.LaneRoot != "" {
		if tg, hasTG, tgErr := trunkgreen.Read(l.laneDirPath(candidate.LaneID)); tgErr == nil && hasTG &&
			(tg.State == trunkgreen.StateGreenAdvanced || tg.State == trunkgreen.StateCheckRepairedOnTip) &&
			tg.TargetSHA != "" && tg.TargetSHA != candidate.BaseSHA && tg.TargetSHA != mergeBase {
			afterBase, ancErr := lanepool.ContainsCommit(ctx, l.cfg.Root, candidate.BaseSHA, tg.TargetSHA)
			if ancErr != nil {
				return candidate, ancErr
			}
			onMain, mainErr := lanepool.ContainsCommit(ctx, l.cfg.Root, tg.TargetSHA, mainSHA)
			if mainErr != nil {
				return candidate, mainErr
			}
			if afterBase && onMain {
				tgTarget = tg.TargetSHA
				tgState = tg.State
			}
		}
	}
	rebaseTarget := mainSHA
	reason := ""
	if repairedSHA != "" && repairedSHA != candidate.BaseSHA {
		older, err := trunkAncestor(ctx, l.cfg.Root, candidate.BaseSHA, repairedSHA)
		if err != nil {
			return candidate, err
		}
		if older {
			if tgTarget != "" {
				newerThanTG, err := trunkAncestor(ctx, l.cfg.Root, tgTarget, repairedSHA)
				if err != nil {
					return candidate, err
				}
				if newerThanTG && repairedSHA != tgTarget {
					reason = fmt.Sprintf("trunk repaired at %s, newer than base %s", shortSHA(repairedSHA), shortSHA(candidate.BaseSHA))
				} else {
					rebaseTarget = tgTarget
					reason = fmt.Sprintf("trunk-green.json (%s) at %s", tgState, shortSHA(tgTarget))
				}
			} else {
				reason = fmt.Sprintf("trunk repaired at %s, newer than base %s", shortSHA(repairedSHA), shortSHA(candidate.BaseSHA))
			}
		}
	}
	if reason == "" && tgTarget != "" {
		rebaseTarget = tgTarget
		reason = fmt.Sprintf("trunk-green.json (%s) at %s", tgState, shortSHA(tgTarget))
	}
	if reason == "" {
		// Trunk moved but no repair is newer: rebase when trunk touched this candidate's files,
		// or when the candidate's tree lacks check declarations that trunk now provides.
		behind, err := trunkAncestor(ctx, l.cfg.Root, mergeBase, mainSHA)
		if err != nil || !behind {
			return candidate, err
		}
		paths := pathclaims.CandidatePaths(l.cfg.Root, mergeBase, candidate.HeadSHA, nil)
		if pathclaims.TrunkOverlaps(l.cfg.Root, mergeBase, mainSHA, paths) {
			reason = "trunk modified the candidate's files since base " + shortSHA(candidate.BaseSHA)
		} else if l.worktreeMissingChecksPresentOnTrunk(ctx, candidate.Worktree, mainSHA) {
			reason = "trunk provides gate check declarations missing from candidate base " + shortSHA(candidate.BaseSHA)
		} else if l.disabledTestsChangedSince(ctx, mergeBase, mainSHA) {
			reason = "trunk disabled a flaky test since base " + shortSHA(candidate.BaseSHA)
		} else {
			return candidate, nil
		}
	}
	// The rebase runs on the pinned candidate: changes a run left in the lane are recorded
	// and removed first, and an index lock is waited out rather than held for the operator.
	if err := l.restoreCandidateLane(ctx, candidate, candidate.HeadSHA); err != nil {
		return candidate, err
	}
	if candidate.RunID != "" && candidate.HeadSHA != "" {
		if err := writeRunPin(ctx, l.git, l.cfg.Root, candidate.RunID, candidate.HeadSHA, false); err != nil {
			return candidate, err
		}
	}
	rebase := func() error {
		_, err := l.git(ctx, candidate.Worktree, "rebase", "--onto", rebaseTarget, mergeBase)
		if err != nil && boundary.IsIndexLockError(err) {
			_, _ = l.git(ctx, candidate.Worktree, "rebase", "--abort")
		}
		return err
	}
	if err := l.withLaneIndexLock(ctx, candidate, rebase); err != nil {
		return candidate, l.abortCandidateRebase(ctx, candidate, rebaseTarget, err)
	}
	head, err := l.revParse(ctx, candidate.Worktree, "HEAD")
	if err != nil {
		return candidate, err
	}
	oldHead := candidate.HeadSHA
	candidate.BaseSHA = rebaseTarget
	candidate.HeadSHA = head
	candidate.ClearTakeIn()
	if candidate.RebasedFromHead == "" && oldHead != "" && oldHead != head {
		candidate.RebasedFromHead = oldHead
	}
	if candidate.LaneID != "" && l.cfg.LaneRoot != "" {
		laneDir := l.laneDirPath(candidate.LaneID)
		for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
			path := filepath.Join(laneDir, name)
			if _, statErr := os.Stat(path); statErr == nil {
				if err := os.WriteFile(path, []byte(rebaseTarget+"\n"), 0o644); err != nil {
					return candidate, Externalf("recording lane %s's base: %v", candidate.LaneID, err)
				}
			}
		}
		if candidate.RunID != "" {
			if err := clearStaleLandingOffer(run.DurableDir(laneDir, candidate.RunID), RunDir(l.cfg.Root, candidate.RunID), rebaseTarget); err != nil {
				return candidate, Externalf("clearing stale landing offer for %s: %v", candidate.RunID, err)
			}
		}
	}
	if l.cfg.Store != "" {
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return candidate, err
		}
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			return appendEffect(tx, candidatePreparedKind, candidate.RunID, candidate, l.cfg.Now().UTC())
		})
		s.Close()
		if err != nil {
			return candidate, err
		}
	}
	l.reportf("loop: pre-rebased %s onto %s before gate (%s)\n",
		candidate.ItemID, shortSHA(rebaseTarget), reason)
	return candidate, nil
}

func (l *Loop) disabledTestsChangedSince(ctx context.Context, base, tip string) bool {
	if l.cfg.Root == "" || base == "" || tip == "" {
		return false
	}
	cfg, err := settings.Read(l.cfg.Root)
	if err != nil {
		return false
	}
	path := filepath.ToSlash(cfg.DisabledTestsPath())
	changed, err := heavyGitOutput(ctx, l.cfg.Root, "diff", "--name-only", base, tip, "--", path)
	return err == nil && strings.TrimSpace(changed) != ""
}

// worktreeMissingChecksPresentOnTrunk reports whether the candidate worktree has no *.json
// check declarations in its configured checks_dir while mainSHA provides at least one.
func (l *Loop) worktreeMissingChecksPresentOnTrunk(ctx context.Context, worktree, mainSHA string) bool {
	if worktree == "" || l.cfg.Root == "" || mainSHA == "" {
		return false
	}
	configured, err := settings.ReadChecksDir(worktree)
	if err != nil {
		return false
	}
	if dirHasCheckJSON(filepath.Join(worktree, filepath.FromSlash(configured))) {
		return false
	}
	trunkChecksDir := settings.DefaultChecksDir
	if rawToml, err := l.git(ctx, l.cfg.Root, "show", mainSHA+":.tillr.toml"); err == nil {
		parsed, pErr := settings.ParseChecksDir(mainSHA+":.tillr.toml", []byte(rawToml))
		if pErr != nil {
			return false
		}
		trunkChecksDir = parsed
	} else if ctx.Err() != nil {
		return false
	}
	out, err := l.git(ctx, l.cfg.Root, "ls-tree", mainSHA+":"+trunkChecksDir)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.SplitN(line, "\t", 2)
		if len(fields) == 2 && strings.Contains(fields[0], " blob ") && strings.HasSuffix(fields[1], ".json") {
			return true
		}
	}
	return false
}

func dirHasCheckJSON(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// rebaseCandidateOntoTip rebases a candidate onto a repaired trunk tip after its gate
// failed on a check that was red only on its old base, returning *candidateRebaseConflict
// if the rebase conflicts.
func (l *Loop) rebaseCandidateOntoTip(ctx context.Context, candidate Candidate, tip string) (Candidate, error) {
	from := candidate.WorkerHeadSHA
	if from == "" {
		from = candidate.HeadSHA
	}
	if err := l.restoreCandidateLane(ctx, candidate, from); err != nil {
		return candidate, err
	}
	rebase := func() error {
		_, err := l.git(ctx, candidate.Worktree, "rebase", "--onto", tip, candidate.BaseSHA)
		if err != nil && boundary.IsIndexLockError(err) {
			_, _ = l.git(ctx, candidate.Worktree, "rebase", "--abort")
		}
		return err
	}
	if err := l.withLaneIndexLock(ctx, candidate, rebase); err != nil {
		return candidate, l.abortCandidateRebase(ctx, candidate, tip, err)
	}
	head, err := l.revParse(ctx, candidate.Worktree, "HEAD")
	if err != nil {
		return candidate, err
	}
	oldHead := candidate.HeadSHA
	candidate.BaseSHA = tip
	candidate.HeadSHA = head
	candidate.WorkerHeadSHA = ""
	candidate.RetirementTreeSHA = ""
	candidate.ClearTakeIn()
	if candidate.RebasedFromHead == "" && oldHead != "" && oldHead != head {
		candidate.RebasedFromHead = oldHead
	}
	if candidate.LaneID != "" && l.cfg.LaneRoot != "" {
		laneDir := l.laneDirPath(candidate.LaneID)
		for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
			path := filepath.Join(laneDir, name)
			if _, statErr := os.Stat(path); statErr == nil {
				if err := os.WriteFile(path, []byte(tip+"\n"), 0o644); err != nil {
					return candidate, Externalf("recording lane %s's base: %v", candidate.LaneID, err)
				}
			}
		}
		if candidate.RunID != "" {
			if err := clearStaleLandingOffer(run.DurableDir(laneDir, candidate.RunID), RunDir(l.cfg.Root, candidate.RunID), tip); err != nil {
				return candidate, Externalf("clearing stale landing offer for %s: %v", candidate.RunID, err)
			}
		}
	}
	if l.cfg.Store != "" {
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return candidate, err
		}
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			return appendEffect(tx, candidatePreparedKind, candidate.RunID, candidate, l.cfg.Now().UTC())
		})
		s.Close()
		if err != nil {
			return candidate, err
		}
	}
	return candidate, nil
}

func (l *Loop) abortCandidateRebase(ctx context.Context, candidate Candidate, tip string, cause error) error {
	unmerged, _ := l.git(ctx, candidate.Worktree, "diff", "--name-only", "--diff-filter=U")
	reports := []string{}
	for _, line := range strings.Split(unmerged, "\n") {
		if path := strings.TrimSpace(line); path != "" {
			reports = append(reports, "CONFLICT (content): Merge conflict in "+path)
		}
	}
	_, _ = l.git(ctx, candidate.Worktree, "rebase", "--abort")
	if candidate.HeadSHA != "" {
		if err := l.restoreCandidateLane(ctx, candidate, candidate.HeadSHA); err != nil {
			return Externalf("restoring %s's lane after a failed pre-gate rebase: %v (rebase: %v)", candidate.ItemID, err, cause)
		}
	}
	return &candidateRebaseConflict{ItemID: candidate.ItemID, Tip: tip, Reports: reports, Cause: cause}
}

func disallowedReplayDetail(baseSHA, headSHA, reason string) string {
	return fmt.Sprintf(
		"candidate base_sha %s is not an ancestor of head_sha %s and mechanical replay is disallowed (%s); remedy: restage the lane or run tillr drain retry",
		baseSHA, headSHA, reason,
	)
}

func (l *Loop) disallowedReplayReason(candidate Candidate) string {
	switch {
	case candidate.WorkerHeadSHA != "":
		return "bound maintenance tree (worker_head_sha set)"
	case l.laneForkTarget(candidate.LaneID) != "":
		return "fork delivery lane"
	default:
		return ""
	}
}

// verifyPreGateAncestry checks that candidate.BaseSHA is an ancestor of
// candidate.HeadSHA when mechanical replay is disallowed, holding as
// candidate-record-mismatch without invoking the gate.
func (l *Loop) verifyPreGateAncestry(ctx context.Context, candidate Candidate, reason string) error {
	if candidate.Worktree == "" || candidate.BaseSHA == "" || candidate.HeadSHA == "" {
		return nil
	}
	if _, err := l.git(ctx, candidate.Worktree, "merge-base", "--is-ancestor", candidate.BaseSHA, candidate.HeadSHA); err == nil {
		return nil
	} else if ctx.Err() != nil {
		return ctx.Err()
	}
	return l.candidateFault(ctx, candidate, disallowedReplayDetail(candidate.BaseSHA, candidate.HeadSHA, reason))
}

// replayOffBaseCandidate re-applies a candidate whose head does not descend from its
// recorded base onto that base. The gate refuses such a pair ("--base must resolve to an
// ancestor of --head"), and the lander squashes base..head, so an unchanged candidate
// would also carry a revert of every base commit it lacks. Offering it again could never
// give a different answer.
//
// Only the candidate's own commits (those after the merge-base) are replayed; the base
// stays where it was recorded. Where mechanical replay is disallowed (bound
// WorkerHeadSHA or fork delivery lanes), a non-ancestor pair is held immediately as a
// candidate mismatch with the remedy named. A replay that conflicts answers a
// *candidateRebaseConflict (rebase aborted, lane back on the candidate's head) for
// conflict repair. A pair with no common history, or a replay that fails for another
// reason, is held as a candidate mismatch with the remedy named. No pass count or elapsed
// time is involved.
func (l *Loop) replayOffBaseCandidate(ctx context.Context, candidate Candidate) (Candidate, error) {
	if candidate.Worktree == "" || candidate.BaseSHA == "" || candidate.HeadSHA == "" {
		return candidate, nil
	}
	// The gate asks git itself, so this asks git itself: a trunk-rewrite translation
	// would call a pair contained that the gate still refuses.
	if _, err := l.git(ctx, candidate.Worktree, "merge-base", "--is-ancestor", candidate.BaseSHA, candidate.HeadSHA); err == nil {
		return candidate, nil
	} else if ctx.Err() != nil {
		return candidate, ctx.Err()
	}
	if reason := l.disallowedReplayReason(candidate); reason != "" {
		return candidate, l.candidateFault(ctx, candidate, disallowedReplayDetail(candidate.BaseSHA, candidate.HeadSHA, reason))
	}
	fork, err := l.git(ctx, candidate.Worktree, "merge-base", candidate.BaseSHA, candidate.HeadSHA)
	fork = strings.TrimSpace(fork)
	if err != nil || fork == "" {
		return candidate, l.candidateFault(ctx, candidate, fmt.Sprintf(
			"candidate head %s shares no history with its recorded base %s, so it cannot be gated or replayed; remedy: restage the item from its base",
			shortSHA(candidate.HeadSHA), shortSHA(candidate.BaseSHA)))
	}
	if err := l.restoreCandidateLane(ctx, candidate, candidate.HeadSHA); err != nil {
		return candidate, err
	}
	rebase := func() error {
		_, err := l.git(ctx, candidate.Worktree, "rebase", "--onto", candidate.BaseSHA, fork)
		if err != nil && boundary.IsIndexLockError(err) {
			_, _ = l.git(ctx, candidate.Worktree, "rebase", "--abort")
		}
		return err
	}
	if err := l.withLaneIndexLock(ctx, candidate, rebase); err != nil {
		if len(l.unmergedReports(ctx, candidate)) > 0 {
			return candidate, l.abortCandidateRebase(ctx, candidate, candidate.BaseSHA, err)
		}
		_, _ = l.git(ctx, candidate.Worktree, "rebase", "--abort")
		if rErr := l.restoreCandidateLane(ctx, candidate, candidate.HeadSHA); rErr != nil {
			return candidate, Externalf("restoring %s's lane after a failed off-base replay: %v (rebase: %v)", candidate.ItemID, rErr, err)
		}
		return candidate, l.candidateFault(ctx, candidate, fmt.Sprintf(
			"candidate head %s does not descend from its recorded base %s and replaying it onto the base failed: %v; remedy: rebase the lane onto the base by hand, or restage the item",
			shortSHA(candidate.HeadSHA), shortSHA(candidate.BaseSHA), err))
	}
	head, err := l.revParse(ctx, candidate.Worktree, "HEAD")
	if err != nil {
		return candidate, err
	}
	oldHead := candidate.HeadSHA
	candidate.HeadSHA = head
	candidate.ClearTakeIn()
	if candidate.RebasedFromHead == "" && oldHead != head {
		candidate.RebasedFromHead = oldHead
	}
	if l.cfg.Store != "" {
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			return candidate, err
		}
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			return appendEffect(tx, candidatePreparedKind, candidate.RunID, candidate, l.cfg.Now().UTC())
		})
		s.Close()
		if err != nil {
			return candidate, err
		}
	}
	l.reportf("loop: replayed %s onto its recorded base %s before gate (head %s did not descend from it)\n",
		candidate.ItemID, shortSHA(candidate.BaseSHA), shortSHA(oldHead))
	return candidate, nil
}

// unmergedReports lists the lane's unmerged paths in the conflict-report form.
func (l *Loop) unmergedReports(ctx context.Context, candidate Candidate) []string {
	unmerged, _ := l.git(ctx, candidate.Worktree, "diff", "--name-only", "--diff-filter=U")
	var reports []string
	for _, line := range strings.Split(unmerged, "\n") {
		if path := strings.TrimSpace(line); path != "" {
			reports = append(reports, "CONFLICT (content): Merge conflict in "+path)
		}
	}
	return reports
}

// latestLandedBlockerTarget returns the furthest-ahead landed blocked_by
// dependency commit on mainSHA that is strictly ahead of baseSHA.
func latestLandedBlockerTarget(ctx context.Context, storePath, root, itemID, baseSHA, mainSHA string) (targetSHA, blockerID string, err error) {
	if storePath == "" || root == "" || itemID == "" || baseSHA == "" || mainSHA == "" {
		return "", "", nil
	}
	landings, err := readLandedBlockedBySHAs(ctx, storePath, itemID)
	if err != nil {
		return "", "", err
	}
	for _, bl := range landings {
		if !lanepool.IsFullHexSHA(bl.sha) || bl.sha == baseSHA {
			continue
		}
		afterBase, aErr := lanepool.ContainsCommit(ctx, root, baseSHA, bl.sha)
		if aErr != nil || !afterBase {
			continue
		}
		onMain, mErr := lanepool.ContainsCommit(ctx, root, bl.sha, mainSHA)
		if mErr != nil || !onMain {
			continue
		}
		if targetSHA == "" {
			targetSHA, blockerID = bl.sha, bl.blocker
			continue
		}
		if ahead, err := lanepool.ContainsCommit(ctx, root, targetSHA, bl.sha); err == nil && ahead {
			targetSHA, blockerID = bl.sha, bl.blocker
		}
	}
	return targetSHA, blockerID, nil
}

// betweenNodeRebaseTrunkGreen linearly rebases an unapplied actionable
// <lane>/trunk-green.json target (or a newer landed blocked_by dependency commit)
// between sequential workflow nodes on the primary item worktree. If the rebase
// conflicts, it aborts cleanly, pins the worktree head via preserveWork, and routes
// the conflict uncounted via conflictFix (returning handled=true).
func (l *Loop) betweenNodeRebaseTrunkGreen(ctx context.Context, decision *Decision, spec *StageSpec, mainSHA string, result *LoopResult) (bool, error) {
	if l.nonLanding || l.cfg.Root == "" || l.cfg.LaneRoot == "" || decision == nil || decision.LaneID == "" || decision.Workflow == nil || decision.NodeIndex <= 0 {
		return false, nil
	}
	if IsTrunkFixer(decision.ItemID) || IsRemoteSyncItem(decision.ItemID) || l.laneForkTarget(decision.LaneID) != "" {
		return false, nil
	}
	if len(decision.Parallel) > 0 || joinStage(*decision) {
		return false, nil
	}
	if decision.RunRequest != nil && strings.HasPrefix(decision.RunRequest.WorkingDir, "nodes/") {
		return false, nil
	}
	itemBase := l.laneFile(decision.LaneID, ItemBaseSHAFile)
	if itemBase == "" {
		itemBase = l.laneFile(decision.LaneID, BaseSHAFile)
	}
	if itemBase == "" && spec != nil {
		itemBase = spec.ItemBaseSHA
		if itemBase == "" {
			itemBase = spec.KeptItemBaseSHA
		}
	}
	if itemBase == "" {
		return false, nil
	}
	if mainSHA == "" {
		var err error
		mainSHA, err = l.revParse(ctx, l.cfg.Root, l.trunkRef())
		if err != nil || mainSHA == "" {
			return false, err
		}
	}
	laneDir := l.laneDirPath(decision.LaneID)
	var targetSHA, targetReason string
	tg, hasTG, tgErr := trunkgreen.Read(laneDir)
	if tgErr != nil {
		return false, tgErr
	}
	if hasTG && (tg.State == trunkgreen.StateGreenAdvanced || tg.State == trunkgreen.StateCheckRepairedOnTip) && tg.TargetSHA != "" && tg.TargetSHA != itemBase {
		afterBase, err := lanepool.ContainsCommit(ctx, l.cfg.Root, itemBase, tg.TargetSHA)
		if err != nil {
			return false, err
		}
		onMain, err := lanepool.ContainsCommit(ctx, l.cfg.Root, tg.TargetSHA, mainSHA)
		if err != nil {
			return false, err
		}
		if afterBase && onMain {
			targetSHA = tg.TargetSHA
			targetReason = tg.State
		}
	}
	to, hasTO, toErr := trunkgreen.ReadOverlap(laneDir)
	if toErr != nil {
		return false, toErr
	}
	if hasTO && to.TargetSHA != "" {
		ceiling, ceilingOK, cErr := l.trunkOverlapCeiling(ctx, mainSHA)
		if cErr != nil {
			return false, cErr
		}
		if ceilingOK && ceiling != "" {
			overlapTarget := to.TargetSHA
			onCeiling, err := lanepool.ContainsCommit(ctx, l.cfg.Root, overlapTarget, ceiling)
			if err != nil {
				return false, err
			}
			if !onCeiling {
				overlapTarget = ceiling
			}
			if overlapTarget != "" && overlapTarget != itemBase {
				afterBase, err := lanepool.ContainsCommit(ctx, l.cfg.Root, itemBase, overlapTarget)
				if err != nil {
					return false, err
				}
				onMain, err := lanepool.ContainsCommit(ctx, l.cfg.Root, overlapTarget, mainSHA)
				if err != nil {
					return false, err
				}
				if afterBase && onMain {
					if targetSHA == "" {
						targetSHA = overlapTarget
						targetReason = "trunk-overlap.json"
					} else if ahead, err := lanepool.ContainsCommit(ctx, l.cfg.Root, targetSHA, overlapTarget); err == nil && ahead {
						targetSHA = overlapTarget
						targetReason = "trunk-overlap.json"
					}
				}
			}
		}
	}
	blockerSHA, blockerID, bErr := latestLandedBlockerTarget(ctx, l.cfg.Store, l.cfg.Root, decision.ItemID, itemBase, mainSHA)
	if bErr != nil {
		return false, bErr
	}
	if blockerSHA != "" {
		if targetSHA == "" {
			targetSHA = blockerSHA
			targetReason = "landed blocker " + blockerID
		} else if ahead, err := lanepool.ContainsCommit(ctx, l.cfg.Root, targetSHA, blockerSHA); err == nil && ahead {
			targetSHA = blockerSHA
			targetReason = "landed blocker " + blockerID
		}
	}
	if targetSHA == "" || targetSHA == itemBase {
		return false, nil
	}
	worktree := l.laneTarget(decision.LaneID)
	prevRunID := decision.NodeStartRunID
	if spec != nil && spec.PreviousRunID != "" {
		prevRunID = spec.PreviousRunID
	}
	_, handled, err := l.rebaseWorkflowLaneOntoTarget(ctx, decision, spec, laneDir, worktree, itemBase, targetSHA, targetReason, prevRunID, result)
	return handled, err
}

// advanceStaleWorkflowSpecForLandedBlockers advances or rebases a workflow
// continuation's stale retained base onto the latest landed blocked_by dependency
// when betweenNodeRebaseTrunkGreen did not already run (such as NodeIndex == 0
// restarts/continuations, WorkflowRestart, or fresh-candidate/retry returns).
func (l *Loop) advanceStaleWorkflowSpecForLandedBlockers(ctx context.Context, decision *Decision, spec *StageSpec, mainSHA string, result *LoopResult) (bool, error) {
	return l.advanceStaleSpec(ctx, decision, spec, mainSHA, result, false)
}

// restageAnsweredConflict replays retained build commits onto the squash-landed
// answer before a resumed worker receives the old lane checkout. The answer is
// the item's new base; the replayed candidate, when any, remains available as a
// kept head but is staged afresh rather than continued in place.
func (l *Loop) restageAnsweredConflict(ctx context.Context, decision *Decision, spec *StageSpec, mainSHA string, result *LoopResult) (bool, error) {
	if decision == nil || spec == nil || decision.Reason != ReasonConflictAnswered || l.nonLanding || l.cfg.Root == "" || l.cfg.LaneRoot == "" {
		return false, nil
	}
	freshAtTrunk := func() {
		spec.Continue = false
		spec.KeptHeadSHA, spec.KeptItemBaseSHA = "", ""
		if mainSHA != "" {
			spec.BaseSHA, spec.ItemBaseSHA = mainSHA, mainSHA
		}
	}
	conflict := decision.BlockConflict
	if conflict == nil && decision.ConflictID != "" && l.cfg.Store != "" {
		stored, ok, err := l.conflictForItem(ctx, decision.ItemID)
		if err != nil || !ok {
			return false, err
		}
		conflict = &stored
	}
	if conflict != nil && spec.KeptHeadSHA != "" && (conflict.AnswerHead == "" || conflict.AnswerHead == conflict.DesignBranchHeadSHA) {
		// A branch answer (or NEXT-ACTOR without a commit) keeps the original item base.
		return false, nil
	}
	if conflict == nil || conflict.AnswerHead == "" {
		freshAtTrunk()
		return false, nil
	}
	target := conflict.AnswerHead
	resolved, err := l.revParse(ctx, l.cfg.Root, target+"^{commit}")
	if err != nil {
		return false, fmt.Errorf("resolving landed conflict answer %s: %w", target, err)
	}
	if resolved == "" {
		return false, fmt.Errorf("resolving landed conflict answer %s: empty commit", target)
	}
	candidate := spec.KeptHeadSHA
	if candidate == "" {
		freshAtTrunk()
		if spec.BaseSHA == "" {
			spec.BaseSHA, spec.ItemBaseSHA = target, target
		} else if atOrAfter, err := lanepool.ContainsCommit(ctx, l.cfg.Root, target, spec.BaseSHA); err != nil {
			return false, err
		} else if !atOrAfter {
			spec.BaseSHA, spec.ItemBaseSHA = target, target
		}
		return false, nil
	}
	itemBase := spec.KeptItemBaseSHA
	if itemBase == "" {
		itemBase = conflict.LastTakeInSHA
	}
	if itemBase == "" {
		return false, fmt.Errorf("replaying conflict candidate %s has no recorded item base", candidate)
	}
	if candidate == itemBase {
		spec.KeptHeadSHA, spec.KeptItemBaseSHA = "", ""
		spec.BaseSHA, spec.ItemBaseSHA, spec.Continue = target, target, false
		return false, nil
	}
	atOrAfterTarget, err := lanepool.ContainsCommit(ctx, l.cfg.Root, target, candidate)
	if err != nil {
		return false, err
	}
	if !atOrAfterTarget {
		// The stale lane may no longer be at candidate after phase-2 pin recovery.
		// Force the replay routine to restore KeptHeadSHA explicitly rather than
		// treating the current checkout as the continuation head.
		spec.Continue = false
		prevRunID := decision.NodeStartRunID
		if prevRunID == "" {
			prevRunID = conflict.RunID
		}
		replayed, handled, err := l.rebaseWorkflowLaneOntoTarget(ctx, decision, spec, l.laneDirPath(decision.LaneID), l.laneTarget(decision.LaneID), itemBase, target, "landed conflict answer", prevRunID, result)
		if err != nil || handled {
			return handled, err
		}
		candidate = replayed
	}
	if candidate == "" || candidate == target {
		spec.KeptHeadSHA, spec.KeptItemBaseSHA = "", ""
		spec.BaseSHA, spec.ItemBaseSHA, spec.Continue = target, target, false
		if decision.NodeBaseSHA != "" {
			decision.NodeBaseSHA = target
		}
		return false, nil
	}
	spec.KeptHeadSHA, spec.KeptItemBaseSHA = candidate, target
	spec.BaseSHA, spec.ItemBaseSHA, spec.Continue = candidate, target, false
	if decision.NodeBaseSHA != "" {
		decision.NodeBaseSHA = candidate
	}
	return false, nil
}

// restageRefusedStaleBase answers a stale-base lane refusal the ordinary advance did
// not prevent: the same advance or rebase against the current trunk tip, without the guard that skips continuations
// the ordinary advance leaves alone. It reports whether the spec moved (stage again) or
// the rebase conflicted and was routed (nothing more to stage).
func (l *Loop) restageRefusedStaleBase(ctx context.Context, decision *Decision, spec *StageSpec, result *LoopResult) (moved, handled bool, err error) {
	before := spec.BaseSHA
	// The pass's trunk tip may predate the landing the lane was refused for: read it again.
	handled, err = l.advanceStaleSpec(ctx, decision, spec, "", result, true)
	return spec.BaseSHA != before, handled, err
}

func (l *Loop) advanceStaleSpec(ctx context.Context, decision *Decision, spec *StageSpec, mainSHA string, result *LoopResult, refused bool) (bool, error) {
	if l.nonLanding || l.cfg.Root == "" || l.cfg.LaneRoot == "" || l.cfg.Store == "" || decision == nil || spec == nil || decision.LaneID == "" {
		return false, nil
	}
	if IsTrunkFixer(decision.ItemID) || IsRemoteSyncItem(decision.ItemID) || l.laneForkTarget(decision.LaneID) != "" {
		return false, nil
	}
	if len(decision.Parallel) > 0 || joinStage(*decision) {
		return false, nil
	}
	if decision.RunRequest != nil && strings.HasPrefix(decision.RunRequest.WorkingDir, "nodes/") {
		return false, nil
	}
	if !refused && (decision.DesignContinuationFrom != "" || len(decision.LeftUndone) > 0 || decision.SplitDonor != nil || decision.FreshNodeStage) {
		return false, nil
	}
	if mainSHA == "" {
		var err error
		mainSHA, err = l.revParse(ctx, l.cfg.Root, l.trunkRef())
		if err != nil || mainSHA == "" {
			return false, err
		}
	}
	if !spec.Continue && spec.KeptHeadSHA == "" {
		if spec.BaseSHA == "" {
			return false, nil
		}
		blockerSHA, blockerID, err := latestLandedBlockerTarget(ctx, l.cfg.Store, l.cfg.Root, decision.ItemID, spec.BaseSHA, mainSHA)
		if err != nil || blockerSHA == "" {
			return false, err
		}
		oldBase := spec.BaseSHA
		spec.BaseSHA = blockerSHA
		if spec.ItemBaseSHA == "" || spec.ItemBaseSHA == oldBase {
			spec.ItemBaseSHA = blockerSHA
		}
		if decision.NodeBaseSHA == oldBase {
			decision.NodeBaseSHA = blockerSHA
		}
		spec.BaseAdvanceNote = fmt.Sprintf("Base advanced: moved stale base from %s onto landed blocker %s (%s) before staging.",
			shortSHA(oldBase), blockerID, shortSHA(blockerSHA))
		l.reportf("loop: advanced stale workflow base for %s from %s onto %s (landed blocker %s)\n",
			decision.ItemID, shortSHA(oldBase), shortSHA(blockerSHA), blockerID)
		return false, nil
	}
	var itemBase string
	if !spec.Continue && spec.KeptItemBaseSHA != "" {
		itemBase = spec.KeptItemBaseSHA
	} else {
		itemBase = l.laneFile(decision.LaneID, ItemBaseSHAFile)
		if itemBase == "" {
			itemBase = l.laneFile(decision.LaneID, BaseSHAFile)
		}
		if itemBase == "" {
			itemBase = spec.ItemBaseSHA
		}
		if itemBase == "" {
			itemBase = spec.BaseSHA
		}
	}
	if itemBase == "" {
		return false, nil
	}
	blockerSHA, blockerID, err := latestLandedBlockerTarget(ctx, l.cfg.Store, l.cfg.Root, decision.ItemID, itemBase, mainSHA)
	if err != nil {
		return false, err
	}
	if blockerSHA == "" && !spec.Continue && spec.KeptHeadSHA != "" && spec.KeptHeadSHA != itemBase {
		blockerSHA, blockerID, err = latestLandedBlockerTarget(ctx, l.cfg.Store, l.cfg.Root, decision.ItemID, spec.KeptHeadSHA, mainSHA)
		if err != nil {
			return false, err
		}
	}
	if blockerSHA == "" {
		return false, nil
	}
	if !spec.Continue && spec.KeptHeadSHA != "" {
		if spec.KeptHeadSHA == blockerSHA {
			return false, nil
		}
		keptBehindBlocker := spec.KeptHeadSHA == itemBase
		if !keptBehindBlocker {
			if ahead, aErr := lanepool.ContainsCommit(ctx, l.cfg.Root, spec.KeptHeadSHA, blockerSHA); aErr == nil && ahead {
				keptBehindBlocker = true
			}
		}
		if keptBehindBlocker {
			oldKept := spec.KeptHeadSHA
			spec.KeptHeadSHA = blockerSHA
			spec.KeptItemBaseSHA = blockerSHA
			spec.BaseSHA = blockerSHA
			spec.ItemBaseSHA = blockerSHA
			if decision.NodeBaseSHA == itemBase || decision.NodeBaseSHA == oldKept {
				decision.NodeBaseSHA = blockerSHA
			}
			if decision.BlockConflict != nil {
				c := *decision.BlockConflict
				c.ObjectorHeadSHA = blockerSHA
				c.LastTakeInSHA = blockerSHA
				decision.BlockConflict = &c
				spec.BlockConflict = &c
			}
			spec.BaseAdvanceNote = fmt.Sprintf("Base advanced: moved stale base from %s onto landed blocker %s (%s) before staging.",
				shortSHA(oldKept), blockerID, shortSHA(blockerSHA))
			l.reportf("loop: advanced stale workflow base for %s from %s onto %s (landed blocker %s)\n",
				decision.ItemID, shortSHA(oldKept), shortSHA(blockerSHA), blockerID)
			return false, nil
		}
	}
	laneDir := l.laneDirPath(decision.LaneID)
	worktree := l.laneTarget(decision.LaneID)
	prevRunID := decision.NodeStartRunID
	if spec.PreviousRunID != "" {
		prevRunID = spec.PreviousRunID
	}
	_, handled, err := l.rebaseWorkflowLaneOntoTarget(ctx, decision, spec, laneDir, worktree, itemBase, blockerSHA, "landed blocker "+blockerID, prevRunID, result)
	return handled, err
}

// rebaseWorkflowLaneOntoTarget replays the lane's prior node work from itemBase onto
// targetSHA and advances spec and decision to the result. It returns the commit the lane
// now stands on: the replayed head, or targetSHA itself when no prior work could be
// restored. Callers that need the replayed work must read that head rather than
// spec.KeptHeadSHA, which is cleared when a missing worktree is restored and continued in
// place. handled means the rebase conflicted and was routed; the head is then empty.
func (l *Loop) rebaseWorkflowLaneOntoTarget(ctx context.Context, decision *Decision, spec *StageSpec, laneDir, worktree, itemBase, targetSHA, targetReason, prevRunID string, result *LoopResult) (head string, handled bool, err error) {
	restoredMissing := false
	if _, statErr := os.Stat(filepath.Join(worktree, ".git")); os.IsNotExist(statErr) {
		fresh, err := l.restageMissingWorktreeForBetweenNodeRebase(ctx, decision, spec, laneDir, worktree, prevRunID, targetSHA, targetReason, itemBase)
		if err != nil {
			return "", false, err
		}
		if fresh {
			return targetSHA, false, nil
		}
		restoredMissing = true
	}
	headBefore, err := l.revParse(ctx, worktree, "HEAD")
	if err != nil {
		return "", false, err
	}
	targetHead := headBefore
	if spec != nil && !spec.Continue && spec.KeptHeadSHA != "" && headBefore != spec.KeptHeadSHA {
		targetHead = spec.KeptHeadSHA
	}
	cand := Candidate{
		ItemID:   decision.ItemID,
		LaneID:   decision.LaneID,
		RunID:    prevRunID,
		Worktree: worktree,
		BaseSHA:  itemBase,
		HeadSHA:  targetHead,
		Workflow: decision.WorkflowRef(),
	}
	if err := l.restoreCandidateLane(ctx, cand, targetHead); err != nil {
		return "", false, err
	}
	// Replay only the lane's own commits: when the lane's commit was cut from a trunk
	// commit newer than itemBase, the exclusion base moves up to that commit (D-RCPB5).
	exclusionBase, err := effectivebase.EffectiveBase(ctx, worktree, itemBase, targetHead, targetSHA)
	if err != nil {
		return "", false, err
	}
	rebase := func() error {
		_, err := l.git(ctx, worktree, "rebase", "--onto", targetSHA, exclusionBase)
		if err != nil && boundary.IsIndexLockError(err) {
			_, _ = l.git(ctx, worktree, "rebase", "--abort")
		}
		return err
	}
	if err := l.withLaneIndexLock(ctx, cand, rebase); err != nil {
		conflictErr := l.abortCandidateRebase(ctx, cand, targetSHA, err)
		c := asCandidateRebaseConflict(conflictErr)
		if c == nil || l.cfg.Store == "" {
			return "", false, conflictErr
		}
		if prevRunID != "" {
			if pErr := l.preserveWork(ctx, decision.LaneID, prevRunID, "between-node rebase conflict"); pErr != nil {
				return "", false, pErr
			}
		}
		l.resolveBetweenNodeConflictCandidate(ctx, *decision, &cand)
		if _, _, cfErr := l.routeConflict(ctx, cand, LandOutcome{Result: LandSquashConflict, ConflictPaths: c.Reports, RebaseTargetSHA: c.Tip}, result, &PassTiming{}, decision); cfErr != nil {
			return "", false, cfErr
		}
		// The candidate is pinned for evidence by conflictFix, but it is no longer the
		// continuation to replay. Advance the lane's durable between-node boundary to
		// the attempted target so a later missing worktree is staged fresh for the
		// returned producer instead of restoring this exact conflicting commit.
		if err := l.recordBetweenNodeBaseFiles(laneDir, decision.LaneID, "", targetSHA, targetSHA); err != nil {
			return "", false, err
		}
		decision.NodeBaseSHA = targetSHA
		if spec != nil {
			spec.ItemBaseSHA = targetSHA
			spec.BaseSHA = targetSHA
			spec.KeptHeadSHA = ""
			spec.KeptItemBaseSHA = ""
			spec.Continue = false
		}
		return "", true, nil
	}
	newHead, err := l.revParse(ctx, worktree, "HEAD")
	if err != nil {
		return "", false, err
	}
	if err := l.recordBetweenNodeBaseFiles(laneDir, decision.LaneID, prevRunID, targetSHA, newHead); err != nil {
		return "", false, err
	}
	decision.NodeBaseSHA = newHead
	if spec != nil {
		spec.ItemBaseSHA = targetSHA
		spec.BaseSHA = newHead
		if spec.RestartResetTo != "" && spec.RestartResetTo != "HEAD" {
			// A non-committed restart was due to reset back to its old nodeBase;
			// after advancing/rebasing onto targetSHA, reset to targetSHA instead.
			spec.RestartResetTo = targetSHA
			decision.NodeBaseSHA = targetSHA
			spec.BaseSHA = targetSHA
		}
		if restoredMissing {
			spec.Continue = true
			spec.KeptHeadSHA = ""
			spec.KeptItemBaseSHA = ""
		} else {
			if spec.KeptItemBaseSHA != "" {
				spec.KeptItemBaseSHA = targetSHA
			}
			if spec.KeptHeadSHA != "" {
				spec.KeptHeadSHA = newHead
			}
		}
		spec.BaseAdvanceNote = fmt.Sprintf("Base advanced: rebased prior node work from %s onto %s (%s) before staging this node; node base is %s.",
			shortSHA(itemBase), shortSHA(targetSHA), targetReason, shortSHA(newHead))
	}
	if decision.BlockConflict != nil {
		c := *decision.BlockConflict
		c.ObjectorHeadSHA = newHead
		c.LastTakeInSHA = targetSHA
		decision.BlockConflict = &c
		if spec != nil {
			spec.BlockConflict = &c
		}
	}
	l.reportf("loop: rebased %s between nodes onto %s (%s, node base %s)\n",
		decision.ItemID, shortSHA(targetSHA), targetReason, shortSHA(newHead))
	return newHead, false, nil
}

func (l *Loop) recordBetweenNodeBaseFiles(laneDir, laneID, prevRunID, itemBaseSHA, nodeBaseSHA string) error {
	if err := os.WriteFile(filepath.Join(laneDir, ItemBaseSHAFile), []byte(itemBaseSHA+"\n"), 0o644); err != nil {
		return Externalf("recording lane %s's item base: %v", laneID, err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, BaseSHAFile), []byte(nodeBaseSHA+"\n"), 0o644); err != nil {
		return Externalf("recording lane %s's node base: %v", laneID, err)
	}
	if prevRunID != "" {
		runDir := RunDir(l.cfg.Root, prevRunID)
		if info, statErr := os.Stat(runDir); statErr == nil && info.IsDir() {
			if err := os.WriteFile(filepath.Join(runDir, ItemBaseSHAFile), []byte(itemBaseSHA+"\n"), 0o644); err != nil {
				return Externalf("recording run %s's item base: %v", prevRunID, err)
			}
			if err := os.WriteFile(filepath.Join(runDir, BaseSHAFile), []byte(nodeBaseSHA+"\n"), 0o644); err != nil {
				return Externalf("recording run %s's node base: %v", prevRunID, err)
			}
		}
	}
	return nil
}

// restageMissingWorktreeForBetweenNodeRebase recovers when a lane worktree's .git
// is absent (for example after LRU worktree GC deleted a held lane's worktree).
// When a prior candidate commit can be resolved, it restores the worktree at that
// commit so rebaseWorkflowLaneOntoTarget can rebase it onto targetSHA. Otherwise
// it stages a fresh worktree directly at targetSHA and returns fresh=true.
func (l *Loop) restageMissingWorktreeForBetweenNodeRebase(ctx context.Context, decision *Decision, spec *StageSpec, laneDir, worktree, prevRunID, targetSHA, targetReason, itemBase string) (bool, error) {
	var candidates []string
	if spec != nil && spec.KeptHeadSHA != "" {
		candidates = append(candidates, spec.KeptHeadSHA)
	}
	if decision.NodeBaseSHA != "" {
		candidates = append(candidates, decision.NodeBaseSHA)
	}
	if prevRunID != "" {
		candidates = append(candidates, "refs/tillr/runs/"+prevRunID)
	}
	// The item's mutable pin may belong to an earlier refused attempt. Prefer
	// the checkout bound to this node or its predecessor when one is available.
	if decision.ItemID != "" {
		candidates = append(candidates, itemPinRef(decision.ItemID))
	}
	var restoreHead string
	for _, ref := range candidates {
		sha, err := l.revParse(ctx, l.cfg.Root, ref+"^{commit}")
		if err == nil && sha != "" && sha != itemBase {
			restoreHead = sha
			break
		}
	}
	stager := &LaneStager{Root: l.cfg.Root, Store: l.cfg.Store, LaneRoot: l.cfg.LaneRoot, Now: l.cfg.Now}
	if restoreHead != "" {
		if err := stager.ensureWorktree(ctx, StageSpec{
			LaneID:  decision.LaneID,
			ItemID:  decision.ItemID,
			BaseSHA: restoreHead,
		}, laneDir, worktree); err != nil {
			return false, err
		}
		l.reportf("loop: restored missing worktree for %s at %s before between-node rebase\n",
			decision.ItemID, shortSHA(restoreHead))
		return false, nil
	}
	if err := stager.ensureWorktree(ctx, StageSpec{
		LaneID:  decision.LaneID,
		ItemID:  decision.ItemID,
		BaseSHA: targetSHA,
	}, laneDir, worktree); err != nil {
		return false, err
	}
	if err := l.recordBetweenNodeBaseFiles(laneDir, decision.LaneID, prevRunID, targetSHA, targetSHA); err != nil {
		return false, err
	}
	decision.NodeBaseSHA = targetSHA
	if spec != nil {
		spec.ItemBaseSHA = targetSHA
		spec.BaseSHA = targetSHA
		spec.KeptHeadSHA = ""
		spec.KeptItemBaseSHA = ""
		spec.Continue = false
		spec.BaseAdvanceNote = fmt.Sprintf("Base advanced: re-staged fresh worktree at %s (%s) after missing lane worktree during between-node rebase.",
			shortSHA(targetSHA), targetReason)
	}
	if decision.BlockConflict != nil {
		c := *decision.BlockConflict
		c.ObjectorHeadSHA = targetSHA
		c.LastTakeInSHA = targetSHA
		decision.BlockConflict = &c
		if spec != nil {
			spec.BlockConflict = &c
		}
	}
	l.reportf("loop: re-staged fresh worktree for %s at %s (%s) after missing worktree during between-node rebase\n",
		decision.ItemID, shortSHA(targetSHA), targetReason)
	return true, nil
}

// resolveBetweenNodeConflictCandidate ensures a between-node rebase conflict
// candidate carries the returning worker session or, when the prior node was a
// non-writing step (such as a command or evaluator run without a worker session ID),
// attributes the conflict to the item's latest writing agent run.
func (l *Loop) resolveBetweenNodeConflictCandidate(ctx context.Context, decision Decision, cand *Candidate) {
	if decision.Returned != nil && decision.Returned.WorkerSession != nil {
		cand.WorkerSession = decision.Returned.WorkerSession
		if cand.RunID == "" && cand.WorkerSession.RunID != "" {
			cand.RunID = cand.WorkerSession.RunID
		}
		if cand.WorkerSession.RunID != "" && cand.WorkerSession.RunID != cand.RunID && len(cand.Writers) == 0 {
			cand.Writers = []JudgeWriter{{RunID: cand.WorkerSession.RunID}}
		}
		return
	}
	if l.cfg.Store == "" || decision.ItemID == "" {
		return
	}
	isWritingAgentDecision := func(d Decision) bool {
		if d.Workflow == nil || d.NodeIndex < 0 || d.NodeIndex >= len(d.Workflow.Stages) {
			return false
		}
		st := d.Workflow.Stages[d.NodeIndex]
		return st.Access == "write" && (st.Kind == "" || st.Kind == "agent")
	}
	var writerRunID string
	_ = l.readStore(ctx, func(r *store.Reader) error {
		if cand.RunID != "" {
			if _, d, _, ok, err := readStartedWorkForRun(r, cand.RunID); err == nil && ok {
				if isWritingAgentDecision(d) {
					return nil
				}
			} else if decision.Workflow != nil {
				// If no started record exists yet (e.g. a non-agent node), only keep
				// cand.RunID as the writer when it already carries a session ID.
				if id, sErr := ReadSessionID(RunDir(l.cfg.Root, cand.RunID)); sErr == nil && id != "" {
					return nil
				}
			} else {
				return nil
			}
		}
		var hasNodes bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='node_runs')`).Scan(&hasNodes); err != nil || !hasNodes {
			return err
		}
		rows, err := r.Query(`SELECT node_id, run_id FROM node_runs WHERE item_id=? AND outcome NOT IN ('running','skipped') ORDER BY attempt DESC, rowid DESC LIMIT 32`, decision.ItemID)
		if err != nil {
			return err
		}
		defer rows.Close()
		stageWrite := map[string]bool{}
		if decision.Workflow != nil {
			for _, st := range decision.Workflow.Stages {
				stageWrite[st.ID] = st.Access == "write" && (st.Kind == "" || st.Kind == "agent")
			}
		}
		for rows.Next() {
			var nodeID, rid string
			if err := rows.Scan(&nodeID, &rid); err != nil {
				return err
			}
			if rid == "" || rid == cand.RunID {
				continue
			}
			if len(stageWrite) > 0 && !stageWrite[nodeID] {
				continue
			}
			if id, sErr := ReadSessionID(RunDir(l.cfg.Root, rid)); sErr == nil && id != "" {
				writerRunID = rid
				break
			}
		}
		return rows.Err()
	})
	if writerRunID != "" {
		if cand.RunID == "" {
			cand.RunID = writerRunID
		} else if len(cand.Writers) == 0 {
			cand.Writers = []JudgeWriter{{RunID: writerRunID}}
		}
	}
}

func isTrunkRepairItem(r *store.Reader, itemID string) (bool, error) {
	if IsTrunkFixer(itemID) {
		return true, nil
	}
	if r == nil || itemID == "" {
		return false, nil
	}
	row, found, err := readItemByID(r, itemID)
	if err != nil || !found {
		return false, err
	}
	return row.TrunkRepair, nil
}

type remainingTestsRecord struct {
	ItemID         string                 `json:"item_id"`
	RunID          string                 `json:"run_id"`
	LandedSHA      string                 `json:"landed_sha,omitempty"`
	RemainingTests []triage.RemainingTest `json:"remaining_tests"`
}

func (l *Loop) isTrunkRepairCandidate(ctx context.Context, itemID string) bool {
	if IsTrunkFixer(itemID) {
		return true
	}
	if l.cfg.Store == "" || itemID == "" {
		return false
	}
	var ok bool
	_ = l.readStore(ctx, func(r *store.Reader) error {
		var err error
		ok, err = isTrunkRepairItem(r, itemID)
		return err
	})
	return ok
}

func (l *Loop) recordLandedRemainingTests(ctx context.Context, candidate Candidate, landedSHA string) {
	if !l.isTrunkRepairCandidate(ctx, candidate.ItemID) {
		return
	}
	runIDs := make([]string, 0, len(candidate.Writers)+1)
	seenRun := map[string]bool{}
	addRun := func(id string) {
		if id != "" && !seenRun[id] {
			seenRun[id] = true
			runIDs = append(runIDs, id)
		}
	}
	for _, w := range candidate.Writers {
		addRun(w.RunID)
	}
	addRun(candidate.RunID)

	var entries []triage.RemainingTest
	for _, rid := range runIDs {
		var reportPaths []string
		if l.cfg.Root != "" {
			rdir := RunDir(l.cfg.Root, rid)
			reportPaths = append(reportPaths,
				filepath.Join(rdir, "node-report.md"),
				filepath.Join(rdir, "report.md"),
				filepath.Join(rdir, "run.report.md"),
			)
		}
		if candidate.LaneID != "" && l.cfg.LaneRoot != "" {
			ddir := run.DurableDir(l.laneDirPath(candidate.LaneID), rid)
			reportPaths = append(reportPaths,
				filepath.Join(ddir, "report.md"),
				filepath.Join(ddir, "node-report.md"),
			)
		}
		for _, p := range reportPaths {
			raw, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			if parsed := triage.ParseRemainingTests(string(raw)); len(parsed) > 0 {
				entries = append(entries, parsed...)
			}
			break
		}
	}
	if len(entries) == 0 {
		return
	}
	rec := remainingTestsRecord{
		ItemID:         candidate.ItemID,
		RunID:          candidate.RunID,
		LandedSHA:      landedSHA,
		RemainingTests: entries,
	}
	if l.cfg.Root != "" && candidate.RunID != "" {
		dir := RunDir(l.cfg.Root, candidate.RunID)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			l.reportf("loop: trunk-repair %s could not create run dir for %s: %v\n", candidate.ItemID, remainingTestsFile, err)
		} else if err := writeLandingArtifact(dir, remainingTestsFile, rec); err != nil {
			l.reportf("loop: trunk-repair %s could not write %s: %v\n", candidate.ItemID, remainingTestsFile, err)
		}
	}
	if l.cfg.Store != "" && candidate.RunID != "" {
		if err := appendJudgment(ctx, l.cfg.Store, trunkRepairRemainingTestsKind, "run", candidate.RunID, rec, l.cfg.Now()); err != nil {
			l.reportf("loop: trunk-repair %s could not record remaining tests event: %v\n", candidate.ItemID, err)
		}
	}
	l.reportf("loop: trunk-repair %s (%s) landed with %d remaining test(s): %s\n", candidate.ItemID, shortSHA(landedSHA), len(entries), triage.FormatRemainingTestsSummary(entries))
}

// rebasedBaseFaultCleared reports whether an operator or drain already cleared a
// settle-failed or stale-base fault mentioning rebased-base.json for (itemID, runID).
func (l *Loop) rebasedBaseFaultCleared(ctx context.Context, itemID, runID string) bool {
	if l.cfg.Store == "" || itemID == "" || runID == "" {
		return false
	}
	var cleared bool
	if err := l.readStore(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT EXISTS(
			SELECT 1 FROM events f
			JOIN events c ON c.object_type = 'item' AND c.object_id = f.object_id
				AND c.kind = 'drain.item-fault-cleared' AND c.seq > f.seq
			WHERE f.object_type = 'item' AND f.object_id = ?
				AND f.kind = 'drain.item-fault'
				AND json_extract(f.payload, '$.reason') IN (?, ?)
				AND (json_extract(f.payload, '$.run_id') = ? OR json_extract(f.payload, '$.detail') LIKE '%' || ? || '%')
				AND json_extract(f.payload, '$.detail') LIKE '%' || ? || '%'
		)`, itemID, ReasonSettleFailed, ReasonStaleBase, runID, runID, trunkgreen.RebasedBaseFile).Scan(&cleared)
	}); err != nil {
		return false
	}
	return cleared
}
