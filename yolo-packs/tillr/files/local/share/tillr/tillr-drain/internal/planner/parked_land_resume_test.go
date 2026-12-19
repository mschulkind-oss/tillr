package planner

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
)

// TestParkedLandResumeKeepsReturnedAttempt pins that resuming a returned run's worker
// session (a parked land call answered) names the resume after the returned run's
// attempt, and that each further resume of that attempt gets a distinct id.
func TestParkedLandResumeKeepsReturnedAttempt(t *testing.T) {
	t.Parallel()
	const item = "item-land"
	returned := drainmodel.AttemptRunID(item, 3)
	first := drainmodel.ResumedRunID(item, returned)
	if got := drainmodel.AttemptFromRunID(item, first); got != 3 {
		t.Fatalf("resumed run %s has attempt %d, want 3", first, got)
	}
	if first == returned || !drainmodel.IsResumedRunID(first) || drainmodel.IsResumedRunID(returned) {
		t.Fatalf("resumed run %s must be distinct from %s and marked as a resume", first, returned)
	}
	second := drainmodel.ResumedRunID(item, first)
	if second == first || drainmodel.AttemptFromRunID(item, second) != 3 {
		t.Fatalf("second resume %s must be distinct from %s and keep attempt 3", second, first)
	}
}

// TestParkedLandResumeDoesNotConsumeAttempt pins that a resumed run's prior does not
// open a new ordinal, with or without node runs: the next attempt after a resume of
// attempt 2 is 3, not 4.
func TestParkedLandResumeDoesNotConsumeAttempt(t *testing.T) {
	t.Parallel()
	const item = "item-land"
	priors := []policyPkg.PriorRun{
		{RunID: drainmodel.AttemptRunID(item, 1)},
		{RunID: drainmodel.AttemptRunID(item, 2)},
		{RunID: drainmodel.ResumedRunID(item, drainmodel.AttemptRunID(item, 2))},
	}
	ids := []string{priors[0].RunID, priors[1].RunID, priors[2].RunID}
	if next, _ := computeAttemptInputs(item, 0, priors, ids, nil); next != 3 {
		t.Fatalf("next attempt after a parked-land resume = %d, want 3", next)
	}
	if n := freshPriorCount(priors); n != 2 {
		t.Fatalf("fresh prior count = %d, want 2", n)
	}
}
