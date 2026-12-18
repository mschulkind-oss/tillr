package main

import (
	"testing"

	"github.com/mschulkind-oss/tillr-trace/yardstick"
)

func TestSummarizePairedLoopCost(t *testing.T) {
	rep := summarizePairedLoopCost([]PairedLoopEntry{
		{CaseID: "c1", Candidate: "candA", WorkCostUSD: 0.10, JudgeCostUSD: 0.02, WorkTokens: 100, JudgeTokens: 20, TrulyAccepted: true},
		{CaseID: "c2", Candidate: "candA", WorkCostUSD: 0.08, JudgeCostUSD: 0.04, WorkTokens: 80, JudgeTokens: 40, TrulyAccepted: false},
		{CaseID: "c1", Candidate: "candB", WorkCostUSD: 0.05, JudgeCostUSD: 0.01, WorkTokens: 50, JudgeTokens: 10, TrulyAccepted: false},
	})
	if len(rep.Candidates) != 2 {
		t.Fatalf("candidates = %d, want 2", len(rep.Candidates))
	}
	a := rep.Candidates[0]
	if a.Candidate != "candA" || a.TrulyAccepted != 1 || a.CostPerTrulyAcceptedUSD == nil {
		t.Fatalf("unexpected candA: %+v", a)
	}
	if *a.CostPerTrulyAcceptedUSD < 0.239 || *a.CostPerTrulyAcceptedUSD > 0.241 {
		t.Fatalf("candA cost_per_truly_accepted = %v, want 0.24", *a.CostPerTrulyAcceptedUSD)
	}
	b := rep.Candidates[1]
	if b.Candidate != "candB" || b.CostPerTrulyAcceptedUSD != nil {
		t.Fatalf("candB should have nil cost_per_truly_accepted_usd: %+v", b)
	}
}

func TestBuildYardstickCaseFromCells(t *testing.T) {
	c := BacktestCase{RunID: "run-1", Prompt: "fix bug", BaselineVerdict: "PASS"}
	base := BacktestCell{
		Case:      c,
		Candidate: BacktestCandidate{Label: "base", Harness: "pi", Model: "p/m1"},
		Outcome:   BacktestOutcome{Status: "ok", Verdict: "PASS", Tokens: 100, CostUSD: 0.01},
	}
	treat := BacktestCell{
		Case:      c,
		Candidate: BacktestCandidate{Label: "treat", Harness: "claude", Model: "sonnet", Effort: "medium"},
		Outcome:   BacktestOutcome{Status: "ok", Verdict: "PASS", Tokens: 60, CostUSD: 0.005},
	}
	raw, err := buildYardstickCaseFromCells("case-1", "pair-1", "rev-1", base, treat)
	if err != nil {
		t.Fatalf("buildYardstickCaseFromCells: %v", err)
	}
	res, err := yardstick.Compare(raw)
	if err != nil {
		t.Fatalf("yardstick.Compare rejected built case: %v\n%s", err, raw)
	}
	if len(res) == 0 {
		t.Fatal("empty yardstick result")
	}
}
