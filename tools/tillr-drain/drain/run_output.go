package drain

import "github.com/mschulkind-oss/tillr-drain/internal/steps"

func (s *ProcessSteps) runOutputDir(runID string) string {
	return steps.RunOutputDir(s.Root, s.LaneRoot, runID)
}

// runStreamLocator is a Steps that starts run faces with their streams in per-run files,
// and says where, so a loop in another process domain can judge the face by them.
type runStreamLocator interface {
	runOutputFiles(runID string) []string
}

// runOutputFiles is where Run puts the face's two streams (runStreamLocator).
func (s *ProcessSteps) runOutputFiles(runID string) []string {
	return steps.RunOutputFiles(s.Root, s.LaneRoot, runID)
}
