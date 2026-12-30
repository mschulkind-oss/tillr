package planner

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/desk"
	"github.com/mschulkind-oss/tillr-drain/internal/diagnosis"
	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-drain/internal/judgesettle"
	"github.com/mschulkind-oss/tillr-drain/internal/mechanic"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	ReasonItemAlreadyTerminal = "item-already-terminal"
	QuickWayFile              = "do-it-now"
	preVerifySizeLimitDetail  = "candidate is over the size limit before verify"
)

type VerdictComparison struct {
	PreviousRunID        string `json:"previous_run_id,omitempty"`
	AllEarlierFixed      bool   `json:"all_earlier_fixed"`
	NewFindingAtNewPlace bool   `json:"new_finding_at_new_place"`
	NewFindingAfterFix   bool   `json:"new_finding_after_fix"`
	FilesDelta           *int64 `json:"files_delta,omitempty"`
	AddedLinesDelta      *int64 `json:"added_lines_delta,omitempty"`
	RepairGrowing        bool   `json:"repair_growing"`
	HasUnexaminedPaths   bool   `json:"has_unexamined_paths"`
}

type RefusalPayload struct {
	WorkerSession              *flowgraph.WorkerSession `json:"worker_session,omitempty"`
	Step                       string                   `json:"step"`
	RefusalCauses              []storelog.RefusalCause  `json:"refusal_causes"`
	Attempt                    int                      `json:"attempt,omitempty"`
	PostLandingAttempt         int                      `json:"post_landing_attempt,omitempty"`
	ConsecutiveRefusalAttempts int                      `json:"consecutive_refusal_attempts,omitempty"`
	// Seat is the seat the refused run was dispatched to, and DispatchReason says why that
	// dispatch happened (a split-call assessment, a conflict answer, or an ordinary build), so
	// an operator can tell a repeated build from a repeated assessment.
	Seat           string   `json:"seat,omitempty"`
	DispatchReason string   `json:"dispatch_reason,omitempty"`
	ItemID         string   `json:"item_id,omitempty"`
	LaneID         string   `json:"lane_id,omitempty"`
	TickID         string   `json:"tick_id,omitempty"`
	RedSHA         string   `json:"red_sha,omitempty"`
	FailingChecks  []string `json:"failing_checks,omitempty"`
	UnmetCriteria  []string `json:"unmet_criteria,omitempty"`
	FixerItem      string   `json:"fixer_item,omitempty"`
	// RepairedChecks names the check IDs a refused fixer item was repairing.
	RepairedChecks     []storelog.RepairedCheck    `json:"repaired_checks,omitempty"`
	DefectItem         string                      `json:"defect_item,omitempty"`
	ConflictPaths      []string                    `json:"conflict_paths,omitempty"`
	FixRunID           string                      `json:"fix_run_id,omitempty"`
	TrunkBefore        string                      `json:"trunk_before,omitempty"`
	RebaseNodeBaseSHA  string                      `json:"rebase_node_base_sha,omitempty"`
	RebaseTrunkSHA     string                      `json:"rebase_trunk_sha,omitempty"`
	Reason             string                      `json:"reason,omitempty"`
	Detail             string                      `json:"detail,omitempty"`
	DesignBaseSHA      string                      `json:"design_base_sha,omitempty"`
	DesignHeadSHA      string                      `json:"design_head_sha,omitempty"`
	BaseSHA            string                      `json:"base_sha,omitempty"`
	HeadSHA            string                      `json:"head_sha,omitempty"`
	Checks             []runhistory.EndingCheck    `json:"checks,omitempty"`
	Evidence           string                      `json:"evidence,omitempty"`
	Restart            bool                        `json:"restart,omitempty"`
	Replan             bool                        `json:"replan,omitempty"`
	OutsideFencePaths  []string                    `json:"outside_fence_paths,omitempty"`
	ScopeEscapes       []string                    `json:"scope_escapes,omitempty"`
	ReadOnlyEscape     bool                        `json:"read_only_escape,omitempty"`
	VerifyFeedback     *judgesettle.VerifyFeedback `json:"verify_feedback,omitempty"`
	CandidateSize      *boundary.CandidateSize     `json:"candidate_size,omitempty"`
	CandidateSizeError string                      `json:"candidate_size_error,omitempty"`
	VerdictComparison  *VerdictComparison          `json:"verdict_comparison,omitempty"`
	Selectors          map[string]string           `json:"selectors,omitempty"`
	MechanicReadings   *mechanic.Readings          `json:"mechanic_readings,omitempty"`
	SplitSignals       []string                    `json:"split_signals,omitempty"`
}

func diagnosisHold(st diagnosis.State, itemID string, in *runhistory.RunInputs, laneIn diagnosis.Inputs, at time.Time, holders map[string]bool) diagnosis.Admission {
	var fields map[string]string
	if in != nil {
		fields = diagnosis.RunFields(in.ItemBlock, in.WorkflowDefinition, in.AllowedPaths, in.BackendPolicy, in.TillrBuild)
	}
	return st.Hold(itemID, diagnosis.Facts{Now: at, Fields: fields, LiveHolders: holders}, diagnosis.ComputeInputsHash(laneIn))
}

func diagnosisProbeCacheFor(storePath, sessionID string) *diagnosis.ProbeCache {
	if storePath == "" {
		return diagnosis.NewProbeCache()
	}
	return diagnosis.CacheFor(storePath + "\x00" + sessionID)
}

var supersededByRetry = map[string]bool{
	holdlifecycle.ReasonGateHarnessError:   true,
	holdlifecycle.ReasonGateStalled:        true,
	holdlifecycle.ReasonInstalledGateFault: true,
	holdlifecycle.ReasonCandidateMismatch:  true,
	holdlifecycle.ReasonLandHarnessError:   true,
	holdlifecycle.ReasonLandRecordMissing:  true,
}

func (p *planner) rules() definition.Definition {
	if p.Definition != nil {
		return *p.Definition
	}
	return docintake.DefaultDefinition()
}

func (p *planner) lands() bool                { return p.rules().Completes == "landing" }
func (p *planner) finished(state string) bool { return docintake.FinishedState(p.rules(), state) }
func (p *planner) finishedFor(kind, state string) bool {
	return lifecycleFor(p.rules(), kind).IsFinished(state)
}

func lifecycleFor(d definition.Definition, kind string) definition.Lifecycle {
	if lc, ok := d.LifecycleFor(kind); ok {
		return lc
	}
	return definition.Lifecycle{
		States:      d.States,
		Ready:       d.Ready,
		Blocked:     d.Blocked,
		Closed:      d.Closed,
		Finished:    d.Finished,
		Transitions: d.Transitions,
	}
}

func isCompanionPlanBodyRef(bodyRef string) bool {
	_, frag, ok := strings.Cut(bodyRef, "#")
	return ok && strings.HasPrefix(frag, "task-")
}

func isCompanionTaskIDForDoc(itemID, designDoc string) bool {
	return designDoc != "" && strings.HasPrefix(itemID, "item-design-") && strings.Contains(itemID, "-task-")
}

func isDesignItemRow(row ItemRow) bool {
	if row.Kind != "" {
		return row.Kind == "design"
	}
	if row.IntakeSource != "" {
		return row.IntakeSource == item.IntakeSourceSyncDesign
	}
	if isCompanionPlanBodyRef(row.BodyRef) {
		return false
	}
	if isCompanionTaskIDForDoc(row.ItemID, row.DesignDoc) {
		return false
	}
	return strings.HasPrefix(row.ItemID, "item-design-")
}

func hasItemsColumn(r *store.Reader, name string) (bool, error) {
	if r == nil {
		return false, nil
	}
	var has bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = ?)`, name).Scan(&has); err != nil {
		return false, err
	}
	return has, nil
}

func hasItemsKindColumn(r *store.Reader) (bool, error) {
	return hasItemsColumn(r, "kind")
}

func definitionWork(d definition.Definition, work *PendingWork) *PendingWork {
	copy := *work
	if !docintake.HoldEnabled(d, drainmodel.ReasonRepairStagingFailed) {
		copy.RepairHold = nil
	}
	if !docintake.HoldEnabled(d, gatespans.ReasonGateStallRerun) {
		copy.GateStall = nil
	}
	if !docintake.HoldEnabled(d, drainmodel.ReasonRedCap) {
		copy.RedCapHold = nil
	}
	if !docintake.HoldEnabled(d, drainmodel.ReasonTrunkPathDirty) {
		copy.DirtyHold = nil
	}
	if !docintake.HoldEnabled(d, fixer.ReasonTrunkRewritten) {
		copy.Gated = false
	}
	return &copy
}

func deskDocument(row ItemRow, _ *settings.Comments) string {
	if item.IsCommentItem(row.ItemID) {
		return row.DesignDoc
	}
	if row.Seat != "design" {
		return ""
	}
	if doc, ok := desk.CleanDeskMarkdownPath(row.DesignDoc); ok {
		return doc
	}
	docs := map[string]bool{}
	for _, allowed := range row.Allowed {
		if strings.HasSuffix(allowed, "/") {
			continue
		}
		if doc, ok := desk.CleanDeskMarkdownPath(allowed); ok {
			docs[doc] = true
		}
	}
	if len(docs) == 1 {
		for doc := range docs {
			return doc
		}
	}
	return ""
}

// commentsMaxRunning caps comment desks at comments.max_running, and never above
// ordinary_lanes: desks share the ordinary pool, so a larger setting cannot start more.
func commentsMaxRunning(c *settings.Comments, ordinaryLanes int) int64 {
	limit := int64(max(ordinaryLanes, 0))
	if c != nil && c.MaxRunning > 0 && c.MaxRunning < limit {
		return c.MaxRunning
	}
	return limit
}

// countDocumentDesks deduplicates live desk lane occupancy with this pass's assignments.
// Callers must not pass Held: a lease can outlive the agent that occupied its pool berth.
func countDocumentDesks(live, assigned map[string]bool) int64 {
	busy := map[string]bool{}
	for lane, isLive := range live {
		if isLive && desk.DocumentDesk(lane) {
			busy[lane] = true
		}
	}
	for lane := range assigned {
		if desk.DocumentDesk(lane) {
			busy[lane] = true
		}
	}
	return int64(len(busy))
}

func ordinaryLaneCount(lanes []string) int {
	n := 0
	for _, lane := range lanes {
		if !strings.HasPrefix(lane, "express-") && !desk.DocumentDesk(lane) {
			n++
		}
	}
	return n
}

func trunkBranchFor(root string) string {
	if root == "" {
		return settings.DefaultTrunkBranch
	}
	s, err := settings.Read(root)
	if err != nil {
		return settings.DefaultTrunkBranch
	}
	return s.TrunkBranch()
}

func fenceEntries(body string) []string {
	entries := []string{}
	for _, line := range strings.Split(body, "\n") {
		if entry := strings.TrimSpace(line); entry != "" {
			entries = append(entries, entry)
		}
	}
	return entries
}

func nodeOutputsDir(root, runID string) string {
	return filepath.Join(drainmodel.RunDir(root, runID), "artifacts")
}

// Registered hooks from drain.
var (
	readBuildStampFn                        func() BuildStamp
	commandRequestFn                        func(flowgraph.WorkflowStage, string, string, string) *run.Request
	designContinuationWorkFn                func(item.Conflict, *PendingWork) *PendingWork
	objectorHeadStaleFn                     func(*item.Conflict) bool
	conflictAnswerSkipsObjectorHeadFn       func(Decision) bool
	returnedBriefFn                         func(ReturnedEnding) string
	isTransientRetryFaultFn                 func(string) bool
	workHasUnfinishedRunFn                  func(*store.Reader, *PendingWork) (bool, error)
	operatorFinishedLandingFn               func(*store.Reader, string) (bool, error)
	terminalSettlementExceptFn              func(*store.Reader, *PendingWork, time.Time, string, string) (Decision, bool, error)
	testFixHeldWaitFn                       func(item.WaitingOn) bool
	candidateHeldWaitFn                     func(item.WaitingOn) bool
	gateNoVerdictExhaustedFn                func(*store.Reader, *judgesettle.Candidate) (bool, error)
	pieceScopeReturnFn                      func(*ReturnedEnding) bool
	readOnlyBoundaryReturnFn                func(*ReturnedEnding) bool
	readPendingVerifyRepeatedUnfixedItemsFn func(*store.Reader, []string) (map[string]VerifyRepeatedUnfixed, error)
	verifyBuildReturnFn                     func(*ReturnedEnding) bool
	verifyNoVerdictReturnFn                 func(*ReturnedEnding) bool
	gateBuildReturnFn                       func(*ReturnedEnding) bool
	conflictBuildReturnFn                   func(*ReturnedEnding) bool
	workerSessionReasonFn                   func(*flowgraph.WorkerSession, *run.Request) string
	buildStageForGateReturnFn               func(*flowgraph.Workflow, int) (*flowgraph.Workflow, int)
	buildStageForConflictReturnFn           func(*flowgraph.Workflow, int) (*flowgraph.Workflow, int)
	selectWorkflowFn                        func(*store.Reader, string, ItemRow, map[string]string, *policyPkg.Policy) (*flowgraph.Workflow, string, string, error)
	selectWorkflowDeferredFn                func(*store.Reader, string, ItemRow, map[string]string, *policyPkg.Policy) func() (*flowgraph.Workflow, string, string, error)
	conflictDesignWorkflowFn                func(string, map[string]string, *policyPkg.Policy) (*flowgraph.Workflow, error)
	evaluatorNodeFn                         func(Decision) bool
	commandNodeHoldFn                       func(*store.Reader, string) (CommandNodeHold, error)
	liveFirstSegmentWorkerFn                func(*store.Reader, *PendingWork, time.Time, map[string]bool) (bool, error)
	liveDrainingWorkerFn                    func(*store.Reader, *PendingWork, time.Time) (bool, error)
	pendingDecisionExceptFn                 func(*store.Reader, *PendingWork, time.Time, *runhistory.RunInputs, *string, *policyPkg.Policy, map[string]bool, int, string, string, bool) (Decision, error)
	liveForksForItemsFn                     func(*store.Reader, time.Time, map[string]*PendingWork, []ItemRow) ([]PlannedFork, error)
	reconstructSplitCallWorkflowFn          func(*store.Reader, item.SplitCall) (*flowgraph.Workflow, string, string)
	reconstructSplitCallWorkerSessionFn     func(*store.Reader, item.SplitCall) *flowgraph.WorkerSession
	workflowHasPlanStageFn                  func(*flowgraph.Workflow) bool
	conflictDecisionFn                      func(*Planner, ItemRow, item.Conflict) Decision
	triageDecisionFn                        func(*Planner, *store.Reader, ItemRow) (Decision, error)
	operatorRetryCandidateFn                func(*Planner, string, string) *RetryCandidate
	retryCandidateFn                        func(*Planner, string, string) *RetryCandidate
	splitCallDecisionFn                     func(*Planner, ItemRow, item.SplitCall) Decision
	repeatedUnfixedDecisionFn               func(*Planner, ItemRow, VerifyRepeatedUnfixed) Decision
	rewriteCallDecisionFn                   func(*Planner, ItemRow, item.RewriteCall, *PendingWork) Decision
	leftUndoneDecisionFn                    func(*Planner, ItemRow, *PendingWork, []item.LeftUndoneEntry) Decision
	needsFilingReadFn                       func(*Planner, ItemRow, string, bool) bool
	filingReadDecisionFn                    func(*Planner, ItemRow) Decision
)

func RegisterReadBuildStamp(fn func() BuildStamp) { readBuildStampFn = fn }
func RegisterCommandRequest(fn func(flowgraph.WorkflowStage, string, string, string) *run.Request) {
	commandRequestFn = fn
}
func RegisterDesignContinuationWork(fn func(item.Conflict, *PendingWork) *PendingWork) {
	designContinuationWorkFn = fn
}
func RegisterObjectorHeadStale(fn func(*item.Conflict) bool) { objectorHeadStaleFn = fn }
func RegisterConflictAnswerSkipsObjectorHead(fn func(Decision) bool) {
	conflictAnswerSkipsObjectorHeadFn = fn
}
func RegisterReturnedBrief(fn func(ReturnedEnding) string) { returnedBriefFn = fn }
func RegisterIsTransientRetryFault(fn func(string) bool)   { isTransientRetryFaultFn = fn }
func RegisterWorkHasUnfinishedRun(fn func(*store.Reader, *PendingWork) (bool, error)) {
	workHasUnfinishedRunFn = fn
}
func RegisterOperatorFinishedLanding(fn func(*store.Reader, string) (bool, error)) {
	operatorFinishedLandingFn = fn
}
func RegisterTerminalSettlementExcept(fn func(*store.Reader, *PendingWork, time.Time, string, string) (Decision, bool, error)) {
	terminalSettlementExceptFn = fn
}
func RegisterTestFixHeldWait(fn func(item.WaitingOn) bool)   { testFixHeldWaitFn = fn }
func RegisterCandidateHeldWait(fn func(item.WaitingOn) bool) { candidateHeldWaitFn = fn }
func RegisterGateNoVerdictExhausted(fn func(*store.Reader, *judgesettle.Candidate) (bool, error)) {
	gateNoVerdictExhaustedFn = fn
}
func RegisterPieceScopeReturn(fn func(*ReturnedEnding) bool) { pieceScopeReturnFn = fn }
func RegisterReadOnlyBoundaryReturn(fn func(*ReturnedEnding) bool) {
	readOnlyBoundaryReturnFn = fn
}
func RegisterReadPendingVerifyRepeatedUnfixedForItems(fn func(*store.Reader, []string) (map[string]VerifyRepeatedUnfixed, error)) {
	readPendingVerifyRepeatedUnfixedItemsFn = fn
}
func RegisterVerifyBuildReturn(fn func(*ReturnedEnding) bool)     { verifyBuildReturnFn = fn }
func RegisterVerifyNoVerdictReturn(fn func(*ReturnedEnding) bool) { verifyNoVerdictReturnFn = fn }
func RegisterGateBuildReturn(fn func(*ReturnedEnding) bool)       { gateBuildReturnFn = fn }
func RegisterConflictBuildReturn(fn func(*ReturnedEnding) bool)   { conflictBuildReturnFn = fn }
func RegisterWorkerSessionReason(fn func(*flowgraph.WorkerSession, *run.Request) string) {
	workerSessionReasonFn = fn
}
func RegisterBuildStageForGateReturn(fn func(*flowgraph.Workflow, int) (*flowgraph.Workflow, int)) {
	buildStageForGateReturnFn = fn
}
func RegisterBuildStageForConflictReturn(fn func(*flowgraph.Workflow, int) (*flowgraph.Workflow, int)) {
	buildStageForConflictReturnFn = fn
}
func RegisterSelectWorkflow(fn func(*store.Reader, string, ItemRow, map[string]string, *policyPkg.Policy) (*flowgraph.Workflow, string, string, error)) {
	selectWorkflowFn = fn
}

// RegisterSelectWorkflowDeferred registers a selection that reads the stored workflow choice
// inside the read transaction and returns a loader to run after the transaction ends.
func RegisterSelectWorkflowDeferred(fn func(*store.Reader, string, ItemRow, map[string]string, *policyPkg.Policy) func() (*flowgraph.Workflow, string, string, error)) {
	selectWorkflowDeferredFn = fn
}
func RegisterConflictDesignWorkflow(fn func(string, map[string]string, *policyPkg.Policy) (*flowgraph.Workflow, error)) {
	conflictDesignWorkflowFn = fn
}
func RegisterEvaluatorNode(fn func(Decision) bool) { evaluatorNodeFn = fn }

type CommandNodeHold struct {
	Reason string
	RunID  string
}

func RegisterCommandNodeHold(fn func(*store.Reader, string) (CommandNodeHold, error)) {
	commandNodeHoldFn = fn
}
func RegisterLiveFirstSegmentWorker(fn func(*store.Reader, *PendingWork, time.Time, map[string]bool) (bool, error)) {
	liveFirstSegmentWorkerFn = fn
}
func RegisterLiveDrainingWorker(fn func(*store.Reader, *PendingWork, time.Time) (bool, error)) {
	liveDrainingWorkerFn = fn
}
func RegisterPendingDecisionExcept(fn func(*store.Reader, *PendingWork, time.Time, *runhistory.RunInputs, *string, *policyPkg.Policy, map[string]bool, int, string, string, bool) (Decision, error)) {
	pendingDecisionExceptFn = fn
}
func RegisterLiveForksForItems(fn func(*store.Reader, time.Time, map[string]*PendingWork, []ItemRow) ([]PlannedFork, error)) {
	liveForksForItemsFn = fn
}
func RegisterReconstructSplitCallWorkflow(fn func(*store.Reader, item.SplitCall) (*flowgraph.Workflow, string, string)) {
	reconstructSplitCallWorkflowFn = fn
}
func RegisterReconstructSplitCallWorkerSession(fn func(*store.Reader, item.SplitCall) *flowgraph.WorkerSession) {
	reconstructSplitCallWorkerSessionFn = fn
}
func RegisterWorkflowHasPlanStage(fn func(*flowgraph.Workflow) bool) {
	workflowHasPlanStageFn = fn
}
func RegisterConflictDecision(fn func(*Planner, ItemRow, item.Conflict) Decision) {
	conflictDecisionFn = fn
}
func RegisterTriageDecision(fn func(*Planner, *store.Reader, ItemRow) (Decision, error)) {
	triageDecisionFn = fn
}
func RegisterOperatorRetryCandidate(fn func(*Planner, string, string) *RetryCandidate) {
	operatorRetryCandidateFn = fn
}
func RegisterRetryCandidate(fn func(*Planner, string, string) *RetryCandidate) {
	retryCandidateFn = fn
}
func RegisterSplitCallDecision(fn func(*Planner, ItemRow, item.SplitCall) Decision) {
	splitCallDecisionFn = fn
}
func RegisterRepeatedUnfixedDecision(fn func(*Planner, ItemRow, VerifyRepeatedUnfixed) Decision) {
	repeatedUnfixedDecisionFn = fn
}
func RegisterRewriteCallDecision(fn func(*Planner, ItemRow, item.RewriteCall, *PendingWork) Decision) {
	rewriteCallDecisionFn = fn
}
func RegisterLeftUndoneDecision(fn func(*Planner, ItemRow, *PendingWork, []item.LeftUndoneEntry) Decision) {
	leftUndoneDecisionFn = fn
}
func RegisterNeedsFilingRead(fn func(*Planner, ItemRow, string, bool) bool) {
	needsFilingReadFn = fn
}
func RegisterFilingReadDecision(fn func(*Planner, ItemRow) Decision) {
	filingReadDecisionFn = fn
}

func ReadBuildStamp() BuildStamp {
	if readBuildStampFn != nil {
		return readBuildStampFn()
	}
	return BuildStamp{}
}
func commandRequest(s flowgraph.WorkflowStage, itemID, laneID, runID string) *run.Request {
	if commandRequestFn != nil {
		return commandRequestFn(s, itemID, laneID, runID)
	}
	return &run.Request{ItemID: itemID, LaneID: laneID, RunID: runID, Backend: "command", Access: s.Access, Command: s.Command}
}
func designContinuationWork(c item.Conflict, work *PendingWork) *PendingWork {
	if designContinuationWorkFn != nil {
		return designContinuationWorkFn(c, work)
	}
	return nil
}
func objectorHeadStale(c *item.Conflict) bool {
	if objectorHeadStaleFn != nil {
		return objectorHeadStaleFn(c)
	}
	return false
}
func conflictAnswerSkipsObjectorHead(d Decision) bool {
	if conflictAnswerSkipsObjectorHeadFn != nil {
		return conflictAnswerSkipsObjectorHeadFn(d)
	}
	return false
}
func returnedBrief(e ReturnedEnding) string {
	if returnedBriefFn != nil {
		return returnedBriefFn(e)
	}
	return ""
}
func isTransientRetryFault(reason string) bool {
	if isTransientRetryFaultFn != nil {
		return isTransientRetryFaultFn(reason)
	}
	return false
}
func workHasUnfinishedRun(r *store.Reader, work *PendingWork) (bool, error) {
	if workHasUnfinishedRunFn != nil {
		return workHasUnfinishedRunFn(r, work)
	}
	return false, nil
}
func operatorFinishedLanding(r *store.Reader, id string) (bool, error) {
	if operatorFinishedLandingFn != nil {
		return operatorFinishedLandingFn(r, id)
	}
	return false, nil
}
func terminalSettlementExcept(r *store.Reader, work *PendingWork, at time.Time, exceptLane, exceptRunID string) (Decision, bool, error) {
	if terminalSettlementExceptFn != nil {
		return terminalSettlementExceptFn(r, work, at, exceptLane, exceptRunID)
	}
	return Decision{}, false, nil
}
func testFixHeldWait(wait item.WaitingOn) bool {
	if testFixHeldWaitFn != nil {
		return testFixHeldWaitFn(wait)
	}
	return false
}
func candidateHeldWait(wait item.WaitingOn) bool {
	if candidateHeldWaitFn != nil {
		return candidateHeldWaitFn(wait)
	}
	return false
}
func gateNoVerdictExhausted(r *store.Reader, candidate *judgesettle.Candidate) (bool, error) {
	if gateNoVerdictExhaustedFn != nil {
		return gateNoVerdictExhaustedFn(r, candidate)
	}
	return false, nil
}
func pieceScopeReturn(e *ReturnedEnding) bool {
	if pieceScopeReturnFn != nil {
		return pieceScopeReturnFn(e)
	}
	return false
}
func readOnlyBoundaryReturn(e *ReturnedEnding) bool {
	if readOnlyBoundaryReturnFn != nil {
		return readOnlyBoundaryReturnFn(e)
	}
	return false
}
func readPendingVerifyRepeatedUnfixedForItems(r *store.Reader, itemIDs []string) (map[string]VerifyRepeatedUnfixed, error) {
	if readPendingVerifyRepeatedUnfixedItemsFn != nil {
		return readPendingVerifyRepeatedUnfixedItemsFn(r, itemIDs)
	}
	return nil, nil
}
func verifyBuildReturn(e *ReturnedEnding) bool {
	if verifyBuildReturnFn != nil {
		return verifyBuildReturnFn(e)
	}
	return false
}
func verifyNoVerdictReturn(e *ReturnedEnding) bool {
	if verifyNoVerdictReturnFn != nil {
		return verifyNoVerdictReturnFn(e)
	}
	return false
}
func gateBuildReturn(e *ReturnedEnding) bool {
	if gateBuildReturnFn != nil {
		return gateBuildReturnFn(e)
	}
	return false
}
func conflictBuildReturn(e *ReturnedEnding) bool {
	if conflictBuildReturnFn != nil {
		return conflictBuildReturnFn(e)
	}
	return false
}
func workerSessionReason(s *flowgraph.WorkerSession, req *run.Request) string {
	if workerSessionReasonFn != nil {
		return workerSessionReasonFn(s, req)
	}
	return ""
}
func buildStageForGateReturn(w *flowgraph.Workflow, currentIndex int) (*flowgraph.Workflow, int) {
	if buildStageForGateReturnFn != nil {
		return buildStageForGateReturnFn(w, currentIndex)
	}
	return w, currentIndex
}
func buildStageForConflictReturn(w *flowgraph.Workflow, currentIndex int) (*flowgraph.Workflow, int) {
	if buildStageForConflictReturnFn != nil {
		return buildStageForConflictReturnFn(w, currentIndex)
	}
	return w, currentIndex
}
func selectWorkflow(r *store.Reader, root string, row ItemRow, defaults map[string]string, pol *policyPkg.Policy) (*flowgraph.Workflow, string, string, error) {
	if selectWorkflowFn != nil {
		return selectWorkflowFn(r, root, row, defaults, pol)
	}
	return nil, "", "", nil
}
func conflictDesignWorkflow(root string, defaults map[string]string, pol *policyPkg.Policy) (*flowgraph.Workflow, error) {
	if conflictDesignWorkflowFn != nil {
		return conflictDesignWorkflowFn(root, defaults, pol)
	}
	return nil, nil
}
func evaluatorNode(d Decision) bool {
	if evaluatorNodeFn != nil {
		return evaluatorNodeFn(d)
	}
	return false
}
func liveFirstSegmentWorker(r *store.Reader, work *PendingWork, at time.Time, faces map[string]bool) (bool, error) {
	if liveFirstSegmentWorkerFn != nil {
		return liveFirstSegmentWorkerFn(r, work, at, faces)
	}
	return false, nil
}
func liveDrainingWorker(r *store.Reader, work *PendingWork, at time.Time) (bool, error) {
	if liveDrainingWorkerFn != nil {
		return liveDrainingWorkerFn(r, work, at)
	}
	return false, nil
}
func pendingDecisionExcept(r *store.Reader, work *PendingWork, at time.Time, inputs *runhistory.RunInputs, template *string, pol *policyPkg.Policy, shut map[string]bool, gates int, exceptLane, exceptRunID string, waiting bool) (Decision, error) {
	if pendingDecisionExceptFn != nil {
		return pendingDecisionExceptFn(r, work, at, inputs, template, pol, shut, gates, exceptLane, exceptRunID, waiting)
	}
	return Decision{}, nil
}
func liveForksForItems(r *store.Reader, at time.Time, works map[string]*PendingWork, items []ItemRow) ([]PlannedFork, error) {
	if liveForksForItemsFn != nil {
		return liveForksForItemsFn(r, at, works, items)
	}
	return nil, nil
}
func reconstructSplitCallWorkflow(r *store.Reader, call item.SplitCall) (*flowgraph.Workflow, string, string) {
	if reconstructSplitCallWorkflowFn != nil {
		return reconstructSplitCallWorkflowFn(r, call)
	}
	return nil, "", ""
}
func reconstructSplitCallWorkerSession(r *store.Reader, call item.SplitCall) *flowgraph.WorkerSession {
	if reconstructSplitCallWorkerSessionFn != nil {
		return reconstructSplitCallWorkerSessionFn(r, call)
	}
	return nil
}
func workflowHasPlanStage(w *flowgraph.Workflow) bool {
	if workflowHasPlanStageFn != nil {
		return workflowHasPlanStageFn(w)
	}
	return false
}
func (p *Planner) conflictDecision(row ItemRow, c item.Conflict) Decision {
	if conflictDecisionFn != nil {
		return conflictDecisionFn(p, row, c)
	}
	return Decision{ItemID: row.ItemID, Action: drainmodel.ActionHold}
}
func (p *Planner) triageDecision(r *store.Reader, row ItemRow) (Decision, error) {
	if triageDecisionFn != nil {
		return triageDecisionFn(p, r, row)
	}
	return Decision{ItemID: row.ItemID, Action: drainmodel.ActionHold}, nil
}
func (p *Planner) operatorRetryCandidate(itemID, runID string) *RetryCandidate {
	if operatorRetryCandidateFn != nil {
		return operatorRetryCandidateFn(p, itemID, runID)
	}
	return nil
}
func (p *Planner) retryCandidate(itemID, runID string) *RetryCandidate {
	if retryCandidateFn != nil {
		return retryCandidateFn(p, itemID, runID)
	}
	return nil
}
func (p *Planner) splitCallDecision(row ItemRow, sc item.SplitCall) Decision {
	if splitCallDecisionFn != nil {
		return splitCallDecisionFn(p, row, sc)
	}
	return Decision{ItemID: row.ItemID, Action: drainmodel.ActionHold}
}
func (p *Planner) repeatedUnfixedDecision(row ItemRow, ru VerifyRepeatedUnfixed) Decision {
	if repeatedUnfixedDecisionFn != nil {
		return repeatedUnfixedDecisionFn(p, row, ru)
	}
	return Decision{ItemID: row.ItemID, Action: drainmodel.ActionHold}
}
func (p *Planner) rewriteCallDecision(row ItemRow, rc item.RewriteCall, work *PendingWork) Decision {
	if rewriteCallDecisionFn != nil {
		return rewriteCallDecisionFn(p, row, rc, work)
	}
	return Decision{ItemID: row.ItemID, Action: drainmodel.ActionHold}
}
func (p *Planner) leftUndoneDecision(row ItemRow, work *PendingWork, entries []item.LeftUndoneEntry) Decision {
	if leftUndoneDecisionFn != nil {
		return leftUndoneDecisionFn(p, row, work, entries)
	}
	return Decision{ItemID: row.ItemID, Action: drainmodel.ActionHold}
}
func (p *Planner) needsFilingRead(row ItemRow, readyState string, depBlocked bool) bool {
	if needsFilingReadFn != nil {
		return needsFilingReadFn(p, row, readyState, depBlocked)
	}
	return false
}
func (p *Planner) filingReadDecision(row ItemRow) Decision {
	if filingReadDecisionFn != nil {
		return filingReadDecisionFn(p, row)
	}
	return Decision{ItemID: row.ItemID, Action: drainmodel.ActionHold}
}
