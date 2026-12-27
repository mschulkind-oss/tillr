package drain

import (
	"context"
	"reflect"
	"sync/atomic"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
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
	internalplanner.RegisterReadBuildStamp(func() internalplanner.BuildStamp {
		return internalplanner.BuildStamp(ReadBuildStamp())
	})
	internalplanner.RegisterCommandRequest(commandRequest)
	internalplanner.RegisterDesignContinuationWork(designContinuationWork)
	internalplanner.RegisterObjectorHeadStale(objectorHeadStale)
	internalplanner.RegisterConflictAnswerSkipsObjectorHead(conflictAnswerSkipsObjectorHead)
	internalplanner.RegisterReturnedBrief(returnedBrief)
	internalplanner.RegisterIsTransientRetryFault(isTransientRetryFault)
	internalplanner.RegisterWorkHasUnfinishedRun(workHasUnfinishedRun)
	internalplanner.RegisterOperatorFinishedLanding(operatorFinishedLanding)
	internalplanner.RegisterTerminalSettlementExcept(terminalSettlementExcept)
	internalplanner.RegisterTestFixHeldWait(testFixHeldWait)
	internalplanner.RegisterCandidateHeldWait(candidateHeldWait)
	internalplanner.RegisterGateNoVerdictExhausted(gateNoVerdictExhausted)
	internalplanner.RegisterPieceScopeReturn(pieceScopeReturn)
	internalplanner.RegisterReadOnlyBoundaryReturn(readOnlyBoundaryReturn)
	internalplanner.RegisterReadPendingVerifyRepeatedUnfixedForItems(readPendingVerifyRepeatedUnfixedForItems)
	internalplanner.RegisterVerifyBuildReturn(verifyBuildReturn)
	internalplanner.RegisterVerifyNoVerdictReturn(verifyNoVerdictReturn)
	internalplanner.RegisterGateBuildReturn(gateBuildReturn)
	internalplanner.RegisterConflictBuildReturn(conflictBuildReturn)
	internalplanner.RegisterWorkerSessionReason(workerSessionReason)
	internalplanner.RegisterBuildStageForGateReturn(buildStageForGateReturn)
	internalplanner.RegisterBuildStageForConflictReturn(buildStageForConflictReturn)
	internalplanner.RegisterSelectWorkflow(selectWorkflow)
	internalplanner.RegisterSelectWorkflowDeferred(selectWorkflowDeferred)
	internalplanner.RegisterConflictDesignWorkflow(conflictDesignWorkflow)
	internalplanner.RegisterEvaluatorNode(evaluatorNode)
	internalplanner.RegisterCommandNodeHold(commandNodeHold)
	internalplanner.RegisterLiveFirstSegmentWorker(liveFirstSegmentWorker)
	internalplanner.RegisterLiveDrainingWorker(liveDrainingWorker)
	internalplanner.RegisterPendingDecisionExcept(pendingDecisionExcept)
	internalplanner.RegisterLiveForksForItems(liveForksForItems)
	internalplanner.RegisterReconstructSplitCallWorkflow(reconstructSplitCallWorkflow)
	internalplanner.RegisterReconstructSplitCallWorkerSession(reconstructSplitCallWorkerSession)
	internalplanner.RegisterWorkflowHasPlanStage(workflowHasPlanStage)
	internalplanner.RegisterConflictDecision(conflictDecision)
	internalplanner.RegisterTriageDecision(triageDecision)
	internalplanner.RegisterOperatorRetryCandidate(operatorRetryCandidate)
	internalplanner.RegisterRetryCandidate(retryCandidate)
	internalplanner.RegisterSplitCallDecision(splitCallDecision)
	internalplanner.RegisterRepeatedUnfixedDecision(repeatedUnfixedDecision)
	internalplanner.RegisterRewriteCallDecision(rewriteCallDecision)
	internalplanner.RegisterLeftUndoneDecision(leftUndoneDecision)
	internalplanner.RegisterNeedsFilingRead(needsFilingRead)
	internalplanner.RegisterFilingReadDecision(filingReadDecision)
}

const (
	candidateDiscardedKind = internalplanner.CandidateDiscardedKind
	candidateGatedKind     = internalplanner.CandidateGatedKind
	judgeLandedKind        = internalplanner.JudgeLandedKind
	repairHeldKind         = internalplanner.RepairHeldKind
)

type (
	Pass                  = internalplanner.Pass
	PlanProfile           = internalplanner.PlanProfile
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
	Planner               = internalplanner.Planner
	planner               = internalplanner.Planner
	plannedFork           = internalplanner.PlannedFork
	planDetails           = internalplanner.PlanDetails
	runHistory            = internalplanner.RunHistory
	retry                 = internalplanner.Retry
	itemEdge              = internalplanner.ItemEdge
	refusalPayload        = internalplanner.RefusalPayload
	verdictComparison     = internalplanner.VerdictComparison
)

const AuxiliaryAttemptKind = internalplanner.AuxiliaryAttemptKind

var (
	pendingHistoryKinds = internalplanner.PendingHistoryKinds
	planDefinitionCalls = internalplanner.PlanDefinitionCalls
	planItemsHook       = internalplanner.PlanItemsHook
)

func readSplitCallDesignAttempts(r *store.Reader, itemIDs []string) (map[string]map[int]bool, error) {
	return internalplanner.ReadSplitCallDesignAttempts(r, itemIDs)
}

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

// PendingCheckoutLanes identifies the item worktrees that directory GC must keep.
func PendingCheckoutLanes(r *store.Reader, itemIDs []string) (map[string]bool, error) {
	return internalplanner.PendingCheckoutLanes(r, itemIDs)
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
func shallowClonePendingWorksMaps(s *pendingHistoryState) *pendingHistoryState {
	return internalplanner.ShallowClonePendingWorksMaps(s)
}

// DefaultNodeTimeoutMS is the default 15-minute wall timeout for build and design workflow nodes.
const DefaultNodeTimeoutMS = internalplanner.DefaultNodeTimeoutMS

func resolveStageTimeoutMS(stage workflow.WorkflowStage, currentTimeoutMS, defaultNodeTimeoutMS int) int {
	return internalplanner.ResolveStageTimeoutMS(stage, currentTimeoutMS, defaultNodeTimeoutMS)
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
func (l *Loop) plannerBuild() *internalplanner.BuildStamp {
	return (*internalplanner.BuildStamp)(&l.build)
}
func currentRunInputs(ctx context.Context, r *store.Reader, row itemRow, policy *Policy, root string, build BuildStamp) (*RunInputs, error) {
	return internalplanner.CurrentRunInputs(ctx, r, row, policy, root, internalplanner.BuildStamp(build))
}
func currentRunInputsFromStored(ctx context.Context, row itemRow, fields storedBlockFields, policy *Policy, root string, build BuildStamp) (*RunInputs, error) {
	return internalplanner.CurrentRunInputsFromStored(ctx, row, fields, policy, root, internalplanner.BuildStamp(build))
}
func readInputDecisions(r *store.Reader) (map[string]Decision, error) {
	return internalplanner.ReadInputDecisions(r)
}
func readInputDecisionsForRuns(r *store.Reader, runIDs []string) (map[string]Decision, error) {
	return internalplanner.ReadInputDecisionsForRuns(r, runIDs)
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
func ProbeBackendExplicit(ctx context.Context, path, root, backend string, argv []string, p *Policy) error {
	return internalplanner.ProbeBackendExplicit(ctx, path, root, backend, argv, p)
}

func readRawLanes(r *store.Reader) ([]rawLaneRow, error) {
	return internalplanner.ReadRawLanes(r)
}

// plannerLiveRunIDs reads the live run-ID set for the store behind r. A failed scan
// returns nil, which the planner reads as liveness unknown, so every row keeps its berth.
func plannerLiveRunIDs(r *store.Reader) map[string]bool {
	if r == nil || r.StorePath() == "" {
		return nil
	}
	live, err := liveRunIDs(r.StorePath())
	if err != nil {
		return nil
	}
	return live
}
func collectActiveOrdinaryAgents(r *store.Reader, at time.Time, works, byRun map[string]*pendingWork, expressByID map[string]bool) (map[string]string, error) {
	return internalplanner.CollectActiveOrdinaryAgents(r, at, works, byRun, expressByID, plannerLiveRunIDs(r))
}
func collectActiveAgentPools(r *store.Reader, at time.Time, works, byRun map[string]*pendingWork, expressByID map[string]bool) (map[string]string, map[string]string, error) {
	return internalplanner.CollectActiveAgentPools(r, at, works, byRun, expressByID, plannerLiveRunIDs(r))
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
	return internalplanner.CollectActiveExpressAgents(r, at, works, byRun, expressByID, plannerLiveRunIDs(r))
}
func collectOccupancySnapshot(r *store.Reader, at time.Time, works, byRun map[string]*pendingWork, expressByID map[string]bool, includeExpress bool, extraActive []internalplanner.ActiveRun) (internalplanner.OccupancySnapshot, error) {
	return internalplanner.CollectOccupancySnapshot(r, at, works, byRun, expressByID, includeExpress, extraActive, plannerLiveRunIDs(r))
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
func Plan(r *store.Reader, tick Pass, pol *Policy, questions QuestionSource) ([]record.Envelope, error) {
	return internalplanner.Plan(r, tick, pol, questions)
}
func policyHasBackend(pol *Policy, backend string) bool {
	return internalplanner.PolicyHasBackend(pol, backend)
}
func activeLeases(r *store.Reader, now time.Time, lanes []string) ([]LaneLease, error) {
	return internalplanner.ActiveLeases(r, now, lanes)
}
func activeLeasesExcept(r *store.Reader, now time.Time, lanes []string, exceptLane, exceptRunID string) ([]LaneLease, error) {
	return internalplanner.ActiveLeasesExcept(r, now, lanes, exceptLane, exceptRunID)
}
func backendMissingReason(seat, backend string) string {
	return internalplanner.BackendMissingReason(seat, backend)
}
func companionSlug(design string) string { return internalplanner.CompanionSlug(design) }
func designSlug(design string) string    { return internalplanner.DesignSlug(design) }
func edgesNameAny(edges []itemEdge, set map[string]bool) bool {
	return internalplanner.EdgesNameAny(edges, set)
}
func identifyDecision(d *Decision) { internalplanner.IdentifyDecision(d) }
func indexPriorRuns(priors map[string][]priorRun) (map[string]AttemptClass, map[string]string) {
	return internalplanner.IndexPriorRuns(priors)
}
func isMechanicDecision(d Decision, row itemRow) bool {
	return internalplanner.IsMechanicDecision(d, row)
}
func isPreVerifyS1Refusal(e refusalPayload) bool { return internalplanner.IsPreVerifyS1Refusal(e) }
func itemFence(allowed []string) []string        { return internalplanner.ItemFence(allowed) }
func mayMaskPendingWorker(d Decision) bool       { return internalplanner.MayMaskPendingWorker(d) }
func namedWaitHold(def definition.Definition, hold obstacles.Hold, id string, wait item.WaitingOn, attempt int) Decision {
	return internalplanner.NamedWaitHold(def, hold, id, wait, attempt)
}
func overrideIDs(pol *Policy) []string { return internalplanner.OverrideIDs(pol) }
func planDefinitionWith(readTx func(func(*store.Reader) error) error, singleReader *store.Reader, tick Pass, pol *Policy, questions QuestionSource, def definition.Definition) ([]record.Envelope, error) {
	return internalplanner.PlanDefinitionWith(readTx, singleReader, tick, pol, questions, def)
}
func planWithDetails(r *store.Reader, tick Pass, pol *Policy, questions QuestionSource, def definition.Definition, details *planDetails) ([]record.Envelope, error) {
	return internalplanner.PlanWithDetails(r, tick, pol, questions, def, details)
}
func plannerDocumentKey(root, doc string) string {
	return internalplanner.PlannerDocumentKey(root, doc)
}
func promoteBlockersWithWorks(r *store.Reader, items []itemRow, edges map[string][]itemEdge, works map[string]*pendingWork, def definition.Definition) ([]itemRow, error) {
	return internalplanner.PromoteBlockersWithWorks(r, items, edges, works, def)
}
func readAttemptInputs(r *store.Reader, hasNodes bool, id string, priors []priorRun, byRun map[string]*pendingWork) (int, int, error) {
	return internalplanner.ReadAttemptInputs(r, hasNodes, id, priors, byRun)
}
func readEdgesForItems(r *store.Reader, itemIDs []string) (map[string][]itemEdge, error) {
	return internalplanner.ReadEdgesForItems(r, itemIDs)
}
func readItemEdges(r *store.Reader, itemID string) ([]itemEdge, error) {
	return internalplanner.ReadItemEdges(r, itemID)
}
func readItems(r *store.Reader) ([]itemRow, error) { return internalplanner.ReadItems(r) }
func readItemByID(r *store.Reader, id string) (itemRow, bool, error) {
	if id == "" {
		return itemRow{}, false, nil
	}
	def, err := definition.ForReader(r)
	if err != nil {
		return itemRow{}, false, err
	}
	rows, err := internalplanner.ReadItemsByIDs(r, def.Parsed, id)
	if err != nil {
		return itemRow{}, false, err
	}
	if len(rows) == 0 {
		return itemRow{}, false, nil
	}
	return rows[0], true, nil
}
func readLanes(r *store.Reader, now time.Time) (map[string]bool, error) {
	return internalplanner.ReadLanes(r, now)
}
func readMissingItemStates(r *store.Reader, states map[string]string, candidateIDs []string) error {
	return internalplanner.ReadMissingItemStates(r, states, candidateIDs)
}
func readMissingItemStatesAndFindings(r *store.Reader, states map[string]string, findings map[string]bool, candidateIDs []string) error {
	return internalplanner.ReadMissingItemStatesAndFindings(r, states, findings, candidateIDs)
}
func readOpenItems(r *store.Reader, def definition.Definition, extraIDs ...string) ([]itemRow, error) {
	return internalplanner.ReadOpenItems(r, def, extraIDs...)
}
func readItemsByIDs(r *store.Reader, def definition.Definition, ids ...string) ([]itemRow, error) {
	return internalplanner.ReadItemsByIDs(r, def, ids...)
}
func readOpenRunIDs(r *store.Reader, itemIDs []string) ([]string, error) {
	return internalplanner.ReadOpenRunIDs(r, itemIDs)
}
func readReplacesMap(r *store.Reader) (map[string]string, error) {
	return internalplanner.ReadReplacesMap(r)
}
func readRunHistory(r *store.Reader) (runHistory, error) {
	return internalplanner.ReadRunHistory(r)
}
func readRunHistoryForItems(r *store.Reader, itemIDs, runIDs []string) (runHistory, error) {
	return internalplanner.ReadRunHistoryForItems(r, itemIDs, runIDs)
}
func readRunIDs(r *store.Reader, itemID string) ([]string, error) {
	return internalplanner.ReadRunIDs(r, itemID)
}
func resolveReplacedEdges(def definition.Definition, states map[string]string, findings map[string]bool, replaces map[string]string, edges map[string][]itemEdge) map[string][]itemEdge {
	return internalplanner.ResolveReplacedEdges(def, states, findings, replaces, edges)
}
func resolveReplacedTarget(def definition.Definition, states map[string]string, findings map[string]bool, replaces map[string]string, target string) string {
	return internalplanner.ResolveReplacedTarget(def, states, findings, replaces, target)
}
func stamp(at time.Time) string { return internalplanner.Stamp(at) }
func checkHoldRepeatDigest(r *store.Reader, itemID, headSHA string) (string, error) {
	return internalplanner.CheckHoldRepeatDigest(r, itemID, headSHA)
}
func computeAttemptInputs(id string, count int, priors []priorRun, ids []string, byRun map[string]*pendingWork) (int, int) {
	return internalplanner.ComputeAttemptInputs(id, count, priors, ids, byRun)
}
func pickDesigner(latest *lastDesigner, saved []*lastDesigner, req *run.Request) *lastDesigner {
	return internalplanner.PickDesigner(latest, saved, req)
}
func planDefinition(r *store.Reader, tick Pass, pol *Policy, questions QuestionSource, def definition.Definition) ([]record.Envelope, error) {
	return internalplanner.PlanDefinition(r, tick, pol, questions, def)
}
func promoteBlockers(r *store.Reader, items []itemRow, edges map[string][]itemEdge, def definition.Definition) ([]itemRow, error) {
	return internalplanner.PromoteBlockers(r, items, edges, def)
}
func readAllRunIDs(r *store.Reader) (map[string][]string, error) {
	return internalplanner.ReadAllRunIDs(r)
}
func readEdges(r *store.Reader) (map[string][]itemEdge, error) {
	return internalplanner.ReadEdges(r)
}
func readLandedAttemptsForItems(r *store.Reader, itemIDs []string) (map[string]int, error) {
	return internalplanner.ReadLandedAttemptsForItems(r, itemIDs)
}
func heldByDispatchScope(r *store.Reader, itemID string) (string, error) {
	return internalplanner.HeldByDispatchScope(r, itemID)
}

// cutoffByIDLookups counts per-item cutoff re-reads (heldBehindMilestoneCutoffByID). A planning
// pass reads the cutoff once and must not re-read it per pending item; the scale test pins that.
var cutoffByIDLookups atomic.Int64

func heldBehindMilestoneCutoffByID(r *store.Reader, itemID string) (string, error) {
	cutoffByIDLookups.Add(1)
	return internalplanner.HeldBehindMilestoneCutoffByID(r, itemID)
}

// BelowMilestoneCutoffIDs names the items the active milestone cutoff holds behind it (see
// internal/planner.BelowMilestoneCutoffIDs).
func BelowMilestoneCutoffIDs(r *store.Reader) (map[string]bool, bool, error) {
	return internalplanner.BelowMilestoneCutoffIDs(r)
}

// milestoneCutoffHoldFor answers the cutoff hold reason for one planner row (empty when the
// row may run past the cutoff), given whether the row is a milestone member. The drain pass
// reads it from rows already in hand.
func milestoneCutoffHoldFor(cutoff *heavy.MilestoneCutoff, row itemRow, member bool) string {
	return internalplanner.MilestoneCutoffHoldWithMembership(cutoff, row, member)
}
