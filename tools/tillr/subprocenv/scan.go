package subprocenv

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Rule identifiers reported by ScanModule.
const (
	RuleRawOSEnviron        = "raw-os-environ"
	RuleDirectCmdEnvLiteral = "direct-cmd-env-literal"
	RuleDirectCmdEnvAssign  = "direct-cmd-env-assign"
)

// Finding is one ad-hoc subprocess environment construction.
type Finding struct {
	Path        string
	Line        int
	Rule        string
	Snippet     string
	Replacement string
}

// String renders a finding for test output.
func (f Finding) String() string {
	return fmt.Sprintf("%s:%d [%s] %s (use %s)", f.Path, f.Line, f.Rule, f.Snippet, f.Replacement)
}

// ScanModule walks every non-test .go file under moduleRoot and reports ad-hoc
// subprocess environment construction. It skips .git, node_modules, testdata,
// *_test.go, and any path under a subprocenv directory. Read or parse errors
// are returned, never skipped.
//
// The .Env rule is fail-closed: an assignment `x.Env = ...` in a package that
// imports os/exec is a finding unless every binding of x in its enclosing
// declaration is provably not an *exec.Cmd (see classifyBinding).
func ScanModule(moduleRoot string) ([]Finding, error) {
	var files []string
	err := filepath.WalkDir(moduleRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "testdata", "subprocenv":
				if path != moduleRoot {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	fset := token.NewFileSet()
	type parsed struct {
		path string
		src  []byte
		file *ast.File
	}
	var all []parsed
	for _, path := range files {
		src, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution|parser.ParseComments)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		all = append(all, parsed{path, src, f})
	}

	// Per directory: whether some file imports os/exec, and which package-level
	// type names are defined as exec.Cmd (type X = exec.Cmd, type X exec.Cmd).
	execDirs := map[string]bool{}
	dirExecTypes := map[string]map[string]bool{}
	for _, p := range all {
		alias := importAlias(p.file, "os/exec")
		if alias == "" {
			continue
		}
		dir := filepath.Dir(p.path)
		execDirs[dir] = true
		if dirExecTypes[dir] == nil {
			dirExecTypes[dir] = map[string]bool{}
		}
		for _, decl := range p.file.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts := spec.(*ast.TypeSpec)
				if isQualified(ts.Type, alias, "Cmd") {
					dirExecTypes[dir][ts.Name.Name] = true
				}
			}
		}
	}

	var findings []Finding
	for _, p := range all {
		lines := strings.Split(string(p.src), "\n")
		snippet := func(pos token.Pos) (int, string) {
			line := fset.Position(pos).Line
			text := ""
			if line-1 < len(lines) {
				text = strings.TrimSpace(lines[line-1])
			}
			return line, text
		}
		add := func(pos token.Pos, rule, repl string) {
			line, text := snippet(pos)
			findings = append(findings, Finding{p.path, line, rule, text, repl})
		}

		if alias := importAlias(p.file, "os"); alias != "" {
			ast.Inspect(p.file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Environ" {
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == alias {
						add(call.Pos(), RuleRawOSEnviron, "subprocenv.FromHost().Build() or an explicit base")
					}
				}
				return true
			})
		}

		execAlias := importAlias(p.file, "os/exec")
		if execAlias != "" {
			ast.Inspect(p.file, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok || !isQualified(lit.Type, execAlias, "Cmd") {
					return true
				}
				for _, elt := range lit.Elts {
					if kv, ok := elt.(*ast.KeyValueExpr); ok {
						if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Env" {
							add(kv.Pos(), RuleDirectCmdEnvLiteral, "subprocenv.<profile>.Apply(cmd)")
						}
					}
				}
				return true
			})
		}

		dir := filepath.Dir(p.path)
		if execDirs[dir] {
			ctx := scanCtx{
				execAlias: importAlias(p.file, "os/exec"),
				imports:   importNames(p.file),
				execTypes: dirExecTypes[dir],
			}
			for _, decl := range p.file.Decls {
				ast.Inspect(decl, func(n ast.Node) bool {
					assign, ok := n.(*ast.AssignStmt)
					if !ok {
						return true
					}
					for _, lhs := range assign.Lhs {
						sel, ok := lhs.(*ast.SelectorExpr)
						if !ok || sel.Sel.Name != "Env" {
							continue
						}
						if ctx.mayBeExecCmd(decl, sel.X) {
							add(assign.Pos(), RuleDirectCmdEnvAssign, "subprocenv.<profile>.Apply(cmd)")
						}
					}
					return true
				})
			}
		}
	}
	return findings, nil
}

// importAlias returns the local name bound to importPath ("" when absent or
// blank-imported). The default alias is the last path element.
func importAlias(f *ast.File, importPath string) string {
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil || p != importPath {
			continue
		}
		if imp.Name != nil {
			if imp.Name.Name == "_" {
				return ""
			}
			return imp.Name.Name
		}
		return filepath.Base(importPath)
	}
	return ""
}

// importNames returns the local package names a file imports (blank and dot
// imports excluded).
func importNames(f *ast.File) map[string]bool {
	names := map[string]bool{}
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		switch {
		case imp.Name == nil:
			names[filepath.Base(p)] = true
		case imp.Name.Name != "_" && imp.Name.Name != ".":
			names[imp.Name.Name] = true
		}
	}
	return names
}

// isQualified reports whether e is the selector pkg.name for the given package alias.
func isQualified(e ast.Expr, pkg, name string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || pkg == "" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg && sel.Sel.Name == name
}

// scanCtx carries the per-file facts the .Env classifier needs.
type scanCtx struct {
	execAlias string
	imports   map[string]bool
	execTypes map[string]bool
}

// isExecCmdType reports whether a type expression denotes exec.Cmd or *exec.Cmd
// (directly, through a package-level alias, or through a pointer).
func (c scanCtx) isExecCmdType(e ast.Expr) bool {
	for {
		switch t := e.(type) {
		case *ast.StarExpr:
			e = t.X
			continue
		case *ast.ParenExpr:
			e = t.X
			continue
		case *ast.Ident:
			return c.execTypes[t.Name]
		}
		break
	}
	return isQualified(e, c.execAlias, "Cmd")
}

// isForeignQualifiedCall reports whether e is a call pkg.F(...) into another
// imported package (not os/exec). Such calls are the only call form proven to
// return a non-exec.Cmd value without seeing the callee.
func (c scanCtx) isForeignQualifiedCall(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && c.imports[id.Name] && id.Name != c.execAlias
}

// valueIsSafe reports whether value is provably not an *exec.Cmd: a composite
// literal (optionally address-taken) of a non-exec.Cmd type, or a qualified call
// into another package. Everything else is unproven.
func (c scanCtx) valueIsSafe(value ast.Expr) bool {
	if u, ok := value.(*ast.UnaryExpr); ok && u.Op == token.AND {
		value = u.X
	}
	if lit, ok := value.(*ast.CompositeLit); ok {
		return lit.Type != nil && !c.isExecCmdType(lit.Type)
	}
	return c.isForeignQualifiedCall(value)
}

// mayBeExecCmd reports whether the base of a `base.Env = ...` assignment might
// be an *exec.Cmd. It is fail-closed: unless the identifier has at least one
// binding in decl and every binding is provably a non-exec.Cmd, it may be.
// Direct exec.Command/CommandContext calls, method and unqualified calls, and
// bindings with no visible origin (package-level vars, range, index) all count.
func (c scanCtx) mayBeExecCmd(decl ast.Decl, base ast.Expr) bool {
	if isExecCall(base, c.execAlias) {
		return true
	}
	id, ok := base.(*ast.Ident)
	if !ok {
		return false // nested selectors such as cfg.Lanes.Env are not exec.Cmd fields
	}
	bindings, safe := 0, true
	note := func(isSafe bool) {
		bindings++
		if !isSafe {
			safe = false
		}
	}
	bindsName := func(e ast.Expr) bool {
		x, ok := e.(*ast.Ident)
		return ok && x.Name == id.Name
	}
	if fn, ok := decl.(*ast.FuncDecl); ok {
		for _, fl := range []*ast.FieldList{fn.Recv, fn.Type.Params} {
			if fl == nil {
				continue
			}
			for _, field := range fl.List {
				for _, name := range field.Names {
					if name.Name == id.Name {
						note(!c.isExecCmdType(field.Type))
					}
				}
			}
		}
	}
	ast.Inspect(decl, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.FuncLit:
			for _, field := range node.Type.Params.List {
				for _, name := range field.Names {
					if name.Name == id.Name {
						note(!c.isExecCmdType(field.Type))
					}
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				if !bindsName(lhs) {
					continue
				}
				switch {
				case len(node.Rhs) == len(node.Lhs):
					note(c.valueIsSafe(node.Rhs[i]))
				case len(node.Rhs) == 1 && i == 0:
					note(c.valueIsSafe(node.Rhs[0]))
				default:
					note(false)
				}
			}
		case *ast.ValueSpec:
			for i, name := range node.Names {
				if name.Name != id.Name {
					continue
				}
				switch {
				case node.Type != nil:
					note(!c.isExecCmdType(node.Type))
				case len(node.Values) == len(node.Names):
					note(c.valueIsSafe(node.Values[i]))
				default:
					note(false)
				}
			}
		case *ast.RangeStmt:
			if (node.Key != nil && bindsName(node.Key)) || (node.Value != nil && bindsName(node.Value)) {
				note(false)
			}
		}
		return true
	})
	return bindings == 0 || !safe
}

// isExecCall reports whether e is a direct exec.Command or exec.CommandContext call.
func isExecCall(e ast.Expr, execAlias string) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || execAlias == "" {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == execAlias && (sel.Sel.Name == "Command" || sel.Sel.Name == "CommandContext")
}
