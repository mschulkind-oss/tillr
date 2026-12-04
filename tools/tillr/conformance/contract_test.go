package conformance_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const tillrModulePrefix = "github.com/mschulkind-oss/"

type reachInKind string

const (
	riImport reachInKind = "import"
	riSQL    reachInKind = "sql"
	riExec   reachInKind = "exec"
	riExpect reachInKind = "expect"
)

type reachInRule struct {
	ID       string
	Consumer string
	Provider string
	Kind     reachInKind
	Target   string // optional: table name, entry name, or "" for any
}

// baselineReachInIDs is the closed set of Section 10 reach-in IDs remaining at Slice 5
// (docs/design/tillr-utility-contracts.md §10, D-UC9). Already-cleared IDs (RI-01,
// RI-05..RI-15, RI-49..RI-50) are excluded; the active allowlist may only shrink from
// this set.
var baselineReachInIDs = map[string]bool{
	"RI-02": true, "RI-03": true, "RI-04": true,
	"RI-16": true, "RI-17": true, "RI-18": true, "RI-19": true, "RI-20": true, "RI-21": true,
	"RI-22": true, "RI-23": true, "RI-24": true, "RI-25": true, "RI-26": true,
	"RI-27": true, "RI-28": true, "RI-29": true, "RI-30": true, "RI-31": true, "RI-32": true, "RI-33": true,
	"RI-34": true, "RI-35": true, "RI-36": true, "RI-37": true, "RI-38": true, "RI-39": true,
	"RI-40": true, "RI-41": true, "RI-42": true, "RI-43": true, "RI-44": true, "RI-45": true, "RI-46": true,
	"RI-47": true, "RI-48": true,
	"RI-51": true, "RI-52": true, "RI-53": true, "RI-54": true, "RI-55": true, "RI-56": true, "RI-57": true, "RI-58": true,
}

// currentReachInAllowlist lists the remaining Section 10 reach-ins at Slice 5.
// Each slice removes its cleared IDs; adding any ID not in baselineReachInIDs fails (D-UC9).
var currentReachInAllowlist = []reachInRule{
	// Slice 1d (tillr-view <-> tillr-drain, tillr-item)
	{ID: "RI-02", Consumer: "tillr-view", Provider: "tillr-drain", Kind: riImport},
	{ID: "RI-03", Consumer: "tillr-view", Provider: "tillr-drain", Kind: riSQL},
	{ID: "RI-04", Consumer: "tillr-view", Provider: "tillr-drain", Kind: riSQL},

	// Slice 6 / 13 (tillr-run <-> tillr-drain, tillr-item, tillr-view)
	{ID: "RI-16", Consumer: "tillr-drain", Provider: "tillr-run", Kind: riImport},
	{ID: "RI-17", Consumer: "tillr-drain", Provider: "tillr-run", Kind: riSQL},
	{ID: "RI-18", Consumer: "tillr-drain", Provider: "tillr-run", Kind: riExpect},
	{ID: "RI-18", Consumer: "tillr-item", Provider: "tillr-run", Kind: riSQL},
	{ID: "RI-18", Consumer: "tillr-item", Provider: "tillr-run", Kind: riExpect},
	{ID: "RI-19", Consumer: "tillr-drain", Provider: "tillr-run", Kind: riExec},
	{ID: "RI-20", Consumer: "tillr-view", Provider: "tillr-run", Kind: riSQL},
	{ID: "RI-20", Consumer: "tillr-item", Provider: "tillr-run", Kind: riExpect},
	{ID: "RI-21", Consumer: "tillr-run", Provider: "tillr-drain", Kind: riSQL},

	// Slice 7 (tillr-item <-> tillr-drain)
	{ID: "RI-22", Consumer: "tillr-drain", Provider: "tillr-item", Kind: riImport},
	{ID: "RI-22", Consumer: "tillr-item", Provider: "tillr-drain", Kind: riExpect},
	{ID: "RI-23", Consumer: "tillr-drain", Provider: "tillr-item", Kind: riSQL},
	{ID: "RI-23", Consumer: "tillr-item", Provider: "tillr-drain", Kind: riSQL},
	{ID: "RI-23", Consumer: "tillr-item", Provider: "tillr-drain", Kind: riExpect},
	{ID: "RI-24", Consumer: "tillr-item", Provider: "tillr-drain", Kind: riExpect},
	{ID: "RI-25", Consumer: "tillr-item", Provider: "tillr-drain", Kind: riExpect},
	{ID: "RI-26", Consumer: "tillr-drain", Provider: "tillr-item", Kind: riExec},

	// Slice 8 (tillr-land <-> tillr-drain, tillr-item)
	{ID: "RI-27", Consumer: "tillr-drain", Provider: "tillr-land", Kind: riImport},
	{ID: "RI-27", Consumer: "tillr-land", Provider: "tillr-drain", Kind: riImport},
	{ID: "RI-28", Consumer: "tillr-drain", Provider: "tillr-land", Kind: riSQL},
	{ID: "RI-29", Consumer: "tillr-land", Provider: "tillr-drain", Kind: riSQL},
	{ID: "RI-30", Consumer: "tillr-view", Provider: "tillr-land", Kind: riSQL},
	{ID: "RI-31", Consumer: "tillr-land", Provider: "tillr-item", Kind: riSQL},
	{ID: "RI-32", Consumer: "tillr-item", Provider: "tillr-land", Kind: riSQL},
	{ID: "RI-32", Consumer: "tillr-item", Provider: "tillr-land", Kind: riExpect},
	{ID: "RI-33", Consumer: "tillr-item", Provider: "tillr-land", Kind: riExpect},

	// Slice 9 (tillr-gate -> readers)
	{ID: "RI-34", Consumer: "tillr-drain", Provider: "tillr-gate", Kind: riImport},
	{ID: "RI-34", Consumer: "tillr-land", Provider: "tillr-gate", Kind: riImport},
	{ID: "RI-35", Consumer: "tillr-gate", Provider: "tillr-drain", Kind: riImport},
	{ID: "RI-36", Consumer: "tillr-loop", Provider: "tillr-gate", Kind: riExec},
	{ID: "RI-37", Consumer: "tillr-item", Provider: "tillr-drain", Kind: riExpect},
	{ID: "RI-38", Consumer: "tillr-drain", Provider: "tillr-gate", Kind: riExec},

	// Slice 10 (tillr library <-> utilities)
	{ID: "RI-40", Consumer: "*", Provider: "tillr", Kind: riImport},
	{ID: "RI-40", Consumer: "*", Provider: "tillr", Kind: riExpect},
	{ID: "RI-40", Consumer: "*", Provider: "tillr", Kind: riSQL},
	{ID: "RI-41", Consumer: "tillr", Provider: "tillr-item", Kind: riSQL},
	{ID: "RI-41", Consumer: "tillr", Provider: "tillr-drain", Kind: riSQL},
	{ID: "RI-41", Consumer: "tillr", Provider: "tillr-land", Kind: riSQL},
	{ID: "RI-41", Consumer: "tillr", Provider: "tillr-run", Kind: riSQL},
	{ID: "RI-45", Consumer: "tillr-view", Provider: "tillr", Kind: riImport},

	// Slice 14 (tillr-store, tillr-cli, tillr-watch)
	{ID: "RI-42", Consumer: "tillr-store", Provider: "*", Kind: riImport},
	{ID: "RI-42", Consumer: "tillr-watch", Provider: "*", Kind: riImport},
	{ID: "RI-42", Consumer: "tillr-view", Provider: "tillr-item", Kind: riSQL},
	{ID: "RI-42", Consumer: "tillr-drain", Provider: "tillr-item", Kind: riSQL},
	{ID: "RI-43", Consumer: "tillr-store", Provider: "*", Kind: riSQL},
	{ID: "RI-44", Consumer: "tillr-cli", Provider: "*", Kind: riExec},
	{ID: "RI-46", Consumer: "tillr-watch", Provider: "tillr-item", Kind: riSQL},
	{ID: "RI-46", Consumer: "tillr-watch", Provider: "tillr-drain", Kind: riSQL},

	// Slice 11 (tillr-loop)
	{ID: "RI-47", Consumer: "tillr-loop", Provider: "tillr-land", Kind: riExec},
	{ID: "RI-47", Consumer: "tillr-loop", Provider: "tillr-item", Kind: riExec},
	{ID: "RI-47", Consumer: "tillr-drain", Provider: "tillr-loop", Kind: riImport},
	{ID: "RI-48", Consumer: "tillr-loop", Provider: "tillr-item", Kind: riImport},

	// Slice 14 (tillr-cli doctor side-effect registration)
	{ID: "RI-42", Consumer: "tillr-cli", Provider: "tillr-drain", Kind: riImport},

	// Slice 6 (tillr-run reading items.title)
	{ID: "RI-21", Consumer: "tillr-run", Provider: "tillr-item", Kind: riSQL, Target: "items"},

	// Slice 12 (tillr-roll)
	{ID: "RI-51", Consumer: "tillr-roll", Provider: "tillr-land", Kind: riSQL},
	{ID: "RI-52", Consumer: "tillr-roll", Provider: "tillr-drain", Kind: riExec},
	{ID: "RI-52", Consumer: "tillr-roll", Provider: "tillr-view", Kind: riExec},

	// Slice 13 (tillr-trace, tillr-view)
	{ID: "RI-55", Consumer: "tillr-trace", Provider: "tillr-run", Kind: riSQL},
	{ID: "RI-55", Consumer: "tillr-trace", Provider: "tillr-drain", Kind: riSQL},
	{ID: "RI-57", Consumer: "tillr-view", Provider: "tillr-trace", Kind: riExec},

	// Bench helper in tools/tillr/bench invoking tillr-run
	{ID: "RI-19", Consumer: "tillr", Provider: "tillr-run", Kind: riExec},
}

type manifestEntry struct {
	kind   string
	fields []string
}

type utilityContract struct {
	name     string
	dir      string
	provides []manifestEntry
	expects  []manifestEntry
}

var (
	createTableRE = regexp.MustCompile(`(?i)\bCREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([a-z_][a-z0-9_]*)\b`)
	sqlStmtRE     = regexp.MustCompile(`(?is)\b(?:SELECT\b.*\bFROM|INSERT\s+(?:OR\s+\w+\s+)?INTO|UPDATE|DELETE\s+FROM)\b`)
	sqlTableRefRE = regexp.MustCompile(`(?i)\b(?:FROM|INTO|UPDATE|JOIN)\s+([a-z_][a-z0-9_]*)\b`)
	contractFnRE  = regexp.MustCompile(`(?m)^func\s+Test\w*Contract\w*\s*\(`)
)

// knownExtraTableOwners records tables whose DDL is historic or not in a current CREATE TABLE.
var knownExtraTableOwners = map[string]string{
	"item_grants":       "tillr-item",
	"schema_migrations": "tillr",
}

func TestContracts(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	findings, err := checkContracts(root, currentReachInAllowlist)
	if err != nil {
		t.Fatalf("checkContracts failed: %v", err)
	}
	for _, f := range findings {
		t.Errorf("contract check: %s", f)
	}
}

func checkContracts(root string, allowlist []reachInRule) ([]string, error) {
	var findings []string

	// 1. Validate allowlist monotonicity (D-UC9): no newly added IDs outside baselineReachInIDs.
	for _, r := range allowlist {
		if !baselineReachInIDs[r.ID] {
			findings = append(findings, fmt.Sprintf("allowlist contains disallowed or newly added reach-in ID %q (D-UC9)", r.ID))
		}
	}

	isAllowed := func(consumer, provider string, kind reachInKind, target string) bool {
		for _, r := range allowlist {
			if r.Kind != kind {
				continue
			}
			if r.Consumer != "*" && r.Consumer != consumer {
				continue
			}
			if r.Provider != "*" && r.Provider != provider {
				continue
			}
			if r.Target != "" && r.Target != target {
				continue
			}
			return true
		}
		return false
	}

	// 2. Discover all tools/tillr* utilities and load contract/{provides,expects}.
	toolsDir := filepath.Join(root, "tools")
	entries, err := os.ReadDir(toolsDir)
	if err != nil {
		return nil, err
	}
	var utilNames []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if name == "tillr" || strings.HasPrefix(name, "tillr-") {
			utilNames = append(utilNames, name)
		}
	}
	sort.Strings(utilNames)

	contracts := make(map[string]*utilityContract, len(utilNames))
	for _, name := range utilNames {
		dir := filepath.Join(toolsDir, name)
		c := &utilityContract{name: name, dir: dir}
		provPath := filepath.Join(dir, "contract", "provides")
		expPath := filepath.Join(dir, "contract", "expects")
		provEntries, err := parseManifestFile(provPath)
		if err != nil {
			findings = append(findings, fmt.Sprintf("%s: missing or unreadable contract/provides: %v", name, err))
		} else {
			c.provides = provEntries
		}
		expEntries, err := parseManifestFile(expPath)
		if err != nil {
			findings = append(findings, fmt.Sprintf("%s: missing or unreadable contract/expects: %v", name, err))
		} else {
			c.expects = expEntries
		}
		contracts[name] = c
	}

	// 3. Check every provides entry is pinned (file exists if referenced, and utility has a Contract test).
	for _, name := range utilNames {
		c := contracts[name]
		if len(c.provides) == 0 {
			continue
		}
		hasContractTest, err := utilityHasContractTest(c.dir)
		if err != nil {
			return nil, err
		}
		if !hasContractTest {
			findings = append(findings, fmt.Sprintf("%s: contract/provides has %d entries but utility has no Test*Contract* test", name, len(c.provides)))
		}
		for _, e := range c.provides {
			if e.kind == "route" || len(e.fields) < 2 {
				continue
			}
			last := e.fields[len(e.fields)-1]
			if !strings.HasPrefix(last, "/") && (strings.Contains(last, "/") || strings.HasSuffix(last, ".txt") || strings.HasSuffix(last, ".json") || strings.HasSuffix(last, ".md")) {
				target := filepath.Join(c.dir, "contract", filepath.FromSlash(last))
				if _, err := os.Stat(target); err != nil {
					findings = append(findings, fmt.Sprintf("%s: unpinned provides entry %q %q: missing file contract/%s", name, e.kind, strings.Join(e.fields, " "), last))
				}
			}
		}
	}

	// 4. Check every expects entry resolves to a provider entry (unless allowlisted).
	for _, name := range utilNames {
		c := contracts[name]
		for _, e := range c.expects {
			if errMsg := validateExpectation(name, e, contracts, isAllowed); errMsg != "" {
				findings = append(findings, errMsg)
			}
		}
	}

	// 5. Discover SQL table owners from non-test Go files across tools/tillr*.
	tableOwner := make(map[string]string, len(knownExtraTableOwners))
	for tbl, owner := range knownExtraTableOwners {
		tableOwner[tbl] = owner
	}
	prodFilesByUtil := make(map[string][]string, len(utilNames))
	for _, name := range utilNames {
		c := contracts[name]
		files, err := collectProdGoFiles(c.dir)
		if err != nil {
			return nil, err
		}
		prodFilesByUtil[name] = files
		for _, fpath := range files {
			raw, err := os.ReadFile(fpath)
			if err != nil {
				return nil, err
			}
			for _, m := range createTableRE.FindAllStringSubmatch(string(raw), -1) {
				tbl := strings.ToLower(m[1])
				if _, exists := tableOwner[tbl]; !exists {
					tableOwner[tbl] = name
				}
			}
		}
	}

	// 6. Scan production Go files for undeclared cross-utility imports, foreign SQL tables,
	//    and sibling binary invocations.
	fset := token.NewFileSet()
	for _, name := range utilNames {
		c := contracts[name]
		for _, fpath := range prodFilesByUtil[name] {
			relPath, _ := filepath.Rel(root, fpath)
			relPath = filepath.ToSlash(relPath)

			astFile, err := parser.ParseFile(fset, fpath, nil, 0)
			if err != nil {
				return nil, fmt.Errorf("parse %s: %w", relPath, err)
			}

			// 6a. Cross-utility Go imports.
			for _, imp := range astFile.Imports {
				impPath, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					continue
				}
				rest, ok := strings.CutPrefix(impPath, tillrModulePrefix)
				if !ok || rest == "" {
					continue
				}
				targetUtil, pkgName := splitUtilityImport(rest)
				if targetUtil == "" || targetUtil == name {
					continue
				}
				if hasPackageExpectation(c, targetUtil, pkgName) {
					continue
				}
				if isAllowed(name, targetUtil, riImport, pkgName) {
					continue
				}
				findings = append(findings, fmt.Sprintf("%s: undeclared cross-utility import %q (add expectation to %s/contract/expects)", relPath, impPath, name))
			}

			// 6b. Foreign SQL tables and sibling binary invocations in AST.
			ast.Inspect(astFile, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.BasicLit:
					if node.Kind != token.STRING {
						return true
					}
					lit, err := strconv.Unquote(node.Value)
					if err != nil {
						return true
					}
					if !sqlStmtRE.MatchString(lit) {
						return true
					}
					for _, m := range sqlTableRefRE.FindAllStringSubmatch(lit, -1) {
						tbl := strings.ToLower(m[1])
						owner := tableOwner[tbl]
						if owner == "" || owner == name {
							continue
						}
						if hasTableExpectation(c, owner, tbl) {
							continue
						}
						if isAllowed(name, owner, riSQL, tbl) {
							continue
						}
						findings = append(findings, fmt.Sprintf("%s: undeclared foreign SQL table %q owned by %s", relPath, tbl, owner))
					}
				case *ast.CallExpr:
					targetUtil, binName := invokedSiblingBinary(node)
					if targetUtil == "" || targetUtil == name {
						return true
					}
					if hasExecExpectation(c, targetUtil) {
						return true
					}
					if isAllowed(name, targetUtil, riExec, binName) {
						return true
					}
					findings = append(findings, fmt.Sprintf("%s: undeclared sibling binary invocation %q (owned by %s)", relPath, binName, targetUtil))
				}
				return true
			})
		}
	}

	sort.Strings(findings)
	return findings, nil
}

func parseManifestFile(path string) ([]manifestEntry, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []manifestEntry
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		out = append(out, manifestEntry{kind: fields[0], fields: fields[1:]})
	}
	return out, nil
}

func utilityHasContractTest(dir string) (bool, error) {
	found := false
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != dir && (name == "vendor" || name == "testdata" || name == "node_modules" || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if contractFnRE.Match(raw) {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found, err
}

func collectProdGoFiles(dir string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != dir && (name == "vendor" || name == "testdata" || name == "node_modules" || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			files = append(files, path)
		}
		return nil
	})
	sort.Strings(files)
	return files, err
}

func splitUtilityImport(rest string) (util string, pkg string) {
	parts := strings.Split(rest, "/")
	util = parts[0]
	if util != "tillr" && !strings.HasPrefix(util, "tillr-") {
		return "", ""
	}
	if len(parts) == 1 {
		return util, util
	}
	return util, strings.Join(parts[1:], "/")
}

func hasProviderEntry(provider *utilityContract, kind, name string, pathSuffix string) bool {
	for _, p := range provider.provides {
		if p.kind != kind {
			continue
		}
		if len(p.fields) == 0 || p.fields[0] != name {
			continue
		}
		if pathSuffix != "" {
			if len(p.fields) < 2 || p.fields[1] != pathSuffix {
				continue
			}
		}
		return true
	}
	return false
}

func validateExpectation(consumer string, e manifestEntry, contracts map[string]*utilityContract, isAllowed func(string, string, reachInKind, string) bool) string {
	// tillr-view legacy expectation syntax (Slice 1b / 2).
	if consumer == "tillr-view" {
		switch e.kind {
		case "name-set":
			if len(e.fields) >= 1 && hasProviderEntry(contracts["tillr-drain"], "name-set", e.fields[0], "") {
				return ""
			}
			return fmt.Sprintf("%s: expects %s %s not found in tillr-drain/contract/provides", consumer, e.kind, strings.Join(e.fields, " "))
		case "record":
			if len(e.fields) >= 2 && hasProviderEntry(contracts["tillr-drain"], "record", e.fields[0], e.fields[1]) {
				return ""
			}
			return fmt.Sprintf("%s: expects %s %s not found in tillr-drain/contract/provides", consumer, e.kind, strings.Join(e.fields, " "))
		case "field":
			if len(e.fields) >= 2 {
				recKind := strings.TrimSuffix(e.fields[0], "-row")
				if hasProviderEntry(contracts["tillr-drain"], "record", recKind, "") {
					return ""
				}
			}
			return fmt.Sprintf("%s: expects %s %s not found in tillr-drain/contract/provides", consumer, e.kind, strings.Join(e.fields, " "))
		case "symbol":
			if len(e.fields) >= 2 && hasProviderEntry(contracts["tillr-drain"], "package", e.fields[0], "") {
				return ""
			}
			return fmt.Sprintf("%s: expects %s %s not found in tillr-drain/contract/provides", consumer, e.kind, strings.Join(e.fields, " "))
		case "store-write":
			if hasProviderEntry(contracts["tillr-drain"], "package", "restart", "") {
				return ""
			}
			return fmt.Sprintf("%s: expects %s %s not found in tillr-drain/contract/provides", consumer, e.kind, strings.Join(e.fields, " "))
		case "item-name-set":
			if len(e.fields) >= 1 && hasProviderEntry(contracts["tillr-item"], "name-set", e.fields[0], "") {
				return ""
			}
			return fmt.Sprintf("%s: expects %s %s not found in tillr-item/contract/provides", consumer, e.kind, strings.Join(e.fields, " "))
		case "item-record":
			if len(e.fields) >= 2 && hasProviderEntry(contracts["tillr-item"], "record", e.fields[0], e.fields[1]) {
				return ""
			}
			return fmt.Sprintf("%s: expects %s %s not found in tillr-item/contract/provides", consumer, e.kind, strings.Join(e.fields, " "))
		case "item-face":
			if len(e.fields) >= 2 && hasProviderEntry(contracts["tillr-item"], "face", e.fields[0], e.fields[1]) {
				return ""
			}
			return fmt.Sprintf("%s: expects %s %s not found in tillr-item/contract/provides", consumer, e.kind, strings.Join(e.fields, " "))
		case "item-place":
			if len(e.fields) >= 2 && hasProviderEntry(contracts["tillr-item"], "place", e.fields[0], e.fields[1]) {
				return ""
			}
			return fmt.Sprintf("%s: expects %s %s not found in tillr-item/contract/provides", consumer, e.kind, strings.Join(e.fields, " "))
		case "item-rejection-rule":
			if hasProviderEntry(contracts["tillr-item"], "name-set", "rejection-rules", "") {
				return ""
			}
			return fmt.Sprintf("%s: expects %s %s not found in tillr-item/contract/provides", consumer, e.kind, strings.Join(e.fields, " "))
		case "item-symbol":
			if len(e.fields) >= 2 && hasProviderEntry(contracts["tillr-item"], "package", e.fields[0], "") {
				return ""
			}
			return fmt.Sprintf("%s: expects %s %s not found in tillr-item/contract/provides", consumer, e.kind, strings.Join(e.fields, " "))
		}
	}

	// Standard expectation syntax: <kind> <provider> <entry...>
	if len(e.fields) < 2 {
		return fmt.Sprintf("%s: malformed expectation %q %s", consumer, e.kind, strings.Join(e.fields, " "))
	}
	providerName := e.fields[0]
	provider, ok := contracts[providerName]
	if !ok {
		return fmt.Sprintf("%s: expectation %q names unknown provider %q", consumer, e.kind, providerName)
	}
	entryName := e.fields[1]
	if e.kind == "delegate" {
		return ""
	}
	if hasProviderEntry(provider, e.kind, entryName, "") {
		return ""
	}
	if isAllowed(consumer, providerName, riExpect, entryName) {
		return ""
	}
	return fmt.Sprintf("%s: expects %s %s %s, but %s/contract/provides has no matching entry", consumer, e.kind, providerName, entryName, providerName)
}

func hasPackageExpectation(c *utilityContract, targetUtil, pkgName string) bool {
	for _, e := range c.expects {
		if e.kind == "package" && len(e.fields) >= 2 && e.fields[0] == targetUtil && e.fields[1] == pkgName {
			return true
		}
		if c.name == "tillr-view" {
			if targetUtil == "tillr-drain" && e.kind == "symbol" && len(e.fields) >= 1 && e.fields[0] == pkgName {
				return true
			}
			if targetUtil == "tillr-item" && e.kind == "item-symbol" && len(e.fields) >= 1 && e.fields[0] == pkgName {
				return true
			}
		}
	}
	return false
}

func hasTableExpectation(c *utilityContract, owner, table string) bool {
	for _, e := range c.expects {
		if e.kind == "table" && len(e.fields) >= 2 && e.fields[0] == owner && e.fields[1] == table {
			return true
		}
	}
	return false
}

func hasExecExpectation(c *utilityContract, targetUtil string) bool {
	for _, e := range c.expects {
		if (e.kind == "face" || e.kind == "delegate" || e.kind == "exec") && len(e.fields) >= 1 && e.fields[0] == targetUtil {
			return true
		}
	}
	return false
}

func invokedSiblingBinary(call *ast.CallExpr) (targetUtil string, binName string) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", ""
	}
	pkgIdent, ok := sel.X.(*ast.Ident)
	if !ok || pkgIdent.Name != "exec" {
		return "", ""
	}
	var argIdx int
	switch sel.Sel.Name {
	case "Command":
		argIdx = 0
	case "CommandContext":
		argIdx = 1
	default:
		return "", ""
	}
	if len(call.Args) <= argIdx {
		return "", ""
	}
	lit, ok := call.Args[argIdx].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", ""
	}
	bin, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", ""
	}
	base := filepath.Base(bin)
	if base == "tillr" || strings.HasPrefix(base, "tillr-") {
		return base, bin
	}
	if base == "bash-shim.sh" {
		return "tillr-trace", bin
	}
	return "", ""
}

func setupSyntheticContractRepo(t *testing.T) string {
	t.Helper()
	dir := scratch(t, "contract-check")
	for _, util := range []string{"tillr", "tillr-a", "tillr-b"} {
		cdir := filepath.Join(dir, "tools", util, "contract")
		if err := os.MkdirAll(cdir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cdir, "provides"), []byte("# baseline\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cdir, "expects"), []byte("# baseline\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func assertFindingContains(t *testing.T, findings []string, substr string) {
	t.Helper()
	for _, f := range findings {
		if strings.Contains(f, substr) {
			return
		}
	}
	t.Fatalf("expected finding containing %q, got %v", substr, findings)
}

func TestContractCheckFailsOnUnpinnedEntry(t *testing.T) {
	root := setupSyntheticContractRepo(t)
	if err := os.WriteFile(filepath.Join(root, "tools", "tillr-a", "contract", "provides"), []byte("record foo records/foo.json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	findings, err := checkContracts(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertFindingContains(t, findings, "no Test*Contract* test")
	assertFindingContains(t, findings, "missing file contract/records/foo.json")
}

func TestContractCheckFailsOnMissingProviderEntry(t *testing.T) {
	root := setupSyntheticContractRepo(t)
	if err := os.WriteFile(filepath.Join(root, "tools", "tillr-b", "contract", "expects"), []byte("record tillr-a missing-entry\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	findings, err := checkContracts(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertFindingContains(t, findings, "has no matching entry")
}

func TestContractCheckFailsOnUndeclaredImport(t *testing.T) {
	root := setupSyntheticContractRepo(t)
	src := "package main\nimport _ \"github.com/mschulkind-oss/tillr-a/pkg\"\n"
	if err := os.WriteFile(filepath.Join(root, "tools", "tillr-b", "main.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	findings, err := checkContracts(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertFindingContains(t, findings, "undeclared cross-utility import")
}

func TestContractCheckFailsOnUndeclaredForeignSQLTable(t *testing.T) {
	root := setupSyntheticContractRepo(t)
	ddl := "package a\nconst ddl = `CREATE TABLE IF NOT EXISTS secret_rows (id TEXT PRIMARY KEY)`\n"
	if err := os.WriteFile(filepath.Join(root, "tools", "tillr-a", "schema.go"), []byte(ddl), 0o644); err != nil {
		t.Fatal(err)
	}
	query := "package b\nconst q = `SELECT id FROM secret_rows`\n"
	if err := os.WriteFile(filepath.Join(root, "tools", "tillr-b", "read.go"), []byte(query), 0o644); err != nil {
		t.Fatal(err)
	}
	findings, err := checkContracts(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertFindingContains(t, findings, "undeclared foreign SQL table \"secret_rows\"")
}

func TestContractCheckFailsOnUndeclaredSiblingBinaryInvocation(t *testing.T) {
	root := setupSyntheticContractRepo(t)
	src := "package b\nimport \"os/exec\"\nfunc run() { _ = exec.Command(\"tillr-a\", \"status\") }\n"
	if err := os.WriteFile(filepath.Join(root, "tools", "tillr-b", "call.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	findings, err := checkContracts(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertFindingContains(t, findings, "undeclared sibling binary invocation \"tillr-a\"")
}

func TestContractCheckFailsOnNewlyAddedAllowlistID(t *testing.T) {
	root := setupSyntheticContractRepo(t)
	for _, badID := range []string{"RI-59", "RI-01"} {
		findings, err := checkContracts(root, []reachInRule{
			{ID: badID, Consumer: "tillr-b", Provider: "tillr-a", Kind: riImport},
		})
		if err != nil {
			t.Fatal(err)
		}
		assertFindingContains(t, findings, badID)
	}
}
