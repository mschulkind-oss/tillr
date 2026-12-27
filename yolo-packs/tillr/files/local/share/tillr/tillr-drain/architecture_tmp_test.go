package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func checkNoHardcodedTmpInTests(t *testing.T) {
	t.Helper()
	if os.Getenv("TILLR_LANDLOCK_POLICY") != "" {
		t.Skip("repository-wide source check runs in the drain-architecture gate check, outside package Landlock")
	}
	const root = "../.."
	// Check tracked source, not generated pack mirrors or local scratch worktrees.
	cmd := exec.Command("git", "ls-files", "-z", "--", "*_test.go", ":(exclude)yolo-packs/**")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("list repository test sources: %v", err)
	}
	fset := token.NewFileSet()
	for _, name := range strings.Split(string(out), "\x00") {
		if name == "" {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(root, name), nil, 0)
		if err != nil {
			t.Error(err)
			continue
		}
		for _, pos := range hardcodedTmpCalls(file) {
			t.Errorf("%s: use t.TempDir() or os.TempDir() instead of hardcoded /tmp", fset.Position(pos))
		}
	}
}

func hardcodedTmpCalls(file *ast.File) []token.Pos {
	osName := ""
	for _, imp := range file.Imports {
		if path, _ := strconv.Unquote(imp.Path.Value); path == "os" {
			osName = "os"
			if imp.Name != nil {
				osName = imp.Name.Name
			}
			break
		}
	}
	var positions []token.Pos
	if osName == "" || osName == "_" {
		return positions
	}
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		var name string
		switch fun := ast.Unparen(call.Fun).(type) {
		case *ast.SelectorExpr:
			if pkg, ok := fun.X.(*ast.Ident); ok && pkg.Name == osName && pkg.Obj == nil {
				name = fun.Sel.Name
			}
		case *ast.Ident:
			if osName == "." && fun.Obj == nil {
				name = fun.Name
			}
		}
		if name != "MkdirTemp" && name != "CreateTemp" {
			return true
		}
		if lit, ok := ast.Unparen(call.Args[0]).(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if dir, _ := strconv.Unquote(lit.Value); dir == "/tmp" {
				positions = append(positions, lit.Pos())
			}
		}
		return true
	})
	return positions
}

func TestArchitectureHardcodedTmpCalls(t *testing.T) {
	const src = `package fixture
import fs "os"
func forbidden() {
	fs.MkdirTemp("/tmp", "x")
	fs.CreateTemp(("\x2ftmp"), "x")
}
func allowed(fs someType) { fs.MkdirTemp("/tmp", "x") }
func alsoAllowed() { fs.MkdirTemp(fs.TempDir(), "/tmp") }
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "fixture_test.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := hardcodedTmpCalls(file)
	if len(got) != 2 || fset.Position(got[0]).Line != 4 || fset.Position(got[1]).Line != 5 {
		t.Fatalf("expected both literal violations on lines 4 and 5, got %v", got)
	}
}
