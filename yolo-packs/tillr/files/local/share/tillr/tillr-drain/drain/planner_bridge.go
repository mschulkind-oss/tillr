package drain

import (
	"reflect"
	"time"

	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func init() {
	internalplanner.RegisterReopenPausedJudgeUnreadable(reopenPausedJudgeUnreadableSnapshot, reopenPausedJudgeUnreadableForItems)
}

const (
	candidateDiscardedKind = internalplanner.CandidateDiscardedKind
	candidateGatedKind     = internalplanner.CandidateGatedKind
	judgeLandedKind        = internalplanner.JudgeLandedKind
	repairHeldKind         = internalplanner.RepairHeldKind
)

type (
	BuildStamp            = internalplanner.BuildStamp
	Pass                  = internalplanner.Pass
	Decision              = internalplanner.Decision
	LaneLease             = internalplanner.LaneLease
	itemRow               = internalplanner.ItemRow
	exclusiveBlocker      = internalplanner.ExclusiveBlocker
	startRefs             = internalplanner.StartRefs
	ReturnedEnding        = internalplanner.ReturnedEnding
	RetryCandidate        = internalplanner.RetryCandidate
	verifyRepeatedUnfixed = internalplanner.VerifyRepeatedUnfixed
	candidateLane         = internalplanner.CandidateLane
	dispatchStaged        = internalplanner.DispatchStaged
	gateStallHold         = internalplanner.GateStallHold
	dirtyHold             = internalplanner.DirtyHold
	redCapHold            = internalplanner.RedCapHold
	repairHold            = internalplanner.RepairHold
	resumedSegment        = internalplanner.ResumedSegment
	pendingWork           = internalplanner.PendingWork
	pendingHistoryState   = internalplanner.PendingHistoryState
	pendingFoldMeta       = internalplanner.PendingFoldMeta
)

var (
	pendingHistoryKinds = internalplanner.PendingHistoryKinds
	pendingFolds        = &internalplanner.PendingFolds
)

func newPendingHistoryState() *pendingHistoryState { return internalplanner.NewPendingHistoryState() }
func readPending(r *store.Reader) (map[string]*pendingWork, error) {
	return internalplanner.ReadPending(r)
}
func readPendingHistory(r *store.Reader) (map[string]*pendingWork, map[string]*pendingWork, error) {
	return internalplanner.ReadPendingHistory(r)
}
func readPendingHistoryWithClassifier(r *store.Reader, classify func(checkresult.Observation) checkresult.Result) (map[string]*pendingWork, map[string]*pendingWork, error) {
	return internalplanner.ReadPendingHistoryWithClassifier(r, classify)
}
func readPendingHistoryForItems(r *store.Reader, itemIDs, runIDs []string) (map[string]*pendingWork, map[string]*pendingWork, error) {
	return internalplanner.ReadPendingHistoryForItems(r, itemIDs, runIDs)
}
func readPendingHistoryState(r *store.Reader) (*pendingHistoryState, error) {
	return internalplanner.ReadPendingHistoryState(r)
}
func readPendingHistoryStateWithHook(r *store.Reader, hook func()) (*pendingHistoryState, error) {
	return internalplanner.ReadPendingHistoryStateWithHook(r, hook)
}
func readPendingHistoryStateCached(r *store.Reader) (*pendingHistoryState, error) {
	return internalplanner.ReadPendingHistoryStateCached(r)
}
func readPendingHistoryStateIfCached(r *store.Reader) (*pendingHistoryState, bool, error) {
	return internalplanner.ReadPendingHistoryStateIfCached(r)
}
func foldPendingHistory(r *store.Reader, seq int64, s *pendingHistoryState, events []event.Event) error {
	return internalplanner.FoldPendingHistory(r, seq, s, events)
}
func foldPendingHistoryWithMeta(r *store.Reader, seq int64, s *pendingHistoryState, events []event.Event, meta *pendingFoldMeta) error {
	return internalplanner.FoldPendingHistoryWithMeta(r, seq, s, events, meta)
}
func pendingHistoryCacheFor(path string) *internalplanner.PendingHistoryCacheEntry {
	return internalplanner.PendingHistoryCacheFor(path)
}
func clonePendingHistoryState(s *pendingHistoryState) *pendingHistoryState {
	return internalplanner.ClonePendingHistoryState(s)
}
func cloneWorkValue(v reflect.Value) reflect.Value   { return internalplanner.CloneWorkValue(v) }
func repairTemplateHash(path string) (string, error) { return internalplanner.RepairTemplateHash(path) }
func parallelNodes(d Decision) []Decision            { return internalplanner.ParallelNodes(d) }
func isSingleWorkerWorkflow(w *Workflow) bool        { return internalplanner.IsSingleWorkerWorkflow(w) }
func quotaSingleRun(d Decision) bool                 { return internalplanner.QuotaSingleRun(d) }
func recordGateStallHold(tx *store.Tx, hold gateStallHold, at time.Time) error {
	return internalplanner.RecordGateStallHold(tx, hold, at, func(d *Decision) { identifyDecision(d) }, recordDirtyDecision)
}
