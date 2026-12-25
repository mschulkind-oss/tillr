package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestDrainHasNoUnguardedIndexedBy(t *testing.T) {
	indexedBy := regexp.MustCompile(`(?i)\bINDEXED\s+BY\b`)
	files := token.NewFileSet()
	boundaryException := false
	if err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			text, _ := strconv.Unquote(literal.Value)
			if !indexedBy.MatchString(text) {
				return true
			}
			// The legacy-store test exercises the fallback for this one optional index.
			if !boundaryException && filepath.ToSlash(path) == "faults/read.go" && text == " INDEXED BY events_boundary_dirty" {
				boundaryException = true
				return true
			}
			t.Errorf("%s: unexpected SQL INDEXED BY clause", files.Position(literal.Pos()))
			return true
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
