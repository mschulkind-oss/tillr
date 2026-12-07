package steps

import (
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/remotesync"
	"github.com/mschulkind-oss/tillr-land/land"
)

// The gate's candidate verdicts and harness error. A recorded stall is the
// distinct exit 6 outcome declared with its retry handling in gate_stall.go.
// GatePassedInherited is the second passing verdict (design §8.2, OQ-GP7): the
// candidate's only failing checks also fail on the trunk tip, each recorded as
// inherited with its output.
const (
	GatePassed          = "pass"
	GatePassedInherited = "pass-inherited"
	GateFailed          = "fail"
	GateErrored         = "error"
)

// InheritedFailure records one check that failed on both the candidate and the trunk tip,
// with the tip commit and output that acquitted the candidate.
type InheritedFailure struct {
	CheckID string `json:"check_id"`
	TipSHA  string `json:"tip_sha,omitempty"`
	LogRef  string `json:"log_ref,omitempty"`
	Output  string `json:"output,omitempty"`
}

// The land outcomes the loop distinguishes. `landed` is the positive decision; `refused`
// is the land step declining to move the trunk, which the loop records as the item's
// verdict; `squash-conflict` is the moved trunk's own outcome and becomes one bounded
// conflict-fix request rather than a failed candidate (design §6: no self-healing in the
// loop, but a conflict is a fact about the moved trunk the next run can resolve).
const (
	LandLanded         = land.ResultLanded
	LandRefused        = land.ResultRefused
	LandSquashConflict = land.ResultSquashConflict
)

// VerdictPassed retires the item's criteria only after the candidate lands.
// An attempt that did not land records a run-level refusal, never an item verdict.
const VerdictPassed = "pass"

// GateOutcome is what the gate step answers: the verdict the gate reached and the gate
// program's own wall time.
//
// The duration is the gate's and nothing else's: the step measures around the program it
// starts, so a slow lane or a slow model cannot enter the number. It is carried out of the
// step rather than timed by the loop because the loop's wall clock around the call would also
// include the step's own store write (the gate judgment), which is the loop's bookkeeping
// and not the gate.
type GateOutcome struct {
	Finish        func(current GateOutcome) error // publish after the named phase, at most once
	StallHeld     bool                            // first-stall transition committed atomically with the judgment
	StalledChecks []gatespans.StallObservation

	// Outcome is GatePassed, GatePassedInherited, GateFailed, GateErrored or GateStalled.
	Outcome string
	// InheritedFailures records the trunk-red checks that acquitted a GatePassedInherited
	// candidate, each with its tip sha and output.
	InheritedFailures []InheritedFailure
	// DurationMS is the gate program's wall time in milliseconds.
	DurationMS int64
	// ErrorDetail is set on a GateErrored answer that no later pass can change: the gate
	// could not start (gate_start_error.go) or refused its own arguments (gate_usage_error.go).
	// It is the hold's reason.
	ErrorDetail string
	// StartError is true when ErrorDetail came from a gate program that could not start
	// (distinct from a gate that started and refused its own arguments).
	StartError bool
	// PreconditionError is true when ErrorDetail came from a deterministic gate
	// precondition refusal (for example, --base not an ancestor of --head) that should
	// hold as candidate-record-mismatch without acquitting the installed gate.
	PreconditionError bool
	// FailingChecks is the check ids the gate recorded as failed. It is the set the
	// trunk-already-red replay re-runs on the base; a gate failure that names none cannot
	// be replayed and takes the ordinary refusal.
	FailingChecks  []string
	ForkConflicts  map[string]remotesync.ForkObservation
	Unfinished     bool // some planned checks could not be judged
	UnansweredFork bool // an INV-2 was unable to reach a verdict
	// SuspectPaths is the candidate's changed paths, the first half of a fixer's fence.
	SuspectPaths []string
	// CheckWatches maps a check id to the read and write paths its plan declared, the
	// second half of a fixer's fence.
	CheckWatches map[string][]string
	// RepairDetail carries an unattributable heavy batch's endpoints into its fixer.
	RepairDetail string
	// CandidateChangedPaths records the candidate's changed paths (base..head) for
	// OQ-GP7 path intersection against failing red checks' declared reads.
	CandidateChangedPaths []string
	// CheckReads maps a check id to its declared `reads` (defaulting to ["."] when
	// undeclared, matching checkfiles.go) for OQ-GP7 path intersection.
	CheckReads map[string][]string
	// CheckLogs maps a failing check id to its log or triage file path so a trunk
	// fixer's brief can keep a copy with its run and show the failing cases.
	CheckLogs map[string]string
}

// FinishJudgment publishes the judgment deferred by Finish, at most once.
func (g *GateOutcome) FinishJudgment() error {
	if g.Finish == nil {
		return nil
	}
	finish := g.Finish
	g.Finish = nil
	return finish(*g)
}

// FinishFailed publishes a deferred judgment as failed.
func (g *GateOutcome) FinishFailed() error {
	g.Outcome = GateFailed
	return g.FinishJudgment()
}
