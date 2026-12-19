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

// shimReservedWords are the shell reserved words that can lead a simple command inside a
// compound command (`if`, `then`, `else`, `elif`, `while`, `until`, `do` and `!`). They are
// removed before the wrappers are, so `then env A=1 go test ./...` classifies as its go test.
// `fi`, `done`, `esac` and the `for`/`case` headers are not listed: they stay non-commands.
var shimReservedWords = map[string]bool{
	"if": true, "then": true, "else": true, "elif": true, "while": true, "until": true, "do": true, "!": true,
}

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
// whole-suite `go test` or a just recipe of the justfile under root that reaches one, by its
// body, its dependency recipes, or recipes it calls with `just`. The lane shim refuses such a
// run, so the defect criterion must name a targeted reproduction instead. A go test is
// whole-suite when any package argument contains `...`, wherever it sits; leading NAME=value
// assignments, `go -C <dir>` and other go flags before `test` do not change that. A just
// recipe that cannot be resolved (no justfile, no such recipe) is not classified.
func NeedsShimCompatibleReproduction(root, command string) bool {
	return commandRunsWholeSuite(root, command, loadJustRecipes(root), map[string]bool{}, 0)
}

// commandRunsWholeSuite reports whether command runs a whole-suite go test directly, or runs a
// just recipe in recipes, with the arguments the command gives it, that reaches one (see
// justRecipeReaches).
func commandRunsWholeSuite(root, command string, recipes map[string]*justRecipe, seen map[string]bool, depth int) bool {
	found := false
	shimSimpleCommands(command, func(toks []string) {
		if found {
			return
		}
		switch path.Base(toks[0]) {
		case "just":
			if c := parseJustCall(root, toks[1:], recipes); c.name != "" && justRecipeReaches(root, c.name, c.args, c.recipes, seen, depth+1) {
				found = true
			}
		case "go":
			if goTestSubcommandIsWhole(toks[1:]) {
				found = true
			}
		}
	})
	return found
}

// shimSimpleCommands calls visit with the words of each simple command in command, after its
// wrappers are removed; the script of a `sh -c` or `bash -c` is visited in turn.
func shimSimpleCommands(command string, visit func(toks []string)) {
	for _, seg := range strings.Split(shimSegmentSplitter.Replace(shimSplitBackground(command)), "\n") {
		toks, script, isScript := unwrapShimCommand(strings.Fields(seg))
		if isScript {
			shimSimpleCommands(script, visit)
			continue
		}
		if len(toks) == 0 {
			continue
		}
		visit(toks)
	}
}

// shimSplitBackground turns each lone `&` background operator into a line break, so it separates
// simple commands as `;` does. The `&&` operator, the `&` of a redirection (`2>&1`, `>&2`, `<&`)
// and the `&` of `&>` and `&>>` are not background operators and are left as they are.
func shimSplitBackground(command string) string {
	b := []byte(command)
	for i, c := range b {
		if c != '&' {
			continue
		}
		if i > 0 && (b[i-1] == '&' || b[i-1] == '>' || b[i-1] == '<') {
			continue
		}
		if i+1 < len(b) && (b[i+1] == '&' || b[i+1] == '>') {
			continue
		}
		b[i] = '\n'
	}
	return string(b)
}

// shimWrapperSpec describes one command wrapper the detector looks through: the short options
// that take a separate value, and whether a DURATION operand follows its options.
type shimWrapperSpec struct {
	valueFlags map[string]bool
	duration   bool
}

// shimShells are the shells whose -c script string the detector reads, keyed by base name.
var shimShells = map[string]bool{"sh": true, "bash": true, "dash": true, "zsh": true, "ksh": true}

// shimWrappers are the leading command wrappers removed before a simple command is classified,
// keyed by base name so that /usr/bin/env and env match alike.
var shimWrappers = map[string]shimWrapperSpec{
	"env":     {valueFlags: map[string]bool{"u": true, "C": true}},
	"command": {},
	"exec":    {valueFlags: map[string]bool{"a": true}},
	"nohup":   {},
	"time":    {valueFlags: map[string]bool{"f": true, "o": true}},
	"nice":    {valueFlags: map[string]bool{"n": true}},
	"timeout": {valueFlags: map[string]bool{"s": true, "k": true}, duration: true},
}

// unwrapShimCommand removes any sequence of leading wrappers, in any order: shell reserved words
// (shimReservedWords), NAME=value assignments and the shimWrappers. A `sh -c` or `bash -c` command is not classified by its
// own words: it returns the script string it runs with isScript set.
func unwrapShimCommand(toks []string) (rest []string, script string, isScript bool) {
	for len(toks) > 0 {
		if shimReservedWords[toks[0]] {
			toks = toks[1:]
			continue
		}
		if isEnvAssignment(toks[0]) {
			toks = toks[1:]
			continue
		}
		name := path.Base(toks[0])
		if spec, ok := shimWrappers[name]; ok {
			toks = skipWrapperOptions(toks[1:], spec)
			continue
		}
		if shimShells[name] {
			if i := shellCommandFlagIndex(toks[1:]); i >= 0 {
				return nil, shellScriptText(toks[2+i:]), true
			}
		}
		return toks, "", false
	}
	return nil, "", false
}

// skipWrapperOptions drops a wrapper's options (a valued short flag takes the next word, an
// attached value or a long flag with `=` is one word) and then, for timeout, its DURATION.
func skipWrapperOptions(toks []string, spec shimWrapperSpec) []string {
	for len(toks) > 0 && strings.HasPrefix(toks[0], "-") {
		tok := toks[0]
		toks = toks[1:]
		if tok == "--" {
			break
		}
		if len(tok) == 2 && spec.valueFlags[tok[1:]] && len(toks) > 0 {
			toks = toks[1:]
		}
	}
	if spec.duration && len(toks) > 0 {
		toks = toks[1:]
	}
	return toks
}

// shellCommandFlagIndex finds the option that runs a script string among a shell's leading
// option words, answering its index in args or -1 when the shell runs no script string (its
// options end at `--`, or a script file name comes before any such option). It looks through
// every leading option: single-letter bundles of `-` or `+` options (`-ec`, `+e`, `-euc`),
// where any `c` in the bundle is the script option; the value word of `-o`, `+o`, `-O` and `+O`
// and of `--rcfile` and `--init-file`; and long options that take no value.
func shellCommandFlagIndex(args []string) int {
	for i := 0; i < len(args); i++ {
		tok := args[i]
		switch {
		case tok == "--":
			return -1
		case tok == "--rcfile" || tok == "--init-file":
			i++
		case strings.HasPrefix(tok, "--"):
			continue
		case len(tok) >= 2 && (tok[0] == '-' || tok[0] == '+') && isShellOptionBundle(tok[1:]):
			if strings.ContainsRune(tok[1:], 'c') {
				return i
			}
			if strings.ContainsAny(tok[1:], "oO") {
				i++
			}
		default:
			return -1
		}
	}
	return -1
}

// isShellOptionBundle reports whether s is made of ASCII letters only, the letters of one
// single-letter shell option bundle.
func isShellOptionBundle(s string) bool {
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return true
}

// shellScriptText answers the script string a shell option takes, from the words that follow
// that option: the first word, extended over following words while a quote opened by the first
// is still open. Words after the script (the shell's $0 and positional arguments) are not part
// of it.
func shellScriptText(words []string) string {
	if len(words) == 0 {
		return ""
	}
	first := words[0]
	if first == "" || (first[0] != '\'' && first[0] != '"') {
		return strings.Trim(first, "'\"")
	}
	q := first[:1]
	for j, w := range words {
		if (j > 0 || len(w) > 1) && strings.HasSuffix(w, q) {
			return strings.Trim(strings.Join(words[:j+1], " "), "'\"")
		}
	}
	return strings.Trim(strings.Join(words, " "), "'\"")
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
