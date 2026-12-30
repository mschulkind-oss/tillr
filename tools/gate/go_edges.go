package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

const edgeModulePrefix = "github.com/mschulkind-oss/"

// childGoCommandRE matches a command variable assigned from a go build or go test child
// process and captures the rest of the line, which holds the remaining arguments.
var childGoCommandRE = regexp.MustCompile(`(\w+)\s*:?=\s*exec\.Command(?:Context)?\(([^\n]*"go"\s*,[^\n]*"(?:build|test)"[^\n]*)`)

var (
	stringLiteralRE = regexp.MustCompile(`"([^"\n]*)"`)
	identRE         = regexp.MustCompile(`\b[A-Za-z_]\w*\b`)
	tillrSegmentRE  = regexp.MustCompile(`^tillr(?:-[a-z0-9-]+)?$`)
)

// edgePackageDir maps an edge manifest package key to its tools/ directory, or "" when the
// key is not under a tillr module.
func edgePackageDir(pkg string) string {
	rest, ok := strings.CutPrefix(pkg, edgeModulePrefix)
	if !ok || rest == "" {
		return ""
	}
	if rest == "tillr-repo-gate" {
		return filepath.Join("tools", "gate")
	}
	if sub, ok := strings.CutPrefix(rest, "tillr-repo-gate/"); ok {
		return filepath.Join("tools", "gate", filepath.FromSlash(sub))
	}
	if sub, ok := strings.CutPrefix(rest, "tillr/tools/"); ok {
		return filepath.Join("tools", filepath.FromSlash(sub))
	}
	return filepath.Join("tools", filepath.FromSlash(rest))
}

// childTarget is one intra-tools go build or go test target a test file starts.
type childTarget struct {
	importPath string
	wildcard   bool // ./... covers every package of the module
}

type testFileScan struct {
	files      []string
	edgeInputs bool
	targets    []childTarget
	targetFile map[string]string
}

// edgeParityFindings checks that every manifest key is a real tools/ test package whose
// *_test.go reads TILLR_GATE_EDGE_INPUTS, and that every intra-tools go build or go test
// target a test file starts appears in that package's builds.
func edgeParityFindings(root string) ([]string, error) {
	edges, err := loadGoTestEdges(root)
	if err != nil {
		return nil, err
	}
	modules, err := discoverTillrModules(root)
	if err != nil {
		return nil, err
	}
	if info, err := os.Stat(filepath.Join(root, "tools", "gate", "go.mod")); err == nil && !info.IsDir() {
		modules = append(modules, "tools/gate")
	}
	knownModules := make(map[string]bool, len(modules))
	for _, mod := range modules {
		if mod == "tools/gate" {
			knownModules["tillr-repo-gate"] = true
		} else {
			knownModules[strings.TrimPrefix(mod, "tools/")] = true
		}
	}
	// Collect every package directory once, then scan them concurrently: the check runs in the
	// fast-check budget and reading every test file serially does not fit it.
	var dirs []string
	for _, mod := range modules {
		modRoot := filepath.Join(root, mod)
		err := filepath.WalkDir(modRoot, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() {
				return nil
			}
			if path != modRoot && (d.Name() == "vendor" || d.Name() == "testdata" || d.Name() == "node_modules" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			dirs = append(dirs, path)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	scans := make(map[string]testFileScan, len(dirs))
	scanErrs := make(map[string]error)
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 16)
	for _, dir := range dirs {
		wg.Add(1)
		sem <- struct{}{}
		go func(dir string) {
			defer wg.Done()
			defer func() { <-sem }()
			sc, err := scanTestFiles(dir)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				scanErrs[dir] = err
				return
			}
			scans[dir] = sc
		}(dir)
	}
	wg.Wait()
	scan := func(dir string) (testFileScan, error) {
		if sc, ok := scans[dir]; ok {
			return sc, nil
		}
		if err, ok := scanErrs[dir]; ok {
			return testFileScan{}, err
		}
		return scanTestFiles(dir)
	}
	var findings []string
	pkgs := make([]string, 0, len(edges))
	for pkg := range edges {
		pkgs = append(pkgs, pkg)
	}
	sort.Strings(pkgs)
	for _, pkg := range pkgs {
		dir := edgePackageDir(pkg)
		if dir == "" {
			findings = append(findings, fmt.Sprintf("%s: key does not resolve to a tools/ Go package", pkg))
			continue
		}
		sc, err := scan(filepath.Join(root, dir))
		if err != nil {
			findings = append(findings, fmt.Sprintf("%s: key does not resolve to a tools/ Go test package (%s)", pkg, dir))
			continue
		}
		if len(sc.files) == 0 {
			findings = append(findings, fmt.Sprintf("%s: %s holds no *_test.go file", pkg, dir))
			continue
		}
		if !sc.edgeInputs {
			findings = append(findings, fmt.Sprintf("%s: no *_test.go file in %s reads TILLR_GATE_EDGE_INPUTS", pkg, dir))
		}
	}
	for _, dir := range dirs {
		sc := scans[dir]
		if len(sc.targets) == 0 {
			continue
		}
		rel, err := filepath.Rel(root, dir)
		if err != nil {
			return nil, err
		}
		relSlash := filepath.ToSlash(rel)
		var pkg string
		if relSlash == "tools/gate" {
			pkg = edgeModulePrefix + "tillr-repo-gate"
		} else if sub, ok := strings.CutPrefix(relSlash, "tools/gate/"); ok {
			pkg = edgeModulePrefix + "tillr-repo-gate/" + sub
		} else {
			pkg = edgeModulePrefix + strings.TrimPrefix(relSlash, "tools/")
		}
		for _, tg := range sc.targets {
			modName, _, _ := strings.Cut(strings.TrimPrefix(tg.importPath, edgeModulePrefix), "/")
			if !knownModules[modName] {
				continue
			}
			if !buildDeclared(edges[pkg].Builds, tg) {
				findings = append(findings, fmt.Sprintf("%s: %s runs go build or go test on %s without declaring it in tools/gate/go-test-edges.json builds", pkg, sc.targetFile[tg.importPath], tg.importPath))
			}
		}
	}
	sort.Strings(findings)
	return findings, nil
}

func buildDeclared(builds []string, tg childTarget) bool {
	for _, b := range builds {
		if b == tg.importPath || (tg.wildcard && strings.HasPrefix(b, tg.importPath+"/")) {
			return true
		}
	}
	return false
}

func scanTestFiles(dir string) (testFileScan, error) {
	out := testFileScan{targetFile: map[string]string{}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out, err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return out, err
		}
		out.files = append(out.files, e.Name())
		text := string(raw)
		if strings.Contains(text, "TILLR_GATE_EDGE_INPUTS") {
			out.edgeInputs = true
		}
		if !strings.Contains(text, `"go"`) {
			continue
		}
		for _, tg := range childGoTargets(text) {
			if _, seen := out.targetFile[tg.importPath]; !seen {
				out.targets = append(out.targets, tg)
				out.targetFile[tg.importPath] = e.Name()
			}
		}
	}
	return out, nil
}

// childGoTargets resolves every go build or go test child command in text whose go -C or
// Dir expression names a tillr module (through up to three levels of variable assignment)
// to the import path of the package it builds or tests.
func childGoTargets(text string) []childTarget {
	var out []childTarget
	// Run the regexp only on lines that can match: it is the dominant cost of the check.
	var all [][]int
	for off := 0; off < len(text); {
		end := strings.IndexByte(text[off:], '\n')
		if end < 0 {
			end = len(text) - off
		}
		line := text[off : off+end]
		if strings.Contains(line, "exec.Command") && strings.Contains(line, `"go"`) {
			if loc := childGoCommandRE.FindStringSubmatchIndex(line); loc != nil {
				for i := range loc {
					loc[i] += off
				}
				all = append(all, loc)
			}
		}
		off += end + 1
	}
	for n, loc := range all {
		name := text[loc[2]:loc[3]]
		args := text[loc[4]:loc[5]]
		// The command variable may be reassigned; its Dir belongs to this command only up to
		// the next assignment of the same name.
		scope := text[loc[1]:]
		if n+1 < len(all) {
			scope = text[loc[1]:all[n+1][0]]
		}
		var dirExprs []string
		if i := strings.Index(args, `"-C"`); i >= 0 {
			rest := args[i+4:]
			if j := strings.Index(rest, `"-`); j >= 0 {
				rest = rest[:j]
			}
			dirExprs = append(dirExprs, rest)
		}
		if expr, ok := assignedExpr(scope, name+".Dir"); ok {
			dirExprs = append(dirExprs, expr)
		}
		for _, expr := range dirExprs {
			segs := moduleSegments(text, expr, 3)
			if len(segs) == 0 {
				continue
			}
			base := edgeModulePrefix + strings.Join(segs, "/")
			pkgArgs := 0
			for _, lit := range stringLiteralRE.FindAllStringSubmatch(args, -1) {
				v := lit[1]
				switch {
				case v == ".":
					out = append(out, childTarget{importPath: base})
					pkgArgs++
				case v == "./...":
					out = append(out, childTarget{importPath: base, wildcard: true})
					pkgArgs++
				case strings.HasPrefix(v, "./") && !strings.Contains(v, "..."):
					out = append(out, childTarget{importPath: base + "/" + strings.TrimPrefix(v, "./")})
					pkgArgs++
				}
			}
			if pkgArgs == 0 {
				out = append(out, childTarget{importPath: base, wildcard: true})
			}
		}
	}
	return out
}

// moduleSegments returns the tools/ module name (as a one-element slice) named by the string literals of expr, or nil when expr names no tillr module.
func moduleSegments(text, expr string, depth int) []string {
	var segs []string
	for _, lit := range stringLiteralRE.FindAllStringSubmatch(expr, -1) {
		for _, part := range strings.Split(lit[1], "/") {
			if len(segs) == 0 && tillrSegmentRE.MatchString(part) {
				segs = append(segs, part)
			}
		}
	}
	if len(segs) > 0 || depth == 0 {
		return segs
	}
	stripped := stringLiteralRE.ReplaceAllString(expr, "")
	for _, id := range identRE.FindAllString(stripped, -1) {
		if a, ok := assignedExpr(text, id); ok {
			if sub := moduleSegments(text, a, depth-1); len(sub) > 0 {
				return sub
			}
		}
	}
	return nil
}

type goTestEdgeEntry struct {
	Builds     []string            `json:"builds"`
	Reads      []string            `json:"reads"`
	BuildTests map[string][]string `json:"build_tests"`
	ReadTests  map[string][]string `json:"read_tests"`
}

func discoverTillrModules(root string) ([]string, error) {
	var modules []string
	if info, err := os.Stat(filepath.Join(root, "tools", "tillr", "go.mod")); err == nil && !info.IsDir() {
		modules = append(modules, "tools/tillr")
	}
	matches, err := filepath.Glob(filepath.Join(root, "tools", "tillr-*", "go.mod"))
	if err != nil {
		return nil, err
	}
	sort.Strings(matches)
	for _, m := range matches {
		modules = append(modules, "tools/"+filepath.Base(filepath.Dir(m)))
	}
	return modules, nil
}

func loadGoTestEdges(root string) (map[string]goTestEdgeEntry, error) {
	path := filepath.Join(root, "tools", "gate", "go-test-edges.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]goTestEdgeEntry{}, nil
		}
		return nil, err
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawMap); err != nil {
		return nil, fmt.Errorf("%s: expected JSON object: %w", path, err)
	}
	out := make(map[string]goTestEdgeEntry, len(rawMap))
	for pkg, itemRaw := range rawMap {
		var entry goTestEdgeEntry
		if err := json.Unmarshal(itemRaw, &entry); err != nil {
			return nil, fmt.Errorf("%s: invalid entry for %q: %w", path, pkg, err)
		}
		for mapName, m := range map[string]struct {
			tests   map[string][]string
			allowed []string
			listKey string
		}{
			"build_tests": {entry.BuildTests, entry.Builds, "builds"},
			"read_tests":  {entry.ReadTests, entry.Reads, "reads"},
		} {
			allowed := make(map[string]bool, len(m.allowed))
			for _, k := range m.allowed {
				allowed[k] = true
			}
			for rule, names := range m.tests {
				if !allowed[rule] {
					return nil, fmt.Errorf("%s: %s.%s key %q must appear in %s.%s", path, pkg, mapName, rule, pkg, m.listKey)
				}
				if len(names) == 0 {
					return nil, fmt.Errorf("%s: %s.%s[%q] must be a non-empty list of test names", path, pkg, mapName, rule)
				}
				for _, name := range names {
					if strings.TrimSpace(name) == "" || name != strings.TrimSpace(name) {
						return nil, fmt.Errorf("%s: %s.%s[%q] must be a non-empty list of test names", path, pkg, mapName, rule)
					}
				}
			}
		}
		out[pkg] = entry
	}
	return out, nil
}

type sourceScanningEdgeSpec struct {
	pkg               string
	testName          string
	includeRootModule bool
}

var sourceScanningEdges = []sourceScanningEdgeSpec{
	{
		pkg:               "github.com/mschulkind-oss/tillr/definition",
		testName:          "TestNameOnlyInOneConstantAndOnlyLifecycleConsumers",
		includeRootModule: true,
	},
	{
		pkg:               "github.com/mschulkind-oss/tillr/store",
		testName:          "TestEveryStoreProgramFlushesTheSQLiteTraceOnExit",
		includeRootModule: false,
	},
	{
		pkg:               "github.com/mschulkind-oss/tillr/conformance",
		testName:          "TestContracts",
		includeRootModule: true,
	},
}

func missingSourceScanningEdges(root string) ([]string, error) {
	edges, err := loadGoTestEdges(root)
	if err != nil {
		return nil, err
	}
	modules, err := discoverTillrModules(root)
	if err != nil {
		return nil, err
	}
	var findings []string
	for _, spec := range sourceScanningEdges {
		entry, ok := edges[spec.pkg]
		if !ok {
			findings = append(findings, fmt.Sprintf("%s: missing entry in tools/gate/go-test-edges.json", spec.pkg))
			continue
		}
		reads := make(map[string]bool, len(entry.Reads))
		for _, r := range entry.Reads {
			reads[r] = true
		}
		for _, mod := range modules {
			if !spec.includeRootModule && mod == "tools/tillr" {
				continue
			}
			rule := mod + "/"
			if !reads[rule] {
				findings = append(findings, fmt.Sprintf("%s: missing %q in tools/gate/go-test-edges.json reads", spec.pkg, rule))
				continue
			}
			tests := entry.ReadTests[rule]
			found := false
			for _, tn := range tests {
				if tn == spec.testName {
					found = true
					break
				}
			}
			if !found {
				findings = append(findings, fmt.Sprintf("%s: missing %q in tools/gate/go-test-edges.json read_tests[%q]", spec.pkg, spec.testName, rule))
			}
		}
	}
	return findings, nil
}

// buildTargetFindings reports every builds target that names no Go package under
// tools/: the gate grants a target's dependency closure from the package graph, so
// a target that is not a package (a module path with no root package, or a module
// named for a directory it is not in) is silently granted nothing.
func buildTargetFindings(root string) ([]string, error) {
	edges, err := loadGoTestEdges(root)
	if err != nil {
		return nil, err
	}
	var findings []string
	for pkg, entry := range edges {
		for _, target := range entry.Builds {
			dir := edgePackageDir(target)
			if dir == "" || !holdsGoPackage(filepath.Join(root, dir)) {
				findings = append(findings, fmt.Sprintf("%s: builds target %s is not a Go package under tools/", pkg, target))
			}
		}
	}
	sort.Strings(findings)
	return findings, nil
}

// holdsGoPackage reports whether dir holds a non-test .go file.
func holdsGoPackage(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if n := e.Name(); !e.IsDir() && strings.HasSuffix(n, ".go") && !strings.HasSuffix(n, "_test.go") {
			return true
		}
	}
	return false
}

// edgeRepoRoot returns the nearest directory at or above start that holds
// tools/gate/go-test-edges.json, so the check reads the repository manifest whether it runs
// from the repository root or from inside tools/gate. Without a manifest it returns start.
func edgeRepoRoot(start string) string {
	for dir := start; ; {
		if info, err := os.Stat(filepath.Join(dir, "tools", "gate", "go-test-edges.json")); err == nil && !info.IsDir() {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return start
		}
		dir = parent
	}
}

func cmdGoEdges(args []string) int {
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "go-edges: could not judge: %v\n", err)
		return 4
	}
	root := edgeRepoRoot(cwd)
	findings, err := missingSourceScanningEdges(root)
	if err != nil {
		if os.IsNotExist(err) || os.IsPermission(err) {
			fmt.Fprintf(os.Stderr, "go-edges: could not judge: %v\n", err)
			return 4
		}
		fmt.Printf("go-edges: %v\n", err)
		return 1
	}
	parity, err := edgeParityFindings(root)
	if err != nil {
		fmt.Printf("go-edges: %v\n", err)
		return 1
	}
	findings = append(findings, parity...)
	targets, err := buildTargetFindings(root)
	if err != nil {
		fmt.Printf("go-edges: %v\n", err)
		return 1
	}
	findings = append(findings, targets...)
	for _, f := range findings {
		fmt.Printf("go-edges: %s\n", f)
	}
	if len(findings) > 0 {
		return 1
	}
	return 0
}

// assignedExpr returns the right-hand side of the first line in text that assigns to lhs
// with = or :=.
func assignedExpr(text, lhs string) (string, bool) {
	for off := 0; ; {
		i := strings.Index(text[off:], lhs)
		if i < 0 {
			return "", false
		}
		start := off + i
		off = start + len(lhs)
		if start > 0 {
			if c := text[start-1]; c == '_' || c == '.' || (c >= '0' && c <= '9') || (c|0x20 >= 'a' && c|0x20 <= 'z') {
				continue
			}
		}
		rest := strings.TrimLeft(text[off:], " \t")
		rest = strings.TrimPrefix(rest, ":")
		if !strings.HasPrefix(rest, "=") || strings.HasPrefix(rest, "==") {
			continue
		}
		rest = rest[1:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			rest = rest[:nl]
		}
		return strings.TrimSpace(rest), true
	}
}
