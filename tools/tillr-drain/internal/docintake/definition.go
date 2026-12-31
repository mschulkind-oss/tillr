package docintake

import (
	"strings"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/internal/amendment"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	ReasonDesignUnderComment = "design-under-comment"
	ReasonWorkflowInvalid    = "workflow-invalid"
	ReasonNodeFailed         = "node-failed"
	// ReasonNodeAnswerUnread holds a workflow item at a node recorded blocked whose
	// retained report does not say blocked: its answer was misread, not given
	// (workflow_order.go, unreadAnswerHold). It is written "node-answer-unread: <node>".
	ReasonNodeAnswerUnread   = "node-answer-unread"
	ReasonVantageUnavailable = "Vantage not answering"
	ReasonNodeOutputMissing  = "node-output-missing"
	ReasonReportMissing      = drainmodel.ReasonReportMissing
	ReasonAwaitsRewrite      = "awaits-rewrite"
	ReasonProseCriteriaCount = "prose-criteria-count"
	ReasonIcebox             = "icebox"
)

// LandingHolds is the single classification of holds that belong to Git landing,
// including its gate, conflict repair and retained-candidate checks. A prerequisite
// entry additionally requires that check to be named by the definition.
var LandingHolds = map[string]string{
	drainmodel.ReasonBoundaryScopeEscape: "",
	drainmodel.ReasonGateFailed:          "",
	drainmodel.ReasonGateReplay:          "",
	drainmodel.ReasonLandRefused:         "",
	drainmodel.RefusalDeliveryOrder:      "",
	drainmodel.ReasonNoFence:             definition.PrerequisiteFence,
	drainmodel.ReasonForkHeld:            "",
	drainmodel.ReasonPathHeld:            "",
	drainmodel.ReasonTrunkBroken:         "",
	drainmodel.ReasonFixerPackageBusy:    "",
	drainmodel.ReasonObstacleTrunk:       "",
	drainmodel.ReasonConflictDesign:      "",
	drainmodel.ReasonConflictOwner:       "",
	drainmodel.ReasonConflictWhale:       "",
	drainmodel.ReasonQuestionRemoved:     "",
	drainmodel.ReasonTrunkPathDirty:      definition.PrerequisiteOwnerClean,
	fixer.ReasonTrunkRewritten:           "",
	runhistory.ReasonCandidateMismatch:   "",
	runhistory.ReasonPackSyncFailed:      "",
	runhistory.ReasonLandHarnessError:    "",
	drainmodel.StopGateHarnessError:      "",
	drainmodel.ReasonInstalledGateFault:  "",
	drainmodel.ReasonTrunkUnproved:       "",
	drainmodel.ReasonTrunkProofPending:   "",
	drainmodel.ReasonRedCap:              "",
	runhistory.ReasonLandingReverted:     "",
	runhistory.ReasonLiveRunFailed:       "",
	drainmodel.ReasonRepairStagingFailed: "",
	gatespans.ReasonGateStallRerun:       "",
	gatespans.ReasonGateStalled:          "",
	gatespans.ReasonGateNoVerdict:        "",
	ReasonTriageNoBlock:                  definition.PrerequisiteDesignDocument,
	ReasonAwaitsRewrite:                  definition.PrerequisiteDesignDocument,
	ReasonProseCriteriaCount:             definition.PrerequisiteDesignDocument,

	drainmodel.ReasonBlockerLandingNotOnTrunk: "",
}

// GeneralHolds covers execution, capacity, item readiness and optional design
// checks. These are not landing-specific; the value names an optional prerequisite.
var GeneralHolds = map[string]string{
	drainmodel.ReasonCompleteItemDeclined: "", drainmodel.ReasonCompleteItemFault: "", drainmodel.ReasonRunReleaseFailed: "", drainmodel.ReasonCriteriaUnjudged: "", drainmodel.ReasonCandidateNoOp: "",
	drainmodel.ReasonBackendWindow: "", drainmodel.ReasonBackendClosed: "", drainmodel.ReasonBackendMissing: "", drainmodel.ReasonSeatUnmapped: "", drainmodel.ReasonSeatContract: "", drainmodel.ReasonInfrastructureRepeat: "", drainmodel.ReasonDiagnosisTicketHeld: "", drainmodel.ReasonDiagnosisFleetSuspended: "", drainmodel.ReasonBlocked: "", drainmodel.ReasonNotReady: "", drainmodel.ReasonNotDue: "",
	drainmodel.ReasonWorkflowSizeBudget: "",
	drainmodel.ReasonRunLinkMissing:     "", drainmodel.ReasonRunLost: "", drainmodel.ReasonResumeFailed: "", drainmodel.ReasonSessionLost: "", drainmodel.ReasonCandidateRecordIncomplete: "", drainmodel.ReasonCandidateLost: "", drainmodel.ReasonLandRecordMissing: "", drainmodel.ReasonRunUnjudged: "", drainmodel.ReasonNoPolicy: "", drainmodel.ReasonOwnerOnlyOwed: "",
	drainmodel.ReasonNoLane: "", drainmodel.ReasonOverBudgetThrottle: "", drainmodel.ReasonUnrelatedFailureStop: "", drainmodel.ReasonHeldBehindMilestoneCutoff: "", drainmodel.ReasonIntakeSourcePaused: "", drainmodel.ReasonRetryCircuitBreaker: "", drainmodel.ReasonLiveProofOwed: "", drainmodel.ReasonUpstreamLiveFailed: "", drainmodel.ReasonAgentLimit: "", drainmodel.ReasonBackendCapped: "", drainmodel.ReasonSeatCapped: "", drainmodel.ReasonWorkCapped: "", drainmodel.ReasonExclusiveBusy: "", drainmodel.ReasonExclusiveActive: "", drainmodel.ReasonExclusiveWaiting: "", drainmodel.ReasonWorktreeBound: "", drainmodel.ReasonRunLive: "", drainmodel.ReasonRunReprompted: "", drainmodel.ReasonRunEndingCallFailed: "", drainmodel.ReasonRunCommittedNotEnded: "", drainmodel.ReasonInfraExhausted: "", drainmodel.ReasonCommandFault: "",
	drainmodel.ReasonDeskCapacity: "", drainmodel.ReasonDocumentDeskBusy: "",
	drainmodel.ReasonRetryJudged: "", drainmodel.ReasonRetryUnjudged: "", drainmodel.ReasonToolingDefect: "",
	runhistory.ReasonDecisionCollision: "", runhistory.ReasonSettleFailed: "", runhistory.ReasonAdapterRefused: "", runhistory.ReasonStageFailed: "", runhistory.ReasonRepeatingCall: "",
	drainmodel.ReasonQuestionOpen:            definition.PrerequisiteDesignQuestions,
	drainmodel.ReasonQuestionBlocked:         definition.PrerequisiteDesignQuestions,
	drainmodel.ReasonQuestionBlockedExternal: definition.PrerequisiteDesignQuestions,
	drainmodel.ReasonQuestionsUnknown:        definition.PrerequisiteDesignQuestions,
	drainmodel.ReasonDependencyCycle:         definition.PrerequisiteDesignQuestions,
	drainmodel.ReasonDependencyTargetMissing: definition.PrerequisiteDesignQuestions,
	drainmodel.ReasonAwaitingReplan:          definition.PrerequisiteDesignQuestions,
	drainmodel.ReasonDesignDocMissing:        definition.PrerequisiteDesignDocument,
	ReasonDesignUnderComment:                 definition.PrerequisiteDesignQuestions,
	ReasonVantageUnavailable:                 definition.PrerequisiteDesignQuestions,
	drainmodel.ReasonItemUnstagleable:        "", drainmodel.ReasonStagingFailed: "", runhistory.ReasonDefinitionSyncFailed: "", drainmodel.ReasonCharterSyncFailed: "",
	workflow.ReasonNodeScopeOutsideFence: "",
	drainmodel.ReasonLaneUnlandedChange:  "", drainmodel.ReasonLaneBranchHeld: "", drainmodel.ReasonLaneUncommittedWork: "", drainmodel.ReasonUntrackedSaveBoundExceeded: "", drainmodel.ReasonLaneChildren: "",
	drainmodel.ReasonPreserveFailed: "", drainmodel.ReasonPreserveIncomplete: "", drainmodel.ReasonPreservedWorkMissing: "", procguard.ReasonRunProcessesLive: "",
	drainmodel.ReasonPredecessorUnstaged: "", drainmodel.ReasonItemDefinitionFault: "", drainmodel.ReasonStaleBase: "", runhistory.ReasonStoreReadFailed: "",
	drainmodel.StopHostBoundaryViolation: "",
	ReasonWorkflowInvalid:                "", ReasonNodeFailed: "", ReasonNodeAnswerUnread: "", ReasonNodeOutputMissing: "", ReasonReportMissing: "",
	drainmodel.ReasonJudgeUnreadable: "", runhistory.ReasonEvalFailed: "",
	drainmodel.ReasonJudgeBlocked: "", drainmodel.ReasonJudgeDefective: "",
	drainmodel.ReasonJudgeDefectiveMismatch: "", drainmodel.ReasonJudgeCloseRefused: "",
	drainmodel.ReasonObstacleAccess: "", drainmodel.ReasonObstacleOwner: "", drainmodel.ReasonObstacleTooling: "", drainmodel.ReasonConditionWait: "", drainmodel.ReasonConditionWaitProbed: "", drainmodel.ReasonConditionProbeFailed: "",
	drainmodel.ReasonObstacleSeat: "", drainmodel.ReasonObstacleDefinition: "",
	ReasonIcebox: "", drainmodel.ReasonNeedsCompanionPlanSlice: "", drainmodel.ReasonWaitsOnPieces: "",
	ReasonSplitCallDesign: "", amendment.ReasonRewriteCallDesign: "", amendment.ReasonLeftUndoneDesign: "", amendment.ReasonFilingRead: "", drainmodel.ReasonVerifyRepeatedUnfixed: "", holdlifecycle.ReasonVerifyTriage: "",
}

func HasPrerequisite(d definition.Definition, name string) bool {
	for _, prerequisite := range d.Prerequisites {
		if prerequisite == name {
			return true
		}
	}
	return false
}

func FinishedState(d definition.Definition, state string) bool {
	return d.IsFinished(state)
}

func ClosedState(d definition.Definition, state string) bool {
	if state == "closed" {
		return true
	}
	if len(d.Kinds) == 0 {
		return d.Closed != "" && state == d.Closed
	}
	for name := range d.Kinds {
		if lc, ok := d.LifecycleFor(name); ok && lc.Closed != "" && state == lc.Closed {
			return true
		}
	}
	return d.Closed != "" && state == d.Closed
}

// BlockerSatisfied reports whether a dependency in state (with optional no_change finding)
// satisfies a blocked_by edge. Deliverable outcomes (landed, resolved-elsewhere, or a
// closed item with a verified no_change finding) satisfy the dependency; a manual close
// without a finding does not.
func BlockerSatisfied(d definition.Definition, state string, hasFinding ...bool) bool {
	if !ClosedState(d, state) && FinishedState(d, state) {
		return true
	}
	if ClosedState(d, state) && len(hasFinding) > 0 && hasFinding[0] {
		return true
	}
	return false
}

// EdgeSatisfied reports whether a scheduling edge of kind to a target in state is satisfied.
// Legacy ordering-only ("after") edges are satisfied by any finished state (including closed);
// blocked_by edges require a deliverable outcome (landed, resolved-elsewhere, or closed with
// a verified no_change finding).
func EdgeSatisfied(d definition.Definition, kind, state string, hasFinding ...bool) bool {
	if state == "" {
		return false
	}
	if kind == "replaces" {
		return true
	}
	if kind == item.EdgeKindAfter {
		return FinishedState(d, state)
	}
	return BlockerSatisfied(d, state, hasFinding...)
}

func HoldEnabled(d definition.Definition, reason string) bool {
	name, _, _ := strings.Cut(reason, ":")
	prerequisite, landing := LandingHolds[name]
	if landing && d.Completes != "landing" {
		return false
	}
	if !landing {
		prerequisite = GeneralHolds[name]
	}
	return prerequisite == "" || HasPrerequisite(d, prerequisite)
}

// RequireHold guards durable hold writes in the same transaction as the write.
// An incompatible landing path is a configuration error, not a hold against the item.
func RequireHold(r *store.Reader, reason string) error {
	d, err := definition.ForReader(r)
	if err != nil {
		return err
	}
	if !HoldEnabled(d.Parsed, reason) {
		return drainmodel.Usagef("definition %q does not enable hold %q", d.Name, reason)
	}
	return nil
}

// DefaultDefinition is the embedded default landing definition that direct planner fixtures use
// before a pinned transaction supplies one.
func DefaultDefinition() definition.Definition {
	d, err := definition.GitLean()
	if err != nil {
		panic(err)
	} // The embedded declaration is validated by its package tests.
	return d
}
