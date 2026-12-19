package whyview

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/judgesettle"
	"github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
)

// An idle candidate with no examiner claim and no verdict waits for the gate, and the
// gate scheduler picks it up when nothing else holds its run.
func TestCandidateWaitingForGateWhenUnclaimed(t *testing.T) {
	work := &planner.PendingWork{Candidate: &judgesettle.Candidate{}}
	if got := CandidateWaitingFor(work, planner.Decision{}, ""); got != "waiting for gate" {
		t.Fatalf("CandidateWaitingFor(unclaimed) = %q, want %q", got, "waiting for gate")
	}
}

// A candidate still carrying an examination claim is skipped by both the gate and the
// examiner schedulers, so the idle reason must name that hold instead of claiming the gate
// will pick it up.
func TestCandidateWithStaleExaminationClaimNamesHold(t *testing.T) {
	for name, work := range map[string]*planner.PendingWork{
		"examining": {Candidate: &judgesettle.Candidate{}, Examining: true},
		"examiner":  {Candidate: &judgesettle.Candidate{}, Examiner: &procguard.LoopOwner{}},
	} {
		t.Run(name, func(t *testing.T) {
			for _, mode := range []string{"", "agent"} {
				got := CandidateWaitingFor(work, planner.Decision{}, mode)
				if strings.Contains(got, "waiting for gate") || strings.Contains(got, "waiting for judge") {
					t.Fatalf("judgeMode %q: CandidateWaitingFor = %q, must name the examiner claim hold", mode, got)
				}
				if !strings.Contains(got, "examiner claim") {
					t.Fatalf("judgeMode %q: CandidateWaitingFor = %q, want it to name the examiner claim", mode, got)
				}
			}
		})
	}
}
