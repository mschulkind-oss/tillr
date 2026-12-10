package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"sort"
	"strings"
)

var bannedTestOSCalls = map[string]bool{
	"Setenv":   true,
	"Unsetenv": true,
	"Chdir":    true,
}

func isLintedGoTestPath(name string) bool {
	if deliveredPackTreesRe.MatchString(name) {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".forks" || part == "node_modules" || part == ".yolo" {
			return false
		}
	}
	return strings.HasSuffix(path.Base(name), "_test.go")
}

func importAliasesFor(file *ast.File, targetPath string, defaultName string) map[string]bool {
	aliases := make(map[string]bool)
	for _, imp := range file.Imports {
		if imp.Path == nil || imp.Path.Value != `"`+targetPath+`"` {
			continue
		}
		if imp.Name == nil {
			aliases[defaultName] = true
			continue
		}
		if imp.Name.Name != "_" && imp.Name.Name != "." {
			aliases[imp.Name.Name] = true
		}
	}
	return aliases
}

func isTestMainFunc(fn *ast.FuncDecl, testingAliases map[string]bool) bool {
	if fn.Recv != nil || fn.Name == nil || fn.Name.Name != "TestMain" {
		return false
	}
	if fn.Type == nil || fn.Type.Params == nil || len(fn.Type.Params.List) != 1 {
		return false
	}
	star, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok || sel.Sel == nil || sel.Sel.Name != "M" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && testingAliases[pkg.Name]
}

func isBannedOSCall(call *ast.CallExpr, osAliases map[string]bool) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel == nil || !bannedTestOSCalls[sel.Sel.Name] {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && osAliases[pkg.Name]
}

func diffScopedTestEnvFuncs(filePath string, baseBytes []byte, hasBase bool, headBytes []byte) (*token.FileSet, *ast.File, []*ast.FuncDecl, []*ast.GenDecl) {
	fsetHead := token.NewFileSet()
	headFile, err := parser.ParseFile(fsetHead, filePath, headBytes, 0)
	if err != nil {
		return nil, nil, nil, nil
	}

	baseFuncs := make(map[string]string)
	baseInitCounts := make(map[string]int)
	baseVarCounts := make(map[string]int)
	if hasBase {
		fsetBase := token.NewFileSet()
		if baseFile, err := parser.ParseFile(fsetBase, filePath, baseBytes, 0); err == nil {
			for _, decl := range baseFile.Decls {
				switch d := decl.(type) {
				case *ast.FuncDecl:
					rendered := renderASTNode(fsetBase, d)
					if d.Recv == nil && d.Name != nil && d.Name.Name == "init" {
						baseInitCounts[rendered]++
					} else {
						baseFuncs[funcDeclKey(d)] = rendered
					}
				case *ast.GenDecl:
					if d.Tok == token.VAR {
						baseVarCounts[renderASTNode(fsetBase, d)]++
					}
				}
			}
		} else {
			hasBase = false
		}
	}

	var inScopeFuncs []*ast.FuncDecl
	var inScopeVars []*ast.GenDecl
	for _, decl := range headFile.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if !hasBase {
				inScopeFuncs = append(inScopeFuncs, d)
				continue
			}
			rendered := renderASTNode(fsetHead, d)
			if d.Recv == nil && d.Name != nil && d.Name.Name == "init" {
				if baseInitCounts[rendered] > 0 {
					baseInitCounts[rendered]--
					continue
				}
				inScopeFuncs = append(inScopeFuncs, d)
				continue
			}
			if prev, exists := baseFuncs[funcDeclKey(d)]; !exists || prev != rendered {
				inScopeFuncs = append(inScopeFuncs, d)
			}
		case *ast.GenDecl:
			if d.Tok != token.VAR {
				continue
			}
			if !hasBase {
				inScopeVars = append(inScopeVars, d)
				continue
			}
			rendered := renderASTNode(fsetHead, d)
			if baseVarCounts[rendered] > 0 {
				baseVarCounts[rendered]--
				continue
			}
			inScopeVars = append(inScopeVars, d)
		}
	}
	return fsetHead, headFile, inScopeFuncs, inScopeVars
}

func collectTestEnvLintFindingsForFile(filePath string, baseBytes []byte, hasBase bool, headBytes []byte) []string {
	fset, headFile, inScopeFuncs, inScopeVars := diffScopedTestEnvFuncs(filePath, baseBytes, hasBase, headBytes)
	if fset == nil || headFile == nil {
		return nil
	}
	osAliases := importAliasesFor(headFile, "os", "os")
	if len(osAliases) == 0 {
		return nil
	}
	testingAliases := importAliasesFor(headFile, "testing", "testing")

	var findings []string
	inspectCalls := func(fnName string, node ast.Node) {
		ast.Inspect(node, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if isBannedOSCall(call, osAliases) {
				line := fset.Position(call.Pos()).Line
				snippet := renderASTSingleLine(fset, call)
				findings = append(findings, fmt.Sprintf(
					"%s:%d: %s: raw %s is banned in *_test.go outside func TestMain(m *testing.M); use t.Setenv/t.Chdir or injected config instead",
					filePath, line, fnName, snippet,
				))
			}
			return true
		})
	}

	for _, vd := range inScopeVars {
		inspectCalls("var init", vd)
	}
	for _, fn := range inScopeFuncs {
		if fn.Body == nil || isTestMainFunc(fn, testingAliases) {
			continue
		}
		fnName := funcDeclKey(fn)
		if fn.Name != nil && fn.Recv == nil {
			fnName = fn.Name.Name
		}
		inspectCalls(fnName, fn.Body)
	}
	return findings
}

func testEnvLintFindings(root, base, head string) ([]string, error) {
	diffOut, err := gitRun(root, true, "diff", "--name-only", "--no-renames", "-z", base, head)
	if err != nil {
		return nil, err
	}
	var changedGoTests []string
	for _, p := range strings.Split(diffOut, "\x00") {
		if p != "" && isLintedGoTestPath(p) {
			changedGoTests = append(changedGoTests, p)
		}
	}
	if len(changedGoTests) == 0 {
		return nil, nil
	}
	sort.Strings(changedGoTests)

	blobs, err := readBlobsBatch(root, map[string][]string{
		head: changedGoTests,
		base: changedGoTests,
	})
	if err != nil {
		return nil, err
	}

	var findings []string
	for _, p := range changedGoTests {
		headBytes, ok := blobs[[2]string{head, p}]
		if !ok {
			continue
		}
		baseBytes, hasBase := blobs[[2]string{base, p}]
		findings = append(findings, collectTestEnvLintFindingsForFile(p, baseBytes, hasBase, headBytes)...)
	}
	return findings, nil
}

func cmdTestEnvLint(args []string) int {
	failJudge := func(err error) int {
		fmt.Fprintf(os.Stderr, "test-env-lint: could not judge: %v\n", err)
		return 4
	}
	if len(args) != 2 {
		return failJudge(errors.New("missing base and head arguments; supply BASE HEAD"))
	}
	base, head := args[0], args[1]
	root, err := os.Getwd()
	if err != nil {
		return failJudge(err)
	}
	if _, _, err := validateBaseHeadSHAs(root, base, head); err != nil {
		return failJudge(err)
	}
	findings, err := testEnvLintFindings(root, base, head)
	if err != nil {
		return failJudge(err)
	}
	if len(findings) > 0 {
		fmt.Println(strings.Join(findings, "\n"))
		return 1
	}
	return 0
}
