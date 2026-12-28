package heavyrun

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavy"
)

func commitFileInHeavyRepo(t *testing.T, root, rel, body, msg string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, rel), []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
	if _, err := heavy.GitOutput(context.Background(), root, "add", rel); err != nil {
		t.Fatalf("git add %s: %v", rel, err)
	}
	if _, err := heavy.GitOutput(context.Background(), root, "commit", "-m", msg); err != nil {
		t.Fatalf("git commit %s: %v", msg, err)
	}
	sha, err := heavy.GitOutput(context.Background(), root, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse HEAD: %v", err)
	}
	return sha
}

func TestJudgeRedReproofSplitsFailingGoSuiteIntoNamedSelectors(t *testing.T) {
	ctx := context.Background()
	root, base := heavyRepo(t)
	if _, err := heavy.GitOutput(ctx, root, "update-ref", GreenRef, base); err != nil {
		t.Fatalf("update-ref green: %v", err)
	}
	tip := commitFileInHeavyRepo(t, root, "a.txt", "changed\n", "change a")

	proofDir, err := HeavyDirectory(ctx, root)
	if err != nil {
		t.Fatalf("HeavyDirectory: %v", err)
	}
	if err := os.MkdirAll(proofDir, 0o755); err != nil {
		t.Fatalf("MkdirAll %s: %v", proofDir, err)
	}
	if err := PublishHeavy(proofDir, HeavyRun{
		BaseSHA: base,
		TipSHA:  base,
		Result:  "red",
		Checks: []HeavyCheck{
			{CheckID: "go-test-tillr-drain", Result: "fail", Detail: "prior unattributed failure"},
		},
	}); err != nil {
		t.Fatalf("PublishHeavy: %v", err)
	}

	const namedSel = "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestExactFailure"
	runner := heavyFixture(t, root, func(_ context.Context, _, only string) ([]HeavyCheck, error) {
		if only != "go-test-tillr-drain" {
			t.Fatalf("Judge only = %q, want go-test-tillr-drain", only)
		}
		return []HeavyCheck{{CheckID: only, Result: "fail", Detail: "inventory attached"}}, nil
	})
	runner.OnlyRedChecks = []string{"go-test-tillr-drain"}
	runner.SplitGoSuite = func(_ context.Context, _, id string, suite HeavyCheck) []HeavyCheck {
		child := suite
		child.CheckID = namedSel
		child.ParentCheckID = id
		return []HeavyCheck{child}
	}

	attempt, err := runner.RunAttempt(ctx, tip)
	if err != nil {
		t.Fatalf("RunAttempt: %v", err)
	}
	if len(attempt.Runs) != 1 || attempt.Runs[0].Result != "red" {
		t.Fatalf("Runs = %+v, want 1 red run", attempt.Runs)
	}
	if got := attempt.Runs[0].Checks; len(got) != 1 || got[0].CheckID != namedSel || got[0].ParentCheckID != "go-test-tillr-drain" {
		t.Fatalf("Checks = %+v, want split named child %s with parent go-test-tillr-drain", got, namedSel)
	}

	// Subsequent tip must plan NamedRecovery=true with ONLY the exact named selector, never the full suite.
	nextTip := commitFileInHeavyRepo(t, root, "b.txt", "next\n", "change b")

	plan, err := PlanRedReproof(ctx, root, proofDir, "", nextTip)
	if err != nil {
		t.Fatalf("PlanRedReproof: %v", err)
	}
	if !plan.NamedRecovery {
		t.Fatalf("PlanRedReproof.NamedRecovery = false, want true (plan=%+v)", plan)
	}
	if len(plan.Only) != 0 {
		t.Fatalf("PlanRedReproof.Only = %v, want empty (never substitute full suite)", plan.Only)
	}
	if len(plan.Selectors) != 1 || plan.Selectors[0] != namedSel {
		t.Fatalf("PlanRedReproof.Selectors = %v, want [%s]", plan.Selectors, namedSel)
	}
}

func TestPlanRedReproofEscapesIncompleteInventoryDeadlockOnceNamedSelectorsPass(t *testing.T) {
	ctx := context.Background()
	root, base := heavyRepo(t)
	if _, err := heavy.GitOutput(ctx, root, "update-ref", GreenRef, base); err != nil {
		t.Fatalf("update-ref green: %v", err)
	}
	redTip := commitFileInHeavyRepo(t, root, "a.txt", "red\n", "red tip")
	proofDir, err := HeavyDirectory(ctx, root)
	if err != nil {
		t.Fatalf("HeavyDirectory: %v", err)
	}
	if err := os.MkdirAll(proofDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	const namedSel = "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestExactFailure"
	if err := PublishHeavy(proofDir, HeavyRun{
		BaseSHA: base,
		TipSHA:  redTip,
		Result:  "red",
		Checks: []HeavyCheck{
			{
				CheckID:       namedSel,
				ParentCheckID: "go-test-tillr-drain",
				Result:        "fail",
				Detail:        "complete inventory on earlier entry",
			},
			{
				CheckID:       namedSel,
				ParentCheckID: "go-test-tillr-drain",
				Result:        "fail",
				Detail:        "Go test inventory incomplete: missing test evidence",
			},
		},
	}); err != nil {
		t.Fatalf("PublishHeavy: %v", err)
	}
	nextTip := commitFileInHeavyRepo(t, root, "b.txt", "fixed\n", "next tip")
	// Record the named selector as green at nextTip.
	runner := heavyFixture(t, root, func(context.Context, string, string) ([]HeavyCheck, error) { return nil, nil })
	if err := runner.RecordCheckProof(ctx, nextTip, []HeavyCheck{{CheckID: namedSel, Result: "pass"}}); err != nil {
		t.Fatalf("RecordCheckProof: %v", err)
	}
	plan, err := PlanRedReproof(ctx, root, proofDir, "", nextTip)
	if err != nil {
		t.Fatalf("PlanRedReproof: %v", err)
	}
	if plan.NamedRecovery {
		t.Fatalf("PlanRedReproof.NamedRecovery = true, want false so incomplete parent can re-prove (plan=%+v)", plan)
	}
	if len(plan.Only) != 1 || plan.Only[0] != "go-test-tillr-drain" {
		t.Fatalf("PlanRedReproof.Only = %v, want [go-test-tillr-drain]", plan.Only)
	}
}

func TestJudgeRedReproofDropsSupersededChildrenOfRejudgedParent(t *testing.T) {
	ctx := context.Background()
	root, base := heavyRepo(t)
	if _, err := heavy.GitOutput(ctx, root, "update-ref", GreenRef, base); err != nil {
		t.Fatalf("update-ref green: %v", err)
	}
	redTip := commitFileInHeavyRepo(t, root, "a.txt", "red\n", "red tip")
	proofDir, err := HeavyDirectory(ctx, root)
	if err != nil {
		t.Fatalf("HeavyDirectory: %v", err)
	}
	if err := os.MkdirAll(proofDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	const staleChild = "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestStaleChild"
	const freshChild = "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestFreshChild"
	if err := PublishHeavy(proofDir, HeavyRun{
		BaseSHA: base,
		TipSHA:  redTip,
		Result:  "red",
		Checks: []HeavyCheck{{
			CheckID:       staleChild,
			ParentCheckID: "go-test-tillr-drain",
			Result:        "fail",
			Detail:        "Go test inventory incomplete: stale",
		}},
	}); err != nil {
		t.Fatalf("PublishHeavy: %v", err)
	}
	nextTip := commitFileInHeavyRepo(t, root, "b.txt", "next\n", "next tip")
	runner := heavyFixture(t, root, func(context.Context, string, string) ([]HeavyCheck, error) {
		return []HeavyCheck{{CheckID: "go-test-tillr-drain", Result: "fail", Detail: "fresh failure"}}, nil
	})
	runner.SplitGoSuite = func(_ context.Context, _ string, id string, check HeavyCheck) []HeavyCheck {
		return []HeavyCheck{{
			CheckID:       freshChild,
			ParentCheckID: id,
			Result:        "fail",
			Detail:        "complete inventory",
		}}
	}
	if err := runner.RecordCheckProof(ctx, nextTip, []HeavyCheck{{CheckID: staleChild, Result: "pass"}}); err != nil {
		t.Fatalf("RecordCheckProof: %v", err)
	}
	runner.OnlyRedChecks = []string{"go-test-tillr-drain"}
	attempt, err := runner.RunAttempt(ctx, nextTip)
	if err != nil {
		t.Fatalf("RunAttempt: %v", err)
	}
	if len(attempt.Runs) != 1 || len(attempt.Runs[0].Checks) != 1 || attempt.Runs[0].Checks[0].CheckID != freshChild || attempt.Runs[0].Checks[0].Detail != "complete inventory" {
		t.Fatalf("Runs = %+v, want only fresh child [%s] without superseded stale child", attempt.Runs, freshChild)
	}
}
