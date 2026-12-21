package heavyrun

import (
	"context"
	"testing"
)

func TestRedHeavyProofAttributesAfterHeadFailure(t *testing.T) {
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	heavyCommit(t, root, "red trunk")
	calls := 0
	focused := 0
	runner := heavyFixture(t, root, func(_ context.Context, _, only string) ([]HeavyCheck, error) {
		calls++
		if only != "" {
			focused++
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
	if calls != 2 || focused != 1 {
		t.Fatalf("judge calls = %d, focused = %d; want one whole-tier verdict and one attribution replay", calls, focused)
	}
	if len(out.Runs) != 1 || out.Runs[0].Result != "red" {
		t.Fatalf("runs = %+v, want one red HEAD verdict", out.Runs)
	}
	if got := out.Runs[0].Checks; len(got) != 2 || got[0].CheckID != "unit" || got[0].Detail != "TestBroken" || got[0].FirstRedLanding == "" {
		t.Fatalf("failing checks = %+v, want exact HEAD failure with first-red attribution", got)
	}
	if got := heavyGit(t, root, "rev-parse", GreenRef); got != base {
		t.Fatalf("red proof moved green to %s, want %s", got, base)
	}
}
