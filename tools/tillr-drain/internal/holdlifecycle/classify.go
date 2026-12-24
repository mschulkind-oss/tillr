package holdlifecycle

// Fault reason constants mirrored from drain/runhistory so holdlifecycle stays
// dependency-free at architecture layer 0 while sharing one canonical vocabulary.
const (
	ReasonResumeFailed         = "resume-failed"
	ReasonSettleFailed         = "settle-failed"
	ReasonInfrastructureRepeat = "infrastructure-repeat"
	ReasonCompleteItemDeclined = "complete-item-declined"

	ReasonGateHarnessError   = "gate-harness-error"
	ReasonGateStalled        = "gate-stalled"
	ReasonInstalledGateFault = "installed-gate-fault"
	ReasonCandidateMismatch  = "candidate-record-mismatch"
	ReasonLandHarnessError   = "land-harness-error"
	ReasonLandRecordMissing  = "land-record-missing"

	ReasonVerifyTriage     = "verify-triage"
	ReasonAdapterRefused   = "adapter-refused"
	ReasonStageFailed      = "stage-failed"
	ReasonRunReleaseFailed = "run-release-failed"
	ReasonStaleBase        = "stale-base"

	ActionRetry = "retry"
	ActionHold  = "hold"

	ReasonRetry         = "operator-retry"
	ReasonAgentLimit    = "agent-limit"
	ReasonBackendCapped = "backend-capped"
	ReasonSeatCapped    = "seat-capped"
	ReasonWorkCapped    = "work-capped"
	ReasonNoLane        = "no-lane"
	ReasonRetryJudged   = "retry-judged"
	ReasonRetryUnjudged = "retry-unjudged"
)

// AllStates lists every declared state in hold-lifecycle.sm.
var AllStates = []State{
	StateUnheld,
	StateTransientFaultHeld,
	StateCandidateFaultHeld,
	StateTriageFaultHeld,
	StateStaleBaseFaultHeld,
	StateStaleBaseRestage,
	StateNonRetryableFaultHeld,
	StateRetryAuthorized,
	StateRetryRefused,
	StateCleared,
}

// IsTransientRetryFault reports whether reason is a transient fault hold that
// an active drain.retry authorization on the failed run supersedes.
func IsTransientRetryFault(reason string) bool {
	switch reason {
	case ReasonResumeFailed, ReasonSettleFailed, ReasonInfrastructureRepeat, ReasonCompleteItemDeclined:
		return true
	default:
		return false
	}
}

// IsCandidateFault reports whether reason is a candidate-level fault hold
// under which clearing the fault alone re-examines the same candidate, so an
// operator retry supersedes the candidate instead.
func IsCandidateFault(reason string) bool {
	switch reason {
	case ReasonGateHarnessError,
		ReasonGateStalled,
		ReasonInstalledGateFault,
		ReasonCandidateMismatch,
		ReasonLandHarnessError,
		ReasonLandRecordMissing:
		return true
	default:
		return false
	}
}

// IsTriageFault reports whether reason is a triage/stage fault hold clearable
// by operator retry or regate when its preconditions hold.
func IsTriageFault(reason string) bool {
	switch reason {
	case ReasonVerifyTriage, ReasonAdapterRefused, ReasonStageFailed, ReasonRunReleaseFailed:
		return true
	default:
		return false
	}
}

// IsStaleBaseFault reports whether reason is the preserved stale-base hold.
func IsStaleBaseFault(reason string) bool {
	return reason == ReasonStaleBase
}

// ClassifyFaultState maps an item fault or derived retry refusal to its lifecycle
// state. Retry refusals come from the retry authorization and run outcome, not
// from a persisted item-fault hold.
func ClassifyFaultState(reason string) State {
	switch reason {
	case "":
		return StateUnheld
	case ReasonRetryJudged, ReasonRetryUnjudged:
		return StateRetryRefused
	}
	if IsTransientRetryFault(reason) {
		return StateTransientFaultHeld
	}
	if IsCandidateFault(reason) {
		return StateCandidateFaultHeld
	}
	if IsTriageFault(reason) {
		return StateTriageFaultHeld
	}
	if IsStaleBaseFault(reason) {
		return StateStaleBaseFaultHeld
	}
	return StateNonRetryableFaultHeld
}
