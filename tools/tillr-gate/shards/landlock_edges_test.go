package shards

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/internal/landlock"
)

func TestResolveLandlockEdgePathsHandlesSubtestNames(t *testing.T) {
	pkgInfo := map[string]PkgInfo{
		"example.com/sib": {
			ImportPath: "example.com/sib",
			Module:     "tools/sib",
			DirRel:     "tools/sib",
			Deps:       map[string]struct{}{"example.com/sib/sub": {}},
		},
		"example.com/sib/sub": {
			ImportPath: "example.com/sib/sub",
			Module:     "tools/sib",
			DirRel:     "tools/sib/sub",
		},
	}
	edge := Edge{
		Builds:     []string{"example.com/sib"},
		BuildTests: map[string][]string{"example.com/sib": {"TestFoo"}},
		Reads:      []string{"tools/contract/"},
		ReadTests:  map[string][]string{"tools/contract/": {"TestFoo"}},
	}

	readPaths, buildDirs, modRoots := ResolveLandlockEdgePaths(edge, pkgInfo, []string{"TestFoo/subcase"})
	if !slices.Contains(readPaths, "tools/contract/") {
		t.Fatalf("subtest selection missing tools/contract/ in readPaths: %v", readPaths)
	}
	for _, want := range []string{"tools/sib", "tools/sib/sub"} {
		if !slices.Contains(buildDirs, want) {
			t.Fatalf("subtest selection missing %s in buildDirs: %v", want, buildDirs)
		}
	}
	if !slices.Contains(modRoots, "tools/sib") {
		t.Fatalf("subtest selection missing tools/sib in modRoots: %v", modRoots)
	}
}

func TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	edges, err := LoadEdges(repoRoot)
	if err != nil {
		t.Fatalf("LoadEdges: %v", err)
	}
	mods := DiscoverTillrModules(repoRoot)
	graph, err := LoadTillrGraph(repoRoot, mods)
	if err != nil {
		t.Fatalf("LoadTillrGraph: %v", err)
	}

	shardsWantRO := []string{filepath.Join(repoRoot, "tools/gate/go-test-edges.json")}
	for _, m := range mods {
		shardsWantRO = append(shardsWantRO, filepath.Join(repoRoot, m))
	}

	for _, tc := range []struct {
		name        string
		importPath  string
		activeTests []string
		wantRO      []string
	}{
		{
			name:        "tillr-view shard without TestArchitecture still reads tillr-drain contract",
			importPath:  "github.com/mschulkind-oss/tillr-view",
			activeTests: []string{"TestHoldRulesContract", "TestContractExpectedWrites", "TestLiveWaitingKeepsConflictTransitions"},
			wantRO: []string{
				filepath.Join(repoRoot, "tools/tillr-drain/contract"),
			},
		},
		{
			name:        "tillr-item workflow-reading CLI tests read config/tillr/workflows",
			importPath:  "github.com/mschulkind-oss/tillr-item",
			activeTests: []string{"TestConditionFacesHoldDropAndAnswer", "TestEditCLIRefusalsAreAtomic", "TestEditCLIBatchSharedWordingKeepsIDsAndAuditsEach"},
			wantRO: []string{
				filepath.Join(repoRoot, "config/tillr/workflows"),
			},
		},
		{
			name:        "tillr-drain/drain shard building sibling bundle reads all sibling modules and shared repo paths",
			importPath:  "github.com/mschulkind-oss/tillr-drain/drain",
			activeTests: []string{"TestACandidateInsideItsFenceIsGated"},
			wantRO: []string{
				filepath.Join(repoRoot, "tools/tillr-drain"),
				filepath.Join(repoRoot, "tools/tillr-gate"),
				filepath.Join(repoRoot, "tools/tillr-land"),
				filepath.Join(repoRoot, "tools/tillr-run"),
				filepath.Join(repoRoot, "tools/tillr-item"),
				filepath.Join(repoRoot, "tools/tillr-store"),
				filepath.Join(repoRoot, "tools/tillr-cli"),
				filepath.Join(repoRoot, "tools/tillr-view"),
				filepath.Join(repoRoot, "tools/tillr-trace/bash-shim.sh"),
				filepath.Join(repoRoot, "tools/tillr-watch/rules"),
				filepath.Join(repoRoot, ".justfile"),
				filepath.Join(repoRoot, "config/tillr/brief-template.md"),
				filepath.Join(repoRoot, "yolo-packs/tillr/files"),
				filepath.Join(repoRoot, "tools/gate/checks/commit-identity-test.json"),
				filepath.Join(repoRoot, "tools/gate/checks/format.json"),
				filepath.Join(repoRoot, "tools/tillr"),
			},
		},
		{
			name:        "tillr-gate/shards shard running landlock edges test reads go-test-edges.json and tillr modules",
			importPath:  "github.com/mschulkind-oss/tillr-gate/shards",
			activeTests: []string{"TestShardsLandlockPolicyGrantsRepoEdgesAcrossShards"},
			wantRO:      shardsWantRO,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info, ok := graph.PkgInfo[tc.importPath]
			if !ok {
				t.Fatalf("missing %s in graph", tc.importPath)
			}
			edge := edges[tc.importPath]
			rp, bd, mr := ResolveLandlockEdgePaths(edge, graph.PkgInfo, tc.activeTests)
			selfBD, selfMR := SelfBuildPaths(tc.importPath, graph.PkgInfo)
			pol := landlock.BuildPolicy(landlock.PolicyOptions{
				RepoRoot:    repoRoot,
				PackageDirs: []string{filepath.Join(repoRoot, info.DirRel)},
				ModuleRoots: append(append([]string{filepath.Join(repoRoot, info.Module)}, selfMR...), mr...),
				ReadPaths:   rp,
				BuildDirs:   append(selfBD, bd...),
				ScratchDir:  t.TempDir(),
			})
			for _, want := range tc.wantRO {
				if !slices.Contains(pol.ReadOnly, want) {
					t.Errorf("policy missing %s in ReadOnly (activeTests=%v)", want, tc.activeTests)
				}
			}
		})
	}
}
