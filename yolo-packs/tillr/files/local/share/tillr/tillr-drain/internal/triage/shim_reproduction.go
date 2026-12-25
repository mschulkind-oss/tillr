package triage

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/mschulkind-oss/tillr/settings"
)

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
	whole, _ := ClassifyShimCommand(root, command)
	return whole
}

// ClassifyShimCommand answers the two judgments of a tooling obstacle's COMMAND run at root: whether
// it runs a whole-suite go test (see NeedsShimCompatibleReproduction), and whether it is
// unclassified. A command is unclassified unless every simple command it runs is proven shim-safe
// (see shimCommandProven), so a shell wrapper, interpreter, unreadable or cyclic script, or depth
// overrun is unclassified. A whole-suite go test is a known classification, reported by whole.
func ClassifyShimCommand(root, command string) (whole, unclassified bool) {
	rec := &shimRecord{}
	whole = commandRunsWholeSuiteRec(root, root, command, map[string]bool{}, 0, rec)
	return whole, rec.unclassified
}

// shimProvenBuiltins are the shell builtins and utilities that run no test or build step and
// are proven shim-safe when they lead a simple command.
var shimProvenBuiltins = map[string]bool{
	":": true, "true": true, "false": true, "echo": true, "printf": true, "ls": true, "cat": true,
	"pwd": true, "cd": true, "test": true, "[": true, "exit": true, "set": true, "export": true,
	"head": true, "tail": true, "wc": true, "grep": true, "sort": true, "uniq": true, "cut": true,
	"tr": true, "basename": true, "dirname": true, "date": true, "sleep": true, "mkdir": true,
	"touch": true, "stat": true, "file": true, "diff": true, "gofmt": true,
	"tillr-gate": true,
}

// shimCommandProven reports whether the simple command toks, run from dir under root, is proven
// shim-safe: a shell builtin or utility in shimProvenBuiltins; a go command other than run,
// generate, tool or a bare go (a whole-suite go test is classified by whole); a just or make call
// that resolves to recipes or targets (their bodies are searched by commandRunsWholeSuiteRec, which
// records any unclassified command in them); or a shell or executable script file that
// scriptFile reads (its commands are visited in turn). Anything else is unclassified.
func shimCommandProven(root string, toks []string, dir string) bool {
	if len(toks) == 0 {
		return true
	}
	switch name := path.Base(toks[0]); {
	case shimProvenBuiltins[name]:
		return true
	case name == "go":
		sub := goSubcommand(toks[1:])
		if sub == "test" {
			return goTestProven(root, toks[1:], dir)
		}
		return sub != "" && sub != "run" && sub != "generate" && sub != "tool"
	case name == "just":
		return justCallProven(root, dir, toks[1:])
	case name == "make" || name == "gmake" || name == "bsdmake":
		inv, ok := readMakeInvocation(root, dir, toks[1:])
		if !ok || inv.file.dynamic {
			return false
		}
		for _, t := range inv.targets {
			if _, ruled := inv.file.rules[t]; !ruled {
				return false
			}
		}
		return true
	}
	return false
}

// goSubcommand answers the go subcommand of args (the words after `go`), skipping flags and the
// value of -C. It answers "" when there is none.
func goSubcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		switch tok := args[i]; {
		case tok == "-C":
			i++
		case strings.HasPrefix(tok, "-"):
		default:
			return tok
		}
	}
	return ""
}

// justCallProven reports whether a just call with args, run from dir, is proven: it names recipes
// that resolve (their bodies are searched by the caller); or it runs none, which is the case when it
// lists or inspects recipes, or when the justfile it reads (the -f file, else the one found from the
// -d directory or dir) loads cleanly under root. A call that evaluates or runs a command (-c, --command,
// --evaluate) is never proven, and a -f or -d path outside root, or a file that does not load, is not.
func justCallProven(root, dir string, args []string) bool {
	if justRunsCommandFlag(args) {
		return false
	}
	file, work := justPathOptions(args)
	at := dir
	if work != "" {
		at = shimJoinDir(dir, work)
		if _, ok := relWithin(root, at); !ok {
			return false
		}
	}
	if file != "" {
		p := shimJoinDir(dir, file)
		if _, ok := relWithin(root, p); !ok {
			return false
		}
		if _, ok := loadJustfileAt(p); !ok {
			return false
		}
	}
	if calls := justCalls(parseJustCall(root, dir, args)); len(calls) > 0 {
		return true
	}
	if justInspectionFlag(args) || file != "" {
		return true
	}
	_, _, ok := findJustfile(root, at)
	return ok
}

// justRunsCommandFlag reports whether args give -c, --command, --evaluate, which run or evaluate a
// command rather than a recipe.
func justRunsCommandFlag(args []string) bool {
	for _, a := range args {
		if a == "-c" || a == "--command" || a == "--evaluate" || strings.HasPrefix(a, "--command=") || strings.HasPrefix(a, "--evaluate=") {
			return true
		}
	}
	return false
}

// justInspectionFlag reports whether args give a flag that only lists or inspects the justfile.
func justInspectionFlag(args []string) bool {
	for _, a := range args {
		switch a {
		case "--list", "--summary", "--show", "--help", "--version", "-l", "-s", "-h", "-V":
			return true
		}
	}
	return false
}

// justPathOptions answers the -f/--justfile file and the -d/--working-directory directory that args
// give before the recipe word, as they are written (empty when absent).
func justPathOptions(args []string) (file, work string) {
	for i := 0; i < len(args); i++ {
		a := strings.Trim(args[i], "'\"`")
		switch {
		case a == "--":
			return file, work
		case strings.HasPrefix(a, "--"):
			opt, val, hasVal := strings.Cut(a, "=")
			n, takesValue := justLongValueOpts[opt]
			if !takesValue {
				continue
			}
			vals := []string{}
			if hasVal {
				vals = append(vals, val)
			}
			for len(vals) < n && i+1 < len(args) {
				i++
				vals = append(vals, strings.Trim(args[i], "'\"`"))
			}
			if len(vals) > 0 {
				switch opt {
				case "--justfile":
					file = vals[0]
				case "--working-directory":
					work = vals[0]
				}
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			long, takesValue := justShortValueOpts[a[:2]]
			if !takesValue {
				continue
			}
			var v string
			if len(a) > 2 {
				v = strings.TrimPrefix(a[2:], "=")
			} else if i+1 < len(args) {
				i++
				v = strings.Trim(args[i], "'\"`")
			}
			switch long {
			case "--justfile":
				file = v
			case "--working-directory":
				work = v
			}
		case justOverrideRe.MatchString(a):
		default:
			return file, work
		}
	}
	return file, work
}

// goTestProven reports whether the go test arguments args (after `go`), run from dir, are proven
// shim-safe: dir is known, the effective -C directory stays within root (when root is given), and
// the test runs neither -toolexec nor -exec with a value other than true.
func goTestProven(root string, args []string, dir string) bool {
	if dir == shimNoDir {
		return false
	}
	at := dir
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		switch {
		case args[i] == "-C":
			if i+1 >= len(args) {
				return false
			}
			at = shimJoinDir(at, args[i+1])
			i += 2
			continue
		case strings.HasPrefix(args[i], "-C="):
			at = shimJoinDir(at, strings.TrimPrefix(args[i], "-C="))
		}
		i++
	}
	if i >= len(args) || args[i] != "test" {
		return false
	}
	if root != "" {
		if _, ok := relWithin(root, at); !ok {
			return false
		}
	}
	for j := i + 1; j < len(args); j++ {
		if !strings.HasPrefix(args[j], "-") {
			continue
		}
		key, val, hasVal := strings.Cut(strings.TrimLeft(args[j], "-"), "=")
		switch key {
		case "toolexec":
			return false
		case "exec":
			if !hasVal {
				if j+1 >= len(args) {
					return false
				}
				val = args[j+1]
				j++
			}
			if val != "true" {
				return false
			}
		}
	}
	return true
}

// markUnclassified records in rec, when it is not nil, that a classification reached a command it
// cannot prove shim-safe.
func markUnclassified(rec *shimRecord) {
	if rec != nil {
		rec.unclassified = true
	}
}

// commandRunsWholeSuite reports whether command, run from directory cwd, runs a whole-suite go
// test directly, or runs a just recipe, found from the directory the command is in, with the
// arguments the command gives it, that reaches one (see justRecipeReaches).
func commandRunsWholeSuite(root, cwd, command string, seen map[string]bool, depth int) bool {
	return commandRunsWholeSuiteRec(root, cwd, command, seen, depth, nil)
}

// commandRunsWholeSuiteRec is commandRunsWholeSuite that also records, in rec when it is not nil,
// the unread scripts the command runs (see shimRecord).
func commandRunsWholeSuiteRec(root, cwd, command string, seen map[string]bool, depth int, rec *shimRecord) bool {
	found := false
	shimSimpleCommandsRec(root, command, cwd, rec, func(toks []string, dir string) {
		if found {
			return
		}
		switch path.Base(toks[0]) {
		case "just":
			if argv, runDir, ok := justCommandArgv(root, dir, toks[1:]); ok {
				// just runs the words after -c or --command without a shell, so the argv is
				// classified as the simple command it is, quoted so that no word is re-split.
				if commandRunsWholeSuiteRec(root, runDir, shimShellWords(argv), seen, depth+1, rec) {
					found = true
				}
				return
			}
			for _, c := range justCalls(parseJustCall(root, dir, toks[1:])) {
				if justRecipeReachesRec(root, c.ns, c.name, c.args, c.dir, seen, depth+1, rec) {
					found = true
					break
				}
			}
		case "go":
			if goTestSubcommandIsWhole(root, dir, toks[1:]) {
				found = true
			}
		case "make", "gmake", "bsdmake":
			if makeCallReaches(root, dir, toks[1:], seen, depth+1, rec) {
				found = true
			}
		}
	})
	return found
}

// justCommandArgv answers the argv that a just call with -c or --command runs, and the directory
// just runs it in, when the call gives one under root. The words after the option are the argv, taken
// as just executes them without a shell; a single word with blanks is a program name. The directory
// is the -d/--working-directory directory when given, else the directory of the justfile named by
// -f/--justfile or found from dir. It answers false when no -c or --command comes before any recipe
// word, when the argv is empty, when no justfile resolves under root, or when a path lies outside root.
func justCommandArgv(root, dir string, words []string) (argv []string, runDir string, ok bool) {
	if dir == shimNoDir {
		return nil, "", false
	}
	var file, work string
	for i := 0; i < len(words); i++ {
		a := strings.Trim(words[i], "'\"`")
		switch {
		case a == "-c" || a == "--command":
			argv = justTrimWords(words[i+1:])
			i = len(words)
		case strings.HasPrefix(a, "--command="):
			argv = append([]string{strings.TrimPrefix(a, "--command=")}, justTrimWords(words[i+1:])...)
			i = len(words)
		case a == "--" || justRecipeWord(a):
			return nil, "", false
		case strings.HasPrefix(a, "--"):
			opt, val, hasVal := strings.Cut(a, "=")
			if justOptionsNoRecipe[opt] {
				return nil, "", false
			}
			n, takesValue := justLongValueOpts[opt]
			if !takesValue {
				continue
			}
			vals := []string{}
			if hasVal {
				vals = append(vals, val)
			}
			for len(vals) < n && i+1 < len(words) {
				i++
				vals = append(vals, strings.Trim(words[i], "'\"`"))
			}
			if len(vals) > 0 {
				switch opt {
				case "--justfile":
					file = vals[0]
				case "--working-directory":
					work = vals[0]
				}
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			if justOptionsNoRecipe[a] {
				return nil, "", false
			}
			long, takesValue := justShortValueOpts[a[:2]]
			if !takesValue {
				continue
			}
			var v string
			if len(a) > 2 {
				v = strings.TrimPrefix(a[2:], "=")
			} else if i+1 < len(words) {
				i++
				v = strings.Trim(words[i], "'\"`")
			}
			switch long {
			case "--justfile":
				file = v
			case "--working-directory":
				work = v
			}
		}
	}
	if len(argv) == 0 {
		return nil, "", false
	}
	at := dir
	if work != "" {
		at = shimJoinDir(dir, work)
		if _, ok := relWithin(root, at); !ok {
			return nil, "", false
		}
	}
	justDir := at
	if file != "" {
		p := shimJoinDir(dir, file)
		if _, ok := relWithin(root, p); !ok {
			return nil, "", false
		}
		if _, ok := loadJustfileAt(p); !ok {
			return nil, "", false
		}
		justDir = path.Dir(p)
	} else {
		ns, found, ok := findJustfile(root, at)
		if !ok || ns == nil {
			return nil, "", false
		}
		justDir = found
	}
	if work != "" {
		return argv, at, true
	}
	return argv, justDir, true
}

// justRecipeWord reports whether a is a word that can only be a recipe: one that is neither an
// option nor a NAME=value override.
func justRecipeWord(a string) bool {
	return !strings.HasPrefix(a, "-") && !justOverrideRe.MatchString(a)
}

// shimShellWords quotes each word of argv for a shell, so that the command the words make is read
// back as exactly those words.
func shimShellWords(argv []string) string {
	quoted := make([]string, len(argv))
	for i, w := range argv {
		quoted[i] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
	}
	return strings.Join(quoted, " ")
}

// makeCallReaches reports whether the make call args, run from dir, builds a target that reaches a
// whole-suite go test (see makeTargetReaches). A call whose makefile or target cannot be read is
// not classified.
func makeCallReaches(root, dir string, args []string, seen map[string]bool, depth int, rec *shimRecord) bool {
	inv, ok := readMakeInvocation(root, dir, args)
	if !ok {
		return false
	}
	for _, t := range inv.targets {
		if makeTargetReaches(root, inv.file, t, seen, depth, rec) {
			return true
		}
	}
	return false
}

// shimEnv is the shell variables a command sees at one point of a script: the values set so far
// and which of them are exported to a child shell.
type shimEnv struct {
	vars     map[string]string
	exported map[string]bool
	// params are the positional parameters $1..., and argv0 is $0, in effect in the script.
	params []string
	argv0  string
}

func newShimEnv() shimEnv {
	return shimEnv{vars: map[string]string{}, exported: map[string]bool{}}
}

func (e shimEnv) clone() shimEnv {
	c := newShimEnv()
	for k, v := range e.vars {
		c.vars[k] = v
	}
	for k := range e.exported {
		c.exported[k] = true
	}
	c.params, c.argv0 = e.params, e.argv0
	return c
}

// shimCmd is one simple command's words, with the variables in effect before it ran.
type shimCmd struct {
	words []string
	env   shimEnv
	dir   string
}

// shimSub is a command substitution's body with the variables in effect where it opens.
type shimSub struct {
	body string
	env  shimEnv
	dir  string
}

// shimLoop is a for loop whose body is being scanned: its variable, the words it runs over, the
// index of the value now bound, and the byte where its body starts.
type shimLoop struct {
	name  string
	vals  []string
	pos   int
	start int
}

// shimMaxLoopPasses bounds how many extra passes over for-loop bodies the scanner makes.
const shimMaxLoopPasses = 4096

// shimSimpleCommands calls visit with the words of each simple command in command, after its
// wrappers are removed; the script of a `sh -c` or `bash -c` is visited in turn, and so is each
// command substitution's body. Shell variables set earlier in command are expanded (see
// shimScanCommands). Script files are not read: see shimSimpleCommandsDirIn.
func shimSimpleCommands(command string, visit func(toks []string)) {
	shimSimpleCommandsIn(shimRun{}, command, newShimEnv(), "", func(toks []string, _ string) { visit(toks) })
}

// shimSimpleCommandsIn is shimSimpleCommands for a command run with the variables in env from
// dir, reading the script files it runs under run (see shimRun).
func shimSimpleCommandsIn(run shimRun, command string, env shimEnv, dir string, visit func(toks []string, dir string)) {
	s := run.scan(command, env, dir)
	if len(s.subs) > 0 && run.rec != nil {
		// A command substitution's words are not known until it runs, so the command is not proven.
		run.rec.unclassified = true
	}
	for _, c := range s.cmds {
		toks, script, isScript, runDir, args := unwrapShimCommand(c.words, c.dir)
		if isScript {
			child := shellChildEnv(c)
			child.argv0, child.params = shimScriptArgs(args)
			shimSimpleCommandsIn(run, script, child, runDir, visit)
			continue
		}
		if len(toks) == 0 {
			continue
		}
		visit(toks, runDir)
		text, next, fileEnv, ok := run.scriptFile(c, toks, runDir)
		if ok {
			shimSimpleCommandsIn(next, text, fileEnv, runDir, visit)
		} else if run.rec != nil && !shimCommandProven(run.root, toks, runDir) {
			run.rec.unclassified = true
		}
	}
	for _, sub := range s.subs {
		shimSimpleCommandsIn(run, sub.body, sub.env, sub.dir, visit)
	}
}

// shellChildEnv answers the variables a `sh -c` script sees when it runs as c: the exported
// variables in effect, then the NAME=value assignments that come before the shell word.
func shellChildEnv(c shimCmd) shimEnv {
	child := newShimEnv()
	for name := range c.env.exported {
		if v, ok := c.env.vars[name]; ok {
			child.vars[name] = v
			child.exported[name] = true
		}
	}
	for _, w := range c.words {
		if shimShells[path.Base(w)] {
			break
		}
		if isEnvAssignment(w) {
			name, val := splitAssignment(w)
			child.vars[name] = val
			child.exported[name] = true
		}
	}
	return child
}

// splitAssignment splits a NAME=value word at its first `=`.
func splitAssignment(w string) (name, val string) {
	eq := strings.IndexByte(w, '=')
	return w[:eq], w[eq+1:]
}

// isShellName reports whether s is a shell variable name.
func isShellName(s string) bool {
	if s == "" || !isNameStartByte(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isNameStartByte(s[i]) && (s[i] < '0' || s[i] > '9') {
			return false
		}
	}
	return true
}

func isNameStartByte(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// parseParam reads the parameter expansion that starts at command[i], a `$`. It answers the text
// inside `${...}` or the bare name after `$`, the index after the expansion, and whether command
// has one there. A `$` before a name, a `{`, or one of the special parameters is an expansion; any
// other `$` is a literal byte.
func parseParam(command string, i int) (text string, next int, ok bool) {
	if i+1 >= len(command) {
		return "", 0, false
	}
	c := command[i+1]
	switch {
	case c == '{':
		j := strings.IndexByte(command[i+2:], '}')
		if j < 0 {
			return "", 0, false
		}
		return command[i+2 : i+2+j], i + 3 + j, true
	case isNameStartByte(c):
		j := i + 1
		for j < len(command) && (isNameStartByte(command[j]) || (command[j] >= '0' && command[j] <= '9')) {
			j++
		}
		return command[i+1 : j], j, true
	case strings.IndexByte("@?#$*!-0123456789", c) >= 0:
		return command[i+1 : i+2], i + 2, true
	}
	return "", 0, false
}

// evalParam answers the value of a parameter expansion's text in env. A name with no operator
// is its value, or empty when unset. The operators :- - := = give the default when the name is
// unset (or, with the colon, empty), assigning it for := and =. Any other form is treated as
// unset, so it answers empty.
func evalParam(text string, env shimEnv) string {
	name := shimParamName(text)
	rest := text[len(name):]
	val, set, positional := shimPositional(name, env)
	if !positional {
		if !isShellName(name) {
			return ""
		}
		val, set = env.vars[name]
	}
	switch {
	case rest == "":
		return val
	case strings.HasPrefix(rest, ":-"):
		if !set || val == "" {
			return rest[2:]
		}
		return val
	case strings.HasPrefix(rest, ":="):
		if !set || val == "" {
			if !positional {
				env.vars[name] = rest[2:]
			}
			return rest[2:]
		}
		return val
	case strings.HasPrefix(rest, "-"):
		if !set {
			return rest[1:]
		}
		return val
	case strings.HasPrefix(rest, "="):
		if !set {
			if !positional {
				env.vars[name] = rest[1:]
			}
			return rest[1:]
		}
		return val
	}
	return ""
}

// shimParamName answers the name a parameter expansion's text starts with: a run of digits for a
// positional parameter, one special character ($#, $@, $*, $?, $$, $!, $-), or a variable name.
func shimParamName(text string) string {
	if text == "" {
		return ""
	}
	if shimDigits(text[:1]) {
		i := 0
		for i < len(text) && text[i] >= '0' && text[i] <= '9' {
			i++
		}
		return text[:i]
	}
	if strings.IndexByte("#@*?$!-", text[0]) >= 0 {
		return text[:1]
	}
	i := 0
	for i < len(text) && (isNameStartByte(text[i]) || (text[i] >= '0' && text[i] <= '9' && i > 0)) {
		i++
	}
	return text[:i]
}

// shimPositional answers the value and whether it is set for a positional or special parameter
// name in env: $# is the count, $@ and $* the parameters joined, $0 the script name, and $1... the
// parameters. It reports false for any other name, which is a variable.
func shimPositional(name string, env shimEnv) (val string, set, ok bool) {
	switch {
	case name == "#":
		return strconv.Itoa(len(env.params)), true, true
	case name == "@" || name == "*":
		return strings.Join(env.params, " "), len(env.params) > 0, true
	case shimDigits(name):
		n, err := strconv.Atoi(name)
		switch {
		case err != nil:
			return "", false, true
		case n == 0:
			return env.argv0, env.argv0 != "", true
		case n <= len(env.params):
			return env.params[n-1], true, true
		}
		return "", false, true
	}
	return "", false, false
}

// shimApplyCommand updates env for a command that sets variables: a command of only NAME=value
// words, and the export, readonly, local, declare and typeset builtins. A command with a command
// word after its assignments sets them for that command alone and leaves env as it was.
func shimApplyCommand(env shimEnv, words []string) {
	allAssign := true
	for _, w := range words {
		if !isEnvAssignment(w) {
			allAssign = false
			break
		}
	}
	if allAssign {
		for _, w := range words {
			name, val := splitAssignment(w)
			env.vars[name] = val
		}
		return
	}
	switch words[0] {
	case "export":
		for _, w := range words[1:] {
			if isEnvAssignment(w) {
				name, val := splitAssignment(w)
				env.vars[name] = val
				env.exported[name] = true
			} else if isShellName(w) {
				env.exported[w] = true
			}
		}
	case "readonly", "local", "declare", "typeset":
		exp := false
		for _, w := range words[1:] {
			if strings.HasPrefix(w, "-") {
				exp = exp || strings.Contains(w, "x")
				continue
			}
			if isEnvAssignment(w) {
				name, val := splitAssignment(w)
				env.vars[name] = val
				env.exported[name] = exp
			}
		}
	}
}

// shimScanCommands splits command into its simple commands, each a list of shell words with the
// quoting removed the way the shell removes it, and the bodies of its command substitutions. It
// starts from the variables in start.
//
// A word ends at an unquoted blank or an unquoted list or group separator: `;`, `&&`, `||`, `|`,
// a lone `&`, `(`, `)`, `{`, `}` and a newline. Single quotes, double quotes and backslash
// escapes are removed, and adjacent quoted and unquoted pieces join into one word. A separator
// inside quotes does not split a word. A command substitution, `$(...)` or a backtick pair,
// quoted or not, ends the simple command around it and its body is classified as commands. The
// redirection forms `2>&1`, `>&2` and `&>` keep their `&` as part of the word.
//
// A parameter expansion (see parseParam and evalParam) takes the variables set so far. An
// unquoted value splits at its blanks, a quoted one does not, and single quotes and a backslash
// keep the text literal. NAME=value commands and the export, readonly, local, declare and typeset
// builtins set variables for the commands after them, across every separator. A for loop's body
// is scanned once for each word of its list, with the loop variable bound to that word.
func shimScanCommands(command string, start shimEnv, dir string, source shimSourceFunc) shimScan {
	env := start.clone()
	var cmds []shimCmd
	var subs []shimSub
	cwd, pipeDir, pipeMulti := dir, dir, false
	var stack []shimScope
	// endPipeline ends a pipeline: a multi-element one runs each element in a subshell, so its cd
	// does not persist past it.
	endPipeline := func() {
		if pipeMulti {
			cwd = pipeDir
		}
		pipeMulti = false
		pipeDir = cwd
	}
	var words []string
	var cur []byte
	inWord := false
	jump := -1
	var loops []shimLoop
	passes := 0
	endWord := func() {
		if inWord {
			words = append(words, string(cur))
		}
		cur, inWord = nil, false
	}
	endCmd := func(next int) {
		endWord()
		if len(words) == 0 {
			return
		}
		if len(words) == 1 && words[0] == "done" && len(loops) > 0 {
			top := &loops[len(loops)-1]
			top.pos++
			if top.pos < len(top.vals) && passes < shimMaxLoopPasses {
				passes++
				env.vars[top.name] = top.vals[top.pos]
				jump = top.start
			} else {
				loops = loops[:len(loops)-1]
			}
			words = nil
			return
		}
		if source != nil && (words[0] == "." || words[0] == "source") {
			if s, ok := source(words, env, cwd); ok {
				cmds = append(cmds, s.cmds...)
				subs = append(subs, s.subs...)
				env, cwd = s.env, s.dir
				words = nil
				return
			}
		}
		cmds = append(cmds, shimCmd{words: words, env: env.clone(), dir: cwd})
		if len(words) >= 3 && words[0] == "for" && words[2] == "in" && len(words) > 3 {
			loops = append(loops, shimLoop{name: words[1], vals: words[3:], start: next + 1})
			env.vars[words[1]] = words[3]
		}
		shimApplyCommand(env, words)
		cwd = shimApplyDir(cwd, words)
		words = nil
	}
	// expand appends the value of the parameter expansion text: split at blanks when unquoted,
	// whole when quoted.
	expand := func(text string, quoted bool) {
		val := evalParam(text, env)
		if quoted {
			inWord = true
			cur = append(cur, val...)
			return
		}
		for k := 0; k < len(val); k++ {
			switch val[k] {
			case ' ', '\t', '\n':
				endWord()
			default:
				inWord = true
				cur = append(cur, val[k])
			}
		}
	}
	n := len(command)
	// substitution answers the body of the command substitution opened at command[i] and the
	// index of the byte after its close, for `$(` (i at the `$`) or a backtick (i at the backtick).
	substitution := func(i int) (string, int) {
		if command[i] == '`' {
			j := i + 1
			for j < n && command[j] != '`' {
				if command[j] == '\\' {
					j++
				}
				j++
			}
			if j >= n {
				return command[i+1:], n
			}
			return command[i+1 : j], j + 1
		}
		depth := 0
		for j := i + 1; j < n; j++ {
			switch command[j] {
			case '\\':
				j++
			case '\'':
				if k := strings.IndexByte(command[j+1:], '\''); k >= 0 {
					j += 1 + k
				} else {
					return command[i+2:], n
				}
			case '(':
				depth++
			case ')':
				depth--
				if depth == 0 {
					return command[i+2 : j], j + 1
				}
			}
		}
		return command[i+2:], n
	}
	for i := 0; ; i++ {
		if i >= n {
			endCmd(n)
			if jump < 0 {
				break
			}
			i = jump - 1
			jump = -1
			continue
		}
		c := command[i]
		switch c {
		case '\'':
			inWord = true
			j := strings.IndexByte(command[i+1:], '\'')
			if j < 0 {
				cur = append(cur, command[i+1:]...)
				i = n
				break
			}
			cur = append(cur, command[i+1:i+1+j]...)
			i += 1 + j
		case '"':
			inWord = true
			for i++; i < n && command[i] != '"'; i++ {
				d := command[i]
				switch {
				case d == '\\' && i+1 < n && strings.IndexByte("$`\"\\\n", command[i+1]) >= 0:
					if command[i+1] != '\n' {
						cur = append(cur, command[i+1])
					}
					i++
				case d == '$' && i+1 < n && command[i+1] == '(', d == '`':
					endCmd(i)
					body, next := substitution(i)
					subs = append(subs, shimSub{body: body, env: env.clone(), dir: cwd})
					i = next - 1
				case d == '$' && paramStarts(command, i):
					text, next, _ := parseParam(command, i)
					expand(text, true)
					i = next - 1
				default:
					inWord = true
					cur = append(cur, d)
				}
			}
		case '\\':
			if i+1 >= n {
				inWord = true
				cur = append(cur, c)
				break
			}
			i++
			if command[i] != '\n' {
				inWord = true
				cur = append(cur, command[i])
			}
		case '$', '`':
			if c == '`' || (i+1 < n && command[i+1] == '(') {
				endCmd(i)
				body, next := substitution(i)
				subs = append(subs, shimSub{body: body, env: env.clone(), dir: cwd})
				i = next - 1
				break
			}
			if text, next, ok := parseParam(command, i); ok {
				expand(text, false)
				i = next - 1
				break
			}
			inWord = true
			cur = append(cur, c)
		case ' ', '\t', '\r':
			endWord()
		case ';', '\n':
			endCmd(i)
			endPipeline()
		case '|':
			endCmd(i)
			if i+1 < n && command[i+1] == '|' {
				i++
				endPipeline()
			} else {
				pipeMulti = true
				cwd = pipeDir
			}
		case '(':
			endCmd(i)
			stack = append(stack, shimScope{cwd: cwd, pipeDir: pipeDir, multi: pipeMulti})
			pipeDir, pipeMulti = cwd, false
		case ')':
			endCmd(i)
			if k := len(stack); k > 0 {
				s := stack[k-1]
				stack = stack[:k-1]
				cwd, pipeDir, pipeMulti = s.cwd, s.pipeDir, s.multi
			}
		case '{', '}':
			endCmd(i)
		case '&':
			switch {
			case i+1 < n && command[i+1] == '&':
				endCmd(i)
				endPipeline()
				i++
			case i > 0 && (command[i-1] == '>' || command[i-1] == '<'), i+1 < n && command[i+1] == '>':
				inWord = true
				cur = append(cur, c)
			default:
				endCmd(i)
				endPipeline()
			}
		default:
			inWord = true
			cur = append(cur, c)
		}
		if jump >= 0 {
			i = jump - 1
			jump = -1
		}
	}
	return shimScan{cmds: cmds, subs: subs, env: env, dir: cwd}
}

// paramStarts reports whether the `$` at command[i] opens a parameter expansion.
func paramStarts(command string, i int) bool {
	_, _, ok := parseParam(command, i)
	return ok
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
func unwrapShimCommand(toks []string, dir string) (rest []string, script string, isScript bool, runDir string, args []string) {
	runDir = dir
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
			if name == "env" {
				if d, ok := envWrapperChdir(toks[1:]); ok {
					runDir = shimJoinDir(runDir, d)
				}
			}
			toks = skipWrapperOptions(toks[1:], spec)
			continue
		}
		if shimShells[name] {
			if i := shellCommandFlagIndex(toks[1:]); i >= 0 {
				if 3+i < len(toks) {
					args = toks[3+i:]
				}
				return nil, shellScriptText(toks[2+i:]), true, runDir, args
			}
		}
		return toks, "", false, runDir, nil
	}
	return nil, "", false, runDir, nil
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

// shellScriptText answers the script string a shell option takes: the first word after the
// option, already unquoted. Words after the script (the shell's $0 and positional arguments)
// are not part of it.
func shellScriptText(words []string) string {
	if len(words) == 0 {
		return ""
	}
	return words[0]
}

// goTestSubcommandIsWhole reports whether the go arguments (after `go`) are a `test` the lane
// shim refuses as whole-suite under root: a package argument contains a `...` pattern, or the
// unnarrowed packages it names declare more tests than the lane ceiling (goTestOverCeiling).
// Global flags such as `-C dir` come before test.
func goTestSubcommandIsWhole(root, cwd string, args []string) bool {
	i := 0
	dir := ""
	for i < len(args) {
		tok := args[i]
		if tok == "-C" {
			if i+1 < len(args) {
				dir = args[i+1]
			}
			i += 2
			continue
		}
		if strings.HasPrefix(tok, "-C=") {
			dir = strings.TrimPrefix(tok, "-C=")
		}
		if strings.HasPrefix(tok, "-") {
			i++
			continue
		}
		break
	}
	if i >= len(args) || args[i] != "test" {
		return false
	}
	rest := args[i+1:]
	for j := 0; j < len(rest); j++ {
		tok := rest[j]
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
	at := cwd
	if dir != "" {
		at = shimJoinDir(cwd, dir)
	}
	rel, ok := relWithin(root, at)
	if !ok {
		return false
	}
	return goTestOverCeiling(root, rel, rest)
}

// shimGoTestPassFlags are the go test flags the lane shim lets through whatever else the command
// names: a listing, a dry run, or help. `-exec true` is handled with the flags that take a value.
var shimGoTestPassFlags = map[string]bool{
	"-c": true, "--c": true, "-list": true, "--list": true, "-h": true, "-help": true, "--help": true,
	"-n": true, "--n": true,
}

// goTestRunNarrows reports whether a -run pattern selects fewer than every test, as the lane shim's
// shim__go_narrow decides: once `^`, `$`, `(`, `)` and blanks are removed, the pattern is not
// empty, `.`, `.*`, `.+` or `.*.*`.
func goTestRunNarrows(pattern string) bool {
	p := strings.Map(func(r rune) rune {
		if strings.ContainsRune("^$()", r) || unicode.IsSpace(r) {
			return -1
		}
		return r
	}, pattern)
	switch p {
	case "", ".", ".*", ".+", ".*.*":
		return false
	}
	return true
}

// goTestOverCeiling reports whether the shim refuses an unnarrowed go test of the packages in
// rest (the go test arguments after `test`, `...` patterns excluded) run from dir (relative to
// root, or root when empty), as shim__go_judge decides it. A pass flag or a narrowing -run exempts
// the command, and so does a module listed in [lanes] whole_suite_modules. Otherwise the test
// functions declared directly in each named directory are compared with the per-package ceiling.
// Import-path arguments count zero, a directory that does not exist counts zero, and no package
// argument means `.`.
func goTestOverCeiling(root, dir string, rest []string) bool {
	if root == "" {
		return false
	}
	var pkgs []string
	exempt := false
	for j := 0; j < len(rest); j++ {
		tok := rest[j]
		switch {
		case tok == "-args" || tok == "--args":
			j = len(rest)
		case shimGoTestPassFlags[tok] || strings.HasPrefix(tok, "-list=") || strings.HasPrefix(tok, "--list="):
			exempt = true
		case tok == "-exec" || tok == "--exec":
			if j+1 < len(rest) && rest[j+1] == "true" {
				exempt = true
			}
			j++
		case tok == "-exec=true" || tok == "--exec=true":
			exempt = true
		case tok == "-run" || tok == "--run":
			if j+1 < len(rest) && goTestRunNarrows(rest[j+1]) {
				exempt = true
			}
			j++
		case strings.HasPrefix(tok, "-run=") || strings.HasPrefix(tok, "--run="):
			if goTestRunNarrows(tok[strings.IndexByte(tok, '=')+1:]) {
				exempt = true
			}
		case strings.HasPrefix(tok, "-") && strings.Contains(tok, "="):
		case strings.HasPrefix(tok, "-"):
			name := strings.TrimLeft(tok, "-")
			if shimGoTestValueFlags[name] || strings.HasPrefix(name, "test.") {
				j++
			}
		default:
			pkgs = append(pkgs, tok)
		}
	}
	if exempt {
		return false
	}
	if len(pkgs) == 0 {
		pkgs = []string{"."}
	}
	base := root
	if dir != "" {
		base = filepath.Join(root, filepath.FromSlash(dir))
		if filepath.IsAbs(dir) {
			base = dir
		}
	}
	module, ok := goModuleRelDir(root, base)
	if !ok {
		return false
	}
	ceiling, modules := shimWholeSuiteLimits(root)
	if containsString(modules, module) {
		return false
	}
	for _, p := range pkgs {
		var pkgDir string
		switch {
		case p == "." || strings.HasPrefix(p, "./") || strings.HasPrefix(p, "../"):
			pkgDir = filepath.Join(base, filepath.FromSlash(p))
		case strings.HasPrefix(p, "/"):
			pkgDir = p
		default:
			continue
		}
		if shimPackageTestCount(pkgDir) > ceiling {
			return true
		}
	}
	return false
}

// goModuleRelDir answers the repository-relative directory (slash-separated, "." for the root) of
// the module that governs base: the nearest directory from base up to root holding a go.mod. ok is
// false when base is outside root or no go.mod lies between base and root.
func goModuleRelDir(root, base string) (string, bool) {
	rel, err := filepath.Rel(root, base)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	for d := base; ; d = filepath.Dir(d) {
		if info, err := os.Stat(filepath.Join(d, "go.mod")); err == nil && info.Mode().IsRegular() {
			r, err := filepath.Rel(root, d)
			if err != nil {
				return "", false
			}
			return filepath.ToSlash(r), true
		}
		if d == root || filepath.Dir(d) == d {
			return "", false
		}
	}
}

// isEnvAssignment reports whether a shell word is a leading NAME=value assignment.
func isEnvAssignment(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	return eq > 0 && !strings.Contains(tok[:eq], "/")
}

// shimTarget is one failing package from a go test log and the failing tests it printed.
type shimTarget struct {
	pkg         string
	tests       []string
	buildFailed bool // the FAIL line ends in [build failed] or [setup failed]
}

// shimBuildFailedRe matches the suffix go test puts on a FAIL line for a package that did not
// compile or set up, so it ran no test.
var shimBuildFailedRe = regexp.MustCompile(`\[(?:build|setup) failed\]\s*$`)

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
				out = append(out, shimTarget{pkg: pkg, tests: pending, buildFailed: shimBuildFailedRe.MatchString(line)})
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

// shimDefaultWholeSuiteCeiling is the test count above which the lane shim refuses an
// unnarrowed go test of a package, unless the module is exempt.
const shimDefaultWholeSuiteCeiling = 25

// shimWholeSuiteLimits reads the lane's whole-suite ceiling and exempt modules from root's
// .tillr.toml with the tillr settings reader, as tillr-run pins them for the shim. A missing
// or unreadable file gives the default with no exemptions; a zero ceiling gives the default.
func shimWholeSuiteLimits(root string) (int64, []string) {
	if root == "" {
		return shimDefaultWholeSuiteCeiling, nil
	}
	ws, err := settings.ReadLaneWholeSuite(root)
	if err != nil {
		return shimDefaultWholeSuiteCeiling, nil
	}
	if ws.TestCeiling <= 0 {
		return shimDefaultWholeSuiteCeiling, ws.Modules
	}
	return ws.TestCeiling, ws.Modules
}

// shimTestFuncLine reports whether a source line declares a top-level Test, Fuzz or Example
// function the way the lane shim's shim__go_count counts them.
func shimTestFuncLine(line string) bool {
	if !strings.HasPrefix(line, "func Test") && !strings.HasPrefix(line, "func Fuzz") && !strings.HasPrefix(line, "func Example") {
		return false
	}
	r := strings.TrimPrefix(line, "func ")
	r = strings.TrimPrefix(r, "Test")
	r = strings.TrimPrefix(r, "Fuzz")
	r = strings.TrimPrefix(r, "Example")
	if r == "" || (r[0] >= 'a' && r[0] <= 'z') {
		return false
	}
	return strings.Contains(r, "(")
}

// shimPackageTestCount counts the top-level Test, Fuzz and Example functions in the *_test.go
// files directly in dir (hidden and non-regular files excluded), as shim__go_count does.
func shimPackageTestCount(dir string) int64 {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var n int64
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, "_test.go") {
			continue
		}
		file := filepath.Join(dir, name)
		info, err := os.Stat(file)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			if shimTestFuncLine(line) {
				n++
			}
		}
	}
	return n
}

// shimReproductions answers the reproduction command for each failing package the evidence
// names, in log order, each in backticks, and the import paths of the failing packages that
// get none. A package with named failing tests gets its `-run` command. A package whose FAIL
// line says [build failed] or [setup failed] gets the compile-only `-exec true` command. Any
// other package with no named test gets the unnarrowed `go -C <module> test ./<pkg>` only when
// the lane shim would accept it: its directory declares no more top-level Test, Fuzz and
// Example functions than the lane ceiling, or its module is in [lanes] whole_suite_modules.
func shimReproductions(root, evidence string) (cmds, unreproduced []string) {
	ceiling, modules := shimWholeSuiteLimits(root)
	for _, t := range shimTargets(evidence) {
		moduleDir, pkgDir, ok := ResolveGoTarget(root, t.pkg)
		if !ok {
			unreproduced = append(unreproduced, t.pkg)
			continue
		}
		c := "go -C " + moduleDir + " test " + pkgDir
		switch {
		case len(t.tests) > 0:
			c += " -run '^(" + strings.Join(t.tests, "|") + ")$'"
		case t.buildFailed:
			c += " -exec true"
		case containsString(modules, moduleDir):
		case shimPackageTestCount(filepath.Join(root, filepath.FromSlash(path.Join(moduleDir, pkgDir)))) <= ceiling:
		default:
			unreproduced = append(unreproduced, t.pkg)
			continue
		}
		cmds = append(cmds, "`"+c+"`")
	}
	return cmds, unreproduced
}

// ShimCompatibleReproduction answers the targeted reproduction for a whole-suite command: the
// command shimReproductions derives for each failing package the evidence names, joined. It
// answers "" when no failing package gets one; the caller then keeps the criterion's fallback.
func ShimCompatibleReproduction(root, evidence string) string {
	cmds, _ := shimReproductions(root, evidence)
	return strings.Join(cmds, ", ")
}
