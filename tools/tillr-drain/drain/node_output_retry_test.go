package drain

import (
	"strings"
	"testing"
)

// A first node-output-missing refusal (a declared output file missing or invalid, or a
// rejected LEFT-UNDONE list) is retried: the item is dispatched to its worker again with
// the refusal's own words in the brief, and nothing is parked or raised.
func TestFirstNodeOutputRefusalIsRetriedWithItsDetail(t *testing.T) {
	f, l := designSeatFixture(t)
	first := mustPlan(t, l)[0]
	const detail = "declared output delivery.json is missing from the outputs directory"
	finishRefused(t, f, l, first, RefusalNodeOutput, detail, "", "")
	d := mustPlan(t, l)[0].decision
	if d.Action != ActionDispatch || d.Reason != ReasonReturned || d.Returned == nil {
		t.Fatalf("node-output-missing was not retried: %+v", d)
	}
	r := *d.Returned
	if r.Cause != RefusalNodeOutput || r.RunID != first.decision.RunRequest.RunID || !strings.Contains(r.Detail, detail) {
		t.Fatalf("the returned ending lost the refusal detail: %+v", r)
	}
	brief := returnedBrief(r)
	for _, want := range []string{detail, "declared output", "LEFT-UNDONE"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("the retry brief lacks %q:\n%s", want, brief)
		}
	}
	if c := itemConflict(t, f); c.ConflictID != "" {
		t.Fatalf("a first node-output refusal raised a conflict: %+v", c)
	}
}

// A repeated node-output-missing refusal is escalated, not parked: the conflict goes to
// the design seat (the owner when no design seat can take it), and the item is held
// with a mover rather than as an unattended in-queue hold.
func TestRepeatedNodeOutputRefusalEscalatesToTheDesignSeat(t *testing.T) {
	f, l := designSeatFixture(t)
	first := mustPlan(t, l)[0]
	finishRefused(t, f, l, first, RefusalNodeOutput, "declared output delivery.json is missing ("+first.decision.RunRequest.RunID+")", "", "")
	second := mustPlan(t, l)[0]
	if second.decision.Reason != ReasonReturned {
		t.Fatalf("the first refusal was not retried: %+v", second.decision)
	}
	finishRefused(t, f, l, second, RefusalNodeOutput, "declared output delivery.json is missing ("+second.decision.RunRequest.RunID+")", "", "")
	c := itemConflict(t, f)
	if c.Status != "raised" || c.WaitingOn != "design" || !strings.HasPrefix(c.Text, IdenticalRepeatPrefix) {
		t.Fatalf("the repeated node-output refusal did not escalate to the design seat: %+v", c)
	}
	d := mustPlan(t, l)[0].decision
	if d.Seat != "design" || d.BlockConflict == nil {
		t.Fatalf("the repeat was not dispatched to the design seat: %+v", d)
	}
}
