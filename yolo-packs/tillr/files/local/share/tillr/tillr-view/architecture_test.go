package main

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	viewModulePath     = "github.com/mschulkind-oss/tillr-view"
	viewInternalPrefix = "github.com/mschulkind-oss/tillr-view/internal/"
)

type viewArchListPackage struct {
	ImportPath   string
	Dir          string
	Imports      []string
	TestImports  []string
	XTestImports []string
}

type viewGoTestEdge struct {
	Builds []string `json:"builds"`
}

func TestArchitecture(t *testing.T) {
	pkgs := listViewPackages(t)
	edges := loadViewEdges(t)

	for _, pkg := range pkgs {
		if pkg.ImportPath == viewModulePath {
			continue
		}
		for _, imp := range viewAllImports(pkg) {
			if imp == viewModulePath {
				t.Errorf("leaf isolation violation: %s imports parent %s", pkg.ImportPath, imp)
			}
			if strings.HasPrefix(pkg.ImportPath, viewInternalPrefix) &&
				strings.HasPrefix(imp, viewInternalPrefix) &&
				imp != pkg.ImportPath {
				t.Errorf("leaf isolation violation: %s imports sibling %s", pkg.ImportPath, imp)
			}
		}
		checkLeafParentBuilds(t, pkg, viewModulePath, "tillr-view", edges)
	}
}

func listViewPackages(t *testing.T) []viewArchListPackage {
	t.Helper()
	cmd := exec.Command("go", "list", "-json", "./...")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -json ./...: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	var pkgs []viewArchListPackage
	for {
		var p viewArchListPackage
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("decoding go list output: %v", err)
		}
		pkgs = append(pkgs, p)
	}
	return pkgs
}

func viewAllImports(p viewArchListPackage) []string {
	out := make([]string, 0, len(p.Imports)+len(p.TestImports)+len(p.XTestImports))
	out = append(out, p.Imports...)
	out = append(out, p.TestImports...)
	out = append(out, p.XTestImports...)
	return out
}

func loadViewEdges(t *testing.T) map[string]viewGoTestEdge {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "gate", "go-test-edges.json"))
	if err != nil {
		t.Fatalf("reading tools/gate/go-test-edges.json: %v", err)
	}
	var edges map[string]viewGoTestEdge
	if err := json.Unmarshal(raw, &edges); err != nil {
		t.Fatalf("parsing tools/gate/go-test-edges.json: %v", err)
	}
	return edges
}

func checkLeafParentBuilds(t *testing.T, pkg viewArchListPackage, parentPkg, moduleDirName string, edges map[string]viewGoTestEdge) {
	t.Helper()
	if slices.Contains(edges[pkg.ImportPath].Builds, parentPkg) {
		return
	}
	entries, err := os.ReadDir(pkg.Dir)
	if err != nil {
		t.Fatalf("reading %s: %v", pkg.Dir, err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		path := filepath.Join(pkg.Dir, entry.Name())
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", path, err)
		}
		srcBytes, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading %s: %v", path, err)
		}
		src := string(srcBytes)
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if !isExecGoBuildOrTest(call) {
				return true
			}
			// Check whether the call or surrounding file targets the parent module/package.
			if callTargetsParent(call, src, parentPkg, moduleDirName) {
				t.Errorf("leaf isolation violation: %s (%s) invokes go build/test on parent %s without a declared tools/gate/go-test-edges.json builds edge", pkg.ImportPath, entry.Name(), parentPkg)
			}
			return true
		})
	}
}

func isExecGoBuildOrTest(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	startIdx := 0
	switch sel.Sel.Name {
	case "Command":
		startIdx = 0
	case "CommandContext":
		startIdx = 1
	default:
		return false
	}
	if len(call.Args) <= startIdx+1 {
		return false
	}
	if lit, ok := call.Args[startIdx].(*ast.BasicLit); !ok || lit.Value != `"go"` {
		return false
	}
	for _, arg := range call.Args[startIdx+1:] {
		if lit, ok := arg.(*ast.BasicLit); ok && (lit.Value == `"build"` || lit.Value == `"test"`) {
			return true
		}
	}
	return false
}

func callTargetsParent(call *ast.CallExpr, src, parentPkg, moduleDirName string) bool {
	for _, arg := range call.Args {
		if lit, ok := arg.(*ast.BasicLit); ok {
			val := strings.Trim(lit.Value, `"`)
			if val == parentPkg || strings.HasPrefix(val, parentPkg+"/") || val == moduleDirName || strings.Contains(val, "/"+moduleDirName) {
				return true
			}
		}
	}
	// Also check if parentPkg or moduleDirName appears in the file alongside a "." or "./..." build/test arg.
	hasDotTarget := false
	for _, arg := range call.Args {
		if lit, ok := arg.(*ast.BasicLit); ok && (lit.Value == `"."` || lit.Value == `"./..."`) {
			hasDotTarget = true
			break
		}
	}
	if hasDotTarget && (strings.Contains(src, parentPkg) || strings.Contains(src, `"`+moduleDirName+`"`)) {
		return true
	}
	_ = call
	return false
}
