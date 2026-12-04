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

// drainTransitions are the verbs a drain-owned mover may open a clause with. Each is an
// action a loop pass takes by itself (re-dispatch, recovery, backend failover, defect
// filing, or waiting on a recorded condition); none is a person reading something.
var drainTransitions = []string{
	"wait for", "fail over", "record a successful", "file a deduplicated defect item",
	"retry", "restart", "restage", "recover", "rebuild", "reset", "start a fresh", "start fresh", "a non-infrastructure run",
	"re-judge", "probe", "reconcile",
}

// proseOnly are verbs that describe a manual inspection; a drain mover opening a clause
// with one has no transition behind it (the boundary-scope-escape dead end).
var proseOnly = []string{"inspect", "check", "review", "diagnose", "look", "read", "examine", "investigate", "verify", "see "}

// A "drain; ..." mover promises the loop will act. Every clause of it (split on " or ")
// must open with a known executable transition, and none with a manual inspection.
func TestDrainMoversNameAnExecutableTransition(t *testing.T) {
	rules := map[string]Rule{"Unknown": Unknown}
	for reason, rule := range Rules {
		rules[reason] = rule
	}
	checked := 0
	for reason, rule := range rules {
		action, ok := strings.CutPrefix(rule.Mover, "drain; ")
		if !ok {
			continue
		}
		checked++
		for _, clause := range strings.Split(action, " or ") {
			clause = strings.ToLower(strings.TrimSpace(clause))
			for _, bad := range proseOnly {
				if strings.HasPrefix(clause, bad) {
					t.Errorf("%q: drain mover clause %q is a manual inspection with no drain transition", reason, clause)
				}
			}
			known := false
			for _, verb := range drainTransitions {
				if strings.HasPrefix(clause, verb) {
					known = true
				}
			}
			if !known {
				t.Errorf("%q: drain mover clause %q opens with no known drain transition; name the owner or add the transition", reason, clause)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no drain-owned mover was checked")
	}
}

func TestProseOnlyDrainMoverIsRefused(t *testing.T) {
	for _, mover := range []string{"drain; inspect the boundary report", "drain; check the logs or retry"} {
		action, _ := strings.CutPrefix(mover, "drain; ")
		refused := false
		for _, clause := range strings.Split(action, " or ") {
			for _, bad := range proseOnly {
				if strings.HasPrefix(strings.ToLower(clause), bad) {
					refused = true
				}
			}
		}
		if !refused {
			t.Errorf("%q passes the prose-only screen", mover)
		}
	}
}

func TestOperatorMovedRulesDeclareReservedDecision(t *testing.T) {
	if problems := ReservedDecisionProblems(Rules, ReservedDecisions); len(problems) > 0 {
		t.Fatalf("operator-moved hold rules missing reserved decisions:\n%s", strings.Join(problems, "\n"))
	}
	// Negative controls: each operator spelling fails without a declaration, and passes with one.
	for _, mover := range []string{"operator; do something", "the operator: inspect and retry", "Operator"} {
		bad := map[string]Rule{"dummy-operator-hold": {"needs you", "queue", mover}}
		if got := ReservedDecisionProblems(bad, nil); len(got) != 1 {
			t.Fatalf("mover %q without a reserved decision produced %d problems, want 1: %v", mover, len(got), got)
		}
		if got := ReservedDecisionProblems(bad, map[string]string{"dummy-operator-hold": "retry"}); len(got) != 0 {
			t.Fatalf("mover %q with a reserved decision produced %v, want none", mover, got)
		}
	}
	for _, mover := range []string{"the owner", "operators-not", "drain; operator later"} {
		ok := map[string]Rule{"dummy": {"needs you", "queue", mover}}
		if got := ReservedDecisionProblems(ok, nil); len(got) != 0 {
			t.Fatalf("mover %q is not the operator but produced %v", mover, got)
		}
	}
}
