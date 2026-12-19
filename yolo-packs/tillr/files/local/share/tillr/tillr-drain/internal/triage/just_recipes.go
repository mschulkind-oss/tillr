package triage

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// justfileNames are the file names a repository's justfile may carry, in the order they are tried.
var justfileNames = []string{".justfile", "justfile", "Justfile", ".Justfile"}

// justRecipe is one recipe of a justfile: the recipes it depends on and its indented body lines.
type justRecipe struct {
	deps []string
	body []string
}

var (
	justRecipeNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
	justParenRe      = regexp.MustCompile(`\([^)]*\)`)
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
		head := strings.Fields(line[:colon])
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
		var deps []string
		for _, f := range strings.Fields(justParenRe.ReplaceAllString(rest, " ")) {
			if justRecipeNameRe.MatchString(f) {
				deps = append(deps, f)
			}
		}
		cur = &justRecipe{deps: deps}
		out[name] = cur
	}
	return out
}

// justRecipeOfCall answers the recipe a `just` simple command names: its first word that is
// not an option, or "" when it names none.
func justRecipeOfCall(args []string) string {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			return strings.Trim(a, "'\"`")
		}
	}
	return ""
}

// justRecipeReaches reports whether the named recipe reaches a whole-suite go test: its body
// runs one, or one of its dependency recipes or recipes it calls with `just` does. seen holds
// the recipes already searched, so a cycle ends the search rather than looping.
func justRecipeReaches(name string, recipes map[string]*justRecipe, seen map[string]bool) bool {
	if seen[name] {
		return false
	}
	seen[name] = true
	r, ok := recipes[name]
	if !ok {
		return false
	}
	for _, d := range r.deps {
		if justRecipeReaches(d, recipes, seen) {
			return true
		}
	}
	for _, line := range r.body {
		if commandRunsWholeSuite(line, recipes, seen) {
			return true
		}
	}
	return false
}
