package heavyrun

import (
	"context"
	"testing"
)

func TestRedHeavyProofRecordsOneTipScopedVerdictWithoutProbingHistory(t *testing.T) {
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	heavyCommit(t, root, "earlier one")
	heavyCommit(t, root, "earlier two")
	tip := heavyCommit(t, root, "red trunk")
	calls := 0
	var probed []string
	runner := heavyFixture(t, root, func(_ context.Context, _, only string) ([]HeavyCheck, error) {
		calls++
		if only != "" {
			probed = append(probed, only)
			return []HeavyCheck{{CheckID: only, Result: "fail", Detail: "TestBroken"}}, nil
		}
		return []HeavyCheck{
			{CheckID: "unit", Result: "fail", Detail: "TestBroken"},
			{CheckID: "lint", Result: "pass"},
		}, nil
	})

	out, err := runner.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if calls != 1 || len(probed) != 0 {
		t.Fatalf("judge calls = %d, focused probes = %v; want one whole-tier verdict and no historical replay", calls, probed)
	}
	if len(out.Runs) != 1 || out.Runs[0].Result != "red" || out.Runs[0].TipSHA != tip {
		t.Fatalf("runs = %+v, want one red verdict at tip %s", out.Runs, tip)
	}
	if got := out.Runs[0].Checks; len(got) != 2 || got[0].CheckID != "unit" || got[0].Detail != "TestBroken" || got[0].FirstRedLanding != "" {
		t.Fatalf("failing checks = %+v, want exact tip failure with no historical attribution", got)
	}
	if got := heavyGit(t, root, "rev-parse", GreenRef); got != base {
		t.Fatalf("red proof moved green to %s, want %s", got, base)
	}
}
