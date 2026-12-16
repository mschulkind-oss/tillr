package procgroup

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

// RawKillFinding is one raw syscall.Kill or unix.Kill call the static scan refuses.
type RawKillFinding struct {
	Path        string // slash-separated, relative to the scanned root
	Line        int
	Call        string // the call as written, e.g. "syscall.Kill(-pgid, syscall.SIGKILL)"
	Replacement string
}

func (f RawKillFinding) String() string {
	return fmt.Sprintf("%s:%d: %s; use %s", f.Path, f.Line, f.Call, f.Replacement)
}

// exemptDirs are the only packages allowed to issue raw kill calls: they are the
// safety wrappers every other call site must go through.
var exemptDirs = []string{"tillr/procgroup/", "tillr/proctest/"}

// ScanRawKills walks root (the tools/ directory) and returns every raw kill call in a
// .go file outside the exempt wrapper packages that the call rules forbid. A file that
// fails to parse is an error, not a silent skip.
func ScanRawKills(root string) ([]RawKillFinding, error) {
	var findings []RawKillFinding
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); n == ".git" || n == "node_modules" || n == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		for _, dir := range exemptDirs {
			if strings.HasPrefix(rel, dir) {
				return nil
			}
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		found, err := scanRawKillSource(rel, src)
		if err != nil {
			return err
		}
		findings = append(findings, found...)
		return nil
	})
	return findings, err
}

// scanRawKillSource applies the call rules to one file. rel is the path reported in findings
// and decides whether the file is a test (*_test.go).
//
// Rules: a zero or negative pid is forbidden for any signal, in production and test files alike,
// because kill(0, sig) and kill(-n, sig) address whole process groups (kill(-1, sig) reaches every
// process the caller may signal). A positive pid is permitted in production files, which signal
// single processes they own. In a test file a positive pid is permitted only when it is
// os.Getpid() (self-crash injection) or the signal is zero (a liveness probe that delivers nothing).
func scanRawKillSource(rel string, src []byte) ([]RawKillFinding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, rel, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", rel, err)
	}
	killAliases := importAliases(file, "syscall", "syscall")
	unixAliases := importAliases(file, "golang.org/x/sys/unix", "unix")
	if len(killAliases) == 0 && len(unixAliases) == 0 {
		return nil, nil
	}
	osAliases := importAliases(file, "os", "os")
	isTest := strings.HasSuffix(rel, "_test.go")
	var findings []RawKillFinding
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok || sel.Sel.Name != "Kill" || len(call.Args) != 2 {
			return true
		}
		if !killAliases[pkg.Name] && !unixAliases[pkg.Name] {
			return true
		}
		pid := unparen(call.Args[0])
		sig := unparen(call.Args[1])
		var verdict string
		switch {
		case nonPositivePID(pid):
			verdict = groupReplacement
		case isTest && !isSelfPID(pid, osAliases) && !isZeroSignal(sig, killAliases, unixAliases):
			verdict = proctestReplacement
		default:
			return true
		}
		findings = append(findings, RawKillFinding{
			Path:        rel,
			Line:        fset.Position(call.Pos()).Line,
			Call:        renderCall(pkg.Name, sel.Sel.Name, call.Args, src, fset),
			Replacement: verdict,
		})
		return true
	})
	return findings, nil
}

const (
	groupReplacement    = "procgroup.Signal(pgid, sig) or procgroup.Kill(pgid)"
	proctestReplacement = "proctest.Signal(t, pid, sig) or proctest.SignalOwned(pid, sig)"
)

// importAliases returns the names under which path is imported in file: its default name, or
// the explicit alias. Blank and dot imports bind no usable name and are ignored.
func importAliases(file *ast.File, path, defaultName string) map[string]bool {
	aliases := make(map[string]bool)
	for _, imp := range file.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil || p != path {
			continue
		}
		name := defaultName
		if imp.Name != nil {
			name = imp.Name.Name
		}
		if name == "_" || name == "." {
			continue
		}
		aliases[name] = true
	}
	return aliases
}

func unparen(e ast.Expr) ast.Expr {
	for {
		p, ok := e.(*ast.ParenExpr)
		if !ok {
			return e
		}
		e = p.X
	}
}

// nonPositivePID reports whether pid is a literal zero or any negated expression.
func nonPositivePID(pid ast.Expr) bool {
	if u, ok := pid.(*ast.UnaryExpr); ok && u.Op == token.SUB {
		return true
	}
	return isIntLiteral(pid, 0)
}

func isIntLiteral(e ast.Expr, want int64) bool {
	lit, ok := unparen(e).(*ast.BasicLit)
	if !ok || lit.Kind != token.INT {
		return false
	}
	v, err := strconv.ParseInt(lit.Value, 0, 64)
	return err == nil && v == want
}

// isSelfPID reports whether pid is a call to os.Getpid.
func isSelfPID(pid ast.Expr, osAliases map[string]bool) bool {
	call, ok := pid.(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Getpid" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && osAliases[pkg.Name]
}

// isZeroSignal reports whether sig is the literal 0, or syscall.Signal(0) / unix.Signal(0).
func isZeroSignal(sig ast.Expr, killAliases, unixAliases map[string]bool) bool {
	if isIntLiteral(sig, 0) {
		return true
	}
	call, ok := sig.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 || !isIntLiteral(call.Args[0], 0) {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Signal" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && (killAliases[pkg.Name] || unixAliases[pkg.Name])
}

// renderCall returns the call's source text, with the function name and arguments as written.
func renderCall(pkgName, fn string, args []ast.Expr, src []byte, fset *token.FileSet) string {
	parts := make([]string, len(args))
	for i, a := range args {
		start := fset.Position(a.Pos()).Offset
		end := fset.Position(a.End()).Offset
		parts[i] = string(src[start:end])
	}
	return pkgName + "." + fn + "(" + strings.Join(parts, ", ") + ")"
}
