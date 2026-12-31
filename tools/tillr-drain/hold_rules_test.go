package main_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
)

// leafReasonDirs are the root-level subpackages that declare Reason constants. The
// internal/* packages are discovered by internalReasonDirs, so a later extraction adds no
// line here.
var leafReasonDirs = []struct {
	pkg string
	dir string
}{
	{pkg: "workflow", dir: "./workflow"},
	{pkg: "remotesync", dir: "./remotesync"},
	{pkg: "fixer", dir: "./fixer"},
	{pkg: "heavyrun", dir: "./heavyrun"},
}

// nonHoldReasons are exported Reason* constants that name something other than a hold:
// endeddispose's ref-prune reasons ride drain.ended-work-pruned events, capacity's
// idle-slot reasons ride drain.capacity events, and prepausecompact's compaction-trigger
// reasons ride drain.prepause-compact events.
var nonHoldReasons = map[string]bool{
	"endeddispose.ReasonTrunkContains":        true,
	"endeddispose.ReasonCustodyTransferred":   true,
	"endeddispose.ReasonDisposedDrop":         true,
	"capacity.ReasonTrunkRepairLock":          true,
	"capacity.ReasonPathFence":                true,
	"capacity.ReasonDependencyWait":           true,
	"capacity.ReasonOwnerWait":                true,
	"capacity.ReasonBackendAlarm":             true,
	"capacity.ReasonNoEligibleWork":           true,
	"capacity.ReasonOther":                    true,
	"prepausecompact.ReasonGateWait":          true,
	"prepausecompact.ReasonQuotaPause":        true,
	"prepausecompact.ReasonScalePause":        true,
	"detachedpool.ReasonLivePoolOwner":        true,
	"detachedpool.ReasonLiveProcessHolder":    true,
	"detachedpool.ReasonMissingOwnerLock":     true,
	"detachedpool.ReasonInspectionFailed":     true,
	"detachedpool.ReasonNonOwnedRegistration": true,
	"detachedpool.ReasonLockedWorktree":       true,
	"detachedpool.ReasonAttachedBranch":       true,
	"detachedpool.ReasonDirtyWorktree":        true,
	"detachedpool.ReasonDirtyCheckFailed":     true,
	"detachedpool.ReasonDeferredPassCap":      true,
	"detachedpool.ReasonRemoveFailed":         true,
	"detachedpool.ReasonAbandonedSlot":        true,
}

// internalReasonDirs lists every ./internal/* package except testinputs, ordered by the
// layer its doc.go declares (// tillr-arch: layer=<N>) and then by name. A package may
// re-export only constants of a lower layer, so this order resolves each pkg.ReasonX
// before a higher layer refers to it.
func internalReasonDirs(t *testing.T) []struct{ pkg, dir string } {
	t.Helper()
	entries, err := os.ReadDir("./internal")
	if err != nil {
		t.Fatal(err)
	}
	type layered struct {
		pkg   string
		layer int
	}
	var found []layered
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == "testinputs" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("./internal", entry.Name(), "doc.go"))
		if err != nil {
			t.Fatalf("internal/%s has no doc.go declaring its layer: %v", entry.Name(), err)
		}
		layer := -1
		for _, line := range strings.Split(string(raw), "\n") {
			rest, ok := strings.CutPrefix(strings.TrimSpace(line), "// tillr-arch:")
			if !ok {
				continue
			}
			for _, field := range strings.Fields(rest) {
				if value, ok := strings.CutPrefix(field, "layer="); ok {
					if layer, err = strconv.Atoi(value); err != nil {
						t.Fatalf("internal/%s: invalid layer %q", entry.Name(), value)
					}
				}
			}
		}
		if layer < 0 {
			t.Fatalf("internal/%s doc.go declares no // tillr-arch: layer=<N>", entry.Name())
		}
		found = append(found, layered{pkg: entry.Name(), layer: layer})
	}
	slices.SortFunc(found, func(a, b layered) int {
		if a.layer != b.layer {
			return a.layer - b.layer
		}
		return strings.Compare(a.pkg, b.pkg)
	})
	dirs := make([]struct{ pkg, dir string }, 0, len(found))
	for _, f := range found {
		dirs = append(dirs, struct{ pkg, dir string }{f.pkg, filepath.Join("./internal", f.pkg)})
	}
	return dirs
}

// allExportedReasons returns every exported Reason* string constant across drain and
// its extracted domain subpackages. Subpackages allow only string literals; drain may
// also re-export an already-enumerated subpackage constant (pkg.ReasonX). Any other
// nonliteral value fails closed so coverage cannot be skipped. Non-hold reasons
// (nonHoldReasons) are left out.
func allExportedReasons(t *testing.T) map[string]string {
	t.Helper()
	subpkgs := map[string]map[string]string{}
	merged := map[string]string{}
	var dirs []struct{ pkg, dir string }
	for _, entry := range leafReasonDirs {
		dirs = append(dirs, struct{ pkg, dir string }{entry.pkg, entry.dir})
	}
	dirs = append(dirs, internalReasonDirs(t)...)
	for _, entry := range dirs {
		pkgReasons := exportedReasonsFromDir(t, entry.dir, subpkgs)
		subpkgs[entry.pkg] = pkgReasons
		for name, val := range pkgReasons {
			if !nonHoldReasons[entry.pkg+"."+name] {
				merged[entry.pkg+"."+name] = val
			}
		}
	}
	for name, val := range exportedReasonsFromDir(t, "./drain", subpkgs) {
		merged[name] = val
	}
	return merged
}

func exportedReasonsFromDir(t *testing.T, dir string, subpkgs map[string]map[string]string) map[string]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]string{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				values := spec.(*ast.ValueSpec)
				for i, name := range values.Names {
					if !strings.HasPrefix(name.Name, "Reason") || !name.IsExported() {
						continue
					}
					if len(values.Values) <= i {
						t.Fatalf("cannot enumerate %s: constant value is implicit", name.Name)
					}
					val, err := resolveReasonConstExpr(values.Values[i], subpkgs)
					if err != nil {
						t.Fatalf("cannot enumerate %s: %v", name.Name, err)
					}
					found[name.Name] = val
				}
			}
		}
	}
	return found
}

func resolveReasonConstExpr(expr ast.Expr, subpkgs map[string]map[string]string) (string, error) {
	if literal, ok := expr.(*ast.BasicLit); ok && literal.Kind == token.STRING {
		return strconv.Unquote(literal.Value)
	}
	if sel, ok := expr.(*ast.SelectorExpr); ok && subpkgs != nil {
		if pkgIdent, ok := sel.X.(*ast.Ident); ok {
			if val, exists := subpkgs[pkgIdent.Name][sel.Sel.Name]; exists {
				return val, nil
			}
			return "", fmt.Errorf("unknown subpackage constant %s.%s", pkgIdent.Name, sel.Sel.Name)
		}
	}
	return "", fmt.Errorf("update the enumerator for its expression")
}

// TestEveryReasonConstantHasAHoldRule is the single place a missing display rule is
// caught: the view and the history reader read holdrules.Rules, so a Reason constant
// without a row there fails here, in the module its author runs.
func TestEveryReasonConstantHasAHoldRule(t *testing.T) {
	t.Parallel()
	reasons := allExportedReasons(t)
	if len(reasons) == 0 {
		t.Fatal("no exported reasons were enumerated")
	}
	for _, problem := range holdRuleProblems(reasons, holdrules.Rules) {
		t.Error(problem)
	}
}

func TestSeatContractHoldRuleResolvesReasonWithDetail(t *testing.T) {
	t.Parallel()
	const reason = "seat-contract: build: write scope does not fit the contract"
	if got := holdrules.BaseReason(reason); got != "seat-contract" {
		t.Fatalf("BaseReason(%q) = %q, want seat-contract", reason, got)
	}
}

func holdRuleProblems(reasons map[string]string, rules map[string]holdrules.Rule) []string {
	var problems []string
	for name, reason := range reasons {
		rule, ok := rules[reason]
		if !ok {
			problems = append(problems, fmt.Sprintf("%s = %q has no row in holdrules.Rules (tools/tillr-drain/holdrules/holdrules.go): add its class, where and mover", name, reason))
			continue
		}
		if !slices.Contains(holdrules.Classes, rule.Class) || rule.Where == "" || rule.Mover == "" {
			problems = append(problems, fmt.Sprintf("%s = %q has an incomplete rule %+v", name, reason, rule))
		}
	}
	slices.Sort(problems)
	return problems
}

// The check must itself fail for a reason with no row, or it guards nothing.
func TestHoldRuleCheckFailsForAnUnlistedReason(t *testing.T) {
	t.Parallel()
	reasons := map[string]string{"ReasonDummyForTest": "dummy-for-test"}
	if got := holdRuleProblems(reasons, holdrules.Rules); len(got) != 1 {
		t.Fatalf("a reason with no row produced %d problems, want 1: %v", len(got), got)
	}
	incomplete := map[string]holdrules.Rule{"dummy-for-test": {Class: "bogus", Where: "queue", Mover: "x"}}
	if got := holdRuleProblems(reasons, incomplete); len(got) != 1 {
		t.Fatalf("a row with an invalid class produced %d problems, want 1: %v", len(got), got)
	}
	sel, err := parser.ParseExpr("fixer.ReasonTrunkRewritten")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := resolveReasonConstExpr(sel, map[string]map[string]string{"fixer": {"ReasonTrunkRewritten": "trunk-rewritten"}}); err != nil || got != "trunk-rewritten" {
		t.Fatalf("resolveReasonConstExpr(fixer.ReasonTrunkRewritten) = %q, %v", got, err)
	}
	if _, err := resolveReasonConstExpr(sel, map[string]map[string]string{}); err == nil {
		t.Fatal("resolveReasonConstExpr accepted an unknown subpackage constant")
	}
}
