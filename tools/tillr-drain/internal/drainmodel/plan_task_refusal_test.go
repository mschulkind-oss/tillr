package drainmodel

import "testing"

// A pre-gate fence refusal with plan-task-invalid is a plan validation refusal. It must not
// be classified as boundary-scope-escape, and it must not climb the no-split ladder, even
// after the design seat answered SPLIT-ANSWER: no-split.
func TestPlanTaskInvalidFenceAfterNoSplitIsNotBoundaryScopeEscape(t *testing.T) {
	detail := "plan-task-invalid: docs/design/foo-plan.md:12 (Task s1): task s1 names no criteria"
	if ShouldEscalateNoSplitFence(false, detail) {
		t.Fatal("a plan-task-invalid fence refusal must not escalate to the boundary no-split conflict")
	}
	joined := "plan-wrong: x; plan-task-invalid: docs/design/foo-plan.md:3 (Task s2): bad"
	if !IsPlanTaskInvalidRefusal(joined) {
		t.Fatalf("IsPlanTaskInvalidRefusal(%q) = false, want true", joined)
	}
}

// A real path escape after no-split keeps its boundary classification and escalation.
func TestBoundaryFenceAfterNoSplitStillEscalates(t *testing.T) {
	boundary := "boundary-scope-escape: node build: outside/file.txt"
	if IsPlanTaskInvalidRefusal(boundary) {
		t.Fatal("a boundary refusal is not a plan-task-invalid refusal")
	}
	if !ShouldEscalateNoSplitFence(false, boundary) {
		t.Fatal("a boundary fence refusal must still escalate after no-split")
	}
	if !ShouldEscalateNoSplitFence(false, "") {
		t.Fatal("an empty fence detail still escalates after no-split")
	}
}
