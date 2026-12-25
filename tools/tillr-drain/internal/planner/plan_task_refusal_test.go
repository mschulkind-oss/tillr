package planner

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
)

// A pre-gate fence refusal with plan-task-invalid is a plan validation finding: the item's
// retry classification is plan-wrong (the plan step runs again), not boundary-scope-escape.
// A real boundary fence refusal keeps its boundary classification.
func TestRetryHoldReasonPlanTaskInvalidFenceIsPlanWrong(t *testing.T) {
	t.Parallel()
	const detail = "plan-task-invalid: docs/design/foo-plan.md:12 (Task s1): task s1 names no criteria"
	planFor := func(detail string) *planner {
		return &planner{
			Latest: map[string]string{"item-a": "run-1"},
			History: runHistory{
				Refusals: map[string]string{"run-1": runhistory.RefusalFence},
				Endings:  map[string]RefusalPayload{"run-1": {Step: runhistory.RefusalFence, Detail: detail}},
			},
		}
	}

	p := planFor(detail)
	if got := p.retryHoldReason("item-a"); got != runhistory.RefusalPlanWrong {
		t.Fatalf("plan-task-invalid fence classified as %q, want %q", got, runhistory.RefusalPlanWrong)
	}
	if got := p.History.Endings["run-1"].Detail; got != detail {
		t.Fatalf("refusal diagnostics = %q, want the original %q", got, detail)
	}

	boundary := planFor("boundary-scope-escape: node build: outside/file.txt")
	if got := boundary.retryHoldReason("item-a"); got != drainmodel.ReasonBoundaryScopeEscape {
		t.Fatalf("boundary fence classified as %q, want %q", got, drainmodel.ReasonBoundaryScopeEscape)
	}
}
