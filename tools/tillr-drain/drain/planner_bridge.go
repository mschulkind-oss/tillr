package drain

import (
	"context"
	"reflect"
	"time"

	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func init() {
	internalplanner.RegisterReopenPausedJudgeUnreadable(reopenPausedJudgeUnreadableSnapshot, reopenPausedJudgeUnreadableForItems)
	internalplanner.RegisterRunLinkMissingHold(runLinkMissingHold)
	internalplanner.RegisterIdentifyDecision(identifyDecision)
	internalplanner.RegisterInfrastructureFailure(infrastructureDetail, func(r *store.Reader, itemID, field, value string) (string, error) {
		f, err := readRecordedInfrastructureFailure(r, itemID, field, value)
		return f.Detail, err
	})
	internalplanner.RegisterPausedPendingWork(pausedPendingWork)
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
	rawLaneRow            = internalplanner.RawLaneRow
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
func commandStage(d Decision) bool                   { return internalplanner.CommandStage(d) }
func stampDecisionRequest(d Decision, req *run.Request) {
	internalplanner.StampDecisionRequest(d, req)
}
func recordGateStallHold(tx *store.Tx, hold gateStallHold, at time.Time) error {
	return internalplanner.RecordGateStallHold(tx, hold, at, func(d *Decision) { identifyDecision(d) }, recordDirtyDecision)
}

func recordPassDecision(tx *store.Tx, decision Decision, at time.Time) error {
	return internalplanner.RecordPassDecision(tx, decision, at)
}
func recordDecision(tx *store.Tx, decision Decision, at time.Time) error {
	return internalplanner.RecordDecision(tx, decision, at)
}
func currentRunInputs(ctx context.Context, r *store.Reader, row itemRow, policy *Policy, root string, build BuildStamp) (*RunInputs, error) {
	return internalplanner.CurrentRunInputs(ctx, r, row, policy, root, build)
}
func currentRunInputsFromStored(ctx context.Context, row itemRow, fields storedBlockFields, policy *Policy, root string, build BuildStamp) (*RunInputs, error) {
	return internalplanner.CurrentRunInputsFromStored(ctx, row, fields, policy, root, build)
}
func readInputDecisions(r *store.Reader) (map[string]Decision, error) {
	return internalplanner.ReadInputDecisions(r)
}
func usesSeatShares(p *Policy, d Decision) bool { return internalplanner.UsesSeatShares(p, d) }
func selectSeatDispatch(tx *store.Tx, d *Decision, p *Policy, shut map[string]bool, at time.Time) (bool, error) {
	return internalplanner.SelectSeatDispatch(tx, d, p, shut, at)
}
func recordSeatDispatch(tx *store.Tx, d Decision) error {
	return internalplanner.RecordSeatDispatch(tx, d)
}
func readQuotaShutBackends(r *store.Reader, at time.Time, p *Policy) (map[string]bool, error) {
	return internalplanner.ReadQuotaShutBackends(r, at, p)
}
func readQuotaShutBackendsFrom(r *store.Reader, at time.Time, p *Policy, byRun map[string]*pendingWork) (map[string]bool, error) {
	return internalplanner.ReadQuotaShutBackendsFrom(r, at, p, byRun)
}
func readDispatchShut(r *store.Reader, at time.Time, p *Policy, d Decision) (map[string]bool, error) {
	return internalplanner.ReadDispatchShut(r, at, p, d)
}
func readDispatchShutFrom(r *store.Reader, at time.Time, p *Policy, d Decision, byRun map[string]*pendingWork) (map[string]bool, error) {
	return internalplanner.ReadDispatchShutFrom(r, at, p, d, byRun)
}
func refreshRestartRequestForBackend(p *Policy, d Decision, prev *run.Request, targetBackend string) (*run.Request, bool) {
	return internalplanner.RefreshRestartRequestForBackend(p, d, prev, targetBackend)
}
func readPriorRuns(r *store.Reader) (map[string][]priorRun, error) {
	return internalplanner.ReadPriorRuns(r)
}
func readPriorRunsFrom(r *store.Reader, byRun map[string]*pendingWork) (map[string][]priorRun, error) {
	return internalplanner.ReadPriorRunsFrom(r, byRun)
}
func readPriorRunsWithOutcomes(r *store.Reader, byRun map[string]*pendingWork, cached *backendOutcomesState, latestFinished map[string]string) (map[string][]priorRun, error) {
	return internalplanner.ReadPriorRunsWithOutcomes(r, byRun, cached, latestFinished)
}
func readPriorRunsWithOutcomesForItems(r *store.Reader, itemIDs, runIDs []string, byRun map[string]*pendingWork, latestFinished map[string]string) (map[string][]priorRun, error) {
	return internalplanner.ReadPriorRunsWithOutcomesForItems(r, itemIDs, runIDs, byRun, latestFinished)
}
func readBackendOutcomes(r *store.Reader) ([]backendOutcome, error) {
	return internalplanner.ReadBackendOutcomes(r)
}
func readBackendOutcomesFrom(r *store.Reader, byRun map[string]*pendingWork) ([]backendOutcome, error) {
	return internalplanner.ReadBackendOutcomesFrom(r, byRun)
}
func readBackendOutcomesFull(r *store.Reader, byRun map[string]*pendingWork) ([]backendOutcome, int, map[int64]bool, error) {
	return internalplanner.ReadBackendOutcomesFull(r, byRun)
}
func classifyUnsavedBackendOutcomes(r *store.Reader, out []backendOutcome, offered map[int64]bool, byRun map[string]*pendingWork) error {
	return internalplanner.ClassifyUnsavedBackendOutcomes(r, out, offered, byRun)
}
func seedBackendOutcomesState(r *store.Reader, head int64, byRun map[string]*pendingWork) (*backendOutcomesState, error) {
	return internalplanner.SeedBackendOutcomesState(r, head, byRun)
}
func advanceBackendOutcomesState(s *backendOutcomesState, r *store.Reader, checkEvents bool, byRun map[string]*pendingWork) (*backendOutcomesState, bool, error) {
	return internalplanner.AdvanceBackendOutcomesState(s, r, checkEvents, byRun)
}
func answeredByAnotherRule(rec run.Record, interrupted map[string]bool, byRun map[string]*pendingWork) bool {
	return internalplanner.AnsweredByAnotherRule(rec, interrupted, byRun)
}
func RecordBackendOutcomes(ctx context.Context, path string) error {
	return internalplanner.RecordBackendOutcomes(ctx, path)
}
func isMissingWorktreeFailure(r *store.Reader, rec run.Record, log string, termSeq int64) (bool, error) {
	return internalplanner.IsMissingWorktreeFailure(r, rec, log, termSeq)
}
func hasMissingWorktreeDiagnostic(s string) bool {
	return internalplanner.HasMissingWorktreeDiagnostic(s)
}
func readInfrastructureClosed(r *store.Reader) (map[string]bool, error) {
	return internalplanner.ReadInfrastructureClosed(r)
}
func readInfrastructureClosedFrom(r *store.Reader, byRun map[string]*pendingWork) (map[string]backendOutcome, error) {
	return internalplanner.ReadInfrastructureClosedFrom(r, byRun)
}
func ProbeBackend(ctx context.Context, path, root, backend string, argv []string) error {
	return internalplanner.ProbeBackend(ctx, path, root, backend, argv)
}
func describeBackendHold(r *store.Reader, d *Decision, p *Policy, at time.Time, shut map[string]bool) error {
	return internalplanner.DescribeBackendHold(r, d, p, at, shut)
}
func describeBackendHoldWithClosed(r *store.Reader, d *Decision, p *Policy, at time.Time, shut map[string]bool, closed map[string]backendOutcome) error {
	return internalplanner.DescribeBackendHoldWithClosed(r, d, p, at, shut, closed)
}
func describeQuotaHold(r *store.Reader, d *Decision, p *Policy, at time.Time) error {
	return internalplanner.DescribeQuotaHold(r, d, p, at)
}
func describeQuotaHoldFromStatuses(d *Decision, b Backend, name string, statuses []QuotaStatus, at time.Time) {
	internalplanner.DescribeQuotaHoldFromStatuses(d, b, name, statuses, at)
}
func ProbeBackendAs(ctx context.Context, path, root, backend string, argv []string, prov policy.ProbeProvenance) error {
	return internalplanner.ProbeBackendAs(ctx, path, root, backend, argv, prov)
}
func ProbeBackendDerived(ctx context.Context, path, root, backend, route string, p *Policy) error {
	return internalplanner.ProbeBackendDerived(ctx, path, root, backend, route, p)
}

func readRawLanes(r *store.Reader) ([]rawLaneRow, error) {
	return internalplanner.ReadRawLanes(r)
}
func collectActiveOrdinaryAgents(r *store.Reader, at time.Time, works, byRun map[string]*pendingWork, expressByID map[string]bool) (map[string]string, error) {
	return internalplanner.CollectActiveOrdinaryAgents(r, at, works, byRun, expressByID)
}
func collectActiveAgentPools(r *store.Reader, at time.Time, works, byRun map[string]*pendingWork, expressByID map[string]bool) (map[string]string, map[string]string, error) {
	return internalplanner.CollectActiveAgentPools(r, at, works, byRun, expressByID)
}
func readExclusiveByID(r *store.Reader) (map[string]bool, error) {
	return internalplanner.ReadExclusiveByID(r)
}
func collectActiveExclusiveItems(r *store.Reader, at time.Time, works, byRun map[string]*pendingWork, exclusiveByID map[string]bool, excludeItemID string) ([]string, error) {
	return internalplanner.CollectActiveExclusiveItems(r, at, works, byRun, exclusiveByID, excludeItemID)
}
func collectExclusiveState(r *store.Reader, at time.Time, works, byRun map[string]*pendingWork, exclusiveByID map[string]bool, tick Pass) ([]exclusiveBlocker, []exclusiveBlocker, error) {
	return internalplanner.CollectExclusiveState(r, at, works, byRun, exclusiveByID, tick)
}
func filterExclusiveBlockers(list []exclusiveBlocker, excludeItemID string) []string {
	return internalplanner.FilterExclusiveBlockers(list, excludeItemID)
}
func isCommandDecision(d Decision) bool { return internalplanner.IsCommandDecision(d) }
func expressByIDFromRows(items []itemRow) map[string]bool {
	return internalplanner.ExpressByIDFromRows(items)
}
func exclusiveByIDFromRows(items []itemRow) map[string]bool {
	return internalplanner.ExclusiveByIDFromRows(items)
}
func collectActiveExpressAgents(r *store.Reader, at time.Time, works, byRun map[string]*pendingWork, expressByID map[string]bool) (map[string]string, error) {
	return internalplanner.CollectActiveExpressAgents(r, at, works, byRun, expressByID)
}
func exclusiveRunLabel(runID, itemID, fallbackPrefix, fallbackID string) string {
	return internalplanner.ExclusiveRunLabel(runID, itemID, fallbackPrefix, fallbackID)
}
func candidateHasFailedVerdict(r *store.Reader, runID string) (bool, error) {
	return internalplanner.CandidateHasFailedVerdict(r, runID)
}
func appendStoreGateBlockers(r *store.Reader, cutoffMS int64, byRun map[string]*pendingWork, exclusiveByID, gateRunsSeen map[string]bool, activeExclusive, busyBlockers *[]exclusiveBlocker) error {
	return internalplanner.AppendStoreGateBlockers(r, cutoffMS, byRun, exclusiveByID, gateRunsSeen, activeExclusive, busyBlockers)
}
