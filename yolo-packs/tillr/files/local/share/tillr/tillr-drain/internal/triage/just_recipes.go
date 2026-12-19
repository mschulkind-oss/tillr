package triage

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// justfileNames are the file names a repository's justfile may carry, in the order they are tried.
var justfileNames = []string{".justfile", "justfile", "Justfile", ".Justfile"}

// justRecipe is one recipe of a justfile: its parameters, the recipes it depends on (with the
// arguments of a parenthesized dependency) and its indented body lines.
type justRecipe struct {
	params []justParam
	deps   []justDep
	body   []string
	// order is the recipe's position among the justfile's recipes, in declaration order.
	order int
	// isDefault is set when the recipe carries the [default] attribute.
	isDefault bool
	// alias is set for an `alias NAME := RECIPE` entry, which names target rather than a recipe
	// of its own. An alias has no order, no body and no [default] attribute.
	alias  bool
	target string
}

// justParam is one parameter of a recipe. A variadic parameter (`*name` or `+name`) takes the
// remaining arguments.
type justParam struct {
	name     string
	def      string
	hasDef   bool
	variadic bool
	// plus is set for a `+name` variadic parameter, which needs at least one argument.
	plus bool
}

// justDep is one dependency of a recipe: a bare recipe name (no args) or a parenthesized
// `(name args...)` whose args are bound to the dependency's parameters.
type justDep struct {
	name string
	args []string
}

// justMaxDepth bounds the walk through recipes, dependencies and calls. Arguments can grow
// through interpolation, so the bound keeps the search finite as well as the seen set.
const justMaxDepth = 64

var (
	justRecipeNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
	// justAliasRe matches an `alias NAME := RECIPE` line, with an optional trailing comment.
	justAliasRe  = regexp.MustCompile(`^alias\s+([A-Za-z_][A-Za-z0-9_-]*)\s*:=\s*([A-Za-z_][A-Za-z0-9_-]*)\s*(#.*)?$`)
	justInterpRe = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_-]*)\s*\}\}`)
)

// loadJustRecipes reads the recipes of the justfile at root, keyed by name; the first
// declaration of a name wins. It answers an empty map when root is empty or has no justfile.
func loadJustRecipes(root string) map[string]*justRecipe {
	if recipes, _, ok := findJustfile(root, root); ok {
		return recipes
	}
	return map[string]*justRecipe{}
}

// findJustfile reads the justfile that a just run from directory dir finds: the first justfile
// (by justfileNames) in dir, or else in the nearest ancestor of dir up to and including root. It
// answers the recipes, the directory the justfile lies in, and false when neither exists or dir
// is not within root (see relWithin).
func findJustfile(root, dir string) (map[string]*justRecipe, string, bool) {
	if _, ok := relWithin(root, dir); !ok {
		return nil, "", false
	}
	for d := dir; ; d = filepath.Dir(d) {
		for _, n := range justfileNames {
			if data, err := os.ReadFile(filepath.Join(d, n)); err == nil {
				return parseJustfile(data), d, true
			}
		}
		if d == root || filepath.Dir(d) == d {
			return nil, "", false
		}
	}
}

// loadJustfileAt reads the recipes of the justfile at p. It answers false when p cannot be read.
func loadJustfileAt(p string) (map[string]*justRecipe, bool) {
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, false
	}
	return parseJustfile(data), true
}

// parseJustfile reads the recipes of a justfile's text, keyed by name, with their order and
// their [default] attribute.
func parseJustfile(data []byte) map[string]*justRecipe {
	out := map[string]*justRecipe{}
	var cur *justRecipe
	pendingDefault := false
	order := 0
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if cur != nil {
				cur.body = append(cur.body, strings.TrimSpace(line))
			}
			continue
		}
		cur = nil
		if strings.HasPrefix(line, "#") {
			continue
		}
		if t := strings.TrimSpace(line); strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			pendingDefault = pendingDefault || justAttrsHaveDefault(t)
			continue
		}
		if m := justAliasRe.FindStringSubmatch(line); m != nil {
			// An alias is not a recipe: it keeps the pending [default] attribute for the recipe
			// that follows it, and it does not change the order of the recipes.
			if _, dup := out[m[1]]; !dup {
				out[m[1]] = &justRecipe{alias: true, target: m[2]}
			}
			continue
		}
		def := pendingDefault
		pendingDefault = false
		if strings.Contains(line, ":=") {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon < 0 {
			continue
		}
		head := justWords(line[:colon])
		if len(head) == 0 {
			continue
		}
		name := strings.TrimPrefix(head[0], "@")
		if !justRecipeNameRe.MatchString(name) {
			continue
		}
		if _, dup := out[name]; dup {
			continue
		}
		rest := line[colon+1:]
		if i := strings.IndexByte(rest, '#'); i >= 0 {
			rest = rest[:i]
		}
		var params []justParam
		for _, h := range head[1:] {
			if p, ok := justParamOf(h); ok {
				params = append(params, p)
			}
		}
		order++
		cur = &justRecipe{params: params, deps: justDepsOf(rest), order: order, isDefault: def}
		out[name] = cur
	}
	return out
}

// justWords splits s on white space. A quoted word keeps its inner text and loses its quotes,
// so `pkgs="./..."` becomes `pkgs=./...`.
func justWords(s string) []string {
	var out []string
	var cur strings.Builder
	inWord, quote := false, byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				cur.WriteByte(c)
			}
		case c == '"' || c == '\'':
			quote, inWord = c, true
		case c == ' ' || c == '\t':
			if inWord {
				out = append(out, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		out = append(out, cur.String())
	}
	return out
}

// justParamOf reads one parameter word of a recipe header: `name`, `name=default`, `*name`,
// `+name` or `$name`. It answers false when the word names no parameter.
func justParamOf(word string) (justParam, bool) {
	var p justParam
	switch {
	case strings.HasPrefix(word, "*"), strings.HasPrefix(word, "+"):
		p.variadic = true
		p.plus = strings.HasPrefix(word, "+")
		word = word[1:]
	case strings.HasPrefix(word, "$"):
		word = word[1:]
	}
	name, def, hasDef := strings.Cut(word, "=")
	if !justRecipeNameRe.MatchString(name) {
		return justParam{}, false
	}
	p.name, p.def, p.hasDef = name, def, hasDef
	return p, true
}

// justDepsOf reads the dependency list after a recipe's colon: bare recipe names and
// parenthesized `(name args...)` groups, whose first word names the recipe.
func justDepsOf(rest string) []justDep {
	var out []justDep
	for i := 0; i < len(rest); {
		c := rest[i]
		switch {
		case c == ' ' || c == '\t':
			i++
		case c == '(':
			depth, quote, j := 0, byte(0), i
			for ; j < len(rest); j++ {
				ch := rest[j]
				if quote != 0 {
					if ch == quote {
						quote = 0
					}
					continue
				}
				if ch == '"' || ch == '\'' {
					quote = ch
				} else if ch == '(' {
					depth++
				} else if ch == ')' {
					depth--
					if depth == 0 {
						break
					}
				}
			}
			if j >= len(rest) {
				j = len(rest) - 1
			}
			if words := justWords(rest[i+1 : j]); len(words) > 0 && justRecipeNameRe.MatchString(words[0]) {
				out = append(out, justDep{name: words[0], args: words[1:]})
			}
			i = j + 1
		default:
			j := i
			for j < len(rest) && rest[j] != ' ' && rest[j] != '\t' && rest[j] != '(' {
				j++
			}
			if w := rest[i:j]; justRecipeNameRe.MatchString(w) {
				out = append(out, justDep{name: w})
			}
			i = j
		}
	}
	return out
}

// bindJustArgs binds args to params in order: a missing argument takes the parameter's default,
// and a variadic parameter takes all the remaining arguments.
func bindJustArgs(params []justParam, args []string) map[string]string {
	vals := map[string]string{}
	next := 0
	for _, p := range params {
		var v string
		switch {
		case p.variadic:
			if next < len(args) {
				v = strings.Join(args[next:], " ")
			} else if p.hasDef {
				v = p.def
			}
			next = len(args)
		case next < len(args):
			v = args[next]
			next++
		case p.hasDef:
			v = p.def
		}
		vals[p.name] = v
	}
	return vals
}

// interpolateJust replaces each `{{name}}` in line whose name is bound in vals by its value.
func interpolateJust(line string, vals map[string]string) string {
	return justInterpRe.ReplaceAllStringFunc(line, func(m string) string {
		if v, ok := vals[justInterpRe.FindStringSubmatch(m)[1]]; ok {
			return v
		}
		return m
	})
}

// justOptionsNoRecipe are the just options that list or inspect recipes, print help or the
// version, or run a command rather than a recipe. A call that gives one is not classified.
var justOptionsNoRecipe = map[string]bool{
	"--list": true, "--summary": true, "--show": true, "--dump": true, "--evaluate": true,
	"--variables": true, "--groups": true, "--fmt": true, "--init": true, "--edit": true,
	"--choose": true, "--completions": true, "--help": true, "--version": true, "--command": true,
	"-l": true, "-s": true, "-e": true, "-h": true, "-V": true, "-c": true,
}

// justLongValueOpts are the long just options that take values, with how many: --set takes a
// NAME and a VALUE.
var justLongValueOpts = map[string]int{
	"--justfile": 1, "--working-directory": 1, "--set": 2, "--shell": 1, "--shell-arg": 1,
	"--dotenv-filename": 1, "--dotenv-path": 1, "--color": 1, "--chooser": 1,
	"--timestamp-format": 1, "--tempdir": 1,
}

// justShortValueOpts are the short just options that take a value, mapped to their long names.
var justShortValueOpts = map[string]string{"-f": "--justfile", "-d": "--working-directory", "-E": "--dotenv-path"}

// justOverrideRe matches a NAME=value override, which sets a variable rather than naming a recipe.
var justOverrideRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*=`)

// justCall is one `just` simple command resolved against a justfile: the recipe it runs ("" when
// it runs none or none resolves), the arguments it gives that recipe, and the recipes it reads
// (those of its -f/--justfile file, or else the ones it was given).
type justCall struct {
	name    string
	args    []string
	recipes map[string]*justRecipe
	dir     string
}

// justRef names one recipe by the directory its justfile's recipes run in and its name. Two
// justfiles may both declare a recipe, so the name alone does not identify one.
type justRef struct {
	dir, name string
}

// parseJustCall resolves the words after `just` run from directory dir. It skips the options, the
// values of options that take one (`--opt VALUE` and `--opt=VALUE`) and NAME=value overrides to
// find the recipe word. A call that names no recipe runs the default recipe. The justfile is the
// -f/--justfile file (relative to dir unless absolute), else the one findJustfile finds from the
// -d/--working-directory directory or from dir. Recipes run in the justfile's directory, or in
// the working directory when one is given. A missing file, a directory outside root, or an option
// that lists or inspects recipes or runs none leaves the call unclassified.
func parseJustCall(root, dir string, words []string) justCall {
	trim := func(s string) string { return strings.Trim(s, "'\"`") }
	var file, work, word string
	var rest []string
	found := false
	for i := 0; i < len(words) && !found; i++ {
		a := trim(words[i])
		switch {
		case a == "--":
			if i+1 < len(words) {
				word, found = trim(words[i+1]), true
				rest = justTrimWords(words[i+2:])
			}
		case strings.HasPrefix(a, "--"):
			opt, val, hasVal := strings.Cut(a, "=")
			if justOptionsNoRecipe[opt] {
				return justCall{}
			}
			n, takesValue := justLongValueOpts[opt]
			if !takesValue {
				continue
			}
			var vals []string
			if hasVal {
				vals = append(vals, val)
			}
			for len(vals) < n && i+1 < len(words) {
				i++
				vals = append(vals, trim(words[i]))
			}
			if opt == "--justfile" && len(vals) > 0 {
				file = vals[0]
			}
			if opt == "--working-directory" && len(vals) > 0 {
				work = vals[0]
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			if justOptionsNoRecipe[a] {
				return justCall{}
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
				v = trim(words[i])
			}
			switch long {
			case "--justfile":
				file = v
			case "--working-directory":
				work = v
			}
		case justOverrideRe.MatchString(a):
		default:
			word, found = a, true
			rest = justTrimWords(words[i+1:])
		}
	}
	if dir == shimNoDir {
		return justCall{}
	}
	at := dir
	if work != "" {
		at = shimJoinDir(dir, work)
	}
	var recipes map[string]*justRecipe
	var justDir string
	if file != "" {
		p := shimJoinDir(dir, file)
		if _, ok := relWithin(root, p); !ok {
			return justCall{}
		}
		var ok bool
		if recipes, ok = loadJustfileAt(p); !ok {
			return justCall{}
		}
		justDir = path.Dir(p)
	} else {
		var ok bool
		if recipes, justDir, ok = findJustfile(root, at); !ok {
			return justCall{}
		}
	}
	runDir := justDir
	if work != "" {
		runDir = at
	}
	if !found {
		return justCall{name: justDefaultRecipe(recipes), recipes: recipes, dir: runDir}
	}
	return justCall{name: word, args: rest, recipes: recipes, dir: runDir}
}

// justCalls resolves a parsed just call into the recipe calls just runs, in order. just takes
// the words after a recipe name as its arguments, up to the number of its parameters (every
// remaining word when it has a variadic parameter); the next word names the next recipe, until
// the words run out. A word that names an alias is the recipe the alias names. It answers nil
// when a recipe word names no recipe, when a recipe gets fewer arguments than its parameters
// without defaults require, or when the call names no recipe.
func justCalls(c justCall) []justCall {
	if c.name == "" {
		return nil
	}
	words := append([]string{c.name}, c.args...)
	var out []justCall
	for len(words) > 0 {
		name := words[0]
		r, ok := c.recipes[name]
		if !ok {
			return nil
		}
		if r.alias {
			// An alias word resolves to the recipe it names, which takes the arguments.
			t, ok := c.recipes[r.target]
			if !ok || t.alias {
				return nil
			}
			name, r = r.target, t
		}
		words = words[1:]
		n := len(words)
		if !justHasVariadic(r.params) && n > len(r.params) {
			n = len(r.params)
		}
		args := words[:n]
		words = words[n:]
		if !justArgsSuffice(r.params, len(args)) {
			return nil
		}
		out = append(out, justCall{name: name, args: args, recipes: c.recipes, dir: c.dir})
	}
	return out
}

// justHasVariadic reports whether a recipe's parameters include a variadic one.
func justHasVariadic(params []justParam) bool {
	for _, p := range params {
		if p.variadic {
			return true
		}
	}
	return false
}

// justArgsSuffice reports whether n arguments give a recipe with params every argument its
// parameters without defaults require: one each, and one more for a `+` variadic parameter.
func justArgsSuffice(params []justParam, n int) bool {
	need := 0
	for _, p := range params {
		switch {
		case p.hasDef:
		case p.variadic:
			if p.plus {
				need++
			}
		default:
			need++
		}
	}
	return n >= need
}

// justTrimWords strips the quotes around each word of ws.
func justTrimWords(ws []string) []string {
	out := make([]string, 0, len(ws))
	for _, w := range ws {
		out = append(out, strings.Trim(w, "'\"`"))
	}
	return out
}

// justAttrsHaveDefault reports whether a recipe attribute line such as `[default]` or
// `[group('x'), default]` carries the default attribute. Parenthesized arguments are ignored.
func justAttrsHaveDefault(t string) bool {
	inner := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(t), "["), "]")
	inner = justAttrArgsRe.ReplaceAllString(inner, "")
	for _, part := range strings.Split(inner, ",") {
		if strings.TrimSpace(part) == "default" {
			return true
		}
	}
	return false
}

var justAttrArgsRe = regexp.MustCompile(`\([^)]*\)`)

// justDefaultRecipe answers the recipe a just call with no recipe word runs: the recipe marked
// [default], or else the first recipe declared. It is "" when the justfile declares no recipe.
func justDefaultRecipe(recipes map[string]*justRecipe) string {
	var first, def *justRecipe
	var firstName, defName string
	for name, r := range recipes {
		if r.alias {
			continue
		}
		if first == nil || r.order < first.order {
			first, firstName = r, name
		}
		if r.isDefault && (def == nil || r.order < def.order) {
			def, defName = r, name
		}
	}
	if def != nil {
		return defName
	}
	return firstName
}

// justRecipeReaches reports whether the named recipe, run in directory dir and called with args,
// reaches a whole-suite go test: its body runs one, or one of its dependency recipes or recipes it
// calls with `just` does, each bound to its own arguments. seen holds the recipe calls (directory,
// name and arguments) already searched, so a cycle ends the search rather than looping.
func justRecipeReaches(root, name string, args []string, recipes map[string]*justRecipe, dir string, seen map[string]bool, depth int) bool {
	if depth > justMaxDepth {
		return false
	}
	key := strings.Join(append([]string{dir, name}, args...), "\x00")
	if seen[key] {
		return false
	}
	seen[key] = true
	r, ok := recipes[name]
	if !ok {
		return false
	}
	vals := bindJustArgs(r.params, args)
	for _, d := range r.deps {
		dargs := make([]string, len(d.args))
		for i, a := range d.args {
			dargs[i] = interpolateJust(a, vals)
		}
		if justRecipeReaches(root, d.name, dargs, recipes, dir, seen, depth+1) {
			return true
		}
	}
	for _, line := range r.body {
		if commandRunsWholeSuite(root, dir, interpolateJust(line, vals), seen, depth+1) {
			return true
		}
	}
	return false
}
