package dst

import (
	"context"
	"reflect"
	"testing"
)

func reductionCase(actions []Action, faults []string) Case {
	return Case{
		Schema: 1, FixtureVersion: 1, ID: "reduction-original",
		Scenario: "reduction", Scope: "controlled", Inputs: []string{"schedule"},
		Actors: []string{"loop", "replacement"}, Faults: faults,
		MaxSteps: 8, RecoveryRounds: 1, Actions: actions,
		Checks: []string{"lease"}, Goals: []Goal{{Item: "item-a", State: "landed"}},
	}
}

func TestReduceCaseKeepsFailureAndSimplifies(t *testing.T) {
	original := reductionCase([]Action{
		{Actor: "loop", Op: "keep", Arg: "lane-a"},
		{Actor: "loop", Op: "essential", Arg: "lane-a"},
		{Actor: "replacement", Op: "optional", Round: 1},
	}, []string{"noise"})

	reduced, ok := ReduceCase(original, func(c Case) Result {
		for _, act := range c.Actions {
			if act.Op == "essential" {
				return Result{Case: c, Outcome: "safety", Code: "lease", Reason: "wrong owner", Turn: 1}
			}
		}
		return Result{Case: c, Outcome: "pass"}
	})
	if !ok {
		t.Fatal("expected a reproducible reduction")
	}
	if len(reduced.Actions) != 1 || reduced.Actions[0].Op != "essential" {
		t.Fatalf("actions not reduced: %+v", reduced.Actions)
	}
	if reduced.Actions[0].Arg != "" {
		t.Fatalf("argument not simplified: %+v", reduced.Actions[0])
	}
	if len(reduced.Faults) != 0 {
		t.Fatalf("optional faults not removed: %+v", reduced.Faults)
	}
	if err := verifyCase(reduced); err != nil {
		t.Fatalf("reduced case is not resolved: %v", err)
	}
}

func TestReduceCaseRejectsShortcutAndRemovedPrerequisite(t *testing.T) {
	t.Run("shortcut to another failure", func(t *testing.T) {
		original := reductionCase([]Action{
			{Actor: "loop", Op: "keep"},
			{Actor: "loop", Op: "essential"},
		}, nil)
		reduced, ok := ReduceCase(original, func(c Case) Result {
			if len(c.Actions) == 1 {
				return Result{Case: c, Outcome: "safety", Code: "lease", Reason: "different failure", Turn: 1}
			}
			return Result{Case: c, Outcome: "safety", Code: "lease", Reason: "wrong owner", Turn: 2}
		})
		if !ok || len(reduced.Actions) != 2 {
			t.Fatalf("shortcut accepted: ok=%v case=%+v", ok, reduced)
		}
	})

	t.Run("removed prerequisite", func(t *testing.T) {
		original := reductionCase([]Action{
			{Actor: "loop", Op: "essential"},
		}, []string{"prerequisite"})
		reduced, ok := ReduceCase(original, func(c Case) Result {
			if len(c.Faults) == 1 && c.Faults[0] == "prerequisite" {
				return Result{Case: c, Outcome: "safety", Code: "lease", Reason: "wrong owner", Turn: 1}
			}
			return Result{Case: c, Outcome: "pass"}
		})
		if !ok {
			t.Fatal("original reproduction must be retained")
		}
		if len(reduced.Faults) != 1 || reduced.Faults[0] != "prerequisite" {
			t.Fatalf("removed required fault: %+v", reduced.Faults)
		}
	})
}

func TestReduceCaseRequiresStableReplay(t *testing.T) {
	original := reductionCase([]Action{{Actor: "loop", Op: "essential"}}, nil)
	calls := 0
	_, ok := ReduceCase(original, func(c Case) Result {
		calls++
		if calls%2 == 1 {
			return Result{Case: c, Outcome: "safety", Code: "lease", Reason: "wrong owner", Turn: 1}
		}
		return Result{Case: c, Outcome: "pass"}
	})
	if ok {
		t.Fatal("unstable replay accepted")
	}
}

type reductionAdapter struct {
	run string
	seq int64
}

func (a *reductionAdapter) Start(context.Context) (Observation, error) {
	return Observation{Barrier: "start", Plan: Plan{Run: a.run}}, nil
}

func (a *reductionAdapter) Step(_ context.Context, action Action) (Observation, error) {
	a.seq++
	owner := a.run
	return Observation{
		Barrier: action.Op,
		Plan:    Plan{Run: a.run},
		Snapshot: Snapshot{
			Events: []Event{{Seq: a.seq, Kind: action.Op, ObjectType: "run", Object: a.run}},
			Lanes:  []Lane{{ID: "lane-a", Found: true, Owner: &owner}},
		},
	}, nil
}

func reductionReplay(c Case) Result {
	adapter := &reductionAdapter{run: c.ID + "-raw-run"}
	return Replay(context.Background(), c, adapter,
		func(Observation) []Action {
			var enabled []Action
			for _, action := range c.Actions {
				enabled = append(enabled, action)
			}
			return enabled
		},
		func(_ Case, turns []Turn) []Finding {
			last := turns[len(turns)-1]
			if last.Action.Op == "essential" {
				return []Finding{{Code: "lease", Outcome: "safety", Reason: "wrong owner"}}
			}
			return []Finding{{Code: "lease", Outcome: "pass"}}
		})
}

func TestReduceCaseUsesRealReplayForPrefixDeletion(t *testing.T) {
	original := reductionCase([]Action{
		{Actor: "loop", Op: "prepare"},
		{Actor: "replacement", Op: "essential"},
	}, nil)

	reduced, ok := ReduceCase(original, reductionReplay)
	if !ok {
		t.Fatal("real replay did not reproduce")
	}
	if len(reduced.Actions) != 1 || reduced.Actions[0].Op != "essential" {
		t.Fatalf("prefix not removed: %+v", reduced.Actions)
	}
	if err := verifyCase(reduced); err != nil {
		t.Fatalf("reduced case is not resolved: %v", err)
	}
}

func TestReduceCaseRecomputesRounds(t *testing.T) {
	original := reductionCase([]Action{
		{Actor: "loop", Op: "fault", Round: 0},
		{Actor: "loop", Op: "prepare", Round: 2},
		{Actor: "replacement", Op: "essential", Round: 4},
	}, nil)
	original.RecoveryRounds = 4

	reduced, ok := ReduceCase(original, func(c Case) Result {
		for _, action := range c.Actions {
			if action.Op == "fault" {
				return reductionReplay(c)
			}
		}
		return Result{Case: c, Outcome: "pass"}
	})
	if !ok || len(reduced.Actions) != 2 {
		t.Fatalf("round compaction did not retain the failure: ok=%v actions=%+v", ok, reduced.Actions)
	}
	if reduced.Actions[0].Round != 0 || reduced.Actions[1].Round != 1 {
		t.Fatalf("rounds not compacted: %+v", reduced.Actions)
	}
	if err := verifyCase(reduced); err != nil {
		t.Fatalf("reduced case is not resolved: %v", err)
	}
}

func TestReduceCaseKeepsNonContiguousRoundsWhenNothingDeletes(t *testing.T) {
	original := reductionCase([]Action{
		{Actor: "loop", Op: "prepare", Round: 0},
		{Actor: "replacement", Op: "essential", Round: 2},
	}, nil)
	original.RecoveryRounds = 4

	reduced, ok := ReduceCase(original, func(c Case) Result {
		if len(c.Actions) == 2 && c.Actions[1].Op == "essential" && c.Actions[1].Round == 2 {
			return Result{Case: c, Outcome: "safety", Code: "lease", Reason: "wrong owner", Turn: 1}
		}
		return Result{Case: c, Outcome: "pass"}
	})
	if !ok {
		t.Fatal("valid non-contiguous round case did not reproduce")
	}
	if len(reduced.Actions) != 2 || reduced.Actions[1].Round != 2 {
		t.Fatalf("confirmed round not preserved: %+v", reduced.Actions)
	}
	if err := verifyCase(reduced); err != nil {
		t.Fatalf("reduced case is not resolved: %v", err)
	}
}

func TestReduceCaseRejectsNonProductAndInvalidInputs(t *testing.T) {
	valid := reductionCase([]Action{{Actor: "loop", Op: "essential"}}, nil)
	for _, outcome := range []string{"", "pass", "setup", "driver", "unverified"} {
		t.Run("outcome-"+outcome, func(t *testing.T) {
			out, ok := ReduceCase(valid, func(c Case) Result {
				return Result{Case: c, Outcome: outcome, Code: "case", Turn: 1}
			})
			if ok {
				t.Fatalf("outcome %q accepted: %+v", outcome, out)
			}
		})
	}

	t.Run("nil replay", func(t *testing.T) {
		out, ok := ReduceCase(valid, nil)
		if ok || !reflect.DeepEqual(out, valid) {
			t.Fatalf("nil replay returned ok=%v case=%+v", ok, out)
		}
		out.Actions[0].Op = "mutated"
		if valid.Actions[0].Op == "mutated" {
			t.Fatal("unchanged output aliases input actions")
		}
	})

	t.Run("empty actions", func(t *testing.T) {
		empty := reductionCase(nil, nil)
		out, ok := ReduceCase(empty, func(Case) Result { return Result{Outcome: "safety"} })
		if ok || !reflect.DeepEqual(out, empty) {
			t.Fatalf("empty case returned ok=%v case=%+v", ok, out)
		}
	})

	t.Run("one step is retained", func(t *testing.T) {
		out, ok := ReduceCase(valid, func(c Case) Result {
			return Result{Case: c, Outcome: "safety", Code: "lease", Reason: "wrong owner", Turn: 1}
		})
		if !ok || len(out.Actions) != 1 {
			t.Fatalf("one-step case not retained: ok=%v case=%+v", ok, out)
		}
		if err := verifyCase(out); err != nil {
			t.Fatalf("one-step case is not resolved: %v", err)
		}
	})
}

func TestReduceCaseRejectsIdentityMismatches(t *testing.T) {
	original := reductionCase([]Action{
		{Actor: "loop", Op: "keep"},
		{Actor: "loop", Op: "essential"},
	}, nil)
	for _, mismatch := range []string{"outcome", "code", "barrier"} {
		t.Run(mismatch, func(t *testing.T) {
			reduced, ok := ReduceCase(original, func(c Case) Result {
				outcome, code, barrier := "safety", "lease", "failure"
				if len(c.Actions) == 1 {
					switch mismatch {
					case "outcome":
						outcome = "progress"
					case "code":
						code = "other"
					case "barrier":
						barrier = "different"
					}
				}
				return Result{
					Case: c, Outcome: outcome, Code: code, Reason: "wrong owner", Turn: 1,
					Turns: []Turn{{Number: 1, Observation: Observation{Barrier: barrier}}},
				}
			})
			if !ok || len(reduced.Actions) != 2 {
				t.Fatalf("%s mismatch accepted: ok=%v actions=%+v", mismatch, ok, reduced.Actions)
			}
		})
	}
}

func TestReduceCaseRequiresConfirmationTrace(t *testing.T) {
	original := reductionCase([]Action{
		{Actor: "loop", Op: "keep"},
		{Actor: "loop", Op: "essential"},
	}, nil)
	candidateCalls := 0
	red, ok := ReduceCase(original, func(c Case) Result {
		result := Result{
			Case: c, Outcome: "safety", Code: "lease", Reason: "wrong owner", Turn: 1,
			Turns: []Turn{{Number: 1, Observation: Observation{Barrier: "failure", Delivery: "same"}}},
		}
		if len(c.Actions) == 1 {
			candidateCalls++
			if candidateCalls%2 == 0 {
				result.Turns[0].Delivery = "different"
			}
		} else {
			result.Turn = 2
			result.Turns = append([]Turn{{Observation: Observation{Barrier: "before"}}}, result.Turns...)
			result.Turns[1].Number = 2
		}
		return result
	})
	if !ok || len(red.Actions) != 2 {
		t.Fatalf("divergent confirmation accepted: ok=%v actions=%+v", ok, red.Actions)
	}
}
