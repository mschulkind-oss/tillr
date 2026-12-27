package tlog

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const tlogImportPath = "github.com/mschulkind-oss/tillr/tlog"

func TestLoggingArchitecture(t *testing.T) {
	repoRoot, err := findRepositoryRoot()
	if err != nil {
		t.Fatal(err)
	}
	registered := registeredTlogModules(repoRoot)
	for _, finding := range scanLoggingArchitecture(repoRoot, registered) {
		t.Error(finding)
	}

	t.Run("aliased log import", func(t *testing.T) {
		file := `package sample
import stdlog "log"
func f() { stdlog.Print("x") }
`
		findings := lintLoggingFile(t, "/workspace/tools/tillr-example/sample.go", file, nil)
		if !strings.Contains(strings.Join(findings, "\n"), "forbidden stdlib log import") {
			t.Fatalf("aliased log import not rejected: %v", findings)
		}
	})

	t.Run("raw module string cast", func(t *testing.T) {
		file := `package sample
import "github.com/mschulkind-oss/tillr/tlog"
func f() { tlog.Event(nil, tlog.Module("foo"), tlog.Info, "x") }
`
		findings := lintLoggingFile(t, "/workspace/tools/tillr-example/sample.go", file, map[string]bool{"DrainPass": true})
		if !strings.Contains(strings.Join(findings, "\n"), "raw tlog.Module") {
			t.Fatalf("raw tlog.Module cast not rejected: %v", findings)
		}
	})

	t.Run("seam inventory and duplicate keys", func(t *testing.T) {
		file := `package land
import "github.com/mschulkind-oss/tillr/tlog"
func Land() { tlog.Event(nil, tlog.Store, tlog.Info, "x", tlog.Str("same", "1"), tlog.Str("same", "2")) }
`
		findings := lintLoggingFile(t, "/workspace/tools/tillr-land/land/landing.go", file, map[string]bool{"LandDecision": true, "LandPhase": true, "LandResult": true, "Store": true})
		joined := strings.Join(findings, "\n")
		for _, needle := range []string{"duplicate tlog key", "missing required structured seam"} {
			if !strings.Contains(joined, needle) {
				t.Fatalf("negative seam fixture missing %q: %v", needle, findings)
			}
		}
	})

	t.Run("bare store span", func(t *testing.T) {
		file := `package land
import "github.com/mschulkind-oss/tillr/tlog"
func Land() { tlog.Start(nil, tlog.Store, tlog.Info, "hot") }
`
		findings := lintLoggingFile(t, "/workspace/tools/tillr-land/land/landing.go", file, map[string]bool{"Store": true, "LandDecision": true, "LandPhase": true, "LandResult": true})
		if !strings.Contains(strings.Join(findings, "\n"), "bare hot-path store span") {
			t.Fatalf("bare store span fixture not rejected: %v", findings)
		}
	})

	t.Run("dot imports", func(t *testing.T) {
		for name, imp := range map[string]string{
			"tlog":     tlogImportPath,
			"log":      "log",
			"log-slog": "log/slog",
		} {
			t.Run(name, func(t *testing.T) {
				file := "package sample\nimport . \"" + imp + "\"\n"
				findings := lintLoggingFile(t, "/workspace/tools/tillr-example/sample.go", file, nil)
				if !strings.Contains(strings.Join(findings, "\n"), "dot-import") {
					t.Fatalf("dot import not rejected: %v", findings)
				}
			})
		}
	})
}

func lintLoggingFile(t *testing.T, path, src string, registered map[string]bool) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	return lintParsedLoggingFile(path, file, registered)
}

func findRepositoryRoot() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for dir := cwd; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", &repositoryRootError{cwd: cwd}
		}
	}
}

type repositoryRootError struct{ cwd string }

func (e *repositoryRootError) Error() string {
	return "logging architecture: cannot find repository root from " + e.cwd
}

func registeredTlogModules(repoRoot string) map[string]bool {
	registered := map[string]bool{}
	path := filepath.Join(repoRoot, "tools", "tillr", "tlog", "tlog.go")
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		return registered
	}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		if gen.Tok != token.CONST && gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			if gen.Tok == token.CONST {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, name := range vs.Names {
					registered[name.Name] = true
				}
			}
			if gen.Tok == token.VAR {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "modules" {
					continue
				}
				if len(vs.Values) == 0 {
					continue
				}
				lit, ok := vs.Values[0].(*ast.CompositeLit)
				if !ok {
					continue
				}
				moduleNames := map[string]bool{}
				for _, elt := range lit.Elts {
					if ident, ok := elt.(*ast.Ident); ok {
						moduleNames[ident.Name] = true
					}
				}
				for name := range moduleNames {
					registered[name] = true
				}
			}
		}
	}
	// The const block also declares levels; keep only names exported through modules.
	registered = filterRegisteredModules(file, registered)
	return registered
}

func filterRegisteredModules(file *ast.File, candidates map[string]bool) map[string]bool {
	out := map[string]bool{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "modules" {
				continue
			}
			if len(vs.Values) == 0 {
				continue
			}
			lit, ok := vs.Values[0].(*ast.CompositeLit)
			if !ok {
				continue
			}
			for _, elt := range lit.Elts {
				if ident, ok := elt.(*ast.Ident); ok && candidates[ident.Name] {
					out[ident.Name] = true
				}
			}
		}
	}
	return out
}

func scanLoggingArchitecture(repoRoot string, registered map[string]bool) []string {
	var findings []string
	toolsDir := filepath.Join(repoRoot, "tools")
	entries, err := os.ReadDir(toolsDir)
	if err != nil {
		return []string{"logging architecture: cannot read tools directory: " + err.Error()}
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "tillr") {
			continue
		}
		moduleDir := filepath.Join(toolsDir, entry.Name())
		tlogDir := filepath.Join(repoRoot, "tools", "tillr", "tlog")
		if err := filepath.WalkDir(moduleDir, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				name := d.Name()
				if name == "testdata" || name == "vendor" || name == ".git" {
					return filepath.SkipDir
				}
				if path == tlogDir {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			name := d.Name()
			if strings.HasPrefix(name, "zz_generated_") {
				return nil
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				findings = append(findings, "logging architecture: cannot parse "+path+": "+err.Error())
				return nil
			}
			rel, _ := filepath.Rel(repoRoot, path)
			findings = append(findings, lintParsedLoggingFile(filepath.ToSlash(rel), file, registered)...)
			return nil
		}); err != nil {
			findings = append(findings, "logging architecture: cannot walk "+moduleDir+": "+err.Error())
		}
	}
	return findings
}

func seamRequirements(path, fn string) []string {
	switch {
	case strings.Contains(path, "tillr-gate") && fn == "RunWith":
		return []string{"GateSelect", "GateShardResult", "GateVerdict"}
	case strings.Contains(path, "tillr-land") && fn == "Land":
		return []string{"LandDecision", "LandPhase", "LandResult"}
	case strings.Contains(path, "tillr-run") && fn == "Exec":
		return []string{"RunRoute", "RunProcessResult", "RunTeardown", "RunOffer"}
	case strings.Contains(path, "tillr-loop") && fn == "execute":
		return []string{"LoopStepResult", "LoopDecision"}
	case strings.Contains(path, "tillr-watch") && fn == "daemon":
		return []string{"WatchPoll", "WatchRule"}
	case strings.Contains(path, "tillr-watch") && fn == "printNoticesAndReminders":
		return []string{"WatchDelivery"}
	}
	return nil
}

func lintParsedLoggingFile(path string, file *ast.File, registered map[string]bool) []string {
	var findings []string
	packageAliases := map[string]string{}

	for _, imp := range file.Imports {
		if imp.Path == nil {
			continue
		}
		importPath, err := unquoteImportPath(imp.Path.Value)
		if err != nil {
			continue
		}
		local := ""
		if imp.Name != nil {
			local = imp.Name.Name
		} else {
			parts := strings.Split(importPath, "/")
			local = parts[len(parts)-1]
		}
		if imp.Name != nil && imp.Name.Name == "." {
			findings = append(findings, path+": dot-import "+importPath+" is forbidden")
			continue
		}
		packageAliases[local] = importPath
		if importPath == "log" || importPath == "log/slog" {
			findings = append(findings, path+": forbidden stdlib log import "+importPath)
		}
	}

	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if ok {
			pkg, ok := selector.X.(*ast.Ident)
			if ok && packageAliases[pkg.Name] == tlogImportPath {
				if selector.Sel.Name == "Module" {
					findings = append(findings, path+": raw tlog.Module call is forbidden")
					return true
				}
				if selector.Sel.Name == "Event" || selector.Sel.Name == "Start" || selector.Sel.Name == "Enabled" {
					modIdx := 1
					if selector.Sel.Name == "Enabled" {
						modIdx = 0
					}
					if len(call.Args) <= modIdx {
						findings = append(findings, path+": "+selector.Sel.Name+" call has no module argument")
						return true
					}
					if !registeredModuleArg(call.Args[modIdx], pkg.Name, packageAliases, registered) {
						findings = append(findings, path+": "+selector.Sel.Name+" call module must be a registered tlog Mod* constant")
					}
				}
			}
		}
		return true
	})

	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		requirements := seamRequirements(path, fn.Name.Name)
		if len(requirements) == 0 {
			continue
		}
		found := map[string]bool{}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			pkg, ok := selector.X.(*ast.Ident)
			if !ok || packageAliases[pkg.Name] != tlogImportPath {
				return true
			}
			if sel, ok := call.Args[1].(*ast.SelectorExpr); ok {
				found[sel.Sel.Name] = true
			}
			if selector.Sel.Name == "Start" && len(call.Args) >= 3 {
				if mod, ok := call.Args[1].(*ast.SelectorExpr); ok && mod.Sel.Name == "Store" {
					if lvl, ok := call.Args[2].(*ast.SelectorExpr); ok && (lvl.Sel.Name == "Info" || lvl.Sel.Name == "Debug") {
						findings = append(findings, path+":"+fn.Name.Name+": bare hot-path store span is forbidden")
					}
				}
			}
			if selector.Sel.Name == "Event" || selector.Sel.Name == "Start" {
				keys := map[string]bool{}
				for _, arg := range call.Args[3:] {
					attr, ok := arg.(*ast.CallExpr)
					if !ok || len(attr.Args) < 1 {
						continue
					}
					if lit, ok := attr.Args[0].(*ast.BasicLit); ok {
						key, err := strconv.Unquote(lit.Value)
						if err == nil && keys[key] {
							findings = append(findings, path+":"+fn.Name.Name+": duplicate tlog key "+key)
						}
						keys[key] = true
					}
				}
			}
			return true
		})
		for _, requirement := range requirements {
			if !found[requirement] {
				findings = append(findings, path+":"+fn.Name.Name+": missing required structured seam "+requirement)
			}
		}
	}
	return findings
}

func registeredModuleArg(arg ast.Expr, alias string, packageAliases map[string]string, registered map[string]bool) bool {
	selector, ok := arg.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	if _, ok := selector.X.(*ast.Ident); !ok {
		return false
	}
	return registered[selector.Sel.Name]
}

func unquoteImportPath(raw string) (string, error) {
	if len(raw) >= 2 && raw[0] == '`' && raw[len(raw)-1] == '`' {
		return raw[1 : len(raw)-1], nil
	}
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		var out strings.Builder
		for i := 1; i < len(raw)-1; i++ {
			if raw[i] == '\\' {
				i++
				if i >= len(raw)-1 {
					return "", &importPathError{}
				}
			}
			out.WriteByte(raw[i])
		}
		return out.String(), nil
	}
	return "", &importPathError{}
}

type importPathError struct{}

func (*importPathError) Error() string { return "invalid import path" }
