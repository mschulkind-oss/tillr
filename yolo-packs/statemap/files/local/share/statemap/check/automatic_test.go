package check

import (
	"strings"
	"testing"
)

// faultBase is a router whose one fault state, parked, has no exit yet. Each
// case appends the transitions that give parked its exit, or withholds them.
const faultBase = `machine parked_work

actor drain    trigger=automatic
actor operator trigger=manual

state start initial role=operational
state parked held role=fault
state done terminal

event begin
event unpark
event settle
event retire
event poll
event retry
event admit

from start on begin -> parked
  actor drain
`

// admitCommitted is the first half of an investigation admission.
const admitCommitted = `
state investigating role=operational

from parked on admit -> investigating
  guard  InvestigationCommitted
  actor  drain
  admission committed

from investigating on settle -> done
  actor drain
`

// admitFailed is the self-loop that never counts as progress.
const admitFailed = `
from parked on admit -> parked
  guard   InvestigationNotCommitted
  actor   drain
  admission failed
  witness "admission_retried_next_pass"
`

// automaticRecoveryRules are the rules this table exercises.
var automaticRecoveryRules = map[string]bool{RuleDeclarations: true, RuleFaultRecovery: true, RuleClosedCycle: true}

func TestAutomaticRecovery(t *testing.T) {
	autoExit := "\nfrom parked on settle -> done\n  actor drain\n"
	cases := []struct {
		name   string
		src    string
		rule   string // empty: the spec must raise no SM011-SM013 finding
		substr string
	}{
		{
			name:   "manual-only escape fails",
			src:    faultBase + "\nfrom parked on unpark -> done\n  actor operator\n",
			rule:   RuleFaultRecovery,
			substr: "only manual exits",
		},
		{
			name: "manual escape beside an automatic exit passes",
			src:  faultBase + "\nfrom parked on unpark -> done\n  actor operator\n" + autoExit,
		},
		{
			name:   "shutdown-only escape fails",
			src:    faultBase + "\nfrom parked on retire -> done\n  actor drain\n  trigger shutdown\n",
			rule:   RuleFaultRecovery,
			substr: "only shutdown exits",
		},
		{
			name: "shutdown escape beside an automatic exit passes",
			src:  faultBase + "\nfrom parked on retire -> done\n  actor drain\n  trigger shutdown\n" + autoExit,
		},
		{
			name:   "self-loop only fails",
			src:    faultBase + "\nfrom parked on poll -> parked\n  actor drain\n  witness \"polls > prev\"\n",
			rule:   RuleFaultRecovery,
			substr: "only self-loops",
		},
		{
			name: "self-loop beside an automatic exit passes",
			src:  faultBase + "\nfrom parked on poll -> parked\n  actor drain\n  witness \"polls > prev\"\n" + autoExit,
		},
		{
			name:   "conditional retry without fallback fails",
			src:    faultBase + "\nfrom parked on retry -> done\n  actor drain\n  guard Ready\n",
			rule:   RuleFaultRecovery,
			substr: "conditional retry without fallback",
		},
		{
			name: "conditional retry with an unguarded fallback passes",
			src:  faultBase + "\nfrom parked on retry -> done\n  actor drain\n  guard Ready\n" + autoExit,
		},
		{
			name:   "committed admission without failed partner fails",
			src:    faultBase + admitCommitted,
			rule:   RuleFaultRecovery,
			substr: "admission with no failed partner",
		},
		{
			name: "committed admission with failed partner passes",
			src:  faultBase + admitCommitted + admitFailed,
		},
		{
			name:   "failed admission without committed partner fails",
			src:    faultBase + admitFailed,
			rule:   RuleDeclarations,
			substr: "has no committed partner",
		},
		{
			name:   "multi-state automatic cycle fails",
			src:    closedCycleMachine(false),
			rule:   RuleClosedCycle,
			substr: "ping, pong",
		},
		{
			name: "multi-state automatic cycle with an exit passes",
			src:  closedCycleMachine(true),
		},
		{
			name:   "unmapped actor fails",
			src:    faultBase + "\nfrom parked on settle -> done\n  actor seat:triage\n",
			rule:   RuleDeclarations,
			substr: "not mapped by an actor line",
		},
		{
			name:   "held state without a role fails",
			src:    strings.Replace(faultBase, "state parked held role=fault", "state parked held", 1) + autoExit,
			rule:   RuleDeclarations,
			substr: "must name its role",
		},
		{
			name:   "idle on a held state fails",
			src:    strings.Replace(faultBase, "role=fault", "role=idle", 1) + autoExit,
			rule:   RuleDeclarations,
			substr: "cannot be held",
		},
		{
			name: "seat family pattern maps seat actors and passes",
			src:  strings.Replace(faultBase, "actor operator", "actor seat:* trigger=automatic\nactor operator", 1) + "\nfrom parked on settle -> done\n  actor seat:triage\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := CheckWithOptions(mustParse(t, tc.src), Options{Liveness: true})
			if tc.rule == "" {
				for _, d := range res.Diagnostics {
					if automaticRecoveryRules[d.Rule] {
						t.Errorf("unexpected %s: %s", d.Rule, d)
					}
				}
				return
			}
			if !hasRule(res, tc.rule, tc.substr) {
				t.Errorf("want %s containing %q, got %v", tc.rule, tc.substr, res.Diagnostics)
			}
		})
	}
}

// closedCycleMachine has an operational ping and pong that only lead to each
// other, unless exit is true, when pong also settles to done automatically.
func closedCycleMachine(exit bool) string {
	src := `machine closed_loop

actor drain trigger=automatic

state start initial role=operational
state ping role=operational
state pong role=operational
state done terminal

event go
event hop
event back
event settle

from start on go -> ping
  actor drain

from ping on hop -> pong
  actor drain
  witness "hops > prev"

from pong on back -> ping
  actor drain
  witness "backs > prev"
`
	if exit {
		src += "\nfrom pong on settle -> done\n  actor drain\n"
	}
	return src
}
