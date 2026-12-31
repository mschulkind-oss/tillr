package drainmodel

import (
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/remotesync"
	"github.com/mschulkind-oss/tillr/settings"
)

// Env carries immutable workspace, store, clock, build, and logging capabilities
// for loop-free subsystems.
type Env struct {
	Root             string
	StorePath        string
	LaneRoot         string
	GateResultsStore string
	Now              func() time.Time
	Build            BuildStamp
	Reportf          func(format string, args ...any)
}

// TrunkRef is the repository's default trunk branch.
const TrunkRef = settings.DefaultTrunkBranch

// IsStaticTerminalState reports recognized terminal states independent of the installed definition.
func IsStaticTerminalState(state string) bool {
	switch state {
	case StateLanded, "closed", "resolved", "resolved-elsewhere", "abandoned", "superseded", "removed":
		return true
	}
	return false
}

// ActiveItemStates returns declared states that are not finished, including the
// legacy in-progress state when the definition has not declared it finished.
func ActiveItemStates(states, finishedStates []string) []string {
	finished := make(map[string]bool, len(finishedStates))
	included := make(map[string]bool, len(states))
	for _, state := range finishedStates {
		finished[state] = true
	}
	active := make([]string, 0, len(states)+1)
	for _, state := range states {
		included[state] = true
		if !finished[state] {
			active = append(active, state)
		}
	}
	if !finished[StateInProgress] && !included[StateInProgress] {
		active = append(active, StateInProgress)
	}
	return active
}

// Record kinds and producer metadata spoken by drain.
const (
	PassKind       = "drain.pass"
	DecisionKind   = "drain.decision"
	LoopResultKind = "drain.loop"
	Utility        = "drain"
	Version        = "0.1.0"
)

// Decision actions.
const (
	ActionDispatch = "dispatch"
	ActionRetry    = "retry"
	ActionHold     = "hold"
)

// Planner hold/dispatch reasons defined in schema.go.
const (
	ReasonBackendWindow = "backend-window"
	// ReasonWorkflowSizeBudget holds an item whose expanded workflow exceeds the
	// charter graph_policy.max_expanded_nodes; the owner moves it.
	ReasonWorkflowSizeBudget        = "workflow-size-budget"
	ReasonBackendClosed             = "backend-closed"
	ReasonBackendMissing            = "backend-missing"
	ReasonSeatUnmapped              = "seat-unmapped"
	ReasonSeatContract              = "seat-contract"
	ReasonCommandFault              = "command-fault"
	ReasonReady                     = "ready"
	ReasonBlocked                   = "blocked"
	ReasonOwnerOnlyOwed             = "owner-only-owed"
	ReasonNotReady                  = "not-ready"
	ReasonNotDue                    = "not-due"
	ReasonRunLinkMissing            = "run-link-missing"
	ReasonBoundaryScopeEscape       = "boundary-scope-escape"
	ReasonCandidateNoOp             = "candidate-no-op"
	ReasonRunUnjudged               = "run-unjudged"
	ReasonGateFailed                = "gate-failed"
	ReasonReportMissing             = "report-missing"
	ReasonGateReplay                = "gate-replay"
	ReasonLandRefused               = "land-refused"
	ReasonNoPolicy                  = "no-policy"
	ReasonCharterSyncFailed         = "charter-sync-failed"
	ReasonNoLane                    = "no-lane"
	ReasonAgentLimit                = "agent-limit"
	ReasonBackendCapped             = "backend-capped"
	ReasonSeatCapped                = "seat-capped"
	ReasonWorkCapped                = "work-capped"
	ReasonExclusiveBusy             = "exclusive-busy"
	ReasonExclusiveActive           = "exclusive-active"
	ReasonExclusiveWaiting          = "exclusive-waiting"
	ReasonWorktreeBound             = "worktree-bound"
	ReasonRunLive                   = "run-live"
	ReasonRunReprompted             = "run-reprompted"
	ReasonRunEndingCallFailed       = "run-ending-call-failed"
	ReasonRunCommittedNotEnded      = "run-committed-not-ended"
	ReasonRunLost                   = "run-lost"
	ReasonResumeFailed              = "resume-failed"
	ReasonSessionLost               = "session-lost"
	ReasonCandidateRecordIncomplete = "candidate-record-incomplete"
	ReasonNoFence                   = "no-fence"
	ReasonForkHeld                  = "fork-held"
	ReasonPathHeld                  = "shared-path-held"
	ReasonInfraExhausted            = "run-infra-exhausted"
	ReasonRetry                     = "operator-retry"
	ReasonReturned                  = "returned-with-evidence"
	ReasonRetryJudged               = "retry-judged"
	ReasonRetryUnjudged             = "retry-unjudged"
	ReasonQuestionOpen              = "question-open"
	ReasonConditionWait             = "condition-wait"
	ReasonConditionWaitProbed       = "condition-wait-probed"
	ReasonConditionProbeFailed      = "condition-probe-failed"
	ReasonQuestionBlocked           = "question-blocked"
	ReasonQuestionBlockedExternal   = "question-blocked-external"
	ReasonQuestionsUnknown          = "questions-unknown"
	ReasonDependencyCycle           = "dependency-cycle"
	ReasonDependencyTargetMissing   = "dependency-target-missing"
	ReasonAwaitingReplan            = "awaiting-replan"
	ReasonNeedsCompanionPlanSlice   = "needs-companion-plan-slice"
	ReasonWaitsOnPieces             = "waits-on-pieces"
	ReasonDesignDocMissing          = "design-doc-missing"
	ReasonTrunkBroken               = "trunk-broken"
	ReasonFixerPackageBusy          = "fixer-package-busy"
	ReasonOverBudgetThrottle        = "over-budget-throttle"
	ReasonUnrelatedFailureStop      = "unrelated-failure-stop"
	ReasonItemUnstagleable          = "item-unstagleable"
	ReasonStagingFailed             = "staging-failed"
	ReasonLandRecordMissing         = "land-record-missing"
	ReasonCandidateLost             = "candidate-lost"
	ReasonHeldBehindMilestoneCutoff = "held behind milestone cutoff"
	ReasonIntakeSourcePaused        = "intake-source-paused"
	ReasonRetryCircuitBreaker       = "retry-circuit-breaker"
	ReasonLiveProofOwed             = "live-proof-owed"
	ReasonUpstreamLiveFailed        = "upstream-live-failed"
)

// Item and lane states read by drain.
const (
	StateInQueue    = "in-queue"
	StateBlocked    = "blocked"
	StateInProgress = "in-progress"
	StateLanded     = "landed"
	LaneStateLeased = "leased"
)

// RefusalDeliveryOrder is the refusal step for delivery-order violations.
const RefusalDeliveryOrder = "delivery-order"

// Generated repair item prefixes.
const (
	TrunkFixerPrefix     = "fixer-main-"
	DisabledRepairPrefix = "repair-disabled-"
	FlakyRepairPrefix    = "flaky-"
	RevertItemPrefix     = "revert-main-"
	// DisableItemPrefix is the landing id of the commit that lists the tests a trunk proof
	// disabled; it is the `disable` landing kind (reference docs/reference/trunk-proof-per-test-flaky-judgment.md, D-TPF9).
	DisableItemPrefix = "disable-main-"
	DefectItemPrefix  = "defect-"
	SlowCheckPrefix   = "slow-check-"
	HeavyRepairPrefix = "heavy-repair-"
)

// IsAgentCapacityReason reports whether reason waits for a running agent to finish: a full
// lane or agent pool, or a full backend, seat or work cap.
func IsAgentCapacityReason(reason string) bool {
	switch reason {
	case ReasonAgentLimit, ReasonBackendCapped, ReasonSeatCapped, ReasonWorkCapped:
		return true
	}
	return false
}

// IsTrunkFixer answers whether an item is a trunk fixer.
func IsTrunkFixer(itemID string) bool {
	return strings.HasPrefix(itemID, TrunkFixerPrefix)
}

// IsDisabledRepair answers whether an item is a generated repair item for a disabled test.
func IsDisabledRepair(itemID string) bool {
	return strings.HasPrefix(itemID, DisabledRepairPrefix)
}

// IsFlakyRepairItem answers whether itemID is a generated repair item for a disabled check.
func IsFlakyRepairItem(itemID string) bool {
	return strings.HasPrefix(itemID, FlakyRepairPrefix)
}

// IsSlowCheckItem answers whether itemID is a generated drift maintenance item for a slow check.
func IsSlowCheckItem(itemID string) bool {
	return strings.HasPrefix(itemID, SlowCheckPrefix)
}

// IsHeavyRepairItem answers whether itemID is a best-effort repair item for a decoupled heavy check failure.
func IsHeavyRepairItem(itemID string) bool {
	return strings.HasPrefix(itemID, HeavyRepairPrefix)
}

// IsReleaseStabilizationItem answers whether itemID is a stabilization fix permitted to land during release mode.
func IsReleaseStabilizationItem(itemID string) bool {
	return IsTrunkFixer(itemID) ||
		IsHeavyRepairItem(itemID) ||
		IsDisabledRepair(itemID) ||
		IsFlakyRepairItem(itemID) ||
		IsRemoteSyncItem(itemID) ||
		strings.HasPrefix(itemID, RevertItemPrefix) ||
		strings.HasPrefix(itemID, DisableItemPrefix)
}

// IsRemoteSyncItem reports whether an item is a generated remote-sync repair.
func IsRemoteSyncItem(itemID string) bool {
	return remotesync.IsRemoteSyncItem(itemID)
}

// IsExpressLane reports whether a lane id is an express lane.
func IsExpressLane(id string) bool {
	return strings.HasPrefix(id, "express-")
}

// CodeAuditLane is the detached code-audit session's own lane. It is not work: it takes no
// ordinary, express or mechanic slot, and an exclusive item does not wait for it.
const CodeAuditLane = "triage-code-audit"

// IsPoolLaneName reports whether id has the shape of a pool or desk lane name
// (lane-*, express-*, or desk-*).
func IsPoolLaneName(id string) bool {
	return strings.HasPrefix(id, "lane-") || IsExpressLane(id) || strings.HasPrefix(id, "desk-")
}

// IsRevertItem answers whether a landing's item id is an automatic revert.
func IsRevertItem(itemID string) bool {
	return strings.HasPrefix(itemID, RevertItemPrefix)
}

// IsDisableItem answers whether a landing's item id is the disabling commit of a trunk proof.
func IsDisableItem(itemID string) bool {
	return strings.HasPrefix(itemID, DisableItemPrefix)
}

// IsDefectItem answers whether an item is a generated tooling-defect item.
func IsDefectItem(itemID string) bool {
	return strings.HasPrefix(itemID, DefectItemPrefix)
}

// Hold reasons and stop reasons moved down from drain so that internal/docintake can
// classify them by name.
const (
	ReasonCompleteItemDeclined  = "complete-item-declined"
	ReasonCompleteItemFault     = "complete-item-fault"
	ReasonRunReleaseFailed      = "run-release-failed"
	ReasonConflictDesign        = "conflict-design"
	ReasonConflictOwner         = "conflict-owner"
	ReasonConflictWhale         = "conflict-whale"
	ReasonVerifyRepeatedUnfixed = "repeated-unfixed-criterion"
	ReasonCriteriaUnjudged      = "criteria-unjudged"
	ReasonDeskCapacity          = "waits on a desk"
	ReasonDocumentDeskBusy      = "waits on the document's desk"
	ReasonInfrastructureRepeat  = "infrastructure-repeat"
	// ReasonDiagnosisTicketHeld holds an item whose last run failed until its fingerprint's
	// diagnosis ticket clears (D-FD1); the stored condition is the ticket reference.
	ReasonDiagnosisTicketHeld = "diagnosis-ticket-held"
	// ReasonDiagnosisFleetSuspended refuses a lane under an inputs_hash a T3 fleet trip suspended.
	ReasonDiagnosisFleetSuspended = "diagnosis-fleet-suspended"
	ReasonJudgeBlocked            = "judge-blocked"
	ReasonJudgeCloseRefused       = "judge-defective-close-refused"
	ReasonJudgeDefective          = "judge-defective"
	ReasonJudgeDefectiveMismatch  = "judge-defective-evidence-mismatch"
	ReasonJudgeUnreadable         = "judge-unreadable"
	// ReasonLaneBranchHeld is a lane whose branch another worktree has checked out
	// (refuseBranchHeld).
	ReasonLaneBranchHeld = "lane-branch-held"
	// ReasonLaneChildren holds an idle lane while an ended run's marked processes
	// have working directories inside it.
	ReasonLaneChildren = "lane-run-children-live"
	// ReasonLaneUncommittedWork is a lane whose worktree holds uncommitted or untracked
	// files when a pinned candidate is staged onto it (stagePinnedCandidate), which
	// staging will not overwrite.
	ReasonLaneUncommittedWork = "lane-holds-uncommitted-work"
	// ReasonUntrackedSaveBoundExceeded is an ended item's lane or worktree whose untracked
	// files passed a [preservation] bound: tracked edits are saved, the untracked files are
	// neither hashed nor deleted, and the checkout is held (OQ-EW2, Option A).
	ReasonUntrackedSaveBoundExceeded = "untracked-save-bound-exceeded"
	// ReasonLaneUnlandedChange is a lane whose worktree or branch holds a commit the base
	// does not contain (refuseUnlandedCommit): a candidate nobody landed, which staging
	// will not reset.
	ReasonLaneUnlandedChange = "lane-holds-unlanded-change"
	ReasonObstacleAccess     = "obstacle-access"
	ReasonObstacleDefinition = "obstacle-definition"
	ReasonObstacleOwner      = "obstacle-owner"
	ReasonObstacleSeat       = "obstacle-seat"
	ReasonObstacleTooling    = "obstacle-tooling"
	ReasonObstacleTrunk      = "obstacle-trunk"
	ReasonQuestionRemoved    = "question-removed"
	// ReasonToolingDefect is a hold's reason: the item waits on the defect item named in
	// DeferredBy.
	ReasonToolingDefect = "tooling-defect"
	// ReasonBlockerLandingNotOnTrunk means a proof of the current history cannot
	// contain the blocker's recorded landing, even after following known rewrites.
	ReasonBlockerLandingNotOnTrunk = "blocker-landing-not-on-trunk"
	// ReasonPreserveFailed holds an item whose settled run left work in its lane
	// that the loop could not preserve. The lane is retained as it stands — not reset, and not
	// released for the next staging to clear — and the item waits for the operator, who
	// repairs the cause and clears the fault so the next pass settles the run again.
	ReasonPreserveFailed       = "preserve-failed"
	ReasonPreserveIncomplete   = "preserve-incomplete"
	ReasonPreservedWorkMissing = "preserved-work-missing"
	ReasonPredecessorUnstaged  = "predecessor-unstaged"
	ReasonItemDefinitionFault  = "item-definition-fault"
	ReasonStaleBase            = "stale-base"
	ReasonRedCap               = "red-cap"
	// ReasonRepairStagingFailed means a retained candidate's conflict repair cannot be
	// staged. Only changed definition, policy, template, or executable inputs reopen it.
	ReasonRepairStagingFailed = "conflict-repair-staging-failed"
	// ReasonTrunkPathDirty means the owner's content on the main checkout would conflict with a
	// retained landing, or the checkout is in the middle of a merge, rebase or cherry-pick.
	// Resolving that reopens the landing without dispatching another run; dirt that restores
	// cleanly never holds one.
	ReasonTrunkPathDirty = "trunk-path-dirty"
	// ReasonTrunkUnproved means a finished blocker's landing is not yet contained in
	// refs/tillr/green. The blocker is done; proof of the trunk is what is pending.
	ReasonTrunkUnproved = "trunk-unproved"
	// ReasonTrunkProofPending means a proof node is waiting for a full trunk proof to pass.
	ReasonTrunkProofPending = "trunk-proof-pending"
	// StopGateHarnessError holds an item whose gate could not judge; it is not
	// a verdict against the candidate's code.
	StopGateHarnessError = "gate-harness-error"
	// ReasonInstalledGateFault holds a candidate in a consumer repository when direct
	// execution proves the installed tillr-gate binary at fault and no tillr-gate source
	// exists to file a defect item against.
	ReasonInstalledGateFault = "installed-gate-fault"
	// StopHostBoundaryViolation holds the item whose run wrote outside its boundary.
	// Only explicit fault clearance permits examination again.
	StopHostBoundaryViolation = "host-boundary-violation"
)
