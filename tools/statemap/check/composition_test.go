package check

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
)

const compChild = `machine repair_child
  package repairchild

actor drain trigger=automatic

state queued initial
state landed terminal
state closed terminal

event finish
event abandon

from queued on finish -> landed
  actor drain
from queued on abandon -> closed
  actor drain
`

// compParent is the design's strict admit -> await -> verify shape, with the
// child outcomes landed, closed and timed-out.
const compParent = `machine repair_parent
  package repairparent
  strict

actor drain    trigger=automatic
actor operator trigger=manual

slot fixer machine=repair_child entry=queued outcomes=timed-out deadline=24h

state fault_held initial held role=fault
state awaiting_fixer role=operational awaits=fixer
state verifying role=operational
state failed_settled terminal
state cleared terminal

event admit_fixer
event observe_fixer
event verify_fix

from fault_held on admit_fixer -> awaiting_fixer
  guard     AdmitCommitted
  actor     drain
  admission committed
  spawns    repair_child entry=queued slot=fixer

from fault_held on admit_fixer -> fault_held
  guard     AdmitTransientRefusal
  actor     drain
  admission failed
  bounded   RetryCount max=2 escalate=failed_settled scope=episode

from fault_held on admit_fixer -> failed_settled
  guard     AdmitPolicyRefused
  actor     drain
  admission failed

from awaiting_fixer on observe_fixer -> verifying
  guard     ChildLanded
  actor     drain
  awaits    fixer outcome=landed

from awaiting_fixer on observe_fixer -> failed_settled
  guard     ChildUnprovedOrFailed
  actor     drain
  awaits    fixer outcome=closed,timed-out

from verifying on verify_fix -> cleared
  actor     drain
`

func compileComposed(t *testing.T, parts ...string) []Diagnostic {
	t.Helper()
	var machines []*spec.Machine
	for i, text := range parts {
		m, err := spec.ParseString("m"+string(rune('a'+i))+".sm", text)
		if err != nil {
			t.Fatalf("parse part %d: %v", i, err)
		}
		machines = append(machines, m)
	}
	return CheckComposition(machines)
}

func wantRule(t *testing.T, diags []Diagnostic, rule, substr string) {
	t.Helper()
	for _, d := range diags {
		if d.Rule == rule && strings.Contains(d.Message, substr) {
			return
		}
	}
	t.Fatalf("want %s containing %q, got %v", rule, substr, diags)
}

func TestCompositionPassesDesignShape(t *testing.T) {
	if diags := compileComposed(t, compChild, compParent); len(diags) != 0 {
		t.Fatalf("want no diagnostics, got %v", diags)
	}
}

func TestCompositionRefusesDuplicateMachine(t *testing.T) {
	diags := compileComposed(t, compChild, compChild, compParent)
	wantRule(t, diags, RuleComposition, `duplicate machine "repair_child"`)
}

func TestCompositionRefusesMissingOutcome(t *testing.T) {
	mut := strings.Replace(compParent, "outcome=closed,timed-out", "outcome=timed-out", 1)
	wantRule(t, compileComposed(t, compChild, mut), RuleWinningPath, `outcome "closed"`)
}

func TestCompositionRefusesManualOnlyFallback(t *testing.T) {
	mut := strings.Replace(compParent, `  actor     drain
  awaits    fixer outcome=closed,timed-out`, `  actor     operator
  awaits    fixer outcome=closed,timed-out`, 1)
	wantRule(t, compileComposed(t, compChild, mut), RuleWinningPath, "only manual")
}

func TestCompositionRefusesIndefiniteRefusal(t *testing.T) {
	mut := strings.Replace(compParent, "  bounded   RetryCount max=2 escalate=failed_settled scope=episode", "", 1)
	wantRule(t, compileComposed(t, compChild, mut), RuleDeadlineReset, "indefinite refusal")
}

func TestCompositionRefusesDeadlineResetCycle(t *testing.T) {
	mut := strings.Replace(compParent, "from verifying on verify_fix -> cleared", "from awaiting_fixer on observe_fixer -> fault_held\n  guard ChildRetry\n  actor drain\n  awaits fixer outcome=timed-out\n\nfrom verifying on verify_fix -> cleared", 1)
	mut = strings.Replace(mut, "awaits    fixer outcome=closed,timed-out", "awaits    fixer outcome=closed", 1)
	wantRule(t, compileComposed(t, compChild, mut), RuleDeadlineReset, "deadline-reset cycle")
}
