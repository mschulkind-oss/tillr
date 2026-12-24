package goaffected

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestLandlockPolicyGrantsThePackagesOwnBuildClosure(t *testing.T) {
	repo := t.TempDir()
	graph := &Graph{PkgInfo: map[string]PkgInfo{
		"example.com/app": {ImportPath: "example.com/app", Module: "tools/app", DirRel: "tools/app",
			Deps: map[string]bool{"example.com/lib/event": true, "fmt": true}},
		"example.com/lib/event": {ImportPath: "example.com/lib/event", Module: "tools/lib", DirRel: "tools/lib/event"},
		"example.com/lib/other": {ImportPath: "example.com/lib/other", Module: "tools/lib", DirRel: "tools/lib/other"},
	}}
	items := []SelectedPackage{{ImportPath: "example.com/app", Module: "tools/app", DirRel: "tools/app"}}
	pol := buildInvocationLandlockPolicy(repo, "tools/app", items, map[string]EdgeSpec{}, graph,
		filepath.Join(repo, "scratch"), "", "", "", "", "", "", "", "")
	if !slices.Contains(pol.ReadOnly, filepath.Join(repo, "tools/lib/event")) {
		t.Fatalf("a test rebuilding its own package cannot read its dependency tools/lib/event: %v", pol.ReadOnly)
	}
	if slices.Contains(pol.ReadOnly, filepath.Join(repo, "tools/lib/other")) {
		t.Fatalf("policy grants tools/lib/other, which the package does not depend on")
	}
}

func TestLandlockPolicyGrantsScopedEdgesForSubtestSelections(t *testing.T) {
	repo := t.TempDir()
	graph := &Graph{PkgInfo: map[string]PkgInfo{
		"example.com/app": {ImportPath: "example.com/app", Module: "tools/app", DirRel: "tools/app"},
		"example.com/sib": {ImportPath: "example.com/sib", Module: "tools/sib", DirRel: "tools/sib",
			Deps: map[string]bool{"example.com/sib/sub": true}},
		"example.com/sib/sub": {ImportPath: "example.com/sib/sub", Module: "tools/sib", DirRel: "tools/sib/sub"},
	}}
	edges := map[string]EdgeSpec{
		"example.com/app": {
			Builds:     []string{"example.com/sib"},
			BuildTests: map[string][]string{"example.com/sib": {"TestFoo"}},
			Reads:      []string{"tools/contract/"},
			ReadTests:  map[string][]string{"tools/contract/": {"TestFoo"}},
		},
	}
	items := []SelectedPackage{{
		ImportPath:    "example.com/app",
		Module:        "tools/app",
		DirRel:        "tools/app",
		SelectedTests: []string{"TestFoo/subcase"},
	}}
	pol := buildInvocationLandlockPolicy(repo, "tools/app", items, edges, graph,
		filepath.Join(repo, "scratch"), "", "", "", "", "", "", "", "")
	for _, want := range []string{
		filepath.Join(repo, "tools/contract"),
		filepath.Join(repo, "tools/sib"),
		filepath.Join(repo, "tools/sib/sub"),
	} {
		if !slices.Contains(pol.ReadOnly, want) {
			t.Fatalf("subtest selection %v missing %s in ReadOnly: %v", items[0].SelectedTests, want, pol.ReadOnly)
		}
	}
}

func TestLandlockPolicyGrantsRepoContractAndHookParityEdges(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	absRoot, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	edges, err := LoadEdges(absRoot)
	if err != nil {
		t.Fatalf("LoadEdges: %v", err)
	}
	graph, err := LoadTillrGraph(absRoot, nil)
	if err != nil {
		t.Fatalf("LoadTillrGraph: %v", err)
	}

	for _, tc := range []struct {
		pkg  string
		test string
		want []string
	}{
		{
			pkg:  "github.com/mschulkind-oss/tillr-loop/loop",
			test: "TestHookDispatchMatchesDrainFlagCases",
			want: []string{
				filepath.Join(absRoot, "tools/tillr-gate"),
				filepath.Join(absRoot, "tools/tillr-gate/internal/profile"),
				filepath.Join(absRoot, "tools/tillr/testbin"),
			},
		},
		{
			pkg:  "github.com/mschulkind-oss/tillr-view",
			test: "TestGateContractVerdictExamplesDecode",
			want: []string{filepath.Join(absRoot, "tools/tillr-gate/contract")},
		},
		{
			pkg:  "github.com/mschulkind-oss/tillr-loop",
			test: "TestGateContractExitCodes",
			want: []string{filepath.Join(absRoot, "tools/tillr-gate/contract")},
		},
		{
			pkg:  "github.com/mschulkind-oss/tillr-trace",
			test: "TestGateContractExamplesParse",
			want: []string{filepath.Join(absRoot, "tools/tillr-gate/contract")},
		},
		{
			// TestExitOnStalledCLIAndEnv runs nested `go build -C ../tillr-run` and
			// `go build -C ../tillr-item` (faceSiblingBins); both sibling modules must be
			// declared per test in build_tests, or Landlock denies the nested reads.
			pkg:  "github.com/mschulkind-oss/tillr-drain",
			test: "TestExitOnStalledCLIAndEnv",
			want: []string{
				filepath.Join(absRoot, "tools/tillr-run"),
				filepath.Join(absRoot, "tools/tillr-item"),
			},
		},
	} {
		info, ok := graph.PkgInfo[tc.pkg]
		if !ok {
			t.Fatalf("missing %s in graph", tc.pkg)
		}
		items := []SelectedPackage{{
			ImportPath:    tc.pkg,
			Module:        info.Module,
			DirRel:        info.DirRel,
			SelectedTests: []string{tc.test},
		}}
		pol := buildInvocationLandlockPolicy(absRoot, info.Module, items, edges, graph,
			filepath.Join(t.TempDir(), "scratch"), "", "", "", "", "", "", "", "")
		for _, want := range tc.want {
			if !slices.Contains(pol.ReadOnly, want) {
				t.Fatalf("%s (%s): missing %s in ReadOnly", tc.pkg, tc.test, want)
			}
		}
	}
}
