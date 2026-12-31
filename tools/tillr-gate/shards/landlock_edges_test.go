package shards

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/internal/landlock"
	"github.com/mschulkind-oss/tillr/installprefix"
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

func TestResolveLandlockEdgePathsGrantsRepoGateNoPythonHooks(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	edges, err := LoadEdges(repoRoot)
	if err != nil {
		t.Fatalf("LoadEdges: %v", err)
	}
	reads, builds, _ := ResolveLandlockEdgePaths(
		edges["github.com/mschulkind-oss/tillr-repo-gate"],
		nil,
		[]string{"TestNoPythonCleanRepoPasses"},
	)
	pol := landlock.BuildPolicy(landlock.PolicyOptions{
		RepoRoot:   repoRoot,
		ReadPaths:  reads,
		BuildDirs:  builds,
		ScratchDir: t.TempDir(),
	})
	want := filepath.Join(repoRoot, ".githooks")
	if !slices.Contains(pol.ReadOnly, want) {
		t.Fatalf("no-python Landlock policy does not grant %s: %v", want, pol.ReadOnly)
	}
	if slices.Contains(pol.ReadOnly, repoRoot) {
		t.Fatalf("no-python Landlock policy grants the whole repository %s", repoRoot)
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

	// A shard can run any lazy tillr-run builder without another test granting its inputs.
	for _, test := range []string{
		"TestExecSymlinkedPoolWorktreeResolvesBriefFromItemLaneDir",
		"TestFinalReportFromCommitOffer",
		"TestMalformedOrUnreadableOfferMarksReportIncomplete",
		"TestNonZeroPiWorkerRecordsStderrTail",
		"TestSettledLingeringHarnessEndsAsAnswered",
		"TestSettledResumeCannotUsePriorSegmentReport",
		"TestStderrTailTruncatesToLastLinesWithinLimit",
		"TestZeroExitAndStaleStreamErrDoNotLeakStderrTail",
	} {
		t.Run("tillr-run/"+test, func(t *testing.T) {
			edge := edges["github.com/mschulkind-oss/tillr-run/run"]
			reads, builds, _ := ResolveLandlockEdgePaths(edge, graph.PkgInfo, []string{test})
			for _, dir := range []string{"tools/tillr-run/extract", "tools/tillr-run/pihelper", "tools/tillr/checkresult", "tools/tillr/discovery"} {
				if !slices.Contains(builds, dir) {
					t.Errorf("missing tillr-run build input %s", dir)
				}
			}
			if !slices.Contains(reads, "tools/tillr-run/backends/") {
				t.Error("missing backend adapter inputs")
			}
		})
	}

	var installWantRO []string
	for _, program := range installprefix.Programs {
		installWantRO = append(installWantRO, filepath.Join(repoRoot, "tools", program.Module))
	}

	// The graph includes tillr modules that replace statemap with a local module.
	shardsWantRO := []string{
		filepath.Join(repoRoot, "tools/gate/go-test-edges.json"),
		filepath.Join(repoRoot, "tools/statemap"),
	}
	for _, m := range mods {
		shardsWantRO = append(shardsWantRO, filepath.Join(repoRoot, m))
	}

	for _, tc := range []struct {
		name        string
		importPath  string
		activeTests []string
		wantRO      []string
		denyRO      []string
	}{
		{
			name:        "Runner contract reads each declared package",
			importPath:  "github.com/mschulkind-oss/tillr-run/run",
			activeTests: []string{"TestRunContractReaderSymbols"},
			wantRO: []string{
				filepath.Join(repoRoot, "tools/tillr-run/extract"),
				filepath.Join(repoRoot, "tools/tillr-run/claude"),
				filepath.Join(repoRoot, "tools/tillr-run/pihelper"),
				filepath.Join(repoRoot, "tools/tillr-run/testseed"),
			},
		},
		{
			name:        "tillr-run triage build reads tillr-watch",
			importPath:  "github.com/mschulkind-oss/tillr-run/run",
			activeTests: []string{"TestTriageExecRecordTriageWritesToRelativeStore"},
			wantRO: []string{
				filepath.Join(repoRoot, "tools/tillr-watch"),
			},
		},
		{
			name:        "Pi cache retention builds its own runner",
			importPath:  "github.com/mschulkind-oss/tillr-run",
			activeTests: []string{"TestPiAdapterCacheRetentionPerBackend"},
			wantRO: []string{
				filepath.Join(repoRoot, "tools/tillr-run/backends"),
				filepath.Join(repoRoot, "tools/tillr-run/extract"),
				filepath.Join(repoRoot, "tools/tillr/checkresult"),
			},
		},
		{
			name:        "tillr-view builds its own binary with statemap outside snapshot tests",
			importPath:  "github.com/mschulkind-oss/tillr-view",
			activeTests: []string{"TestStatusPrintsGreenRangeAttributionUnavailableAndOverruns"},
			wantRO:      []string{filepath.Join(repoRoot, "tools/statemap")},
		},
		// The standalone statemap module is outside DiscoverTillrModules, so
		// go run needs a scoped source read rather than a graph build target.
		{
			name:        "statemachine SQL generator reads statemap",
			importPath:  "github.com/mschulkind-oss/tillr/statemachine",
			activeTests: []string{"TestStatemapSQLRetryAndEscalation"},
			wantRO:      []string{filepath.Join(repoRoot, "tools/statemap")},
		},
		{
			name:        "other statemachine tests do not read statemap",
			importPath:  "github.com/mschulkind-oss/tillr/statemachine",
			activeTests: []string{"TestDeclaredValidation"},
			denyRO:      []string{filepath.Join(repoRoot, "tools/statemap")},
		},
		{
			name:        "installprefix reads every installed program module and statemap source",
			importPath:  "github.com/mschulkind-oss/tillr/installprefix",
			activeTests: []string{"TestInstalledPrefixRunsOutsideTheCheckout"},
			wantRO: append(installWantRO,
				filepath.Join(repoRoot, "tools/statemap")),
		},
		{
			name:        "detached-proof child builds read statemap source",
			importPath:  "github.com/mschulkind-oss/tillr/tillrdocs",
			activeTests: []string{"TestConsumerContractHelpPositiveAndNegative"},
			wantRO: []string{
				filepath.Join(repoRoot, "tools/statemap"),
			},
		},
		{
			name:        "drain detached-proof workflow read is scoped to the shipped workflow",
			importPath:  "github.com/mschulkind-oss/tillr-drain",
			activeTests: []string{"TestWorkThenJudgePromptBoundsRetryScope"},
			wantRO: []string{
				filepath.Join(repoRoot, "config/tillr/charters/git-lean/workflows/work-then-judge@v1.json"),
			},
		},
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
		{
			name:        "tillr-gate/goaffected narrowed to TestSelectionRules reads statemap and tillr-roll",
			importPath:  "github.com/mschulkind-oss/tillr-gate/goaffected",
			activeTests: []string{"TestSelectionRules"},
			wantRO: []string{
				filepath.Join(repoRoot, "tools/statemap"),
				filepath.Join(repoRoot, "tools/tillr-roll"),
			},
		},
		{
			name:        "tillr-gate/goaffected narrowed to TestOverBudgetPackageRunsTargetedTestsPreMerge reads tools/tillr-roll",
			importPath:  "github.com/mschulkind-oss/tillr-gate/goaffected",
			activeTests: []string{"TestOverBudgetPackageRunsTargetedTestsPreMerge"},
			wantRO: []string{
				filepath.Join(repoRoot, "tools/tillr-roll"),
			},
		},
		{
			name:        "tillr-gate/goaffected narrowed to TestSelectAffectedPackagesContractConsumers reads contract consumers",
			importPath:  "github.com/mschulkind-oss/tillr-gate/goaffected",
			activeTests: []string{"TestSelectAffectedPackagesContractConsumers"},
			wantRO: []string{
				filepath.Join(repoRoot, "tools/tillr-drain"),
				filepath.Join(repoRoot, "tools/tillr-item"),
				filepath.Join(repoRoot, "tools/tillr-loop"),
				filepath.Join(repoRoot, "tools/tillr-roll"),
				filepath.Join(repoRoot, "tools/tillr-view"),
			},
		},
		{
			name:        "tillr-gate/shards narrowed to TestDrainNameParity reads statemap and tillr-roll",
			importPath:  "github.com/mschulkind-oss/tillr-gate/shards",
			activeTests: []string{"TestDrainNameParity"},
			wantRO: []string{
				filepath.Join(repoRoot, "tools/statemap"),
				filepath.Join(repoRoot, "tools/tillr-roll"),
			},
		},
		{
			name:        "tillr-gate shard with TestCheckExceedsPreGateBudgetRepoPolicy reads config/tillr/gate-policy.json",
			importPath:  "github.com/mschulkind-oss/tillr-gate",
			activeTests: []string{"TestCheckExceedsPreGateBudgetRepoPolicy"},
			wantRO: []string{
				filepath.Join(repoRoot, "config/tillr/gate-policy.json"),
			},
		},
		{
			name:        "tillr-watch lint test reads repo policy inputs",
			importPath:  "github.com/mschulkind-oss/tillr-watch",
			activeTests: []string{"TestConditionUnprobedOpenRule"},
			wantRO: []string{
				filepath.Join(repoRoot, ".tillr.toml"),
				filepath.Join(repoRoot, "config/tillr/gate-policy.json"),
			},
		},
		{
			name:        "tillr-bridge git-lean charter test reads config/tillr/charters",
			importPath:  "github.com/mschulkind-oss/tillr-bridge",
			activeTests: []string{"TestSyncCleanlyAgainstGitLeanCharterStore"},
			wantRO: []string{
				filepath.Join(repoRoot, "config/tillr/charters"),
			},
		},
		{
			name:        "tillr-cli doctor charter tests read config/tillr/charters",
			importPath:  "github.com/mschulkind-oss/tillr-cli",
			activeTests: []string{"TestDoctorCharterStoreMismatchWarning", "TestDoctorCharterValidation", "TestDoctorGitLeanCharterEndToEnd"},
			wantRO: []string{
				filepath.Join(repoRoot, "config/tillr/charters"),
			},
		},
		{
			name:        "tillr-drain repository settings test reads .tillr.toml",
			importPath:  "github.com/mschulkind-oss/tillr-drain",
			activeTests: []string{"TestRepositorySettingsLoadPackSyncRegenerator"},
			wantRO: []string{
				filepath.Join(repoRoot, ".tillr.toml"),
			},
		},
		{
			name:        "tillr-drain auditsched tests read code-audit fixtures",
			importPath:  "github.com/mschulkind-oss/tillr-drain/internal/auditsched",
			activeTests: []string{"TestCodeAuditRewrittenTrunkReanchorsOnce"},
			wantRO: []string{
				filepath.Join(repoRoot, "config/tillr/loops/code-audit.json"),
				filepath.Join(repoRoot, "config/tillr/playbooks/code-audit.md"),
			},
		},
		{
			name:        "tillr-drain workflow check directory test reads config/tillr/charters",
			importPath:  "github.com/mschulkind-oss/tillr-drain",
			activeTests: []string{"TestWorkflowCheckDirectory"},
			wantRO: []string{
				filepath.Join(repoRoot, "config/tillr/charters"),
			},
		},
		{
			name:        "tillr-loop hook flag parity test reads tillr-drain internal/scratchclean and statemap",
			importPath:  "github.com/mschulkind-oss/tillr-loop/loop",
			activeTests: []string{"TestHookDispatchMatchesDrainFlagCases"},
			wantRO: []string{
				filepath.Join(repoRoot, "tools/tillr-drain/internal/scratchclean"),
				filepath.Join(repoRoot, "tools/statemap"),
			},
		},
		{
			name:        "tillr-store charter tests read config/tillr/charters",
			importPath:  "github.com/mschulkind-oss/tillr-store",
			activeTests: []string{"TestInitReportsDefinitionCharter", "TestCheckReportsActiveGitLeanCharter"},
			wantRO: []string{
				filepath.Join(repoRoot, "config/tillr/charters"),
			},
			denyRO: []string{
				filepath.Join(repoRoot, "tools/statemap"),
			},
		},
		{
			name:        "tillr-store drain-building tests read statemap",
			importPath:  "github.com/mschulkind-oss/tillr-store",
			activeTests: []string{"TestInitAloneSupportsEveryReadFace"},
			wantRO: []string{
				filepath.Join(repoRoot, "tools/statemap"),
			},
		},
		{
			name:        "tillr-cli unscoped statemap read reaches tillr-cli tests without repoRoot",
			importPath:  "github.com/mschulkind-oss/tillr-cli",
			activeTests: []string{"TestDoctorFailingChecks"},
			wantRO: []string{
				filepath.Join(repoRoot, "tools/statemap"),
			},
		},
		{
			name:        "tillr-drain/keep drain-building test reads statemap",
			importPath:  "github.com/mschulkind-oss/tillr-drain/keep",
			activeTests: []string{"TestJustTillrRestartEndToEndRecordsRequestAndQuietsAlert"},
			wantRO: []string{
				filepath.Join(repoRoot, "tools/statemap"),
			},
		},
		{
			name:        "tillr-drain/keep non-drain-building test does not read statemap",
			importPath:  "github.com/mschulkind-oss/tillr-drain/keep",
			activeTests: []string{"TestKeepContractProcessAndStop"},
			denyRO: []string{
				filepath.Join(repoRoot, "tools/statemap"),
			},
		},
		{
			name:        "tillr-drain/drain codeAuditLoop test reads code-audit fixtures",
			importPath:  "github.com/mschulkind-oss/tillr-drain/drain",
			activeTests: []string{"TestDetachedAuditEveryTenLandingsTakesNoLane"},
			wantRO: []string{
				filepath.Join(repoRoot, "config/tillr/loops/code-audit.json"),
				filepath.Join(repoRoot, "config/tillr/playbooks/code-audit.md"),
			},
		},
		{
			name:        "tillr-drain/drain unrelated test does not read code-audit fixtures",
			importPath:  "github.com/mschulkind-oss/tillr-drain/drain",
			activeTests: []string{"TestWhaleDutyActorAddressesForegroundHandoff"},
			denyRO: []string{
				filepath.Join(repoRoot, "config/tillr/loops/code-audit.json"),
				filepath.Join(repoRoot, "config/tillr/playbooks/code-audit.md"),
			},
		},
		{
			name:        "tillr-trace git-lean test reads config/tillr/charters",
			importPath:  "github.com/mschulkind-oss/tillr-trace",
			activeTests: []string{"TestGitLeanCharterStoreInspectsCleanly"},
			wantRO: []string{
				filepath.Join(repoRoot, "config/tillr/charters"),
			},
		},
		{
			name:        "tillr-view git-lean charter tests read config/tillr/charters",
			importPath:  "github.com/mschulkind-oss/tillr-view",
			activeTests: []string{"TestSnapshotCharterGitLeanAndDefault", "TestStatuslineGitLeanCharter", "TestWaitingGitLeanCharterRendersQueuedBlockedClosed"},
			wantRO: []string{
				filepath.Join(repoRoot, "config/tillr/charters"),
			},
		},
		{
			name:        "tillr-watch git-lean charter tests read config/tillr/charters",
			importPath:  "github.com/mschulkind-oss/tillr-watch",
			activeTests: []string{"TestShippedRulesLintCleanAgainstGitLeanCharter", "TestShippedRulesEvaluateCleanOnEmptyGitLeanStore", "TestGitLeanCharterLintRejectsUnknownCharterOperand"},
			wantRO: []string{
				filepath.Join(repoRoot, "config/tillr/charters"),
			},
		},
		{
			name:        "tillr-drain/drain git-lean charter tests read config/tillr/charters",
			importPath:  "github.com/mschulkind-oss/tillr-drain/drain",
			activeTests: []string{"TestGitLeanCharterLoadsAndValidates"},
			wantRO: []string{
				filepath.Join(repoRoot, "config/tillr/charters"),
			},
		},
		{
			name:        "tillr-drain/internal/stager reads both shipped brief templates without a test scope",
			importPath:  "github.com/mschulkind-oss/tillr-drain/internal/stager",
			activeTests: []string{"TestEdgeInputs"},
			wantRO: []string{
				filepath.Join(repoRoot, "config/tillr/charters/git-lean/brief-template.md"),
				filepath.Join(repoRoot, "tools/tillr-run/backends/brief-template.md"),
			},
			denyRO: []string{
				filepath.Join(repoRoot, "config/tillr/brief-template.md"),
			},
		},
		{
			name:        "tillr-drain/internal/reviewcheck design-style test reads config/tillr/compliance",
			importPath:  "github.com/mschulkind-oss/tillr-drain/internal/reviewcheck",
			activeTests: []string{"TestComplianceShippedDesignStyleEnforcesWalkthroughAndProse"},
			wantRO: []string{
				filepath.Join(repoRoot, "config/tillr/compliance"),
			},
		},
		{
			name:        "tillr-item/item git-lean lifecycle test reads config/tillr/charters",
			importPath:  "github.com/mschulkind-oss/tillr-item/item",
			activeTests: []string{"TestGitLeanCharterLifecycle"},
			wantRO: []string{
				filepath.Join(repoRoot, "config/tillr/charters"),
			},
		},
		{
			name:        "tillr/definition git-lean tests read config/tillr/charters",
			importPath:  "github.com/mschulkind-oss/tillr/definition",
			activeTests: []string{"TestGitLeanShippedDefinition", "TestGitLeanDefinitionValidationRejectsUndeclaredTransitionTarget"},
			wantRO: []string{
				filepath.Join(repoRoot, "config/tillr/charters"),
			},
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
			for _, deny := range tc.denyRO {
				if slices.Contains(pol.ReadOnly, deny) {
					t.Errorf("policy unexpectedly grants %s in ReadOnly (activeTests=%v)", deny, tc.activeTests)
				}
			}
			for _, want := range tc.wantRO {
				if !slices.Contains(pol.ReadOnly, want) {
					t.Errorf("policy missing %s in ReadOnly (activeTests=%v)", want, tc.activeTests)
				}
			}
		})
	}
}

func TestShardsLandlockPolicyGrantsTillrViewForTillrBuilders(t *testing.T) {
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
	degradedPkgInfo := make(map[string]PkgInfo, len(graph.PkgInfo))
	for k, v := range graph.PkgInfo {
		if k == "github.com/mschulkind-oss/tillr-view" {
			continue
		}
		degradedPkgInfo[k] = v
	}

	wantView := filepath.Join(repoRoot, "tools/tillr-view")
	cases := []struct {
		name        string
		importPath  string
		activeTests []string
	}{
		{
			name:        "installprefix unscoped",
			importPath:  "github.com/mschulkind-oss/tillr/installprefix",
			activeTests: nil,
		},
		{
			name:        "installprefix scoped to TestInstalledPrefixRunsOutsideTheCheckout",
			importPath:  "github.com/mschulkind-oss/tillr/installprefix",
			activeTests: []string{"TestInstalledPrefixRunsOutsideTheCheckout"},
		},
		{
			name:        "scenario unscoped",
			importPath:  "github.com/mschulkind-oss/tillr/scenario",
			activeTests: nil,
		},
		{
			name:        "scenario scoped to TestScenarioConflictRepair",
			importPath:  "github.com/mschulkind-oss/tillr/scenario",
			activeTests: []string{"TestScenarioConflictRepair"},
		},
		{
			name:        "tillrdocs unscoped",
			importPath:  "github.com/mschulkind-oss/tillr/tillrdocs",
			activeTests: nil,
		},
		{
			name:        "tillrdocs scoped to build-binary tests",
			importPath:  "github.com/mschulkind-oss/tillr/tillrdocs",
			activeTests: []string{"TestConsumerContractHelpPositiveAndNegative", "TestExplicitStoreRecipeCommandsAnswerHelp", "TestExplicitStoreRecipeRunsOutsideGit", "TestFacesHelpFixtureError"},
		},
	}

	for _, graphMode := range []struct {
		label   string
		pkgInfo map[string]PkgInfo
	}{
		{label: "full-graph", pkgInfo: graph.PkgInfo},
		{label: "missing-tillr-view-in-graph", pkgInfo: degradedPkgInfo},
	} {
		for _, tc := range cases {
			t.Run(graphMode.label+"/"+tc.name, func(t *testing.T) {
				info, ok := graph.PkgInfo[tc.importPath]
				if !ok {
					t.Fatalf("missing %s in graph", tc.importPath)
				}
				edge := edges[tc.importPath]
				rp, bd, mr := ResolveLandlockEdgePaths(edge, graphMode.pkgInfo, tc.activeTests)
				selfBD, selfMR := SelfBuildPaths(tc.importPath, graphMode.pkgInfo)
				pol := landlock.BuildPolicy(landlock.PolicyOptions{
					RepoRoot:    repoRoot,
					PackageDirs: []string{filepath.Join(repoRoot, info.DirRel)},
					ModuleRoots: append(append([]string{filepath.Join(repoRoot, info.Module)}, selfMR...), mr...),
					ReadPaths:   rp,
					BuildDirs:   append(selfBD, bd...),
					ScratchDir:  t.TempDir(),
				})
				if !slices.Contains(pol.ReadOnly, wantView) {
					t.Errorf("policy missing %s in ReadOnly (activeTests=%v)", wantView, tc.activeTests)
				}
				if slices.Contains(pol.ReadDirOnly, wantView) {
					t.Errorf("policy unexpectedly keeps %s in ReadDirOnly despite ReadOnly grant", wantView)
				}
			})
		}
	}
}
