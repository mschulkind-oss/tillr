package goaffected

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr/testbudgets"
)

// topLevelTestRE matches top-level Test*, Fuzz*, and Example* functions in Go test files,
// matching TOP_LEVEL_TEST_RE in tools/gate/go_affected.py without lookahead.
var topLevelTestRE = regexp.MustCompile(
	`(?m)^func\s+(?:(Test(?:[^a-z\W]\w*)?)\s*\(\s*\w+\s+\*testing\.T\b|(Fuzz(?:[^a-z\W]\w*)?)\s*\(\s*\w+\s+\*testing\.F\b|(Example(?:[^a-z\W]\w*)?)\s*\(\s*\))`,
)

// ResolvedBuilds holds the per-target resolved build input files and missing build targets for an edge.
type ResolvedBuilds struct {
	PerTarget map[string][]string
	Missing   map[string]bool
}

// SelectedPackage represents one selected test package in the selection output.
type SelectedPackage struct {
	ImportPath     string          `json:"import_path"`
	Module         string          `json:"module"`
	DirRel         string          `json:"dir_rel"`
	TestFiles      []string        `json:"test_files"`
	Reason         string          `json:"reason"`
	SelectedTests  []string        `json:"selected_tests"`
	HasEdge        bool            `json:"has_edge"`
	EdgeDigest     *string         `json:"edge_digest"`
	ResolvedBuilds *ResolvedBuilds `json:"-"`
}

// Selection is the result of SelectAffectedPackages, matching the JSON schema of --select-only.
type Selection struct {
	SelectionMs            int64               `json:"selection_ms"`
	Modules                []string            `json:"modules"`
	Selected               []SelectedPackage   `json:"selected"`
	FloorModules           []string            `json:"floor_modules"`
	DeferredPostMerge      []string            `json:"deferred_post_merge,omitempty"`
	DeferredOverBudget     []string            `json:"deferred_over_budget,omitempty"`
	DeferredPostMergeTests map[string][]string `json:"deferred_post_merge_tests,omitempty"`
	Graph                  *Graph              `json:"-"`
	EdgeCache              *EdgeDigestCache    `json:"-"`
}

// DeferredProofPackages lists packages whose subprocess-heavy integration suites are
// proved after the merge (go-test-tillr-drain) rather than in pre-merge go-affected
// (D-GR53, D-GR54). Used as fallback when pre_gate_budget_ms is not configured.
var DeferredProofPackages = map[string]bool{
	"github.com/mschulkind-oss/tillr-drain/drain": true,
	"github.com/mschulkind-oss/tillr/scenario":    true,
}

// ResolveDeferredPackages computes the set of packages deferred out of pre-merge
// go-affected based on config/tillr/gate-policy.json (pre_gate_budget_ms and
// post_merge_packages) and measured package costs in tools/go-test-durations.json.
// When pre_gate_budget_ms is not configured, it falls back to DeferredProofPackages.
func ResolveDeferredPackages(root string) (deferred, postMerge, overBudget map[string]bool) {
	policy, absent, err := testbudgets.ReadRepo(root)
	if err != nil || absent || !policy.Present || policy.PreGateBudgetMS == nil {
		return DeferredProofPackages, nil, nil
	}
	deferred = make(map[string]bool)
	postMerge = make(map[string]bool)
	overBudget = make(map[string]bool)
	for _, pkg := range policy.PostMergePackages {
		deferred[pkg] = true
		postMerge[pkg] = true
	}
	durations := LoadDurations(root)
	for pkg, tests := range durations {
		if deferred[pkg] {
			continue
		}
		var totalSec float64
		for _, sec := range tests {
			totalSec += sec
		}
		cpuMS := int64(math.Round(totalSec * 1000))
		if policy.PackageExceedsPreGateBudget(cpuMS) {
			deferred[pkg] = true
			overBudget[pkg] = true
		}
	}
	return deferred, postMerge, overBudget
}

// ResolvePostMergeTests returns the per-package map of test names deferred out of
// pre-merge go-affected via config/tillr/gate-policy.json (test_budgets.post_merge_tests).
func ResolvePostMergeTests(root string) map[string]map[string]bool {
	policy, absent, err := testbudgets.ReadRepo(root)
	if err != nil || absent || !policy.Present {
		return nil
	}
	return policy.PostMergeTestMap()
}

// SelectAffectedPackages computes which Go test packages are affected by changed paths,
// using DeferredProofPackages as the default dropped-package set.
func SelectAffectedPackages(
	root string,
	changed []string,
	dropModules map[string]bool,
	graph *Graph,
	edges map[string]EdgeSpec,
) (*Selection, error) {
	return SelectAffectedPackagesWithDrop(root, changed, dropModules, nil, graph, edges)
}

// SelectOptions configures SelectAffectedPackagesWithOptions.
type SelectOptions struct {
	DropModules  map[string]bool
	DropPackages map[string]bool
	Graph        *Graph
	Edges        map[string]EdgeSpec
	EdgeCache    *EdgeDigestCache
	// CommentOnly marks changed Go files whose base and tip differ only in ordinary comments
	// (see CommentOnlyGoChanges). Such files do not select their package's tests or the tests of
	// importing packages, unless a declared test edge reads them.
	CommentOnly map[string]bool
}

// SelectAffectedPackagesWithDrop computes which Go test packages are affected by changed paths.
// When dropPackages is nil, DeferredProofPackages is used; pass an empty non-nil map to include
// deferred packages.
func SelectAffectedPackagesWithDrop(
	root string,
	changed []string,
	dropModules map[string]bool,
	dropPackages map[string]bool,
	graph *Graph,
	edges map[string]EdgeSpec,
) (*Selection, error) {
	return SelectAffectedPackagesWithOptions(root, changed, SelectOptions{
		DropModules:  dropModules,
		DropPackages: dropPackages,
		Graph:        graph,
		Edges:        edges,
	})
}

func normalizeChangedPaths(changed []string) []string {
	norm := make([]string, 0, len(changed))
	for _, p := range changed {
		if strings.TrimSpace(p) == "" {
			continue
		}
		cleaned := path.Clean(filepath.ToSlash(p))
		cleaned = strings.TrimLeft(cleaned, "./")
		norm = append(norm, cleaned)
	}
	return norm
}

func isNonGoDocPath(p string) bool {
	return strings.HasSuffix(strings.ToLower(p), ".md")
}

// readByAnyEdge reports whether a declared test edge reads p, in which case a comment-only edit
// still counts as an input change.
func readByAnyEdge(p string, edges map[string]EdgeSpec) bool {
	for _, e := range edges {
		for _, r := range e.Reads {
			if PathMatchesRead(p, r) {
				return true
			}
		}
	}
	return false
}

func relevantChangedPaths(modules []string, edges map[string]EdgeSpec, dropPkgSet map[string]bool, normChanged []string) []string {
	var allReads []string
	for ip, e := range edges {
		if dropPkgSet[ip] {
			continue
		}
		allReads = append(allReads, e.Reads...)
	}

	var relevant []string
	for _, p := range normChanged {
		isMod := false
		for _, m := range modules {
			if p == m || strings.HasPrefix(p, m+"/") {
				isMod = true
				break
			}
		}
		if isMod && !isNonGoDocPath(p) {
			relevant = append(relevant, p)
			continue
		}
		for _, r := range allReads {
			if PathMatchesRead(p, r) {
				relevant = append(relevant, p)
				break
			}
		}
	}
	return relevant
}

// HasAffectedInputs reports whether any changed path affects a tillr Go module
// or matches a declared non-deferred Go test input in tools/gate/go-test-edges.json.
// Non-Go documentation files (*.md) inside a Go module only count when matched
// by a declared test edge.
func HasAffectedInputs(root string, changed []string) (bool, error) {
	normChanged := normalizeChangedPaths(changed)
	if len(normChanged) == 0 {
		return false, nil
	}
	resolvedRoot := resolvePath(root)
	modules, err := DiscoverTillrModules(resolvedRoot)
	if err != nil {
		return false, err
	}
	edges, err := LoadEdges(resolvedRoot)
	if err != nil {
		return false, err
	}
	dropPkgSet, _, _ := ResolveDeferredPackages(resolvedRoot)
	relevant := relevantChangedPaths(modules, edges, dropPkgSet, normChanged)
	return len(relevant) > 0, nil
}

// SelectAffectedPackagesWithOptions computes which Go test packages are affected by changed paths.
func SelectAffectedPackagesWithOptions(
	root string,
	changed []string,
	opts SelectOptions,
) (*Selection, error) {
	dropModules := opts.DropModules
	dropPackages := opts.DropPackages
	graph := opts.Graph
	edges := opts.Edges
	commentOnly := opts.CommentOnly
	started := time.Now()
	resolvedRoot := resolvePath(root)

	var modules []string
	if graph != nil {
		modules = make([]string, len(graph.Modules))
		copy(modules, graph.Modules)
	} else {
		var err error
		modules, err = DiscoverTillrModules(resolvedRoot)
		if err != nil {
			return nil, err
		}
	}
	if modules == nil {
		modules = []string{}
	}

	if edges == nil {
		var err error
		edges, err = LoadEdges(resolvedRoot)
		if err != nil {
			return nil, err
		}
	}

	var dropPkgSet, postMergeSet, overBudgetSet map[string]bool
	var postMergeTests map[string]map[string]bool
	if dropPackages != nil {
		dropPkgSet = dropPackages
	} else {
		dropPkgSet, postMergeSet, overBudgetSet = ResolveDeferredPackages(resolvedRoot)
		postMergeTests = ResolvePostMergeTests(resolvedRoot)
	}

	normChanged := normalizeChangedPaths(changed)
	relevant := relevantChangedPaths(modules, edges, dropPkgSet, normChanged)

	if len(relevant) == 0 {
		return &Selection{
			SelectionMs:  time.Since(started).Milliseconds(),
			Modules:      modules,
			Selected:     []SelectedPackage{},
			FloorModules: []string{},
		}, nil
	}

	if graph == nil {
		var err error
		needed := selectNeededModules(resolvedRoot, modules, relevant, normChanged, edges, dropModules, dropPkgSet, overBudgetSet)
		graph, err = loadTillrGraphForModules(resolvedRoot, modules, needed, false)
		if err != nil {
			return nil, err
		}
	}

	failedModules := graph.FailedModules
	pkgInfo := graph.PkgInfo
	testDeps := graph.TestDeps
	dirToPkg := graph.DirToPkg
	moduleTestPkgs := graph.ModuleTestPkgs

	reasons := make(map[string]string)
	priority := map[string]int{"changed": 4, "import": 3, "edge": 2, "floor": 1}
	mark := func(pkg, reason string) {
		if prev, ok := reasons[pkg]; !ok || priority[reason] > priority[prev] {
			reasons[pkg] = reason
		}
	}

	changedPkgs := make(map[string]bool)
	changedFiles := make(map[string][]string)
	floorTriggers := make(map[string]bool)
	wholePkgSelected := make(map[string]bool)
	matchedScopedBuilds := make(map[string][]string)
	matchedScopedReads := make(map[string][]string)
	matchedContractTests := make(map[string][]string)

	// Step 1: Changed paths -> packages or floor triggers.
	for _, p := range relevant {
		var ownerMod string
		for _, m := range modules {
			if p == m || strings.HasPrefix(p, m+"/") {
				ownerMod = m
				break
			}
		}
		if ownerMod == "" {
			continue
		}
		if failedModules[ownerMod] {
			floorTriggers[ownerMod] = true
			continue
		}
		if p == ownerMod+"/go.mod" || p == ownerMod+"/go.sum" {
			floorTriggers[ownerMod] = true
			continue
		}
		immDir := PosixDirname(p)
		if !isDir(filepath.Join(resolvedRoot, filepath.FromSlash(immDir))) {
			floorTriggers[ownerMod] = true
			continue
		}
		cur := immDir
		var placed string
		for {
			if ip, ok := dirToPkg[cur]; ok {
				placed = ip
				break
			}
			if cur == ownerMod || !strings.Contains(cur, "/") {
				break
			}
			cur = PosixDirname(cur)
		}
		if placed == "" {
			floorTriggers[ownerMod] = true
		} else {
			if commentOnly[p] && !readByAnyEdge(p, edges) {
				continue
			}
			if !strings.HasSuffix(p, "_test.go") {
				changedPkgs[placed] = true
			}
			if pkgInfo[placed].HasTests {
				if PosixDirname(p) == pkgInfo[placed].DirRel {
					changedFiles[placed] = append(changedFiles[placed], path.Base(p))
				}
				mark(placed, "changed")
				wholePkgSelected[placed] = true
			}
		}
	}

	// Step 2: Importers (reverse import graph across all tillr modules).
	if len(changedPkgs) > 0 {
		for ip, info := range pkgInfo {
			if !info.HasTests {
				continue
			}
			if setsIntersect(testDeps[ip], changedPkgs) {
				mark(ip, "import")
				wholePkgSelected[ip] = true
			}
		}
	}

	// Step 3: Declared edges (builds + reads).
	for testPkg, edge := range edges {
		if dropPkgSet[testPkg] {
			continue
		}
		info, ok := pkgInfo[testPkg]
		if !ok || !info.HasTests {
			continue
		}
		var matchedBuilds []string
		for _, target := range edge.Builds {
			if changedPkgs[target] {
				matchedBuilds = append(matchedBuilds, target)
				continue
			}
			if tinfo, tok := pkgInfo[target]; tok && setsIntersect(tinfo.Deps, changedPkgs) {
				matchedBuilds = append(matchedBuilds, target)
			}
		}
		var matchedReads []string
		for _, rule := range edge.Reads {
			for _, p := range normChanged {
				if PathMatchesRead(p, rule) {
					matchedReads = append(matchedReads, rule)
					break
				}
			}
		}
		if len(matchedBuilds) > 0 || len(matchedReads) > 0 {
			mark(testPkg, "edge")
			allScoped := true
			for _, target := range matchedBuilds {
				if _, has := edge.BuildTests[target]; !has {
					allScoped = false
					break
				}
			}
			if allScoped {
				for _, r := range matchedReads {
					if _, has := edge.ReadTests[r]; !has {
						allScoped = false
						break
					}
				}
			}
			if !allScoped {
				wholePkgSelected[testPkg] = true
			} else {
				if len(matchedBuilds) > 0 {
					matchedScopedBuilds[testPkg] = matchedBuilds
				}
				if len(matchedReads) > 0 {
					matchedScopedReads[testPkg] = matchedReads
				}
			}
		}
	}

	// Step 3b: Contract consumer selection (D-UC8).
	// Whenever tools/<provider>/contract/... changes, select the contract tests of every
	// consumer utility declaring an expectation on <provider>.
	changedContractProviders := changedContractProviderSet(normChanged)
	if len(changedContractProviders) > 0 {
		for _, mod := range modules {
			if dropModules[mod] {
				continue
			}
			consumerName := strings.TrimPrefix(mod, "tools/")
			expected := readExpectedProviders(resolvedRoot, mod, consumerName)
			if !setsIntersect(expected, changedContractProviders) {
				continue
			}
			for _, ip := range moduleTestPkgs[mod] {
				if dropPkgSet[ip] {
					continue
				}
				info := pkgInfo[ip]
				ctests, err := ScanPackageContractTests(resolvedRoot, info.DirRel, info.TestFiles)
				if err != nil {
					return nil, err
				}
				if len(ctests) == 0 {
					continue
				}
				mark(ip, "edge")
				matchedContractTests[ip] = append(matchedContractTests[ip], ctests...)
			}
		}
	}

	// Step 4: Floor (unplaceable changes -> module + modules replacing it).
	floorModules := []string{}
	var failedFloorMods []string
	if len(floorTriggers) > 0 {
		dependents := ModuleReplaceDependents(resolvedRoot, modules)
		expanded := make(map[string]bool, len(floorTriggers))
		for trig := range floorTriggers {
			expanded[trig] = true
			for dep := range dependents[trig] {
				expanded[dep] = true
			}
		}
		floorModules = make([]string, 0, len(expanded))
		for mod := range expanded {
			floorModules = append(floorModules, mod)
		}
		sort.Strings(floorModules)
		for _, mod := range floorModules {
			if failedModules[mod] {
				if !dropModules[mod] {
					failedFloorMods = append(failedFloorMods, mod)
				}
				continue
			}
			for _, ip := range moduleTestPkgs[mod] {
				mark(ip, "floor")
				wholePkgSelected[ip] = true
			}
		}
	}

	reasonKeys := make([]string, 0, len(reasons))
	for ip := range reasons {
		reasonKeys = append(reasonKeys, ip)
	}
	sort.Strings(reasonKeys)

	selected := []SelectedPackage{}
	var deferredPostMerge []string
	var deferredOverBudget []string
	var deferredPostMergeTests map[string][]string
	edgeCache := opts.EdgeCache
	if edgeCache == nil {
		edgeCache = NewEdgeDigestCache()
	}
	for _, ip := range reasonKeys {
		info := pkgInfo[ip]
		if dropModules[info.Module] {
			continue
		}
		var targetedTests []string
		if dropPkgSet[ip] {
			if postMergeSet[ip] {
				deferredPostMerge = append(deferredPostMerge, ip)
				continue
			}
			if !overBudgetSet[ip] {
				continue
			}
			// An over-budget package changed directly runs only the tests in the
			// changed test files and in the test files paired with changed sources.
			var err error
			targetedTests, err = changedFileTests(resolvedRoot, info, changedFiles[ip])
			if err != nil {
				return nil, err
			}
			if len(targetedTests) == 0 {
				deferredOverBudget = append(deferredOverBudget, ip)
				continue
			}
		}
		edge, hasEdge := edges[ip]
		var selectedTests []string
		if targetedTests != nil {
			selectedTests = targetedTests
		} else if !wholePkgSelected[ip] {
			buildTargets := matchedScopedBuilds[ip]
			readRules := matchedScopedReads[ip]
			contractTests := matchedContractTests[ip]
			if len(buildTargets) > 0 || len(readRules) > 0 || len(contractTests) > 0 {
				var wantedList []string
				wantedSet := make(map[string]bool)
				for _, target := range buildTargets {
					for _, tname := range edge.BuildTests[target] {
						if tname != "TestEdgeInputs" && !wantedSet[tname] {
							wantedSet[tname] = true
							wantedList = append(wantedList, tname)
						}
					}
				}
				for _, rule := range readRules {
					for _, tname := range edge.ReadTests[rule] {
						if tname != "TestEdgeInputs" && !wantedSet[tname] {
							wantedSet[tname] = true
							wantedList = append(wantedList, tname)
						}
					}
				}
				for _, tname := range contractTests {
					if tname != "TestEdgeInputs" && !wantedSet[tname] {
						wantedSet[tname] = true
						wantedList = append(wantedList, tname)
					}
				}
				pkgTests, err := ScanPackageTests(resolvedRoot, info.DirRel, info.TestFiles)
				if err != nil {
					return nil, err
				}
				ordered := make([]string, 0, len(wantedList))
				orderedSet := make(map[string]bool, len(wantedList))
				for _, t := range pkgTests {
					if wantedSet[t] {
						ordered = append(ordered, t)
						orderedSet[t] = true
					}
				}
				for _, t := range wantedList {
					if !orderedSet[t] {
						ordered = append(ordered, t)
					}
				}
				selectedTests = ordered
			}
		}

		if excl := postMergeTests[ip]; len(excl) > 0 {
			candidates := selectedTests
			if candidates == nil {
				var err error
				candidates, err = ScanPackageTests(resolvedRoot, info.DirRel, info.TestFiles)
				if err != nil {
					return nil, err
				}
			}
			var kept []string
			var excluded []string
			hasRunnable := false
			for _, t := range candidates {
				if excl[t] {
					excluded = append(excluded, t)
					continue
				}
				if t != "TestEdgeInputs" {
					hasRunnable = true
				}
				kept = append(kept, t)
			}
			if len(excluded) > 0 {
				if deferredPostMergeTests == nil {
					deferredPostMergeTests = make(map[string][]string)
				}
				deferredPostMergeTests[ip] = excluded
				if !hasRunnable {
					continue
				}
				selectedTests = kept
			}
		}

		var rb *ResolvedBuilds
		var digestPtr *string
		if hasEdge {
			rb = ResolveEdgeBuildsWithCache(resolvedRoot, edge, pkgInfo, edgeCache)
			dig, err := ComputeEdgeDigestWithCache(resolvedRoot, edge, pkgInfo, selectedTests, rb, edgeCache)
			if err != nil {
				return nil, err
			}
			digestPtr = &dig
		}
		testFiles := info.TestFiles
		if testFiles == nil {
			testFiles = []string{}
		}
		selected = append(selected, SelectedPackage{
			ImportPath:     ip,
			Module:         info.Module,
			DirRel:         info.DirRel,
			TestFiles:      testFiles,
			Reason:         reasons[ip],
			SelectedTests:  selectedTests,
			HasEdge:        hasEdge,
			EdgeDigest:     digestPtr,
			ResolvedBuilds: rb,
		})
	}

	for _, mod := range failedFloorMods {
		selected = append(selected, SelectedPackage{
			ImportPath:    "./...",
			Module:        mod,
			DirRel:        mod,
			TestFiles:     []string{},
			Reason:        "floor",
			SelectedTests: nil,
			HasEdge:       false,
			EdgeDigest:    nil,
		})
	}

	return &Selection{
		SelectionMs:            time.Since(started).Milliseconds(),
		Modules:                modules,
		Selected:               selected,
		FloorModules:           floorModules,
		DeferredPostMerge:      deferredPostMerge,
		DeferredOverBudget:     deferredOverBudget,
		DeferredPostMergeTests: deferredPostMergeTests,
		Graph:                  graph,
		EdgeCache:              edgeCache,
	}, nil
}

// changedFileTests returns the top-level Test* names declared in the changed
// *_test.go files of a package and in the <stem>_test.go files paired with its
// changed <stem>.go files. Names are in sorted file order, without duplicates.
func changedFileTests(root string, info PkgInfo, changed []string) ([]string, error) {
	have := make(map[string]bool, len(info.TestFiles))
	for _, f := range info.TestFiles {
		have[f] = true
	}
	wanted := make(map[string]bool)
	for _, f := range changed {
		if !strings.HasSuffix(f, ".go") {
			continue
		}
		tf := f
		if !strings.HasSuffix(f, "_test.go") {
			tf = strings.TrimSuffix(f, ".go") + "_test.go"
		}
		if have[tf] {
			wanted[tf] = true
		}
	}
	if len(wanted) == 0 {
		return nil, nil
	}
	files := make([]string, 0, len(wanted))
	for f := range wanted {
		files = append(files, f)
	}
	sort.Strings(files)
	names, err := ScanPackageTests(root, info.DirRel, files)
	if err != nil {
		return nil, err
	}
	var tests []string
	for _, n := range names {
		if strings.HasPrefix(n, "Test") {
			tests = append(tests, n)
		}
	}
	return tests, nil
}

// ScanPackageTests scans top-level Test*, Fuzz*, and Example* functions from Go test source files.
func ScanPackageTests(root string, dirRel string, testFiles []string) ([]string, error) {
	pkgDir := filepath.Join(root, filepath.FromSlash(dirRel))
	if !isDir(pkgDir) {
		return []string{}, nil
	}
	files := testFiles
	if len(files) == 0 {
		matches, err := filepath.Glob(filepath.Join(pkgDir, "*_test.go"))
		if err != nil {
			return nil, err
		}
		files = make([]string, 0, len(matches))
		for _, m := range matches {
			files = append(files, filepath.Base(m))
		}
		sort.Strings(files)
	}
	var seen []string
	seenSet := make(map[string]bool)
	for _, fname := range files {
		raw, err := os.ReadFile(filepath.Join(pkgDir, fname))
		if err != nil {
			continue
		}
		for _, match := range topLevelTestRE.FindAllStringSubmatch(string(raw), -1) {
			name := match[1]
			if name == "" {
				name = match[2]
			}
			if name == "" {
				name = match[3]
			}
			if name != "" && name != "TestMain" && !seenSet[name] {
				seenSet[name] = true
				seen = append(seen, name)
			}
		}
	}
	return seen, nil
}

type dirWalkKey struct {
	root       string
	rule       string
	skipMirror bool
}

type rootRelKey struct {
	root string
	rel  string
}

type cachedDirWalk struct {
	files   []string
	missing bool
}

type cachedFile struct {
	data       []byte
	unreadable bool
}

type cachedTargetBuild struct {
	files   []string
	missing bool
}

// EdgeDigestCache caches directory walks, package file listings, file contents,
// and computed edge digests across ResolveEdgeBuildsWithCache and ComputeEdgeDigestWithCache calls.
type EdgeDigestCache struct {
	mu             sync.RWMutex
	dirWalks       map[dirWalkKey]cachedDirWalk
	fileData       map[rootRelKey]cachedFile
	pkgDirFiles    map[rootRelKey][]string
	resolvedBuilds map[rootRelKey]cachedTargetBuild
	edgeDigests    map[string]string
}

// NewEdgeDigestCache returns an initialized EdgeDigestCache.
func NewEdgeDigestCache() *EdgeDigestCache {
	return &EdgeDigestCache{
		dirWalks:       make(map[dirWalkKey]cachedDirWalk),
		fileData:       make(map[rootRelKey]cachedFile),
		pkgDirFiles:    make(map[rootRelKey][]string),
		resolvedBuilds: make(map[rootRelKey]cachedTargetBuild),
		edgeDigests:    make(map[string]string),
	}
}

// ResolveEdgeBuilds resolves all files in the transitive build dependency closure of each target in edge.Builds.
func ResolveEdgeBuilds(root string, edge EdgeSpec, pkgInfo map[string]PkgInfo) *ResolvedBuilds {
	return ResolveEdgeBuildsWithCache(root, edge, pkgInfo, nil)
}

// ResolveEdgeBuildsWithCache resolves all files in the transitive build dependency closure of each target in edge.Builds,
// reusing cached directory listings and target resolutions when cache is non-nil.
func ResolveEdgeBuildsWithCache(root string, edge EdgeSpec, pkgInfo map[string]PkgInfo, cache *EdgeDigestCache) *ResolvedBuilds {
	perTarget := make(map[string][]string, len(edge.Builds))
	missing := make(map[string]bool)

	for _, target := range edge.Builds {
		bkey := rootRelKey{root: root, rel: target}
		if cache != nil {
			cache.mu.RLock()
			cb, cached := cache.resolvedBuilds[bkey]
			cache.mu.RUnlock()
			if cached {
				if cb.missing {
					missing[target] = true
				} else {
					perTarget[target] = cb.files
				}
				continue
			}
		}

		info, ok := pkgInfo[target]
		if !ok {
			missing[target] = true
			if cache != nil {
				cache.mu.Lock()
				cache.resolvedBuilds[bkey] = cachedTargetBuild{missing: true}
				cache.mu.Unlock()
			}
			continue
		}
		fileSet := make(map[string]bool)
		mods := make(map[string]bool)
		closure := make(map[string]bool, len(info.Deps)+1)
		closure[target] = true
		for d := range info.Deps {
			closure[d] = true
		}
		for dep := range closure {
			dinfo, dok := pkgInfo[dep]
			if !dok {
				continue
			}
			mods[dinfo.Module] = true
			pkey := rootRelKey{root: root, rel: dinfo.DirRel}
			if cache != nil {
				cache.mu.RLock()
				cachedFiles, hasFiles := cache.pkgDirFiles[pkey]
				cache.mu.RUnlock()
				if hasFiles {
					for _, rel := range cachedFiles {
						fileSet[rel] = true
					}
					continue
				}
			}
			dpath := filepath.Join(root, filepath.FromSlash(dinfo.DirRel))
			entries, err := os.ReadDir(dpath)
			if err != nil {
				continue
			}
			var dirFiles []string
			for _, ent := range entries {
				typ := ent.Type()
				if typ.IsDir() {
					continue
				}
				full := filepath.Join(dpath, ent.Name())
				if typ.IsRegular() || isFile(full) {
					rel, rerr := filepath.Rel(root, full)
					if rerr == nil {
						relSlash := filepath.ToSlash(rel)
						fileSet[relSlash] = true
						dirFiles = append(dirFiles, relSlash)
					}
				}
			}
			if cache != nil {
				cache.mu.Lock()
				cache.pkgDirFiles[pkey] = dirFiles
				cache.mu.Unlock()
			}
		}
		for mod := range mods {
			for _, mf := range []string{"go.mod", "go.sum"} {
				mp := filepath.Join(root, filepath.FromSlash(mod), mf)
				if isFile(mp) {
					fileSet[mod+"/"+mf] = true
				}
			}
		}
		files := make([]string, 0, len(fileSet))
		for f := range fileSet {
			files = append(files, f)
		}
		sort.Strings(files)
		perTarget[target] = files
		if cache != nil {
			cache.mu.Lock()
			cache.resolvedBuilds[bkey] = cachedTargetBuild{files: files}
			cache.mu.Unlock()
		}
	}

	return &ResolvedBuilds{
		PerTarget: perTarget,
		Missing:   missing,
	}
}

// ComputeEdgeDigest computes the SHA-256 edge digest matching compute_edge_digest in tools/gate/go_affected.py.
func ComputeEdgeDigest(
	root string,
	edge EdgeSpec,
	pkgInfo map[string]PkgInfo,
	activeTests []string,
	resolvedBuilds *ResolvedBuilds,
) (string, error) {
	return ComputeEdgeDigestWithCache(root, edge, pkgInfo, activeTests, resolvedBuilds, nil)
}

// ComputeEdgeDigestWithCache computes the SHA-256 edge digest, reusing cached directory walks
// and file contents when cache is non-nil.
func ComputeEdgeDigestWithCache(
	root string,
	edge EdgeSpec,
	pkgInfo map[string]PkgInfo,
	activeTests []string,
	resolvedBuilds *ResolvedBuilds,
	cache *EdgeDigestCache,
) (string, error) {
	hasher := sha256.New()
	if resolvedBuilds == nil {
		resolvedBuilds = ResolveEdgeBuildsWithCache(root, edge, pkgInfo, cache)
	}

	var activeSet map[string]bool
	if activeTests != nil {
		activeSet = make(map[string]bool, len(activeTests))
		for _, t := range activeTests {
			activeSet[t] = true
		}
	}

	activeBuilds := make([]string, 0, len(edge.Builds))
	for _, target := range edge.Builds {
		if activeSet != nil {
			if btNames, hasBT := edge.BuildTests[target]; hasBT {
				hit := false
				for _, t := range btNames {
					if activeSet[t] {
						hit = true
						break
					}
				}
				if !hit {
					continue
				}
			}
		}
		activeBuilds = append(activeBuilds, target)
	}

	activeReads := make([]string, 0, len(edge.Reads))
	for _, rule := range edge.Reads {
		if activeSet != nil {
			if rtNames, hasRT := edge.ReadTests[rule]; hasRT {
				hit := false
				for _, t := range rtNames {
					if activeSet[t] {
						hit = true
						break
					}
				}
				if !hit {
					continue
				}
			}
		}
		activeReads = append(activeReads, rule)
	}

	var digestKey string
	if cache != nil {
		var kb strings.Builder
		kb.WriteString(root)
		kb.WriteByte('\x00')
		for _, target := range activeBuilds {
			kb.WriteString("b:")
			kb.WriteString(target)
			if resolvedBuilds.Missing[target] {
				kb.WriteString(":missing")
			} else if targetFiles, ok := resolvedBuilds.PerTarget[target]; !ok {
				kb.WriteString(":missing")
			} else {
				for _, bf := range targetFiles {
					kb.WriteByte(':')
					kb.WriteString(bf)
				}
			}
			kb.WriteByte('\x00')
		}
		for _, rule := range activeReads {
			kb.WriteString("r:")
			kb.WriteString(rule)
			kb.WriteByte('\x00')
		}
		digestKey = kb.String()
		cache.mu.RLock()
		cachedDigest, ok := cache.edgeDigests[digestKey]
		cache.mu.RUnlock()
		if ok {
			return cachedDigest, nil
		}
	}

	fileSet := make(map[string]bool)
	for _, target := range activeBuilds {
		if resolvedBuilds.Missing[target] {
			hasher.Write([]byte("missing-build:" + target + "\n"))
		} else if targetFiles, ok := resolvedBuilds.PerTarget[target]; ok {
			for _, bf := range targetFiles {
				fileSet[bf] = true
			}
		} else {
			hasher.Write([]byte("missing-build:" + target + "\n"))
		}
	}

	for _, rule := range activeReads {
		skipMirror := !strings.HasPrefix(rule, ExcludedPackMirrorPrefix)
		wkey := dirWalkKey{root: root, rule: strings.TrimRight(rule, "/"), skipMirror: skipMirror}
		if cache != nil {
			cache.mu.RLock()
			cw, hasCW := cache.dirWalks[wkey]
			cache.mu.RUnlock()
			if hasCW {
				if cw.missing {
					hasher.Write([]byte("missing-read:" + rule + "\n"))
				} else {
					for _, relSlash := range cw.files {
						fileSet[relSlash] = true
					}
				}
				continue
			}
		}

		rp := filepath.Join(root, filepath.FromSlash(strings.TrimRight(rule, "/")))
		info, err := os.Stat(rp)
		if err == nil && !info.IsDir() {
			rel, rerr := filepath.Rel(root, rp)
			if rerr == nil {
				relSlash := filepath.ToSlash(rel)
				fileSet[relSlash] = true
				if cache != nil {
					cache.mu.Lock()
					cache.dirWalks[wkey] = cachedDirWalk{files: []string{relSlash}}
					cache.mu.Unlock()
				}
			}
		} else if err == nil && info.IsDir() {
			excludedMirrorDir := strings.TrimSuffix(ExcludedPackMirrorPrefix, "/")
			var walked []string
			walkErr := filepath.WalkDir(rp, func(p string, d fs.DirEntry, werr error) error {
				if werr != nil {
					return nil
				}
				rel, rerr := filepath.Rel(root, p)
				if rerr != nil {
					return nil
				}
				relSlash := filepath.ToSlash(rel)
				if d.IsDir() {
					name := d.Name()
					if name == ".git" || name == "node_modules" || name == "__pycache__" {
						return filepath.SkipDir
					}
					if skipMirror && (relSlash == excludedMirrorDir || strings.HasPrefix(relSlash, ExcludedPackMirrorPrefix)) {
						return filepath.SkipDir
					}
					return nil
				}
				if d.Type()&os.ModeSymlink != 0 && isDir(p) {
					return nil
				}
				if skipMirror && strings.HasPrefix(relSlash, ExcludedPackMirrorPrefix) {
					return nil
				}
				fileSet[relSlash] = true
				walked = append(walked, relSlash)
				return nil
			})
			if walkErr != nil {
				return "", walkErr
			}
			if cache != nil {
				cache.mu.Lock()
				cache.dirWalks[wkey] = cachedDirWalk{files: walked}
				cache.mu.Unlock()
			}
		} else {
			hasher.Write([]byte("missing-read:" + rule + "\n"))
			if cache != nil {
				cache.mu.Lock()
				cache.dirWalks[wkey] = cachedDirWalk{missing: true}
				cache.mu.Unlock()
			}
		}
	}

	sortedFiles := make([]string, 0, len(fileSet))
	for f := range fileSet {
		sortedFiles = append(sortedFiles, f)
	}
	sort.Strings(sortedFiles)

	var buf []byte
	if cache == nil {
		buf = make([]byte, 32*1024)
	}
	for _, rel := range sortedFiles {
		hasher.Write([]byte(rel))
		hasher.Write([]byte{0})
		if cache != nil {
			fkey := rootRelKey{root: root, rel: rel}
			cache.mu.RLock()
			cf, hasCF := cache.fileData[fkey]
			cache.mu.RUnlock()
			if !hasCF {
				raw, rerr := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
				cf = cachedFile{data: raw, unreadable: rerr != nil}
				cache.mu.Lock()
				cache.fileData[fkey] = cf
				cache.mu.Unlock()
			}
			if cf.unreadable {
				hasher.Write([]byte("<unreadable>"))
			} else {
				hasher.Write(cf.data)
			}
		} else {
			f, err := os.Open(filepath.Join(root, filepath.FromSlash(rel)))
			if err != nil {
				hasher.Write([]byte("<unreadable>"))
			} else {
				_, cerr := io.CopyBuffer(hasher, f, buf)
				_ = f.Close()
				if cerr != nil {
					hasher.Write([]byte("<unreadable>"))
				}
			}
		}
		hasher.Write([]byte{0})
	}
	sum := hex.EncodeToString(hasher.Sum(nil))
	if cache != nil && digestKey != "" {
		cache.mu.Lock()
		cache.edgeDigests[digestKey] = sum
		cache.mu.Unlock()
	}
	return sum, nil
}

func setsIntersect(a, b map[string]bool) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	for k := range a {
		if b[k] {
			return true
		}
	}
	return false
}

func isTillrUtilityName(name string) bool {
	return name == "tillr" || strings.HasPrefix(name, "tillr-")
}

func changedContractProviderSet(normChanged []string) map[string]bool {
	providers := make(map[string]bool)
	for _, p := range normChanged {
		rest, ok := strings.CutPrefix(p, "tools/")
		if !ok {
			continue
		}
		parts := strings.SplitN(rest, "/", 3)
		if len(parts) >= 2 && isTillrUtilityName(parts[0]) && parts[1] == "contract" {
			providers[parts[0]] = true
		}
	}
	return providers
}

func readExpectedProviders(root, mod, consumerName string) map[string]bool {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(mod), "contract", "expects"))
	if err != nil {
		return nil
	}
	providers := make(map[string]bool)
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 && isTillrUtilityName(fields[1]) {
			providers[fields[1]] = true
			continue
		}
		if strings.HasPrefix(fields[0], "item-") {
			providers["tillr-item"] = true
			continue
		}
		if consumerName == "tillr-view" {
			switch fields[0] {
			case "name-set", "record", "field", "symbol", "store-write":
				providers["tillr-drain"] = true
			}
		}
	}
	return providers
}

func isContractTestFile(fname string) bool {
	return fname == "contract_test.go" ||
		strings.HasSuffix(fname, "_contract_test.go") ||
		(strings.HasPrefix(fname, "contract_") && strings.HasSuffix(fname, "_test.go"))
}

// ScanPackageContractTests returns the contract test names in dirRel (tests in
// contract*_test.go / *_contract_test.go files, plus any Test*Contract* function).
func ScanPackageContractTests(root string, dirRel string, testFiles []string) ([]string, error) {
	pkgDir := filepath.Join(root, filepath.FromSlash(dirRel))
	if !isDir(pkgDir) {
		return nil, nil
	}
	files := testFiles
	if len(files) == 0 {
		matches, err := filepath.Glob(filepath.Join(pkgDir, "*_test.go"))
		if err != nil {
			return nil, err
		}
		files = make([]string, 0, len(matches))
		for _, m := range matches {
			files = append(files, filepath.Base(m))
		}
		sort.Strings(files)
	}
	var seen []string
	seenSet := make(map[string]bool)
	for _, fname := range files {
		raw, err := os.ReadFile(filepath.Join(pkgDir, fname))
		if err != nil {
			continue
		}
		contractFile := isContractTestFile(fname)
		for _, match := range topLevelTestRE.FindAllStringSubmatch(string(raw), -1) {
			name := match[1]
			if name == "" {
				name = match[2]
			}
			if name == "" {
				name = match[3]
			}
			if name == "" || name == "TestMain" {
				continue
			}
			if !contractFile && !strings.Contains(name, "Contract") {
				continue
			}
			if !seenSet[name] {
				seenSet[name] = true
				seen = append(seen, name)
			}
		}
	}
	return seen, nil
}

func readModuleImportPath(root, mod string) (string, bool) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(mod), "go.mod"))
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if idx := strings.Index(line, "//"); idx >= 0 {
			line = line[:idx]
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "module" {
			return fields[1], true
		}
	}
	return "", false
}

func dirHasGoFiles(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, ent := range entries {
		if !ent.IsDir() && strings.HasSuffix(ent.Name(), ".go") {
			return true
		}
	}
	return false
}

func selectNeededModules(
	root string,
	modules []string,
	relevant []string,
	normChanged []string,
	edges map[string]EdgeSpec,
	dropModules map[string]bool,
	dropPkgSet map[string]bool,
	overBudgetSet map[string]bool,
) []string {
	type modPrefix struct {
		mod    string
		prefix string
	}
	prefixes := make([]modPrefix, 0, len(modules))
	for _, mod := range modules {
		imp, ok := readModuleImportPath(root, mod)
		if !ok {
			return modules
		}
		prefixes = append(prefixes, modPrefix{mod: mod, prefix: imp})
	}
	// Longest module path first in case one module path is a prefix of another.
	sort.Slice(prefixes, func(i, j int) bool {
		return len(prefixes[i].prefix) > len(prefixes[j].prefix)
	})
	modForImport := func(ip string) (string, bool) {
		for _, mp := range prefixes {
			if ip == mp.prefix || strings.HasPrefix(ip, mp.prefix+"/") {
				return mp.mod, true
			}
		}
		return "", false
	}

	needed := make(map[string]bool)
	needDependents := make(map[string]bool)
	for _, p := range relevant {
		for _, m := range modules {
			if p == m || strings.HasPrefix(p, m+"/") {
				needed[m] = true
				if !strings.HasSuffix(p, "_test.go") ||
					!isFile(filepath.Join(root, filepath.FromSlash(p))) ||
					!dirHasGoFiles(filepath.Join(root, filepath.FromSlash(PosixDirname(p)))) {
					needDependents[m] = true
				}
				break
			}
		}
	}
	if len(needDependents) > 0 {
		dependents := ModuleReplaceDependents(root, modules)
		for m := range needDependents {
			for dep := range dependents[m] {
				needed[dep] = true
			}
		}
	}

	for testPkg, edge := range edges {
		if dropPkgSet[testPkg] && !overBudgetSet[testPkg] {
			continue
		}
		matched := false
		for _, rule := range edge.Reads {
			for _, p := range normChanged {
				if PathMatchesRead(p, rule) {
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
		if !matched {
			for _, target := range edge.Builds {
				tmod, ok := modForImport(target)
				if !ok {
					return modules
				}
				if needed[tmod] {
					matched = true
					break
				}
			}
		}
		if matched {
			testMod, ok := modForImport(testPkg)
			if !ok {
				return modules
			}
			needed[testMod] = true
			for _, target := range edge.Builds {
				tmod, ok := modForImport(target)
				if !ok {
					return modules
				}
				needed[tmod] = true
			}
		}
	}

	changedContractProviders := changedContractProviderSet(normChanged)
	if len(changedContractProviders) > 0 {
		for _, mod := range modules {
			if dropModules[mod] {
				continue
			}
			consumerName := strings.TrimPrefix(mod, "tools/")
			expected := readExpectedProviders(root, mod, consumerName)
			if setsIntersect(expected, changedContractProviders) {
				needed[mod] = true
			}
		}
	}

	// Close needed under forward replace dependencies and edge.Builds targets of
	// any selected module so PkgInfo, TestDeps, and ResolveEdgeBuilds contain all
	// in-repo packages imported or built by any needed module.
	if len(needed) > 0 {
		deps := moduleReplaceDependencies(root, modules)
		changed := true
		for changed {
			changed = false
			for m := range needed {
				for dep := range deps[m] {
					if !needed[dep] {
						needed[dep] = true
						changed = true
					}
				}
			}
			for testPkg, edge := range edges {
				if dropPkgSet[testPkg] && !overBudgetSet[testPkg] {
					continue
				}
				testMod, ok := modForImport(testPkg)
				if !ok {
					return modules
				}
				if !needed[testMod] {
					continue
				}
				for _, target := range edge.Builds {
					tmod, ok := modForImport(target)
					if !ok {
						return modules
					}
					if !needed[tmod] {
						needed[tmod] = true
						changed = true
					}
				}
			}
		}
	}

	out := make([]string, 0, len(needed))
	for _, m := range modules {
		if needed[m] {
			out = append(out, m)
		}
	}
	return out
}
