package goaffected_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	for _, wantPostMerge := range []string{
		"github.com/mschulkind-oss/tillr/scenario",
		"github.com/mschulkind-oss/tillr-drain/drain",
		"github.com/mschulkind-oss/tillr-gate/goaffected",
		"github.com/mschulkind-oss/tillr-gate/shards",
		"github.com/mschulkind-oss/tillr-item/item",
	} {
		if !repoDef[wantPostMerge] || !repoPost[wantPostMerge] || repoOver[wantPostMerge] {
			t.Fatalf("repo %s should be post-merge: def=%v post=%v over=%v", wantPostMerge, repoDef, repoPost, repoOver)
		}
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

func TestPostMergeTestsExcludedFromSelectionAndExecution(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeFile := func(rel, content string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("config/tillr/gate-policy.json", `{
  "test_budgets": {
    "pre_gate_budget_ms": 120000,
    "post_merge_packages": [],
    "post_merge_tests": {
      "example.com/mod/fastpkg": ["TestHeavySim"]
    }
  }
}`)
	writeFile("tools/gate/go-test-edges.json", `{}`)
	writeFile("tools/tillr-fast/go.mod", "module example.com/mod\n\ngo 1.24\n")
	writeFile("tools/tillr-fast/fastpkg/fast.go", "package fastpkg\n")
	writeFile("tools/tillr-fast/fastpkg/fast_test.go", `package fastpkg

import "testing"

func TestFast(t *testing.T) {}

func TestHeavySim(t *testing.T) {
	t.Fatal("heavy simulation test must not run in pre-merge go-affected")
}
`)

	sel, err := goaffected.SelectAffectedPackages(root, []string{"tools/tillr-fast/fastpkg/fast.go"}, nil, nil, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackages: %v", err)
	}
	if len(sel.Selected) != 1 {
		t.Fatalf("expected 1 selected package, got %+v", sel.Selected)
	}
	sp := sel.Selected[0]
	if slices.Contains(sp.SelectedTests, "TestHeavySim") {
		t.Fatalf("TestHeavySim should be excluded from SelectedTests: %v", sp.SelectedTests)
	}
	if !slices.Contains(sp.SelectedTests, "TestFast") {
		t.Fatalf("TestFast should remain in SelectedTests: %v", sp.SelectedTests)
	}
	if !slices.Contains(sel.DeferredPostMergeTests["example.com/mod/fastpkg"], "TestHeavySim") {
		t.Fatalf("expected TestHeavySim in DeferredPostMergeTests, got %v", sel.DeferredPostMergeTests)
	}

	rc, out, _, err := goaffected.RunSelectedTests(root, sel, goaffected.RunOptions{DisableProgress: true})
	if err != nil {
		t.Fatalf("RunSelectedTests error: %v\n%s", err, out)
	}
	if rc != 0 {
		t.Fatalf("RunSelectedTests failed (rc=%d):\n%s", rc, out)
	}

	selAll, err := goaffected.SelectAffectedPackagesWithDrop(root, []string{"tools/tillr-fast/fastpkg/fast.go"}, nil, map[string]bool{}, nil, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackagesWithDrop: %v", err)
	}
	if len(selAll.Selected) != 1 || selAll.Selected[0].SelectedTests != nil {
		t.Fatalf("expected whole-package selection when dropPackages={}, got %+v", selAll.Selected)
	}
}

func TestRepoPreMergeGoAffectedExcludesHeavySimulationTests(t *testing.T) {
	root := repoRoot(t)
	graph := getRootGraph(t)

	// 1. Direct edit to root tillr-drain simulation test file excludes heavy simulation tests
	// while keeping fast root tests such as TestArchitecture.
	selDrain, err := goaffected.SelectAffectedPackages(root, []string{"tools/tillr-drain/item_worktrees_face_test.go"}, nil, graph, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(item_worktrees_face_test.go): %v", err)
	}
	var rootDrain *goaffected.SelectedPackage
	for i := range selDrain.Selected {
		if selDrain.Selected[i].ImportPath == "github.com/mschulkind-oss/tillr-drain" {
			rootDrain = &selDrain.Selected[i]
			break
		}
	}
	if rootDrain == nil {
		t.Fatalf("expected github.com/mschulkind-oss/tillr-drain in Selected, got %+v", selDrain.Selected)
	}
	for _, heavy := range []string{
		"TestLoopRunsItemInItemWorktreeWithoutStagingPoolLanes",
		"TestExpressItemRunsWithoutExpressDirAndPlanWhyNameItemDir",
		"TestContractWhyExamples",
	} {
		if slices.Contains(rootDrain.SelectedTests, heavy) {
			t.Fatalf("%s should be excluded from pre-merge SelectedTests", heavy)
		}
	}
	if !slices.Contains(rootDrain.SelectedTests, "TestArchitecture") {
		t.Fatalf("TestArchitecture should remain in pre-merge SelectedTests: %v", rootDrain.SelectedTests)
	}

	// 2. Sibling edge from tillr-item excludes heavy loop simulation tests while keeping TestRecordedVerdictExampleREADME.
	selItem, err := goaffected.SelectAffectedPackages(root, []string{"tools/tillr-item/item/doc_triage.go"}, nil, graph, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(doc_triage.go): %v", err)
	}
	rootDrain = nil
	for i := range selItem.Selected {
		if selItem.Selected[i].ImportPath == "github.com/mschulkind-oss/tillr-drain" {
			rootDrain = &selItem.Selected[i]
			break
		}
	}
	if rootDrain == nil {
		t.Fatalf("expected github.com/mschulkind-oss/tillr-drain in Selected, got %+v", selItem.Selected)
	}
	if slices.Contains(rootDrain.SelectedTests, "TestLoopRunsItemInItemWorktreeWithoutStagingPoolLanes") {
		t.Fatalf("TestLoopRunsItemInItemWorktreeWithoutStagingPoolLanes should be excluded on sibling edge")
	}
	if !slices.Contains(rootDrain.SelectedTests, "TestRecordedVerdictExampleREADME") {
		t.Fatalf("TestRecordedVerdictExampleREADME should remain on sibling edge: %v", rootDrain.SelectedTests)
	}

	// 3. Direct edit to forkgate excludes offline end-to-end simulation tests.
	selFork, err := goaffected.SelectAffectedPackages(root, []string{"tools/tillr-drain/forkgate/forkgate.go"}, nil, graph, nil)
	if err != nil {
		t.Fatalf("SelectAffectedPackages(forkgate.go): %v", err)
	}
	var forkPkg *goaffected.SelectedPackage
	for i := range selFork.Selected {
		if selFork.Selected[i].ImportPath == "github.com/mschulkind-oss/tillr-drain/forkgate" {
			forkPkg = &selFork.Selected[i]
			break
		}
	}
	if forkPkg == nil {
		t.Fatalf("expected github.com/mschulkind-oss/tillr-drain/forkgate in Selected, got %+v", selFork.Selected)
	}
	for _, heavy := range []string{
		"TestPiSubagentsOfflineEndToEnd",
		"TestPiSessionSearchOfflineEndToEnd",
		"TestOfflineNpmExecCannotResolveDeclaredRunner",
	} {
		if slices.Contains(forkPkg.SelectedTests, heavy) {
			t.Fatalf("%s should be excluded from forkgate pre-merge SelectedTests", heavy)
		}
	}

	// 4. Heavy post-merge checks still cover tools/tillr-gate and tools/tillr-drain via shards.
	for _, tc := range []struct {
		check string
		want  string
	}{
		{"tools/gate/checks/go-test-tillr-gate.json", "shards tools/tillr-gate"},
		{"tools/gate/checks/go-test-tillr-drain.json", "shards tools/tillr-drain"},
	} {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(tc.check)))
		if err != nil {
			t.Fatalf("reading %s: %v", tc.check, err)
		}
		if !strings.Contains(string(raw), tc.want) {
			t.Fatalf("%s missing %q", tc.check, tc.want)
		}
	}
}
