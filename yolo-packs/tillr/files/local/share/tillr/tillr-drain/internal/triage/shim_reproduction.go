package triage

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// shimSegmentSplitter cuts a shell command at subshell, group and list separators, so each
// simple command is classified on its own.
var shimSegmentSplitter = strings.NewReplacer("(", "\n", ")", "\n", "{", "\n", "}", "\n", "&&", "\n", "||", "\n", ";", "\n", "|", "\n")

// shimGoTestValueFlags are the go test flags that take a separate value argument, so that
// value is not read as a package argument (mirrors tillr-run's shim go.sh).
var shimGoTestValueFlags = map[string]bool{
	"C": true, "run": true, "exec": true, "tags": true, "count": true, "timeout": true, "p": true,
	"parallel": true, "bench": true, "benchtime": true, "cpu": true, "o": true, "vet": true,
	"coverprofile": true, "covermode": true, "coverpkg": true, "mod": true, "modfile": true,
	"ldflags": true, "gcflags": true, "asmflags": true, "gccgoflags": true, "skip": true,
	"shuffle": true, "blockprofile": true, "blockprofilerate": true, "cpuprofile": true,
	"memprofile": true, "memprofilerate": true, "mutexprofile": true, "mutexprofilefraction": true,
	"outputdir": true, "trace": true, "fuzz": true, "fuzztime": true, "fuzzminimizetime": true,
	"pkgdir": true, "toolexec": true, "overlay": true, "installsuffix": true,
}

var (
	goTestFailTestLineRe = regexp.MustCompile(`^\s*--- FAIL: (\S+)`)
	goTestFailPkgLineRe  = regexp.MustCompile(`^FAIL\s+(\S+)`)
	goTestNameRe         = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	goTestPackageRe      = regexp.MustCompile(`^[A-Za-z0-9._/~-]+$`)
)

// NeedsShimCompatibleReproduction answers whether a tooling obstacle's COMMAND runs a
// whole-suite `go test` or a just recipe that may reach one. The lane shim refuses such a
// run, so the defect criterion must name a targeted reproduction instead. A go test is
// whole-suite when any package argument contains `...`, wherever it sits; leading NAME=value
// assignments, `go -C <dir>` and other go flags before `test` do not change that.
func NeedsShimCompatibleReproduction(command string) bool {
	for _, seg := range strings.Split(shimSegmentSplitter.Replace(command), "\n") {
		toks := strings.Fields(seg)
		for len(toks) > 0 && isEnvAssignment(toks[0]) {
			toks = toks[1:]
		}
		if len(toks) == 0 {
			continue
		}
		switch path.Base(toks[0]) {
		case "just":
			return true
		case "go":
			if goTestSubcommandIsWhole(toks[1:]) {
				return true
			}
		}
	}
	return false
}

// goTestSubcommandIsWhole reports whether the go arguments (after `go`) are a `test` whose
// package arguments include a `...` pattern. Global flags such as `-C dir` come before test.
func goTestSubcommandIsWhole(args []string) bool {
	i := 0
	for i < len(args) {
		tok := strings.Trim(args[i], "'\"`")
		if tok == "-C" {
			i += 2
			continue
		}
		if strings.HasPrefix(tok, "-") {
			i++
			continue
		}
		break
	}
	if i >= len(args) || strings.Trim(args[i], "'\"`") != "test" {
		return false
	}
	for j := i + 1; j < len(args); j++ {
		tok := strings.Trim(args[j], "'\"`")
		if strings.HasPrefix(tok, "-") {
			name := strings.TrimLeft(tok, "-")
			if !strings.Contains(name, "=") && shimGoTestValueFlags[name] {
				j++
			}
			continue
		}
		if strings.Contains(tok, "...") {
			return true
		}
	}
	return false
}

// isEnvAssignment reports whether a shell word is a leading NAME=value assignment.
func isEnvAssignment(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	return eq > 0 && !strings.Contains(tok[:eq], "/")
}

// shimTarget is one failing package from a go test log and the failing tests it printed.
type shimTarget struct {
	pkg   string
	tests []string
}

// shimTargets reads the failing packages and tests from go test evidence in log order: a
// package's failing tests print before its FAIL line, so each FAIL line claims the tests
// pending since the previous one. Names the shell or the go test -run pattern cannot take
// verbatim are dropped.
func shimTargets(evidence string) []shimTarget {
	var out []shimTarget
	var pending []string
	seenPkg := map[string]bool{}
	for _, line := range strings.Split(evidence, "\n") {
		if m := goTestFailTestLineRe.FindStringSubmatch(line); m != nil {
			name := strings.SplitN(m[1], "/", 2)[0]
			if goTestNameRe.MatchString(name) && !containsString(pending, name) {
				pending = append(pending, name)
			}
			continue
		}
		if m := goTestFailPkgLineRe.FindStringSubmatch(line); m != nil {
			pkg := m[1]
			if goTestPackageRe.MatchString(pkg) && !seenPkg[pkg] {
				seenPkg[pkg] = true
				out = append(out, shimTarget{pkg: pkg, tests: pending})
			}
			pending = nil
		}
	}
	return out
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// goModule is one go.mod under the repository: its declared module path and directory.
type goModule struct {
	path string
	dir  string // repository-relative, slash-separated, "." for the root
}

// findGoModules lists the go.mod files under root, skipping hidden directories, node_modules
// and vendor trees. Directories are repository-relative.
func findGoModules(root string) []goModule {
	var mods []goModule
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || d.Name() == "vendor") {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() != "go.mod" {
			return nil
		}
		rel, err := filepath.Rel(root, filepath.Dir(p))
		if err != nil {
			return nil
		}
		if mp := goModulePath(p); mp != "" {
			mods = append(mods, goModule{path: mp, dir: filepath.ToSlash(rel)})
		}
		return nil
	})
	return mods
}

// goModulePath reads the module path a go.mod declares, or "" when it declares none.
func goModulePath(gomod string) string {
	data, err := os.ReadFile(gomod)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "module" {
			return strings.Trim(fields[1], "\"")
		}
	}
	return ""
}

// ResolveGoTarget answers the module directory (repository-relative, "." for the root) and
// the package directory (`./<rel>` form) that hold the failing import path under root. The
// module is the one whose declared path is the longest prefix of the import path and that
// holds the package directory. ok is false when no module resolves.
func ResolveGoTarget(root, importPath string) (moduleDir, pkgDir string, ok bool) {
	if root == "" || importPath == "" {
		return "", "", false
	}
	mods := findGoModules(root)
	sort.SliceStable(mods, func(i, j int) bool {
		if len(mods[i].path) != len(mods[j].path) {
			return len(mods[i].path) > len(mods[j].path)
		}
		if di, dj := strings.Count(mods[i].dir, "/"), strings.Count(mods[j].dir, "/"); di != dj {
			return di < dj
		}
		return mods[i].dir < mods[j].dir
	})
	for _, m := range mods {
		var rel string
		switch {
		case importPath == m.path:
			rel = "."
		case strings.HasPrefix(importPath, m.path+"/"):
			rel = strings.TrimPrefix(importPath, m.path+"/")
		default:
			continue
		}
		pkgPath := path.Join(m.dir, rel)
		if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(pkgPath))); err != nil || !info.IsDir() {
			continue
		}
		return m.dir, "./" + rel, true
	}
	return "", "", false
}

// ShimCompatibleReproduction answers the targeted reproduction for a whole-suite command:
// one `go -C <module> test ./<pkg> -run` per failing package the evidence names, selecting
// the package's Go module so it runs from the lane root and limited to that package's
// failing tests. It answers "" when the evidence names no failing package that resolves to a
// module under root; the caller then keeps the criterion's pre-change text.
func ShimCompatibleReproduction(root, evidence string) string {
	var cmds []string
	for _, t := range shimTargets(evidence) {
		moduleDir, pkgDir, ok := ResolveGoTarget(root, t.pkg)
		if !ok {
			continue
		}
		c := "go -C " + moduleDir + " test " + pkgDir
		if len(t.tests) > 0 {
			c += " -run '^(" + strings.Join(t.tests, "|") + ")$'"
		}
		cmds = append(cmds, "`"+c+"`")
	}
	return strings.Join(cmds, ", ")
}
