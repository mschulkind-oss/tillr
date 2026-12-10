package goaffected_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/goaffected"
)

func TestResolveDeferredPackagesPreGateBudgetAndRepo(t *testing.T) {
	t.Parallel()

	// Synthetic repo with pre_gate_budget_ms=120000, one post-merge suite, one under-budget pkg, and one over-budget pkg.
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "config", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	policyJSON := `{
  "test_budgets": {
    "pre_gate_budget_ms": 120000,
    "post_merge_packages": ["example.com/mod/scenario"]
  }
}`
	if err := os.WriteFile(filepath.Join(root, "config", "tillr", "gate-policy.json"), []byte(policyJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	durationsJSON := `{
  "example.com/mod/fast": {"TestA": 12.5, "TestB": 8.0},
  "example.com/mod/slow": {"TestHeavy1": 90.0, "TestHeavy2": 45.0},
  "example.com/mod/scenario": {"TestE2E": 200.0}
}`
	if err := os.WriteFile(filepath.Join(root, "tools", "go-test-durations.json"), []byte(durationsJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	deferred, postMerge, overBudget := goaffected.ResolveDeferredPackages(root)
	if !deferred["example.com/mod/scenario"] || !postMerge["example.com/mod/scenario"] || overBudget["example.com/mod/scenario"] {
		t.Fatalf("scenario classification wrong: deferred=%v postMerge=%v overBudget=%v", deferred, postMerge, overBudget)
	}
	if !deferred["example.com/mod/slow"] || !overBudget["example.com/mod/slow"] || postMerge["example.com/mod/slow"] {
		t.Fatalf("slow classification wrong: deferred=%v postMerge=%v overBudget=%v", deferred, postMerge, overBudget)
	}
	if deferred["example.com/mod/fast"] {
		t.Fatalf("fast package should not be deferred: %v", deferred)
	}

	// Verify against the actual repository root.
	rootRepo := repoRoot(t)
	repoDef, repoPost, repoOver := goaffected.ResolveDeferredPackages(rootRepo)
	if !repoDef["github.com/mschulkind-oss/tillr/scenario"] || !repoPost["github.com/mschulkind-oss/tillr/scenario"] {
		t.Fatalf("repo scenario should be post-merge: def=%v post=%v", repoDef, repoPost)
	}
	if !repoDef["github.com/mschulkind-oss/tillr-drain/drain"] || !repoPost["github.com/mschulkind-oss/tillr-drain/drain"] || repoOver["github.com/mschulkind-oss/tillr-drain/drain"] {
		t.Fatalf("repo tillr-drain/drain should be post-merge: def=%v post=%v over=%v", repoDef, repoPost, repoOver)
	}
	for _, wantPreMerge := range []string{
		"github.com/mschulkind-oss/tillr-gate",
		"github.com/mschulkind-oss/tillr-land",
		"github.com/mschulkind-oss/tillr-view",
		"github.com/mschulkind-oss/tillr-item",
		"github.com/mschulkind-oss/tillr-store",
	} {
		if repoDef[wantPreMerge] {
			t.Fatalf("%s should qualify for pre-merge gating under pre_gate_budget_ms=120000", wantPreMerge)
		}
	}
}
