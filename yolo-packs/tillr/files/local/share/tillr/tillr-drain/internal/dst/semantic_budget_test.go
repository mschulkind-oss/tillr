package dst

import (
	"strings"
	"testing"
)

func TestDSTSemanticBudget(t *testing.T) {
	input := GateInput("candidate-1", "base-1")

	t.Run("unchanged gate input exhausts durable allowance", func(t *testing.T) {
		budget := NewSemanticBudget(1)
		if got := budget.Check(SemanticBudgetStep{Input: input, Attempt: true}); got != nil {
			t.Fatal(got)
		}
		// A loop restart changes no field in the next observation. The same
		// oracle therefore still observes the exhausted semantic budget.
		got := budget.Check(SemanticBudgetStep{Input: input, Attempt: true})
		if got == nil || got.Outcome != "safety" || !strings.Contains(got.Reason, "unchanged semantic input") {
			t.Fatalf("repeat = %+v", got)
		}
	})

	t.Run("stage lineage is keyed by source and target", func(t *testing.T) {
		budget := NewSemanticBudget(1)
		stage := StageInput("conflict-1", "objector-1", "target-1")
		if got := budget.Check(SemanticBudgetStep{Input: stage, Attempt: true, Evidence: []string{"conflict:base.txt"}}); got != nil {
			t.Fatal(got)
		}
		got := budget.Check(SemanticBudgetStep{Input: stage, Attempt: true, Evidence: []string{"conflict:base.txt"}})
		if got == nil || !strings.Contains(got.Reason, "budget") {
			t.Fatalf("repeat stage attempt = %+v", got)
		}
	})

	t.Run("refusal evidence cannot be dropped", func(t *testing.T) {
		budget := NewSemanticBudget(2)
		if got := budget.Check(SemanticBudgetStep{Input: input, Attempt: true, Evidence: []string{"gate:timeout"}}); got != nil {
			t.Fatal(got)
		}
		got := budget.Check(SemanticBudgetStep{Input: input, Attempt: true})
		if got == nil || !strings.Contains(got.Reason, "dropped refusal evidence") {
			t.Fatalf("dropped evidence = %+v", got)
		}
	})

	t.Run("superseded source cannot be dispatched", func(t *testing.T) {
		budget := NewSemanticBudget(1)
		stage := StageInput("conflict-1", "objector-1", "target-1")
		if got := budget.Check(SemanticBudgetStep{Input: stage, Superseded: true}); got != nil {
			t.Fatal(got)
		}
		got := budget.Check(SemanticBudgetStep{Input: stage, Dispatch: true})
		if got == nil || !strings.Contains(got.Reason, "became dispatchable") {
			t.Fatalf("stale dispatch = %+v", got)
		}
	})

	t.Run("new semantic input receives fresh allowance", func(t *testing.T) {
		budget := NewSemanticBudget(1)
		for _, changed := range []SemanticInput{input, GateInput("candidate-1", "base-2"), GateInput("candidate-2", "base-2")} {
			if got := budget.Check(SemanticBudgetStep{Input: changed, Attempt: true}); got != nil {
				t.Fatalf("changed input %+v: %+v", changed, got)
			}
		}
		stage := StageInput("conflict-1", "objector-1", "target-1")
		if got := budget.Check(SemanticBudgetStep{Input: stage, Attempt: true}); got != nil {
			t.Fatal(got)
		}
		freshTarget := StageInput("conflict-1", "objector-1", "target-2")
		if got := budget.Check(SemanticBudgetStep{Input: freshTarget, Attempt: true}); got != nil {
			t.Fatal(got)
		}
	})
}
