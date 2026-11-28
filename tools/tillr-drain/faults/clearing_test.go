package faults

import "testing"

func TestDeclareClearingFactCarriesKindAndCommit(t *testing.T) {
	h := Hold{Reason: "gate-failed", HeadSHA: "abc123"}
	h.DeclareClearingFact()
	if h.ClearKind != "check-and-commit" || h.ClearCommit != "abc123" {
		t.Fatalf("%+v", h)
	}
	n := Hold{Reason: "decision-collision", HeadSHA: "abc123"}
	n.DeclareClearingFact()
	if n.ClearKind != "none" || n.ClearCommit != "" {
		t.Fatalf("%+v", n)
	}
}
