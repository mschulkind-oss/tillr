package drain

import (
	"context"
	"github.com/mschulkind-oss/tillr-drain/internal/liverun"
	"path/filepath"

	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-drain/internal/stagelaunch"
	"github.com/mschulkind-oss/tillr-drain/preserved"
	"github.com/mschulkind-oss/tillr/store"
)

// Type aliases to tools/tillr-drain/internal/lanepool.
type (
	landedBlockerCommit        = lanepool.LandedBlockerCommit
	blockSource                = lanepool.BlockSource
	staleBase                  = lanepool.StaleBase
	dispatchRecord             = lanepool.DispatchRecord
	LaneRefusalError           = lanepool.LaneRefusalError
	laneRefusal                = lanepool.LaneRefusal
	LaneProber                 = lanepool.LaneProber
	workSnapshot               = lanepool.WorkSnapshot
	preservedConflict          = lanepool.PreservedConflict
	MissingWorktreeSettled     = lanepool.MissingWorktreeSettled
	laneDiscarded              = lanepool.LaneDiscarded
	laneRetainedError          = lanepool.LaneRetainedError
	preserveStoreBusyError     = lanepool.PreserveStoreBusyError
	RefSweepRequest            = lanepool.RefSweepRequest
	RefDisposition             = lanepool.RefDisposition
	refSweepMode               = lanepool.RefSweepMode
	EndedWorktreeCollected     = lanepool.EndedWorktreeCollected
	EndedWorktreeCollectFailed = lanepool.EndedWorktreeCollectFailed
	EndedWorkSaved             = lanepool.EndedWorkSaved
	poolLaneSweep              = lanepool.PoolLaneSweep
	keptPoolLane               = lanepool.KeptPoolLane
)

// Constants and variables re-exported from tools/tillr-drain/internal/lanepool.
const (
	dirtyHeldKind                  = lanepool.DirtyHeldKind
	staleBaseKind                  = lanepool.StaleBaseKind
	ReasonRestagedStaleBase        = lanepool.ReasonRestagedStaleBase
	laneRefusedKind                = lanepool.LaneRefusedKind
	laneRestoredKind               = lanepool.LaneRestoredKind
	laneRecheckInterval            = lanepool.LaneRecheckInterval
	workPreservedKind              = lanepool.WorkPreservedKind
	workPrunedKind                 = lanepool.WorkPrunedKind
	preservedPrefix                = lanepool.PreservedPrefix
	stopLaneRetained               = lanepool.StopLaneRetained
	stopPreserveStoreBusy          = lanepool.StopPreserveStoreBusy
	laneDiscardedKind              = lanepool.LaneDiscardedKind
	missingWorktreeSettledKind     = lanepool.MissingWorktreeSettledKind
	RetryPinLimit                  = lanepool.RetryPinLimit
	sweepPreservedOnly             = lanepool.SweepPreservedOnly
	sweepIfUnlocked                = lanepool.SweepIfUnlocked
	endedWorkPrefix                = lanepool.EndedWorkPrefix
	endedWorkSavedKind             = lanepool.EndedWorkSavedKind
	endedWorktreeCollectedKind     = lanepool.EndedWorktreeCollectedKind
	endedWorktreeCollectFailedKind = lanepool.EndedWorktreeCollectFailedKind
)

var (
	errDirtyHeld = lanepool.ErrDirtyHeld

	checkAncestry                = lanepool.CheckAncestry
	isFullHexSHA                 = lanepool.IsFullHexSHA
	containsCommit               = lanepool.ContainsCommit
	containsCommits              = lanepool.ContainsCommits
	gitKey                       = lanepool.GitKey
	provedLaneBase               = lanepool.ProvedLaneBase
	provedLaneBaseAt             = lanepool.ProvedLaneBaseAt
	blockBodyAt                  = lanepool.BlockBodyAt
	blockBase                    = lanepool.BlockBase
	blockBaseAt                  = lanepool.BlockBaseAt
	designAnswerLanded           = lanepool.DesignAnswerLanded
	dirtyReason                  = lanepool.DirtyReason
	readDispatch                 = lanepool.ReadDispatch
	itemAsOf                     = lanepool.ItemAsOf
	runBaseLacks                 = lanepool.RunBaseLacks
	blockCarrier                 = lanepool.BlockCarrier
	latestStaleBase              = lanepool.LatestStaleBase
	rawRecordStaleBase           = lanepool.RecordStaleBase
	laneRefusalf                 = lanepool.LaneRefusalf
	unlandedLaneRefusal          = lanepool.UnlandedLaneRefusal
	asLaneRefusal                = lanepool.AsLaneRefusal
	appendLaneEvent              = lanepool.AppendLaneEvent
	formatLeftBy                 = lanepool.FormatLeftBy
	lookupLaneLeftBy             = lanepool.LookupLaneLeftBy
	lookupRunItemID              = lanepool.LookupRunItemID
	nodeBaseOnCandidate          = lanepool.NodeBaseOnCandidate
	snapshotSummary              = lanepool.SnapshotSummary
	applyMismatchPaths           = lanepool.ApplyMismatchPaths
	preservedPathsCover          = lanepool.PreservedPathsCover
	retainedAfter                = lanepool.RetainedAfter
	deleteSettledRefs            = lanepool.DeleteSettledRefs
	refAbsent                    = lanepool.RefAbsent
	operatorRef                  = lanepool.OperatorRef
	hasEndedRef                  = lanepool.HasEndedRef
	poolLaneDirName              = lanepool.PoolLaneDirName
	latestLandedTrunkAfter       = lanepool.LatestLandedTrunkAfter
	itemHasLiveOrInterruptedNode = lanepool.ItemHasLiveOrInterruptedNode
)

func (l *Loop) lanepoolHost() lanepool.RepoHost {
	return lanepool.RepoHost{
		Root: l.cfg.Root, LaneRoot: l.cfg.LaneRoot, Store: l.cfg.Store, NonLanding: l.nonLanding,
		Now: l.cfg.Now, Git: l.git, RevParse: l.revParse, LaneDirPath: l.laneDirPath,
		LaneTarget: l.laneTarget, LaneBase: l.laneBase, LaneWorktreeMissing: l.laneWorktreeMissing,
		ClearStaleIndexLock: l.clearStaleIndexLock, Reportf: l.reportf, TrunkRef: l.trunkRef,
		SettleMissingWorktree: l.settleMissingWorktreeForLanepool, GitEnv: l.cfg.ChildEnv,
		Bounds: l.preservationBounds(),
	}
}

func (l *Loop) preservationBounds() preserved.UntrackedBounds {
	l.settingsMu.RLock()
	defer l.settingsMu.RUnlock()
	p := l.cfg.PostLanding.Preservation
	return preserved.UntrackedBounds{MaxFiles: p.MaxUntrackedFiles, MaxFileBytes: p.MaxUntrackedFileBytes, MaxTotalBytes: p.MaxUntrackedTotalBytes}
}

func (l *Loop) settleMissingWorktreeForLanepool(ctx context.Context, lane, runID, reason string) error {
	_, err := l.settleMissingWorktreePreservation(ctx, lane, runID, reason)
	return err
}

func toLanepoolEdges(edges map[string][]itemEdge) map[string][]lanepool.ItemEdge {
	out := make(map[string][]lanepool.ItemEdge, len(edges))
	for id, list := range edges {
		for _, e := range list {
			out[id] = append(out[id], lanepool.ItemEdge{Target: e.Target, Kind: e.Kind})
		}
	}
	return out
}

func hasLandedBlocker(states map[string]string, edges map[string][]itemEdge) bool {
	return lanepool.HasLandedBlocker(states, toLanepoolEdges(edges))
}

func readLandedBlockerCommits(r *store.Reader, states map[string]string, edges map[string][]itemEdge) (map[string]landedBlockerCommit, error) {
	return lanepool.ReadLandedBlockerCommits(r, states, toLanepoolEdges(edges))
}

func unprovedBlockersFromCommits(ctx context.Context, root, green, tip string, states map[string]string, edges map[string][]itemEdge, commits map[string]landedBlockerCommit) (map[string]string, error) {
	return lanepool.UnprovedBlockersFromCommits(ctx, root, green, tip, states, toLanepoolEdges(edges), commits)
}

func unprovedBlockers(ctx context.Context, r *store.Reader, root, green, tip string, states map[string]string, edges map[string][]itemEdge) (map[string]string, error) {
	return lanepool.UnprovedBlockers(ctx, r, root, green, tip, states, toLanepoolEdges(edges))
}

func unprovedBlockersPure(r *store.Reader, green string, unprovedSet map[string]bool, states map[string]string, edges map[string][]itemEdge) (map[string]string, error) {
	return lanepool.UnprovedBlockersPure(r, green, unprovedSet, states, toLanepoolEdges(edges))
}

func (s *LaneStager) preservedLaneDirtyCovered(ctx context.Context, lane, worktree, base string) (bool, error) {
	l := &Loop{cfg: LoopConfig{Root: s.Root, LaneRoot: s.LaneRoot, Store: s.Store}}
	h := l.lanepoolHost()
	h.Git = s.git
	return h.PreservedLaneDirtyCoveredAtBase(ctx, lane, worktree, base)
}

func (s *LaneStager) ProbeLane(ctx context.Context, lane, base string) error {
	return s.refuseUnlandedCommit(ctx, StageSpec{LaneID: lane, BaseSHA: base}, filepath.Join(s.LaneRoot, lane, WorktreeDir))
}

func acquireStageLockForLanepool() lanepool.AcquireStageLockFunc {
	return stagelaunch.AcquireStageLock
}

func (l *Loop) baseInCheckout(ctx context.Context, lane, base string) (string, error) {
	return l.lanepoolHost().BaseInCheckout(ctx, lane, base)
}

func (l *Loop) workStartBase(ctx context.Context, lane, runID, target, base string) string {
	return l.lanepoolHost().WorkStartBase(ctx, lane, runID, target, base)
}

func (l *Loop) preserveWorkFromBase(ctx context.Context, lane, runID, base, reason string) error {
	return l.lanepoolHost().PreserveWorkFromBase(ctx, lane, runID, base, reason)
}

func (l *Loop) preserveWorkForItemFromBase(ctx context.Context, lane, runID, itemID, base, reason string) error {
	return l.lanepoolHost().PreserveWorkForItemFromBase(ctx, lane, runID, itemID, base, reason)
}

func (l *Loop) preservationItem(ctx context.Context, runID string) (string, error) {
	return l.lanepoolHost().PreservationItem(ctx, runID)
}

func (l *Loop) preservedRepository(ctx context.Context, target string) string {
	return l.lanepoolHost().PreservedRepository(ctx, target)
}

func (l *Loop) copyPreservedRef(ctx context.Context, target string, p preserved.PreservedWork) error {
	return l.lanepoolHost().CopyPreservedRef(ctx, target, p)
}

func (l *Loop) writePreservedRef(ctx context.Context, target string, p preserved.PreservedWork, args ...string) error {
	return l.lanepoolHost().WritePreservedRef(ctx, target, p, args...)
}

func (l *Loop) preservationDisposition(ctx context.Context, runID string) (*PreservedWork, bool, error) {
	return l.lanepoolHost().PreservationDisposition(ctx, runID)
}

func (l *Loop) snapshotWork(ctx context.Context, lane, runID string) (workSnapshot, error) {
	return l.lanepoolHost().SnapshotWork(ctx, lane, runID)
}

func (l *Loop) snapshotCovered(ctx context.Context, target, ref, tree string, files []PreservedFile) error {
	return l.lanepoolHost().SnapshotCovered(ctx, target, ref, tree, files)
}

func (l *Loop) applyPreservedWork(ctx context.Context, lane, target string, p PreservedWork) (*preservedConflict, error) {
	return l.lanepoolHost().ApplyPreservedWork(ctx, lane, target, p)
}

func (l *Loop) runItem(ctx context.Context, runID string) (string, error) {
	return lanepool.RunItem(ctx, l.cfg.Store, runID)
}

func (l *Loop) abortInProgress(ctx context.Context, dir string) bool {
	return l.lanepoolHost().AbortInProgress(ctx, dir)
}

func (l *Loop) writeEndedWorkRef(ctx context.Context, target string, p EndedWorkSaved, args ...string) error {
	return l.lanepoolHost().WriteEndedWorkRef(ctx, target, p, args...)
}

func (l *Loop) measureEndedWorkKept(ctx context.Context, target string, snapshot workSnapshot, includeIndex bool) (int64, int64, error) {
	return l.lanepoolHost().MeasureEndedWorkKept(ctx, target, snapshot, includeIndex)
}

func (l *Loop) endedWorkRecorded(ctx context.Context, runID, ref string) (bool, error) {
	return lanepool.EndedWorkRecorded(ctx, l.cfg.Store, runID, ref)
}

func planRefSweep(ctx context.Context, r *store.Reader, refs []RefDisposition, operators map[string][]string, contained map[string]bool, root string) ([]RefDisposition, error) {
	return lanepool.PlanRefSweep(ctx, r, refs, operators, contained, root, nil)
}

func liveProofBlockers(r *store.Reader, states map[string]string, edges map[string][]itemEdge) (map[string]string, map[string][]string, error) {
	owed, err := liverun.OwedItemSet(r)
	if err != nil {
		return nil, nil, err
	}
	holds, flags := lanepool.LiveProofBlockersPure(owed, states, toLanepoolEdges(edges))
	return holds, flags, nil
}

func liveFailedItems(r *store.Reader, states map[string]string) (map[string]bool, error) {
	return liverun.FailedItemSet(r, states)
}
