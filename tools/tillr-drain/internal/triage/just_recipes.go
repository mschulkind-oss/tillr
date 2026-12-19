package triage

import (
	"os"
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
}

// justParam is one parameter of a recipe. A variadic parameter (`*name` or `+name`) takes the
// remaining arguments.
type justParam struct {
	name     string
	def      string
	hasDef   bool
	variadic bool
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
	justInterpRe     = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_-]*)\s*\}\}`)
)

// loadJustRecipes reads the recipes of the justfile at root, keyed by name; the first
// declaration of a name wins. It answers an empty map when root is empty or has no justfile.
func loadJustRecipes(root string) map[string]*justRecipe {
	out := map[string]*justRecipe{}
	if root == "" {
		return out
	}
	var data []byte
	found := false
	for _, n := range justfileNames {
		if b, err := os.ReadFile(filepath.Join(root, n)); err == nil {
			data, found = b, true
			break
		}
	}
	if !found {
		return out
	}
	var cur *justRecipe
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
		if strings.HasPrefix(line, "#") || strings.Contains(line, ":=") {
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
		cur = &justRecipe{params: params, deps: justDepsOf(rest)}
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

// justCallOf answers the recipe a `just` simple command names, its first word that is not an
// option, and the words after it as the recipe's arguments. The name is "" when it names none.
func justCallOf(args []string) (string, []string) {
	for i, a := range args {
		if !strings.HasPrefix(a, "-") {
			rest := make([]string, 0, len(args)-i-1)
			for _, r := range args[i+1:] {
				rest = append(rest, strings.Trim(r, "'\"`"))
			}
			return strings.Trim(a, "'\"`"), rest
		}
	}
	return "", nil
}

// justRecipeOfCall answers the recipe a `just` simple command names: its first word that is
// not an option, or "" when it names none.
func justRecipeOfCall(args []string) string {
	name, _ := justCallOf(args)
	return name
}

// justRecipeReaches reports whether the named recipe, called with args, reaches a whole-suite
// go test: its body runs one, or one of its dependency recipes or recipes it calls with `just`
// does, each bound to its own arguments. seen holds the recipe calls (name and arguments)
// already searched, so a cycle ends the search rather than looping.
func justRecipeReaches(name string, args []string, recipes map[string]*justRecipe, seen map[string]bool, depth int) bool {
	if depth > justMaxDepth {
		return false
	}
	key := strings.Join(append([]string{name}, args...), "\x00")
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
		if justRecipeReaches(d.name, dargs, recipes, seen, depth+1) {
			return true
		}
	}
	for _, line := range r.body {
		if commandRunsWholeSuite(interpolateJust(line, vals), recipes, seen, depth+1) {
			return true
		}
	}
	return false
}
