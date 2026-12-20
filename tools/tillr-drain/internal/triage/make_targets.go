package triage

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// makeMaxDepth bounds how deep make targets, recipes and recursive make calls nest.
const makeMaxDepth = 64

// makeMaxExpand bounds how deep variable references expand inside each other.
const makeMaxExpand = 32

// makeMaxIncludeDepth bounds how deep included makefiles nest.
const makeMaxIncludeDepth = 16

// makeCommands are the make programs the classifier reads (bare or by absolute path, see path.Base).
var makeCommands = map[string]bool{"make": true, "gmake": true, "bsdmake": true}

// makeValueLong are the long make options that take a value (given as a separate argument unless
// written with `=`), and makeValueShort the short ones.
var makeValueLong = map[string]bool{
	"include-dir": true, "old-file": true, "assume-old": true, "what-if": true, "new-file": true,
	"assume-new": true, "eval": true,
}
var makeValueShort = map[byte]bool{'I': true, 'o': true, 'W': true}

// makeNonExecLong and makeNonExecShort are the options that run nothing the classifier reads: a dry
// run, help and version. A call with one is unclassified.
var makeNonExecLong = map[string]bool{"dry-run": true, "just-print": true, "recon": true, "help": true, "version": true}
var makeNonExecShort = map[byte]bool{'n': true, 'h': true, 'v': true}

var (
	makeNumRe       = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)
	makeOverrideRe  = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_.-]*)=(.*)$`)
	makeAssignRe    = regexp.MustCompile(`^([A-Za-z_.][A-Za-z0-9_.-]*)[ \t]*(:::=|::=|:=|\?=|\+=|!=|=)[ \t]*(.*)$`)
	makeTargetVarRe = regexp.MustCompile(`^\s*[A-Za-z_][A-Za-z0-9_.-]*\s*(:::=|::=|:=|\?=|\+=|!=|=)`)
)

// makeRef is a make target a command runs, identified by the directory make runs in and its name.
type makeRef struct {
	dir, target string
}

// label names a make target for a message: its name, with the directory relative to root when
// that is not root itself.
func (r makeRef) label(root string) string {
	if rel, ok := relWithin(root, r.dir); ok && rel != "." {
		return rel + "/" + r.target
	}
	return r.target
}

// makeCall is the parsed options and operands of one make command.
type makeCall struct {
	dir       string
	files     []string
	operands  []string
	overrides map[string]string
}

// parseMakeCall reads the arguments of a make command run from cwd. `-C`/`--directory` change the
// directory in order, relative to the one before; `-f`/`--file`/`--makefile` name makefiles relative
// to the effective directory. Options that take a value are skipped with it, and `-j`/`-l` take a
// following number only. NAME=VALUE operands are variable overrides and the rest are targets. ok is
// false for a command that runs nothing (-n, -h, -v) or that gives an option without its value.
func parseMakeCall(cwd string, args []string) (makeCall, bool) {
	mc := makeCall{dir: cwd, overrides: map[string]string{}}
	var ops []string
	for i := 0; i < len(args); i++ {
		tok := args[i]
		switch {
		case tok == "--":
			ops = append(ops, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(tok, "--"):
			name, val, hasVal := strings.Cut(tok[2:], "=")
			switch {
			case name == "directory" || name == "file" || name == "makefile":
				if !hasVal {
					if i+1 >= len(args) {
						return mc, false
					}
					i++
					val = args[i]
				}
				if name == "directory" {
					mc.dir = shimJoinDir(mc.dir, val)
				} else {
					mc.files = append(mc.files, val)
				}
			case makeValueLong[name]:
				if !hasVal {
					if i+1 >= len(args) {
						return mc, false
					}
					i++
				}
			case name == "jobs" || name == "load-average":
				if !hasVal && i+1 < len(args) && makeNumRe.MatchString(args[i+1]) {
					i++
				}
			case makeNonExecLong[name]:
				return mc, false
			}
		case len(tok) > 1 && tok[0] == '-':
			for j := 1; j < len(tok); j++ {
				c := tok[j]
				rest := tok[j+1:]
				switch {
				case c == 'C' || c == 'f':
					val := rest
					if val == "" {
						if i+1 >= len(args) {
							return mc, false
						}
						i++
						val = args[i]
					}
					if c == 'C' {
						mc.dir = shimJoinDir(mc.dir, val)
					} else {
						mc.files = append(mc.files, val)
					}
					j = len(tok)
				case makeValueShort[c]:
					if rest == "" {
						if i+1 >= len(args) {
							return mc, false
						}
						i++
					}
					j = len(tok)
				case c == 'j' || c == 'l':
					if rest == "" && i+1 < len(args) && makeNumRe.MatchString(args[i+1]) {
						i++
					}
					j = len(tok)
				case makeNonExecShort[c]:
					return mc, false
				}
			}
		default:
			ops = append(ops, tok)
		}
	}
	for _, op := range ops {
		if m := makeOverrideRe.FindStringSubmatch(op); m != nil {
			mc.overrides[m[1]] = m[2]
		} else {
			mc.operands = append(mc.operands, op)
		}
	}
	return mc, true
}

// makeVar is a make variable: a simple one (:=) holds its expanded value, a recursive one its raw
// text, expanded when used.
type makeVar struct {
	raw    string
	value  string
	simple bool
}

// makeRule is the prerequisites (raw text, one entry per rule line) and recipe lines (raw) of a target.
type makeRule struct {
	prereqs []string
	recipes []string
}

// makeFile is one makefile set (the -f files, or the default one, with their includes) read for a
// make call: its variables, rules and default goal, with the command-line overrides in effect.
type makeFile struct {
	root      string
	dir       string
	id        string
	overrides map[string]string
	vars      map[string]makeVar
	rules     map[string]*makeRule
	order     []string
	included  map[string]bool
	bad       bool
	dynamic   bool
	depth     int
}

// makeInvocation is a make call read for classification: its makefile set, the directory make runs
// in, and the targets it builds (the named ones, or the default goal).
type makeInvocation struct {
	file    *makeFile
	dir     string
	targets []string
}

// readMakeInvocation reads the make call args run from cwd (see parseMakeCall) and its makefile set
// under root. ok is false when the call runs nothing, its effective directory lies outside root, no
// makefile is found, a makefile or required include is missing or unreadable, or no target results.
func readMakeInvocation(root, cwd string, args []string) (makeInvocation, bool) {
	mc, ok := parseMakeCall(cwd, args)
	if !ok {
		return makeInvocation{}, false
	}
	f, ok := loadMakefile(root, mc)
	if !ok {
		return makeInvocation{}, false
	}
	targets := mc.operands
	if len(targets) == 0 {
		g := f.defaultGoal()
		if g == "" {
			return makeInvocation{}, false
		}
		targets = []string{g}
	}
	return makeInvocation{file: f, dir: mc.dir, targets: targets}, true
}

// loadMakefile reads the makefile set of a make call under root. Without -f it reads GNUmakefile,
// makefile, then Makefile from the effective directory, the first one that exists.
func loadMakefile(root string, mc makeCall) (*makeFile, bool) {
	if _, ok := relWithin(root, mc.dir); !ok {
		return nil, false
	}
	files := mc.files
	if len(files) == 0 {
		for _, name := range []string{"GNUmakefile", "makefile", "Makefile"} {
			if info, err := os.Stat(filepath.Join(mc.dir, name)); err == nil && info.Mode().IsRegular() {
				files = []string{name}
				break
			}
		}
		if len(files) == 0 {
			return nil, false
		}
	}
	f := &makeFile{root: root, dir: mc.dir, overrides: mc.overrides, vars: map[string]makeVar{}, rules: map[string]*makeRule{}, included: map[string]bool{}}
	var abs []string
	for _, name := range files {
		p := shimJoinDir(mc.dir, name)
		abs = append(abs, p)
		f.include(p, false)
	}
	if f.bad {
		return nil, false
	}
	f.id = makeID(mc.dir, abs, mc.overrides)
	return f, true
}

// makeID names a makefile set for the cycle protection of the recursive classification: the
// directory, the makefiles and the overrides in effect.
func makeID(dir string, files []string, overrides map[string]string) string {
	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(dir + "\x00" + strings.Join(files, "\x00"))
	for _, k := range keys {
		fmt.Fprintf(&b, "\x00%s=%s", k, overrides[k])
	}
	return b.String()
}

// include reads and parses the makefile p. A file outside root, missing or unreadable is an error
// unless optional; a file already read is skipped, so a cycle of includes ends.
func (f *makeFile) include(p string, optional bool) {
	if _, ok := relWithin(f.root, p); !ok {
		f.bad = f.bad || !optional
		return
	}
	if f.included[p] {
		return
	}
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() {
		f.bad = f.bad || !optional
		return
	}
	data, err := os.ReadFile(p)
	if err != nil {
		f.bad = true
		return
	}
	f.included[p] = true
	if f.depth >= makeMaxIncludeDepth {
		f.bad = true
		return
	}
	f.depth++
	f.parse(string(data))
	f.depth--
}

// makeLogicalLines joins the continued lines of a makefile (a trailing backslash joins the next
// line). A recipe line keeps its tab; a continuation of a recipe line drops the next line's tab.
func makeLogicalLines(text string) []string {
	raw := strings.Split(text, "\n")
	var out []string
	for i := 0; i < len(raw); i++ {
		line := strings.TrimSuffix(raw[i], "\r")
		for strings.HasSuffix(line, "\\") && i+1 < len(raw) {
			i++
			next := strings.TrimSuffix(raw[i], "\r")
			if strings.HasPrefix(line, "\t") {
				next = strings.TrimPrefix(next, "\t")
			} else {
				next = strings.TrimLeft(next, " \t")
			}
			line = line[:len(line)-1] + " " + next
		}
		out = append(out, line)
	}
	return out
}

// parse reads the makefile text: variable definitions, include directives, and rules with their
// recipe lines. Conditional and define blocks are not evaluated: define bodies are skipped and both
// branches of a conditional are read.
func (f *makeFile) parse(text string) {
	var cur []*makeRule
	defining := false
	for _, line := range makeLogicalLines(text) {
		if defining {
			if strings.TrimSpace(line) == "endef" {
				defining = false
			}
			continue
		}
		if strings.HasPrefix(line, "\t") {
			for _, r := range cur {
				r.recipes = append(r.recipes, line[1:])
			}
			continue
		}
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		cur = nil
		words := strings.Fields(t)
		for len(words) > 1 && (words[0] == "export" || words[0] == "override" || words[0] == "private") {
			t = strings.TrimSpace(t[len(words[0]):])
			words = strings.Fields(t)
		}
		switch words[0] {
		case "define":
			defining = true
			continue
		case "ifeq", "ifneq", "ifdef", "ifndef", "else", "endif", "vpath", "unexport", "undefine", "endef":
			continue
		case "include", "-include", "sinclude":
			rest := strings.TrimSpace(t[len(words[0]):])
			for _, name := range strings.Fields(f.expand(rest, "", 0)) {
				f.include(shimJoinDir(f.dir, name), words[0] != "include")
			}
			continue
		}
		if m := makeAssignRe.FindStringSubmatch(t); m != nil {
			f.assign(m[1], m[2], m[3])
			continue
		}
		cur = f.rule(t)
	}
}

// assign applies one variable definition with its operator, unless a command-line override names
// the variable. `!=` (a shell assignment) is not run and leaves the variable as it was.
func (f *makeFile) assign(name, op, raw string) {
	if op == "!=" {
		// A shell assignment runs a command whose value is not known here.
		f.dynamic = true
	}
	if _, ok := f.overrides[name]; ok {
		return
	}
	raw = strings.TrimSpace(raw)
	old, exists := f.vars[name]
	switch op {
	case ":=", "::=", ":::=":
		f.vars[name] = makeVar{value: f.expand(raw, "", 0), simple: true}
	case "=":
		f.vars[name] = makeVar{raw: raw}
	case "?=":
		if !exists {
			f.vars[name] = makeVar{raw: raw}
		}
	case "+=":
		switch {
		case !exists:
			f.vars[name] = makeVar{raw: raw}
		case old.simple:
			f.vars[name] = makeVar{value: joinWords(old.value, f.expand(raw, "", 0)), simple: true}
		default:
			f.vars[name] = makeVar{raw: joinWords(old.raw, raw)}
		}
	}
}

// joinWords joins two make values with a blank, leaving out an empty side.
func joinWords(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + " " + b
}

// rule reads a rule line (targets: prerequisites ; recipe) and answers the rules its targets get
// the recipe lines that follow it. A pattern rule, a target-specific variable and a line with no
// colon are not rules and answer nil.
func (f *makeFile) rule(t string) []*makeRule {
	colon := strings.IndexByte(t, ':')
	if colon < 0 {
		return nil
	}
	after := strings.TrimPrefix(t[colon+1:], ":")
	if makeTargetVarRe.MatchString(after) || strings.Contains(t[:colon], "%") {
		return nil
	}
	targets := strings.Fields(f.expand(t[:colon], "", 0))
	prereqs, recipe, hasRecipe := strings.Cut(after, ";")
	var rules []*makeRule
	for _, name := range targets {
		r := f.rules[name]
		if r == nil {
			r = &makeRule{}
			f.rules[name] = r
			f.order = append(f.order, name)
		}
		r.prereqs = append(r.prereqs, prereqs)
		if hasRecipe {
			r.recipes = append(r.recipes, recipe)
		}
		rules = append(rules, r)
	}
	return rules
}

// defaultGoal answers the target make builds when none is named: the .DEFAULT_GOAL variable when it
// is set, else the first target that is not special (does not start with `.`, no `%`). "" when there
// is none.
func (f *makeFile) defaultGoal() string {
	if g := strings.Fields(f.lookup(".DEFAULT_GOAL", "", 0)); len(g) > 0 {
		return g[0]
	}
	for _, name := range f.order {
		if !strings.HasPrefix(name, ".") && !strings.Contains(name, "%") {
			return name
		}
	}
	return ""
}

// expand expands the make references in s: $(NAME), ${NAME}, $X, the functions as empty text,
// $(MAKE) as make, $@ as target, and $$ as $. depth bounds references that expand into each other.
func (f *makeFile) expand(s, target string, depth int) string {
	if depth > makeMaxExpand {
		return ""
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '$' || i+1 >= len(s) {
			b.WriteByte(c)
			continue
		}
		n := s[i+1]
		switch {
		case n == '$':
			b.WriteByte('$')
			i++
		case n == '(' || n == '{':
			end := makeClose(s, i+1)
			if end < 0 {
				b.WriteString(s[i:])
				return b.String()
			}
			b.WriteString(f.reference(s[i+2:end], target, depth))
			i = end
		default:
			b.WriteString(f.reference(string(n), target, depth))
			i++
		}
	}
	return b.String()
}

// makeClose answers the index of the bracket closing the one at s[open], or -1.
func makeClose(s string, open int) int {
	opener := s[open]
	closer := byte(')')
	if opener == '{' {
		closer = '}'
	}
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case opener:
			depth++
		case closer:
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// reference answers the text of one make reference: the inside of $(...) or ${...}, or a single
// character. A function call (a name with blanks) is empty; NAME:from=to substitutes suffixes.
func (f *makeFile) reference(ref, target string, depth int) string {
	name, subst, hasSubst := ref, "", false
	if i := strings.IndexByte(ref, ':'); i >= 0 && !strings.ContainsAny(ref[:i], " \t,") {
		name, subst, hasSubst = ref[:i], ref[i+1:], true
	}
	if strings.Contains(name, "$") {
		name = f.expand(name, target, depth+1)
	}
	name = strings.TrimSpace(name)
	if fn := strings.Fields(name); len(fn) > 0 && (fn[0] == "shell" || fn[0] == "eval" || fn[0] == "call") {
		// A shell or eval call, or a user function, runs or builds text that is not known here.
		f.dynamic = true
	}
	if strings.ContainsAny(name, " \t") {
		return ""
	}
	var val string
	switch name {
	case "MAKE":
		val = "make"
	case "@":
		val = target
	default:
		val = f.lookup(name, target, depth)
	}
	if hasSubst {
		from, to, ok := strings.Cut(subst, "=")
		if ok {
			words := strings.Fields(val)
			for k, w := range words {
				if strings.HasSuffix(w, from) {
					words[k] = strings.TrimSuffix(w, from) + to
				}
			}
			val = strings.Join(words, " ")
		}
	}
	return val
}

// lookup answers the value of the variable name: its command-line override, else its definition.
func (f *makeFile) lookup(name, target string, depth int) string {
	if raw, ok := f.overrides[name]; ok {
		return f.expand(raw, target, depth+1)
	}
	v, ok := f.vars[name]
	if !ok {
		return ""
	}
	if v.simple {
		return v.value
	}
	return f.expand(v.raw, target, depth+1)
}

// makeRecipeText strips the leading @, - and + recipe prefixes and blanks from a recipe line.
func makeRecipeText(s string) string {
	return strings.TrimLeft(s, " \t@-+")
}

// makeTargetReaches reports whether the target of makefile set f, run from its directory, reaches a
// whole-suite go test: one of its prerequisites does, or one of its recipe lines does (see
// commandRunsWholeSuiteRec). seen holds the targets already searched, so a cycle ends the search.
func makeTargetReaches(root string, f *makeFile, target string, seen map[string]bool, depth int, rec *shimRecord) bool {
	if depth > makeMaxDepth {
		if rec != nil {
			rec.unclassified = true
		}
		return false
	}
	key := "make\x00" + f.id + "\x00" + target
	if seen[key] {
		return false
	}
	seen[key] = true
	r, ok := f.rules[target]
	if !ok {
		return false
	}
	for _, p := range r.prereqs {
		for _, name := range strings.Fields(f.expand(strings.ReplaceAll(p, "|", " "), target, 0)) {
			if makeTargetReaches(root, f, name, seen, depth+1, rec) {
				return true
			}
		}
	}
	for _, line := range r.recipes {
		cmd := makeRecipeText(f.expand(line, target, 0))
		if cmd == "" {
			continue
		}
		if f.dynamic {
			markUnclassified(rec)
		}
		if commandRunsWholeSuiteRec(root, f.dir, cmd, seen, depth+1, rec) {
			return true
		}
	}
	return false
}

// makeRefsIn names the make targets the make calls in command run from directory cwd build, each
// once, in order: the named targets of each call, or its default goal.
func makeRefsIn(root, cwd, command string) []makeRef {
	var out []makeRef
	shimSimpleCommandsDirIn(root, command, cwd, func(toks []string, dir string) {
		if !makeCommands[path.Base(toks[0])] {
			return
		}
		inv, ok := readMakeInvocation(root, dir, toks[1:])
		if !ok {
			return
		}
		for _, t := range inv.targets {
			ref := makeRef{dir: inv.dir, target: t}
			if !containsMakeRef(out, ref) {
				out = append(out, ref)
			}
		}
	})
	return out
}

// containsMakeRef reports whether refs holds ref.
func containsMakeRef(refs []makeRef, ref makeRef) bool {
	for _, r := range refs {
		if r == ref {
			return true
		}
	}
	return false
}

// makeWholeSuiteRefs names the make targets of the make calls in command, run from directory cwd,
// that reach a whole-suite go test (see makeTargetReaches), each once, in order. A target such as
// `fmt` that reaches none is left out.
func makeWholeSuiteRefs(root, cwd, command string) []makeRef {
	var out []makeRef
	shimSimpleCommandsDirIn(root, command, cwd, func(toks []string, dir string) {
		if !makeCommands[path.Base(toks[0])] {
			return
		}
		inv, ok := readMakeInvocation(root, dir, toks[1:])
		if !ok {
			return
		}
		for _, t := range inv.targets {
			ref := makeRef{dir: inv.dir, target: t}
			if containsMakeRef(out, ref) {
				continue
			}
			if makeTargetReaches(root, inv.file, t, map[string]bool{}, 0, nil) {
				out = append(out, ref)
			}
		}
	})
	return out
}
