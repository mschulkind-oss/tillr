package holdrules

import (
	"regexp"
	"slices"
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

func TestMigratedHoldHistoryStillResolvesWhyRules(t *testing.T) {
	for _, tc := range []struct {
		reason string
		base   string
	}{
		{"retry-circuit-breaker: 4 failed attempts", "retry-circuit-breaker"},
		{"run-link-missing: run run-x has no finish", "run-link-missing"},
		{"run-unjudged", "run-unjudged"},
		{"repeating-call", "repeating-call"},
		{"stale-base", "stale-base"},
		{"adapter-refused: the adapter rejected the brief", "adapter-refused"},
	} {
		if got := For(tc.reason); got != Rules[tc.base] {
			t.Errorf("For(%q) = %+v, want historical rule %q", tc.reason, got, tc.base)
		}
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

func TestIntakeSourcePausedDetailResolvesToItsRule(t *testing.T) {
	got := For("intake-source-paused: sync-design")
	if got != Rules["intake-source-paused"] {
		t.Fatalf("the detailed reason resolves to %+v, want the intake-source-paused rule", got)
	}
	if got.Class != "parked" || got.HandlerKind != HandlerOwner {
		t.Fatalf("intake-source-paused rule = %+v, want class parked and HandlerOwner", got)
	}
}

func TestPreservedWorkMissingNamesTheWhaleClearFaultRestart(t *testing.T) {
	got := For("preserved-work-missing")
	if got.HandlerKind != HandlerWhale || got.HandlerID != "rung:whale" {
		t.Fatalf("preserved-work-missing handler = %s/%s, want whale/rung:whale", got.HandlerKind, got.HandlerID)
	}
	if !strings.Contains(got.Mover, "tillr-drain clear-fault") || !strings.Contains(got.Mover, "from the item's base") {
		t.Fatalf("preserved-work-missing mover = %q, want clear-fault authorizing restart from the item's base", got.Mover)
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
		bad := map[string]Rule{"dummy-operator-hold": {Class: "needs you", Where: "queue", Mover: mover, HandlerKind: HandlerOwner, HandlerID: "rung:owner:decision", HumanPhrase: "Waiting on operator"}}
		if got := ReservedDecisionProblems(bad, nil); len(got) != 1 {
			t.Fatalf("mover %q without a reserved decision produced %d problems, want 1: %v", mover, len(got), got)
		}
		if got := ReservedDecisionProblems(bad, map[string]string{"dummy-operator-hold": "retry"}); len(got) != 0 {
			t.Fatalf("mover %q with a reserved decision produced %v, want none", mover, got)
		}
	}
	for _, mover := range []string{"the owner", "operators-not", "drain; operator later"} {
		ok := map[string]Rule{"dummy": {Class: "needs you", Where: "queue", Mover: mover, HandlerKind: HandlerOwner, HandlerID: "rung:owner:decision", HumanPhrase: "Waiting on owner"}}
		if got := ReservedDecisionProblems(ok, nil); len(got) != 0 {
			t.Fatalf("mover %q is not the operator but produced %v", mover, got)
		}
	}
}

// Every row names a closed HandlerKind and a non-empty HandlerID shaped for that kind.
func TestEveryRuleCarriesAClosedHandler(t *testing.T) {
	kinds := map[HandlerKind]bool{}
	for _, k := range HandlerKinds {
		kinds[k] = true
	}
	for reason, rule := range Rules {
		if !kinds[rule.HandlerKind] {
			t.Errorf("%s: HandlerKind %q is not in the closed set", reason, rule.HandlerKind)
		}
		if rule.HandlerID == "" {
			t.Errorf("%s: empty HandlerID", reason)
		}
		switch rule.HandlerKind {
		case HandlerDrain:
			if !strings.HasPrefix(rule.HandlerID, "drain:") {
				t.Errorf("%s: drain handler %q lacks the drain: prefix", reason, rule.HandlerID)
			}
		case HandlerWorker, HandlerDesigner:
			if !strings.HasPrefix(rule.HandlerID, "seat:") {
				t.Errorf("%s: seat handler %q lacks the seat: prefix", reason, rule.HandlerID)
			}
		case HandlerWhale:
			if rule.HandlerID != "rung:whale" {
				t.Errorf("%s: whale handler %q, want rung:whale", reason, rule.HandlerID)
			}
		case HandlerOwner:
			if !slices.Contains(OwnerHandlerIDs, rule.HandlerID) {
				t.Errorf("%s: owner handler %q is outside the rung:owner:* allowlist", reason, rule.HandlerID)
			}
		case HandlerHook:
			if !strings.HasPrefix(rule.HandlerID, "hook:") || len(rule.HandlerID) <= len("hook:") {
				t.Errorf("%s: hook handler %q lacks the hook:<name> prefix", reason, rule.HandlerID)
			}
		case HandlerHistory:
			if rule.HandlerID != HandlerRetired {
				t.Errorf("%s: history handler %q, want %q", reason, rule.HandlerID, HandlerRetired)
			}
		}
	}
}

// The handler kinds match the executable-handler table in docs/design/escalation-ladder.md.
func TestHandlerKindCountsMatchTheDesignTable(t *testing.T) {
	counts := map[HandlerKind]int{}
	for _, rule := range Rules {
		counts[rule.HandlerKind]++
	}
	// The design table is supplemented by recorded rows bound to the same ladder.
	// The removed release-stabilization hold no longer contributes an owner reason.
	want := map[HandlerKind]int{HandlerDrain: 76, HandlerWorker: 6, HandlerDesigner: 16, HandlerWhale: 48, HandlerOwner: 28, HandlerHistory: 0}
	for k, n := range want {
		if counts[k] != n {
			t.Errorf("%s rules = %d, want %d", k, counts[k], n)
		}
	}
	if r := Rules["conflict-whale"]; r.HandlerKind != HandlerWhale || r.HandlerID != "rung:whale" {
		t.Errorf("conflict-whale = %+v", r)
	}
	if r := Rules["node-answer-unread"]; r.HandlerKind != HandlerWhale || r.HandlerID != "rung:whale" {
		t.Errorf("node-answer-unread = %+v, want whale / rung:whale", r)
	}
	if r := For("retry-circuit-breaker: 4 failed attempts, 0 tokens in generation"); r.HandlerKind != HandlerWhale || r.HandlerID != "rung:whale" {
		t.Errorf("retry-circuit-breaker = %+v, want whale / rung:whale", r)
	}
}

func TestForResolvesPrefixedConditionReasons(t *testing.T) {
	for _, tc := range []struct {
		reason string
		class  string
		mover  string
	}{
		{"condition-wait: models present", "needs you", "owner"},
		{"condition-wait-probed: models present", "waits on the loop", "drain"},
		{"condition-probe-failed: models present", "needs a cause", "triage"},
	} {
		got := For(tc.reason)
		if got.Class != tc.class || got.Mover != tc.mover {
			t.Errorf("For(%q) = {Class:%q Mover:%q}, want {Class:%q Mover:%q}", tc.reason, got.Class, got.Mover, tc.class, tc.mover)
		}
	}
}

var bannedTier1JargonPattern = regexp.MustCompile(`(?i)\b(pass|dispatch|settling|epistemic_state|unobserved_seam|lane_copy|operator_next)\b`)

func bannedTier1JargonMatches(phrase string) []string {
	return bannedTier1JargonPattern.FindAllString(phrase, -1)
}

func TestEveryRuleHasPlainEnglishHumanPhrase(t *testing.T) {
	rules := map[string]Rule{"Unknown": Unknown}
	for reason, rule := range Rules {
		rules[reason] = rule
	}
	for reason, rule := range rules {
		if strings.TrimSpace(rule.HumanPhrase) == "" {
			t.Errorf("%q has empty HumanPhrase", reason)
		}
		if bad := bannedTier1JargonMatches(rule.HumanPhrase); len(bad) > 0 {
			t.Errorf("%q HumanPhrase %q contains banned Tier 1 jargon: %v", reason, rule.HumanPhrase, bad)
		}
	}
	for _, sample := range []string{
		"Waiting for the next pass",
		"Ready for dispatch",
		"Run is settling now",
		"Unknown epistemic_state",
		"Recorded unobserved_seam",
		"Blocked on lane_copy",
		"Check operator_next",
	} {
		if bad := bannedTier1JargonMatches(sample); len(bad) == 0 {
			t.Errorf("expected banned jargon match in %q, got none", sample)
		}
	}
}

func TestConcurrencyCapsWaitOnWork(t *testing.T) {
	limit := For("agent-limit")
	for _, reason := range []string{"backend-capped", "seat-capped", "work-capped"} {
		rule := For(reason)
		if rule.Class != limit.Class || rule.HandlerKind != limit.HandlerKind || rule.HandlerID != limit.HandlerID || rule.Mover == "" || rule.Mover == limit.Mover {
			t.Errorf("%s rule = %+v, want its own mover in the class of agent-limit", reason, rule)
		}
	}
}
