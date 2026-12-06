package drain

import "github.com/mschulkind-oss/tillr-drain/internal/steps"

// Re-exports from tools/tillr-drain/internal/steps.
const (
	RunStderrFile = steps.RunStderrFile
	RunRecordFile = steps.RunRecordFile

	GatePassed          = steps.GatePassed
	GatePassedInherited = steps.GatePassedInherited
	GateFailed          = steps.GateFailed
	GateErrored         = steps.GateErrored
	LandLanded          = steps.LandLanded
	LandRefused         = steps.LandRefused
	LandSquashConflict  = steps.LandSquashConflict
	VerdictPassed       = steps.VerdictPassed
)

// Type aliases to tools/tillr-drain/internal/steps.
type (
	GateOutcome      = steps.GateOutcome
	InheritedFailure = steps.InheritedFailure
	LandLockEvent    = steps.LandLockEvent
	LandObservation  = steps.LandObservation
	LandOutcome      = steps.LandOutcome
)

func runOutputTail(dir string) (string, error) { return steps.RunOutputTail(dir) }
