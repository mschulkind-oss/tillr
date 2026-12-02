package shards

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
)

func astPackageTests(t *testing.T, dir string, testFiles []string) map[string]bool {
	t.Helper()
	fset := token.NewFileSet()
	found := make(map[string]bool)
	isTestPrefix := func(name, prefix string) bool {
		if !strings.HasPrefix(name, prefix) {
			return false
		}
		if len(name) == len(prefix) {
			return true
		}
		return !unicode.IsLower(rune(name[len(prefix)]))
	}
	isPtrToTesting := func(expr ast.Expr, typeName string) bool {
		star, ok := expr.(*ast.StarExpr)
		if !ok {
			return false
		}
		sel, ok := star.X.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		pkgIdent, ok := sel.X.(*ast.Ident)
		return ok && pkgIdent.Name == "testing" && sel.Sel.Name == typeName
	}
	hasSingleTestingParam := func(ft *ast.FuncType, typeName string) bool {
		if ft.Results != nil && ft.Results.NumFields() > 0 {
			return false
		}
		if ft.Params == nil || len(ft.Params.List) != 1 {
			return false
		}
		f := ft.Params.List[0]
		if len(f.Names) > 1 {
			return false
		}
		return isPtrToTesting(f.Type, typeName)
	}
	for _, fname := range testFiles {
		path := filepath.Join(dir, fname)
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil {
				continue
			}
			name := fn.Name.Name
			switch {
			case name == "TestMain":
				continue
			case isTestPrefix(name, "Test"):
				if hasSingleTestingParam(fn.Type, "T") {
					found[name] = true
				}
			case isTestPrefix(name, "Fuzz"):
				if hasSingleTestingParam(fn.Type, "F") {
					found[name] = true
				}
			case isTestPrefix(name, "Example"):
				if (fn.Type.Params == nil || fn.Type.Params.NumFields() == 0) &&
					(fn.Type.Results == nil || fn.Type.Results.NumFields() == 0) {
					found[name] = true
				}
			}
		}
	}
	return found
}
