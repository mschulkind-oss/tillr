package check

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
)

func mustParse(t *testing.T, src string) *spec.Machine {
	t.Helper()
	m, err := spec.ParseString("fixture.sm", src)
	if err != nil {
		t.Fatalf("ParseString failed: %v", err)
	}
	return m
}

func hasRule(res Result, rule, substr string) bool {
	for _, d := range res.Diagnostics {
		if d.Rule == rule && (substr == "" || strings.Contains(d.Message, substr)) {
			return true
		}
	}
	return false
}

func TestValidAlertTriageMachine(t *testing.T) {
	src := `
machine alert_triage

state eligible initial
state claimed wait owner=seat:triage timeout=15m escalate=escalated
state settled terminal
state escalated terminal

event claim
  input  { AlertID string, RunID string }
  output { Slot string }

event finish
  input  { AlertID string, RunID string, ExitCode int, TimedOut bool }
  output { DefectItemID string }

subsystem triage_lifecycle
  from eligible on claim -> claimed
    guard  HasRunnableTriageSeat
    effect ClaimAndStageTriage
    actor  seat:triage
    code   "(*Loop).dispatchAlertTriage in alert_triage.go"

  from claimed on finish -> settled
    guard  EpisodeAlreadySettled
    actor  drain
    code   "(*Loop).finishAlertTriage in alert_triage.go"

  from claimed on finish -> escalated
    guard  RunFailedOrUnrecorded
    effect RecordTriageFailureAndDefect
    actor  whale
    code   "(*Loop).finishAlertTriage in alert_triage.go"
`
	res := Check(mustParse(t, src))
	if !res.OK {
		t.Fatalf("expected valid machine, got diagnostics: %+v", res.Diagnostics)
	}
}

func TestValidSelfLoopWithWitnessAndBounded(t *testing.T) {
	src := `
machine retry_worker

state queued initial
state running wait owner=seat:build timeout=30m escalate=escalated
state done terminal
state escalated terminal

event start
  input { ItemID string }
event step
  input { Attempt int, BaseSHA string }
event complete
  input { ItemID string }

from queued on start -> running
from running on step -> running
  guard  HasNewBaseSHA
  witness "base_sha != prev_base_sha"
from running on step -> running
  guard  TransientRetry
  bounded Attempt max=3 escalate=escalated
from running on complete -> done
`
	res := Check(mustParse(t, src))
	if !res.OK {
		t.Fatalf("expected valid machine, got diagnostics: %+v", res.Diagnostics)
	}
}

func TestDefect1DeadEndUnreachableMissingTarget(t *testing.T) {
	src := `
machine dead_end_demo

state start initial
state stuck
state orphan
state done terminal

event go
event finish

from start on go -> stuck
from start on finish -> nonexistent
`
	res := Check(mustParse(t, src))
	if res.OK {
		t.Fatal("expected errors, got OK")
	}
	if !hasRule(res, RuleDeadEnd, `"stuck"`) {
		t.Errorf("expected SM001 for stuck dead-end, got %+v", res.Diagnostics)
	}
	if !hasRule(res, RuleIntegrity, `"orphan"`) {
		t.Errorf("expected SM005 for unreachable orphan, got %+v", res.Diagnostics)
	}
	if !hasRule(res, RuleIntegrity, `"nonexistent"`) {
		t.Errorf("expected SM005 for undeclared target, got %+v", res.Diagnostics)
	}
}

func TestDefect2UnownedWaitWithoutTimeout(t *testing.T) {
	src := `
machine unowned_wait_demo

state start initial
state waiting wait
state human_waiting human_wait
state done terminal

event enter
event resolve

from start on enter -> waiting
from waiting on resolve -> human_waiting
from human_waiting on resolve -> done
`
	res := Check(mustParse(t, src))
	if res.OK {
		t.Fatal("expected errors, got OK")
	}
	if !hasRule(res, RuleUnownedWait, `wait state "waiting" omits owner`) {
		t.Errorf("expected SM002 for missing owner, got %+v", res.Diagnostics)
	}
	if !hasRule(res, RuleUnownedWait, `wait state "waiting" omits timeout`) {
		t.Errorf("expected SM002 for missing timeout, got %+v", res.Diagnostics)
	}
	if !hasRule(res, RuleUnownedWait, `wait state "waiting" omits escalate`) {
		t.Errorf("expected SM002 for missing escalate, got %+v", res.Diagnostics)
	}
	if !hasRule(res, RuleUnownedWait, `human_wait state "human_waiting" omits owner`) {
		t.Errorf("expected SM002 for human_wait missing owner, got %+v", res.Diagnostics)
	}
}

func TestDefect3MultiHopCycleWithoutWitnessOrBound(t *testing.T) {
	src := `
machine multihop_cycle

state a initial
state b
state c
state done terminal

event step
event finish

from a on step -> b
from b on step -> c
from c on step -> a
from c on finish -> done
`
	res := Check(mustParse(t, src))
	if res.OK {
		t.Fatal("expected SM003 for multi-hop cycle, got OK")
	}
	if !hasRule(res, RuleUnboundedLoop, "multi-hop cycle") {
		t.Errorf("expected SM003 multi-hop cycle diagnostic, got %+v", res.Diagnostics)
	}

	// Adding a progress witness on one edge of the cycle breaks the unbounded loop.
	fixed := strings.Replace(src, "from c on step -> a", "from c on step -> a\n  witness \"iteration_digest_changed\"", 1)
	resFixed := Check(mustParse(t, fixed))
	if !resFixed.OK {
		t.Fatalf("expected witnessed multi-hop cycle to pass, got %+v", resFixed.Diagnostics)
	}
}

func TestDefect4TerminalEscapeAndMissingTerminal(t *testing.T) {
	t.Run("terminal escape", func(t *testing.T) {
		src := `
machine terminal_escape

state start initial
state settled terminal
state escalated terminal

event settle
event fail

from start on settle -> settled
from settled on fail -> escalated
`
		res := Check(mustParse(t, src))
		if !hasRule(res, RuleTerminalDefect, `terminal state "settled" cannot have outgoing transition`) {
			t.Errorf("expected SM004 for terminal escape, got %+v", res.Diagnostics)
		}
	})

	t.Run("missing terminal state", func(t *testing.T) {
		src := `
machine no_terminal

state running initial
event tick

from running on tick -> running
  witness "seq_advanced"
`
		res := Check(mustParse(t, src))
		if !hasRule(res, RuleTerminalDefect, "declares no terminal state") {
			t.Errorf("expected SM004 for missing terminal state, got %+v", res.Diagnostics)
		}
	})
}

// TestReal20261205DrainDefects models all four real 2026-12-05 drain production bugs
// documented in docs/reference/drain-transitions.md Section 8.3 as failing .sm fixtures
// and verifies statemap check rejects each one statically.
func TestReal20261205DrainDefects(t *testing.T) {
	cases := []struct {
		name     string
		wantRule string
		wantSub  string
		src      string
	}{
		{
			name:     "Bug1_sync_design_prepareOwnerQuestion_refusal_loop",
			wantRule: RuleUnboundedLoop,
			wantSub:  `self-loop on state "conflict_awaiting"`,
			src: `
machine bug1_sync_design_owner_question
  rationale:
    2026-12-05 Bug 1: sync-design prepareOwnerQuestion fails DefinitionBlockExists
    and abandons the lane without advancing conflict_awaiting -> conflict_question.

state conflict_awaiting initial
state conflict_question terminal

event design_handoff
  input { ItemID string, BodyRef string }

from conflict_awaiting on design_handoff -> conflict_awaiting
  guard  MissingDefinitionBlockRefusal
  actor  seat:design
  code   "(*Loop).prepareOwnerQuestion in owner_question.go"

from conflict_awaiting on design_handoff -> conflict_question
  guard  DefinitionBlockPresent
  actor  owner
`,
		},
		{
			name:     "Bug2_reopenedAfterRun_retired_StateInProgress_retry_bypass",
			wantRule: RuleUnboundedLoop,
			wantSub:  `self-loop on state "reopened"`,
			src: `
machine bug2_reopened_after_run
  rationale:
    2026-12-05 Bug 2: readItemStateHistory queries retired StateInProgress,
    making mayBeARetry always false so reopened items self-loop without bound.

state reopened initial
state landed terminal

event dispatch_fail
  input { ItemID string }
event land
  input { ItemID string }

from reopened on dispatch_fail -> reopened
  actor  seat:build
  code   "(*planner).mayBeARetry in plan.go"

from reopened on land -> landed
  actor  drain
`,
		},
		{
			name:     "Bug3_reopened_design_frozen_seat_stale_base",
			wantRule: RuleUnboundedLoop,
			wantSub:  `self-loop on state "design_reopened"`,
			src: `
machine bug3_reopened_design_stale_base
  rationale:
    2026-12-05 Bug 3: recordWorkflowSelection preserves frozen stored.graph
    on reopen, replaying the old design seat on a stale base with no witness.

state design_reopened initial
state design_done terminal

event run_design
  input { ItemID string, StoredGraph string }
event approve
  input { ItemID string }

from design_reopened on run_design -> design_reopened
  actor  seat:design
  code   "selectWorkflowFromStored in workflow_defaults.go"

from design_reopened on approve -> design_done
  actor  owner
`,
		},
		{
			name:     "Bug4_triage_failed_alert_settlement_hijack",
			wantRule: RuleTerminalDefect,
			wantSub:  `terminal state "settled" cannot have outgoing transition`,
			src: `
machine bug4_triage_settlement_hijack
  rationale:
    2026-12-05 Bug 4: finishAlertTriage hijacks an already-settled alert
    into escalated/triage-failed on teardown error.

state eligible initial
state claimed wait owner=seat:triage timeout=15m escalate=escalated
state settled terminal
state escalated terminal

event claim
event finish
event teardown_error

from eligible on claim -> claimed
from claimed on finish -> settled
from settled on teardown_error -> escalated
  actor  whale
  code   "(*Loop).finishAlertTriage in alert_triage.go"
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := Check(mustParse(t, tc.src))
			if res.OK {
				t.Fatalf("expected %s to fail statemap check, got OK", tc.name)
			}
			if !hasRule(res, tc.wantRule, tc.wantSub) {
				t.Fatalf("expected %s (%q), got %+v", tc.wantRule, tc.wantSub, res.Diagnostics)
			}
		})
	}
}

func TestCheckStorageSemantics(t *testing.T) {
	t.Run("zero terminal states allowed in storage mode", func(t *testing.T) {
		src := `
machine backend_closure
  storage
    table backend_windows
    id_column backend
    state_column closure_state
    generation_column window_gen

state open initial
state closed initial

event close_window
event reopen_window

from open on close_window -> closed
  witness "window_gen + 1"
from closed on reopen_window -> open
  witness "window_gen + 1"
`
		res := Check(mustParse(t, src))
		if !res.OK {
			t.Fatalf("expected storage spec with zero terminal states to pass, got %+v", res.Diagnostics)
		}
	})

	t.Run("reopen from terminal state allowed in storage mode", func(t *testing.T) {
		src := `
machine run_store
  storage
    table runs
    id_column run_id
    state_column machine_state
    generation_column generation

state running initial
state failed terminal

event fail
event resume

from running on fail -> failed
  witness "generation + 1"
from failed on resume -> running
  witness "generation + 1"
`
		res := Check(mustParse(t, src))
		if !res.OK {
			t.Fatalf("expected storage spec with reopen edge from terminal state to pass, got %+v", res.Diagnostics)
		}
	})

	t.Run("invalid storage identifier rejected with SM005", func(t *testing.T) {
		src := `
machine bad_storage
  storage
    table 123bad
    id_column id
    state_column state
    generation_column gen

state open initial
state done terminal

event finish
from open on finish -> done
`
		res := Check(mustParse(t, src))
		if !hasRule(res, RuleIntegrity, "not a valid SQL identifier") {
			t.Fatalf("expected SM005 for invalid SQL identifier, got %+v", res.Diagnostics)
		}
	})
}

func TestLivenessRules(t *testing.T) {
	base := func() *spec.Machine {
		return &spec.Machine{States: []spec.State{{Name: "start", Initial: true, Kind: spec.StateWait, Owner: "drain", Timeout: "1m", Escalate: "held", Locks: []string{"lane_lock"}}, {Name: "held", Terminal: true, Held: true}}, Events: []spec.Event{{Name: "resolve", Input: []spec.Field{{Name: "Retries", Type: "int"}, {Name: "Reason", Type: "string"}}, ErrorField: "Reason"}}, Errors: []spec.ErrorClass{{Name: "trunk_rewritten", NonRetryable: true, Escalate: "held", Code: "ReasonTrunkRewritten"}}, Transitions: []spec.Transition{{From: "start", To: "held", Event: "resolve", OnError: "trunk_rewritten"}}}
	}
	cases := []struct {
		name, rule string
		mutate     func(*spec.Machine)
		opts       Options
	}{
		{"valid", "", func(*spec.Machine) {}, Options{}},
		{"sink", RuleLiveness, func(m *spec.Machine) {
			m.States[0].Kind = spec.StateNormal
			m.States[0].Locks = nil
			m.Transitions[0].To = "start"
			m.Errors = nil
		}, Options{}},
		{"TILLR-34 ReasonTrunkRewritten lock spin", RuleLockLiveness, func(m *spec.Machine) { m.Transitions[0].To = "start" }, Options{}},
		{"TILLR-34 nonretryable spin", RuleNonRetryable, func(m *spec.Machine) { m.Transitions[0].To = "start" }, Options{}},
		{"counter typing", RuleBoundedRetry, func(m *spec.Machine) {
			m.Transitions[0].Bounded = &spec.BoundedSpec{Counter: "Reason", Max: 3, Escalate: "held"}
		}, Options{}},
		{"missing error handler", RuleNonRetryable, func(m *spec.Machine) { m.Transitions[0].OnError = "" }, Options{}},
		{"prose witness", RuleStrictLiveness, func(m *spec.Machine) {
			m.Transitions = append(m.Transitions, spec.Transition{From: "start", To: "start", Event: "resolve", Witness: "eventually"})
		}, Options{Liveness: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := base()
			tc.mutate(m)
			r := CheckWithOptions(m, tc.opts)
			found := false
			for _, d := range r.Diagnostics {
				if d.Rule == tc.rule {
					found = true
				}
			}
			if tc.rule != "" && !found {
				t.Fatalf("missing %s: %+v", tc.rule, r.Diagnostics)
			}
			if tc.rule == "" && !r.OK {
				t.Fatalf("unexpected: %+v", r.Diagnostics)
			}
		})
	}
}

func TestLivenessGraphCases(t *testing.T) {
	machine := func() *spec.Machine {
		return &spec.Machine{
			States:      []spec.State{{Name: "a", Initial: true}, {Name: "b"}, {Name: "done", Terminal: true}},
			Events:      []spec.Event{{Name: "tick", Input: []spec.Field{{Name: "Count", Type: "int"}}}},
			Transitions: []spec.Transition{{From: "a", To: "b", Event: "tick"}, {From: "b", To: "a", Event: "tick", Witness: "progress"}, {From: "b", To: "done", Event: "tick"}},
		}
	}
	cases := []struct {
		name, rule string
		mutate     func(*spec.Machine)
		opts       Options
		want       bool
	}{
		{"reachable exit", RuleLiveness, func(*spec.Machine) {}, Options{}, false},
		{"closed cycle", RuleLiveness, func(m *spec.Machine) { m.Transitions = m.Transitions[:2] }, Options{}, true},
		{"storage no goals", RuleLiveness, func(m *spec.Machine) {
			m.Storage = &spec.StorageConfig{}
			m.States[2].Terminal = false
			m.Transitions = m.Transitions[:2]
		}, Options{}, false},
		{"storage reclaimable unreachable", RuleLiveness, func(m *spec.Machine) {
			m.Storage = &spec.StorageConfig{}
			m.States[2].Terminal = false
			m.States[2].Reclaimable = true
			m.Transitions = m.Transitions[:2]
		}, Options{}, true},
		{"bounded escalation inside SCC", RuleBoundedRetry, func(m *spec.Machine) {
			m.Transitions[0].Bounded = &spec.BoundedSpec{Counter: "Count", Max: 2, Escalate: "b"}
		}, Options{}, true},
		{"bounded exit", RuleBoundedRetry, func(m *spec.Machine) {
			m.Transitions[0].Bounded = &spec.BoundedSpec{Counter: "Count", Max: 2, Escalate: "done"}
		}, Options{}, false},
		{"storage retry column", RuleBoundedRetry, func(m *spec.Machine) {
			m.Storage = &spec.StorageConfig{RetryColumns: []string{"attempt"}}
			m.Transitions[0].Bounded = &spec.BoundedSpec{Counter: "attempt", Max: 2, Escalate: "done"}
		}, Options{}, false},
		{"structured witness", RuleStrictLiveness, func(m *spec.Machine) { m.States[0].Kind = spec.StateWait; m.Transitions[1].Witness = "Count > prev" }, Options{Liveness: true}, false},
		{"undeclared witness", RuleStrictLiveness, func(m *spec.Machine) { m.States[0].Kind = spec.StateWait; m.Transitions[1].Witness = "Other > prev" }, Options{Liveness: true}, true},
		{"strict disabled", RuleStrictLiveness, func(m *spec.Machine) { m.States[0].Kind = spec.StateWait }, Options{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := machine()
			tc.mutate(m)
			r := CheckWithOptions(m, tc.opts)
			found := false
			for _, d := range r.Diagnostics {
				if d.Rule == tc.rule {
					found = true
				}
			}
			if found != tc.want {
				t.Fatalf("rule %s found=%v diagnostics=%+v", tc.rule, found, r.Diagnostics)
			}
		})
	}
}

func TestLivenessEscalationPaths(t *testing.T) {
	const locked = `machine locks
state a initial wait owner=worker timeout=1m escalate=done locks=lane_lock
state b wait owner=worker timeout=1m escalate=done locks=lane_lock
state done terminal
event tick
  input { Count int }
`
	const fatal = `machine fatal
state a initial
state done terminal
error fatal non_retryable escalate=held_state
event fail
  input { Reason string }
  error_field Reason
event tick
  input { Count int }
from a on fail -> held_state
  on_error fatal
`
	for _, tc := range []struct{ name, src, rule string }{
		{"lock cycle on exhaustion", locked + `from a on tick -> done
  bounded Count max=2 escalate=b
from b on tick -> a
`, RuleLockLiveness},
		{"exhaustion with bounded return", locked + `from a on tick -> done
  bounded Count max=2 escalate=b
from b on tick -> a
  bounded Count max=2 escalate=done
`, RuleLockLiveness},
		{"bounded ordinary cycle releases lock", locked + `from a on tick -> b
  bounded Count max=2 escalate=done
from b on tick -> a
  bounded Count max=2 escalate=done
`, ""},
		{"nonretryable returns through timeout", fatal + `state held_state held wait owner=worker timeout=1m escalate=a
from held_state on tick -> done
`, RuleNonRetryable},
		{"nonretryable returns through exhaustion", fatal + `state held_state held
from held_state on tick -> done
  bounded Count max=2 escalate=a
`, RuleNonRetryable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Check(mustParse(t, tc.src))
			if tc.rule == "" && !r.OK || tc.rule != "" && !hasRule(r, tc.rule, "") {
				t.Fatalf("want %q, got %+v", tc.rule, r.Diagnostics)
			}
		})
	}
}

func TestStrictWitness(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"ordinary loop beside bounded wait cycle", `machine ordinary
state a initial
state b wait owner=worker timeout=1m escalate=done
state done terminal
event update
event tick
  input { Count int }
from a on update -> a
  witness made progress
from a on tick -> b
from b on tick -> a
  bounded Count max=2 escalate=done
`},
		{"unicode field", `machine unicode
state a initial wait owner=worker timeout=1m escalate=done
state done terminal
event tick
  input { Échecs int }
from a on tick -> a
  witness Échecs > prev
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if r := CheckWithOptions(mustParse(t, tc.src), Options{Liveness: true}); !r.OK {
				t.Fatalf("unexpected diagnostics: %+v", r.Diagnostics)
			}
		})
	}
}
