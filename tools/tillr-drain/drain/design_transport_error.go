package drain

import (
	"github.com/mschulkind-oss/tillr-run/run"
)

func isDesignDecision(d Decision) bool {
	return d.BlockConflict != nil || d.Seat == "design"
}

func isDesignWork(w *pendingWork) bool {
	return w != nil && isDesignDecision(w.Decision)
}

// classifyDecisionAttempt and classifyWorkAttempt classify on every seat the way
// ClassifyAttempt does, which already reads a provider-refused last turn as the
// backend's failure. Exit 77 on a skippable command or precondition is an
// answered skip rather than an infrastructure failure.
func classifyDecisionAttempt(d Decision, rec run.Record, log string) AttemptClass {
	if rec.Backend == "command" && rec.State == run.StateExited && rec.ExitCode != nil && *rec.ExitCode == 77 && d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) {
		stage := d.Workflow.Stages[d.NodeIndex]
		if stage.Skippable || stage.Precondition != nil {
			return AttemptAnswered
		}
	}
	return ClassifyAttempt(rec, log)
}

func classifyWorkAttempt(_ *pendingWork, rec run.Record, log string) AttemptClass {
	return ClassifyAttempt(rec, log)
}
