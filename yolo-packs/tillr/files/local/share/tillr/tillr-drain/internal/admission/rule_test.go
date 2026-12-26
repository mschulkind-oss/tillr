package admission

import "testing"

// TestAdmitsEveryFaultHoldReason: any reason in a *_fault_held state is admitted, including the
// reasons the old list left out and a reason no list names.
func TestAdmitsEveryFaultHoldReason(t *testing.T) {
	reasons := []string{
		"resume-failed", "settle-failed", "complete-item-declined", "infrastructure-repeat",
		"gate-stalled", "gate-harness-error", "installed-gate-fault", "candidate-record-mismatch",
		"land-harness-error", "land-record-missing",
		"verify-triage", "adapter-refused", "stage-failed", "run-release-failed",
		"stale-base", "exec-setup-refused", "preserve-failed", "decision-collision",
		"host-boundary-violation", "trunk-rewritten", "a-reason-added-later",
	}
	for _, reason := range reasons {
		if !Admits(FaultFacts{Reason: reason, ItemID: "item-a", ClearKind: "none"}) {
			t.Errorf("%s is not admitted", reason)
		}
	}
}

// TestAdmitsExcludesWhatItNeverAdmitted: the empty reason, the retry refusals, a fault already
// linked or checked, a non-landing loop and an item-less fault stay unadmitted.
func TestAdmitsExcludesWhatItNeverAdmitted(t *testing.T) {
	cases := map[string]FaultFacts{
		"empty reason":     {Reason: "", ItemID: "item-a"},
		"retry judged":     {Reason: "retry-judged", ItemID: "item-a"},
		"retry unjudged":   {Reason: "retry-unjudged", ItemID: "item-a"},
		"linked to item":   {Reason: "stage-failed", ItemID: "item-a", ClearKind: "item"},
		"check and commit": {Reason: "gate-failed", ItemID: "item-a", ClearKind: "check-and-commit"},
		"non-landing loop": {Reason: "stage-failed", ItemID: "item-a", NonLanding: true},
		"no item":          {Reason: "stage-failed"},
	}
	for name, f := range cases {
		if Admits(f) {
			t.Errorf("%s admitted: %+v", name, f)
		}
	}
}

// TestInfrastructureRepeatIsDeferredAndWaitsForClosedBackend: a repeat is never admitted at raise,
// and waits only while a recorded backend reads closed.
func TestInfrastructureRepeatIsDeferredAndWaitsForClosedBackend(t *testing.T) {
	if !DeferredAtRaise("infrastructure-repeat") || DeferredAtRaise("stage-failed") {
		t.Fatal("only infrastructure-repeat is deferred at raise")
	}
	if !PassWaits("infrastructure-repeat", "fixture", true) {
		t.Error("closed recorded backend must wait")
	}
	if PassWaits("infrastructure-repeat", "fixture", false) {
		t.Error("open backend must not wait")
	}
	if PassWaits("infrastructure-repeat", "", true) {
		t.Error("no recorded backend must not wait: no probe can clear it")
	}
	if PassWaits("stage-failed", "fixture", true) {
		t.Error("only infrastructure-repeat waits on a backend")
	}
}
