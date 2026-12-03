package holdrules

import (
	"strings"
	"testing"
)

// Every hold names who or what clears it: a mover that is empty or says the cause is
// not recorded leaves a person nothing to act on.
func TestNoRuleLeavesTheMoverUnnamed(t *testing.T) {
	rules := map[string]Rule{"Unknown": Unknown}
	for reason, rule := range Rules {
		rules[reason] = rule
	}
	for reason, rule := range rules {
		if strings.TrimSpace(rule.Mover) == "" || strings.Contains(rule.Mover, "cause not recorded") {
			t.Errorf("%q has mover %q", reason, rule.Mover)
		}
	}
}

func TestRunLinkMissingDetailResolvesToItsRule(t *testing.T) {
	got := For("run-link-missing: run run-x-a1 has no finish record (state running)")
	if got != Rules["run-link-missing"] {
		t.Fatalf("the detailed reason resolves to %+v, want the run-link-missing rule", got)
	}
}

func TestIceboxDetailResolvesToItsRule(t *testing.T) {
	got := For(`icebox: "AutoQA" in docs/tillr/roadmap.md`)
	if got != Rules["icebox"] {
		t.Fatalf("the detailed reason resolves to %+v, want the icebox rule", got)
	}
	if got.Class != "parked" || !strings.HasPrefix(got.Mover, "owner; move ") {
		t.Fatalf("icebox rule = %+v, want class parked and mover owner; move ...", got)
	}
}

func TestRoutineHoldsDoNotNameOperator(t *testing.T) {
	routine := []string{
		"run-link-missing",
		"judge-unreadable",
		"resume-failed",
		"stage-failed",
		"settle-failed",
		"infrastructure-repeat",
		"candidate-record-incomplete",
		"session-lost",
		"boundary-scope-escape",
	}
	for _, reason := range routine {
		rule := For(reason)
		if rule.Class != "waits on work" {
			t.Errorf("%q has class %q, want waits on work", reason, rule.Class)
		}
		if strings.Contains(strings.ToLower(rule.Mover), "operator") {
			t.Errorf("%q mover %q must not name operator", reason, rule.Mover)
		}
	}
}
